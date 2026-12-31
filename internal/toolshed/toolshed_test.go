package toolshed

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A person's packs and a builder's are two reads, and each keeps its own
// last answer for when Toolshed is away.
func TestAPersonAndABuilderAreReadApartAndKeptApart(t *testing.T) {
	away := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if away {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		switch r.URL.RequestURI() {
		case "/v1/people/ana@example.com/packs?target=session":
			_, _ = w.Write([]byte(`{"packs":[{"pack":"mine","ring":"mine"}],"layers":["mine"]}`))
		case "/v1/builders/platform-builder/packs?target=session":
			_, _ = w.Write([]byte(`{"packs":[{"pack":"technology","ring":"everyone","through":"platform"},{"pack":"platform","ring":"platform"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c, ctx := New(srv.URL, "a-token"), context.Background()
	for _, gone := range []bool{false, true} {
		away = gone
		if p, stale, err := c.For(ctx, "Ana@example.com"); err != nil || stale != gone || strings.Join(p.Names(), " ") != "mine" {
			t.Errorf("away %v: the person holds %v (stale %v, %v)", gone, p.Names(), stale, err)
		}
		if p, stale, err := c.ForBuilder(ctx, "platform-builder"); err != nil || stale != gone || strings.Join(p.Names(), " ") != "technology platform" {
			t.Errorf("away %v: the builder holds %v (stale %v, %v)", gone, p.Names(), stale, err)
		}
	}
	away = false
	if _, _, err := c.ForBuilder(ctx, "no-such"); err == nil {
		t.Error("a builder the shed does not declare was answered")
	}
}
