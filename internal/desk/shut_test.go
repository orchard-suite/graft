package desk

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func TestARepositoryIsNamedOneWay(t *testing.T) {
	fx := newFixture(t)
	for _, repo := range []string{"acme/lz%2deast", "acme%2Flz-east", "acme//lz-east", "acme/./lz-east", "acme/../lz-east", "acme/lz-east.git", "acme/lz-east.GIT", "acme/lz east", ""} {
		_, err := fx.d.Forge(context.Background(), hostedSession+"c1", repo, "POST", "/git-receive-pack", "")
		var refused *Refusal
		if !errors.As(err, &refused) || refused.Status != http.StatusNotFound {
			t.Errorf("%q: %v", repo, err)
		}
	}
}

func TestAPathThatHidesAClimbIsSeen(t *testing.T) {
	for path, want := range map[string]bool{
		"/v1.0/me/notes/%2e%2e/mail":     true,
		"/v1.0/me/notes/%252E%252e/mail": true,
		"/v1.0/me/notes/.%2e%2fmail":     true,
		"/v1.0/me/notes/..%5cmail":       true,
		"/v1.0/me/notes/100%25":          false,
		"/v1.0/me/notes/a%2Eb":           false,
		"/v1.0/me/notes/today":           false,
	} {
		if got := climbsHidden(path); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
	fx, _, p := gateFixture(t)
	res, err := asLead(fx, map[string]any{"path": "/v1.0/me/drive/%2e%2e/mail"})
	if err != nil || res.State != "refused" || len(p.calls) != 0 {
		t.Fatalf("%+v %v, product calls %v", res, err, p.calls)
	}
}

func TestAnActTheGateCannotJudgeDoesNotGo(t *testing.T) {
	fx := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if waits, err := fx.d.ActWaits(ctx, hostedSession+"c-unread", "files", http.MethodPost); err == nil {
		t.Fatalf("waits %v and no error, though nothing was read", waits)
	}
}

func TestWordsThatMergeAreNoComment(t *testing.T) {
	const js, form = "application/json; charset=utf-8", "application/x-www-form-urlencoded"
	for _, c := range []struct {
		kind, body, query string
		ok                bool
	}{
		{js, `{"body":"see /merge in the docs"}`, "", true},
		{js, `{"description":"/label ~bug"}`, "", true},
		{form, "body=fine", "", true},
		{"", "", "", true},
		{js, `{"body":"ok\n/merge"}`, "", false},
		{js, `{"body":"/approve","body":"ok"}`, "", false},
		{js, `{"body":"  /Submit_Review approve"}`, "", false},
		{form, "body=ok%0A%2Fship", "", false},
		{"", "", "body=%2Fmerge", false},
		{"multipart/form-data; boundary=x", "--x", "", false},
		{"", "body=ok", "", false},
		{js, `{"body":`, "", false},
	} {
		if err := ForgeWords(c.kind, []byte(c.body), c.query); (err == nil) != c.ok {
			t.Errorf("%s %q %q: %v", c.kind, c.body, c.query, err)
		}
	}
}
