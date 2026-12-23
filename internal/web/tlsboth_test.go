package web

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/program"
)

// The handle port answers TLS and plain HTTP on one port. The Azure
// command line asks the gate's identity for a token over plain HTTP, gets
// the stand-in, and calls its cloud over TLS with it: the product gets the
// person's pass and never the stand-in, and the stand-in reaches nothing
// the gate does not lend.
func TestTheAzureCommandLinesStandInReachesItsCloudOverTLSAndThePersonsPassLeavesInItsPlace(t *testing.T) {
	var got []*http.Request
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Clone(r.Context()))
		_, _ = w.Write([]byte(`{"value":[]}`))
	}))
	t.Cleanup(up.Close)
	prog, err := program.Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	// The certificate a test server makes, and a client that trusts it alone.
	issuer := httptest.NewTLSServer(http.NotFoundHandler())
	cert, trusting := issuer.TLS.Certificates[0], issuer.Client()
	issuer.Close()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: New(nil, &fakeDesk{product: up.URL}, prog, discard, "test", "https://graft.example.com").Handle()}
	go func() { _ = srv.Serve(EitherTLS(l, &cert)) }()
	t.Cleanup(func() { _ = srv.Close() })
	addr := l.Addr().String()

	req, _ := http.NewRequest("GET", "http://"+addr+"/identity?api-version=2019-08-01&resource=https%3A%2F%2Fmanagement.core.windows.net%2F", nil)
	req.Header.Set("X-IDENTITY-HEADER", "live-secret")
	req.Header.Set("Metadata", "true")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var token desk.IdentityToken
	_ = json.NewDecoder(resp.Body).Decode(&token)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || token.AccessToken == "" || token.Resource != "https://management.core.windows.net/" {
		t.Fatalf("the identity answered %d %+v", resp.StatusCode, token)
	}
	if strings.Contains(token.AccessToken, "the-persons-pass") {
		t.Fatal("the stand-in carries the person's pass")
	}

	req, _ = http.NewRequest("GET", "https://"+addr+"/serve/files/v1/subscriptions?api-version=2022-12-01", nil)
	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	resp, err = trusting.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(got) != 1 || got[0].Header.Get("Authorization") != "Bearer the-persons-pass" || got[0].URL.Path != "/v1/subscriptions" {
		t.Fatalf("over TLS: %d, the product got %d calls", resp.StatusCode, len(got))
	}

	// The same port still answers plain HTTP, and an identity request
	// with no session's secret gets nothing.
	req, _ = http.NewRequest("GET", "http://"+addr+"/identity?resource=x", nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("an identity request with no secret: %d", resp.StatusCode)
	}
}
