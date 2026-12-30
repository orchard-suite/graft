package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/program"
)

// A call to a served cloud's own host is carried to the gate, which reads
// it and lends it the person's pass. A host no tool serves is not carried
// at all, and a call with no session reaches no product.
func TestACallToAServedHostIsCarriedToTheGateAndNoOtherHostIs(t *testing.T) {
	var got []*http.Request
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Clone(r.Context()))
		_, _ = io.WriteString(w, "{}")
	}))
	t.Cleanup(up.Close)
	prog, err := program.Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	issuer := httptest.NewTLSServer(http.NotFoundHandler())
	cert, client := issuer.TLS.Certificates[0], issuer.Client()
	issuer.Close()
	gate := httptest.NewServer(New(nil, &fakeDesk{product: up.URL, hostTLS: &cert}, prog, discard, "test", "https://graft.example.com").Handle())
	t.Cleanup(gate.Close)
	at, _ := url.Parse(gate.URL)
	via := client.Transport.(*http.Transport)
	via.Proxy = http.ProxyURL(at)
	// httptest's certificate names example.com.
	via.TLSClientConfig.ServerName = "example.com"

	call := func(address, bearer string) (*http.Response, string, error) {
		req, _ := http.NewRequest(http.MethodGet, address, nil)
		req.Header.Set("Authorization", "Bearer "+bearer)
		resp, err := client.Do(req)
		if err != nil {
			return nil, "", err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body), nil
	}
	standIn := desk.StandIn("live-secret", "tenant", "https://management.example.com", time.Now().Add(time.Hour))
	resp, _, err := call("https://management.example.com/v1/guests/a%23EXT%23%3F?api-version=1", standIn)
	if err != nil || resp.StatusCode != http.StatusOK || len(got) != 1 || got[0].Header.Get("Authorization") != "Bearer the-persons-pass" ||
		got[0].URL.EscapedPath() != "/v1/guests/a%23EXT%23%3F" || got[0].URL.RawQuery != "api-version=1" {
		t.Fatalf("a carried call: %v, the product got %+v", err, got)
	}
	resp, body, err := call("https://management.example.com/v2/other", standIn)
	if err != nil || resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "files reaches only /v1/") {
		t.Fatalf("a call past the tool's reach: %v %s", err, body)
	}
	resp, body, err = call("https://management.example.com/v1/x", "a-secret-of-no-session")
	if err != nil || resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "GateRefused") {
		t.Fatalf("a call of no session: %v %s", err, body)
	}
	for _, address := range []string{"https://vault.example.com/v1/x", "https://management.example.com:8443/v1/x"} {
		if _, _, err := call(address, standIn); err == nil {
			t.Errorf("%s was carried", address)
		}
	}
	if len(got) != 1 {
		t.Fatalf("the product got %d calls", len(got))
	}
}
