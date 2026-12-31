package oauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/signin"
)

// forge answers as a GitHub App's sign-in does: a code once, each
// renewing token once, and the person's login.
type forge struct {
	mu      sync.Mutex
	n       int
	spent   map[string]bool
	asked   []url.Values
	expires int
}

func (f *forge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/login/oauth/access_token":
		_ = r.ParseForm()
		f.asked = append(f.asked, r.PostForm)
		if r.PostForm.Get("client_secret") != "s3cret" {
			_, _ = w.Write([]byte(`{"error":"incorrect_client_credentials"}`))
			return
		}
		used := r.PostForm.Get("code") + r.PostForm.Get("refresh_token")
		if f.spent[used] {
			_, _ = w.Write([]byte(`{"error":"bad_refresh_token"}`))
			return
		}
		f.spent[used] = true
		f.n++
		n := strings.Repeat("x", f.n)
		_, _ = w.Write([]byte(`{"access_token":"ghu_` + n + `","refresh_token":"ghr_` + n + `","expires_in":` + strconv.Itoa(f.expires) + `}`))
	case "/api/user":
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghu_") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"login":"ana-at-forge"}`))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func provider(t *testing.T, f *forge) (*Provider, *time.Time) {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return &Provider{Endpoints: GitHub(srv.URL, srv.URL+"/api"), ClientID: "Iv1.app", SecretFile: secret, HTTP: srv.Client(), Now: func() time.Time { return now }}, &now
}

func TestAPersonSignsInOnceAndEachRenewingTokenIsSpentOnce(t *testing.T) {
	f := &forge{spent: map[string]bool{}, expires: 28800}
	p, now := provider(t, f)
	ctx := context.Background()
	u, err := p.ConsentURL(signin.Consent{State: "st", Redirect: "https://graft.example.com/api/forge/callback"})
	if err != nil || !strings.Contains(u, "client_id=Iv1.app") || !strings.Contains(u, "state=st") {
		t.Fatalf("consent url %s %v", u, err)
	}
	g, err := p.Redeem(ctx, signin.Consent{Redirect: "https://graft.example.com/api/forge/callback"}, "c1")
	if err != nil || g.Person != "ana-at-forge" || g.Access != "ghu_x" || g.Refresh != "ghr_x" {
		t.Fatalf("redeem %+v %v", g, err)
	}
	if _, err := p.Redeem(ctx, signin.Consent{}, "c1"); !errors.Is(err, signin.ErrConsent) {
		t.Fatalf("a code answered twice: %v", err)
	}
	pass, kept, err := p.Pass(ctx, g, signin.Agent{}, "", nil)
	if err != nil || pass.Token != "ghu_x" || kept != g {
		t.Fatalf("a token that stands is used as it is: %+v %v", pass, err)
	}
	*now = now.Add(8 * time.Hour)
	pass, next, err := p.Pass(ctx, g, signin.Agent{}, "", nil)
	if err != nil || pass.Token == "ghu_x" || next.Refresh == g.Refresh || next.Person != "ana-at-forge" || !pass.Until.After(*now) {
		t.Fatalf("a token past its end is renewed: %+v %+v %v", pass, next, err)
	}
	if _, _, err := p.Pass(ctx, g, signin.Agent{}, "", nil); !errors.Is(err, signin.ErrConsent) {
		t.Fatalf("a renewing token spent twice: %v", err)
	}
}

func TestAWrongSecretIsNoLostGrant(t *testing.T) {
	f := &forge{spent: map[string]bool{}, expires: 28800}
	p, _ := provider(t, f)
	if err := os.WriteFile(p.SecretFile, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := p.Pass(context.Background(), signin.Grant{Refresh: "ghr_q", Person: "ana-at-forge"}, signin.Agent{}, "", nil)
	if err == nil || errors.Is(err, signin.ErrConsent) {
		t.Fatalf("a secret the forge refused took the person's grant: %v", err)
	}
}

func TestATokenThatNeverEndsIsUsedAsItIs(t *testing.T) {
	f := &forge{spent: map[string]bool{}}
	p, _ := provider(t, f)
	g, err := p.Redeem(context.Background(), signin.Consent{}, "c1")
	if err != nil || !g.Until.IsZero() {
		t.Fatalf("redeem %+v %v", g, err)
	}
	pass, _, err := p.Pass(context.Background(), g, signin.Agent{}, "", nil)
	if err != nil || pass.Token != g.Access || len(f.asked) != 1 {
		t.Fatalf("pass %+v %v, asked %d", pass, err, len(f.asked))
	}
}
