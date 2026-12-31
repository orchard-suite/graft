package desk

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/program"
)

// webFixture is the served fixture whose template also reads the public
// web, held for conversation c1, and a site the gate may reach.
func webFixture(t *testing.T) (*fixture, string, *httptest.Server) {
	t.Helper()
	fx, _ := servedFixture(t)
	tmpl := fx.d.prog.Agents[0]
	tmpl.Tools = append(tmpl.Tools, program.TemplateTool{ID: "web", Authority: program.AsPublic, Serve: &program.Serve{}})
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/docs":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<html><head><title>The docs</title><script>var secret = 1;</script></head><body>
<h1>Getting started</h1><p>Read the <a href="/docs/next#top">next page</a> first.</p><ul><li>one</li><li>two</li></ul></body></html>`)
		case "/docs/next":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "the next page")
		case "/long":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, strings.Repeat("a", pageChunk+10))
		case "/away":
			http.Redirect(w, r, "/docs/next", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(site.Close)
	// The site answers on the loopback, which the gate never reaches: the
	// test lets it, and checks the real rule apart.
	fx.d.web = publicWeb(func(netip.Addr, int) bool { return true })
	return fx, hostOn(fx, "c1", nil), site
}

func TestTheGateFetchesOnlyAnAddressTheConversationHoldsFromOutsideItsAgent(t *testing.T) {
	fx, session, site := webFixture(t)
	ctx := context.Background()
	fetch := func(address string, offset int) ServedAnswer {
		t.Helper()
		got, err := fx.d.FetchPublic(ctx, session, "web", address, offset)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := fetch(site.URL+"/docs", 0); !got.Error || !strings.Contains(got.Text, "does not hold that address") {
		t.Fatalf("an address nobody gave the conversation was fetched: %+v", got)
	}
	fx.d.Found(ctx, session, []string{site.URL + "/docs"})
	got := fetch(site.URL+"/docs", 0)
	for _, want := range []string{"Title: The docs", "# Getting started", "[next page](" + site.URL + "/docs/next)", "- one"} {
		if got.Error || !strings.Contains(got.Text, want) {
			t.Fatalf("the page read %q, want %q in it", got.Text, want)
		}
	}
	if strings.Contains(got.Text, "secret") {
		t.Fatalf("a script's text was read: %q", got.Text)
	}
	// A link on a page the gate fetched is held; the same page with a
	// query the agent wrote is not.
	if got := fetch(site.URL+"/docs/next", 0); got.Error || !strings.Contains(got.Text, "the next page") {
		t.Fatalf("a linked page: %+v", got)
	}
	if got := fetch(site.URL+"/docs?leak=s3cret", 0); !got.Error {
		t.Fatalf("an address the agent wrote was fetched: %+v", got)
	}
	// A long page comes in parts, each saying where the next starts.
	fx.d.Found(ctx, session, []string{site.URL + "/long"})
	first := fetch(site.URL+"/long", 0)
	if !strings.Contains(first.Text, fmt.Sprintf("offset %d", pageChunk)) {
		t.Fatalf("the first part: %q", first.Text[len(first.Text)-80:])
	}
	if rest := fetch(site.URL+"/long", pageChunk); strings.Count(rest.Text, "a") < 10 || strings.Contains(rest.Text, "goes on") {
		t.Fatalf("the rest: %q", rest.Text)
	}
	// A redirect is the site's, and is followed.
	fx.d.Found(ctx, session, []string{site.URL + "/away"})
	if got := fetch(site.URL+"/away", 0); got.Error || !strings.HasPrefix(got.Text, site.URL+"/docs/next\n") {
		t.Fatalf("a redirect: %+v", got)
	}
	// The real rule never reaches the loopback the site answers on.
	fx.d.web = publicWeb(publicAddr)
	if got := fetch(site.URL+"/docs", 0); !got.Error || !strings.Contains(got.Text, "not a public host") {
		t.Fatalf("a private address was fetched: %+v", got)
	}
	// A tool that is not the template's public one fetches nothing.
	if _, err := fx.d.FetchPublic(ctx, session, "files", site.URL+"/docs", 0); err == nil {
		t.Fatal("a person's tool fetched the public web")
	}
	if _, err := fx.d.Lend(ctx, session, "web", "GET", "/", "url="+site.URL); err == nil {
		t.Fatal("the public tool was lent as a product")
	}
}

func TestAPersonsWordsToTheirConversationAreAddressesItHolds(t *testing.T) {
	fx, _, _ := webFixture(t)
	ctx := context.Background()
	h := fx.d.hosted["c1"]
	h.in = make(chan string, 1)
	up := make(chan string, 1)
	fx.d.shared(ctx, `{"id":"m1","do":"send","conversation":"c1","turn":"t1","message":"m1","words":"Read https://docs.example.com/guide?page=2, then (https://example.org/a)."}`, up)
	for _, a := range []string{"https://docs.example.com/guide?page=2", "http://docs.example.com/guide?page=2", "https://example.org/a"} {
		if !fx.d.holdsAddress(ctx, "c1", a) {
			t.Errorf("%s is not held", a)
		}
	}
	if fx.d.holdsAddress(ctx, "c1", "https://example.org/a/b") {
		t.Error("an address the person did not write is held")
	}
}

func TestOnlyAPublicHostOnTheWebsPortsIsReached(t *testing.T) {
	for addr, want := range map[string]bool{
		"93.184.215.14:443": true, "[2606:4700::6810:84e5]:443": true, "93.184.215.14:80": true,
		"93.184.215.14:22": false, "127.0.0.1:443": false, "10.1.2.3:443": false, "172.16.0.1:443": false,
		"192.168.1.10:443": false, "169.254.169.254:80": false, "100.64.0.1:443": false, "100.0.3.4:443": true,
		"[::1]:443": false, "[fd00::1]:443": false, "[fe80::1]:443": false, "[::ffff:10.0.0.1]:443": false,
		"0.0.0.0:443": false, "[64:ff9b::a00:1]:443": false, "168.63.129.16:80": false,
	} {
		ap := netip.MustParseAddrPort(addr)
		if got := publicAddr(ap.Addr(), int(ap.Port())); got != want {
			t.Errorf("%s: public %v, want %v", addr, got, want)
		}
	}
}

// An estate that gives its pods public address space names it, and the
// gate never reaches it.
func TestAnEstatesOwnRangesAreNeverReached(t *testing.T) {
	allow := publicTo([]netip.Prefix{netip.MustParsePrefix("100.0.0.0/16")})
	if allow(netip.MustParseAddr("100.0.3.4"), 443) || !allow(netip.MustParseAddr("100.1.3.4"), 443) {
		t.Fatal("the estate's pod range was reachable, or the range past it was not")
	}
}
