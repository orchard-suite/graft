package claude_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/web"
)

const (
	management = "management.azure.com"
	graph      = "graph.microsoft.com"
	sub        = "00000000-0000-0000-0000-000000000001"
	group      = "00000000-0000-0000-0000-000000000002"
	oldSub     = "00000000-0000-0000-0000-000000000003"
)

// azDesk serves one session a cloud's Resource Manager and its Graph, which
// reads only; both products are one test server that tells them apart by
// the pass a call carries.
type azDesk struct {
	web.Desk
	product string
	certs   map[string]*tls.Certificate
}

func (d *azDesk) Session(_ context.Context, secret string) (string, error) {
	if secret != "session-secret" {
		return "", desk.ErrNoHandle
	}
	return "c1", nil
}
func (d *azDesk) SessionAt(context.Context, string) (string, error) { return "", desk.ErrNoHandle }
func (d *azDesk) ActWaits(context.Context, string, string, string) (bool, error) {
	return false, nil
}
func (d *azDesk) ServedTool(_ context.Context, _, id string) (*program.TemplateTool, error) {
	return &program.TemplateTool{ID: id}, nil
}
func (d *azDesk) HostTLS(host string) *tls.Certificate { return d.certs[host] }
func (d *azDesk) CloudTool(_ context.Context, _, host, tenant string) (string, error) {
	if tenant == "tenant-old" {
		return map[string]string{management: "azure-old", graph: "graph-old"}[host], nil
	}
	return map[string]string{management: "azure", graph: "graph"}[host], nil
}
func (d *azDesk) Identity(ctx context.Context, secret, resource, client string) (desk.IdentityToken, error) {
	if _, err := d.Session(ctx, secret); err != nil {
		return desk.IdentityToken{}, err
	}
	until, tenant := time.Now().Add(time.Hour), "tenant"
	if client != "" {
		tenant += "-" + client
	}
	return desk.IdentityToken{AccessToken: desk.StandIn(secret, tenant, resource, until), ExpiresOn: fmt.Sprint(until.Unix()), Resource: resource, TokenType: "Bearer"}, nil
}
func (d *azDesk) Lend(_ context.Context, _, tool, method, at, query string) (*desk.Lent, error) {
	if tool == "graph" && method != http.MethodGet {
		return nil, desk.CloudRefusal{Refusal: &desk.Refusal{Status: http.StatusForbidden, Why: "graph reads only: " + method + " changes something"}}
	}
	u, err := url.Parse(d.product + at)
	if err != nil {
		return nil, err
	}
	u.RawQuery = query
	return &desk.Lent{Tool: tool, Target: u, Header: http.Header{"Authorization": {"Bearer pass-for-" + tool}}}, nil
}

// hostCert is a certificate for host that is its own authority.
func hostCert(t *testing.T, host string) (*tls.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{host}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, c, c, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// The real Azure command line, on the configuration a sandbox gets, works
// through the gate as its person at the cloud's own addresses: it signs in,
// reads a group and Intune's settings page by page from Microsoft Graph,
// follows a long operation at the address Resource Manager answers with,
// and shows why a call was refused. The product sees the person's pass
// alone, never the stand-in.
func TestTheRealAzureCommandLineWorksThroughTheGateAtTheCloudsOwnAddresses(t *testing.T) {
	if _, err := exec.LookPath("az"); err != nil {
		t.Skip("no az on this machine")
	}
	var mu sync.Mutex
	var calls []string
	polls := 0
	op := "/subscriptions/" + sub + "/providers/Microsoft.Compute/locations/here/operations/op1"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		pass := r.Header.Get("Authorization")
		calls = append(calls, r.Method+" "+r.URL.RequestURI()+" "+pass)
		w.Header().Set("Content-Type", "application/json")
		say := func(s string) { _, _ = io.WriteString(w, s) }
		p := r.URL.Path
		switch {
		case pass == "Bearer pass-for-azure" && p == "/subscriptions":
			say(`{"value":[{"id":"/subscriptions/` + sub + `","subscriptionId":"` + sub + `","tenantId":"tenant","displayName":"Acme","state":"Enabled"}]}`)
		case pass == "Bearer pass-for-azure-old" && p == "/subscriptions":
			say(`{"value":[{"id":"/subscriptions/` + oldSub + `","subscriptionId":"` + oldSub + `","tenantId":"tenant-old","displayName":"Acme old","state":"Enabled"}]}`)
		case pass == "Bearer pass-for-azure" && p == "/subscriptions/"+sub+"/resourcegroups":
			say(`{"value":[{"name":"at-home"}]}`)
		case pass == "Bearer pass-for-azure-old" && p == "/subscriptions/"+oldSub+"/resourcegroups":
			say(`{"value":[{"name":"in-the-old-one"}]}`)
		case pass == "Bearer pass-for-graph-old" && p == "/v1.0/groups/"+group:
			say(`{"id":"` + group + `","displayName":"Old readers"}`)
		case pass == "Bearer pass-for-azure" && strings.HasSuffix(p, "/runCommand"):
			w.Header().Set("Azure-AsyncOperation", "https://"+management+op+"?api-version=2024-07-01")
			w.Header().Set("Location", "https://"+management+op+"?monitor=true&api-version=2024-07-01")
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusAccepted)
		case pass == "Bearer pass-for-azure" && p == op && r.URL.Query().Get("monitor") == "":
			if polls++; polls < 2 {
				w.Header().Set("Retry-After", "1")
				say(`{"status":"InProgress"}`)
				return
			}
			say(`{"status":"Succeeded","properties":{"output":{"value":[{"code":"ok","message":"it ran"}]}}}`)
		case pass == "Bearer pass-for-azure" && p == op:
			say(`{"value":[{"code":"ok","message":"it ran"}]}`)
		case pass == "Bearer pass-for-graph" && p == "/v1.0/groups/"+group:
			say(`{"id":"` + group + `","displayName":"Readers"}`)
		case pass == "Bearer pass-for-graph" && p == "/v1.0/groups/"+group+"/members" && r.URL.Query().Get("page") == "":
			say(`{"value":[{"id":"m1"}],"@odata.nextLink":"https://` + graph + `/v1.0/groups/` + group + `/members?page=2"}`)
		case pass == "Bearer pass-for-graph" && p == "/v1.0/groups/"+group+"/members":
			say(`{"value":[{"id":"m2"}]}`)
		case pass == "Bearer pass-for-graph" && p == "/v1.0/users/guest_example.org#EXT#@example.com":
			say(`{"id":"g1","displayName":"A guest"}`)
		case pass == "Bearer pass-for-graph" && p == "/beta/deviceManagement/deviceConfigurations" && r.URL.Query().Get("$expand") == "assignments":
			say(`{"value":[{"displayName":"Disk encryption","assignments":[]}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			say(`{"error":{"code":"NotFound","message":"nothing here"}}`)
		}
	}))
	t.Cleanup(up.Close)

	d := &azDesk{product: up.URL, certs: map[string]*tls.Certificate{}}
	gate := httptest.NewServer(web.New(nil, d, &program.Program{}, slog.New(slog.DiscardHandler), "test", "https://graft.example.com").Handle())
	t.Cleanup(gate.Close)
	cli := claude.AzureCLI{Identity: gate.URL + "/identity", Gate: gate.URL}
	cli.Serve("acme", "resource_manager", management)
	cli.Serve("acme", "microsoft_graph_resource_id", graph)
	for _, host := range cli.Hosts {
		cert, ca := hostCert(t, host)
		d.certs[host] = cert
		cli.CA += ca
	}
	t.Setenv("TMPDIR", t.TempDir())
	vars, err := claude.WriteAzure("session-secret", cli)
	if err != nil {
		t.Fatal(err)
	}
	// Each call goes through sh, which drops a variable no shell can set.
	run := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "sh", append([]string{"-c", `exec "$0" "$@"`, "az"}, args...)...)
		cmd.Env = append(append(os.Environ(), vars...), "AZURE_CORE_ONLY_SHOW_ERRORS=true")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run("login", "--identity", "--output", "none"); err != nil {
		t.Fatalf("sign in: %v\n%s", err, out)
	}
	// It signs in to another tenant beside its own and works in each by
	// its subscription, as its instructions say.
	if out, err := run("login", "--identity", "--client-id", "old", "--output", "none"); err != nil {
		t.Fatalf("sign in to the other tenant: %v\n%s", err, out)
	}
	if out, err := run("ad", "group", "show", "--group", group); err != nil || !strings.Contains(out, "Old readers") {
		t.Fatalf("the other tenant's directory: %v\n%s", err, out)
	}
	if out, err := run("account", "set", "--subscription", sub); err != nil {
		t.Fatalf("back to its own: %v\n%s", err, out)
	}
	for name, c := range map[string]struct {
		args  []string
		holds []string
		fails bool
	}{
		"its own tenant": {[]string{"group", "list"}, []string{"at-home"}, false},
		"the other one":  {[]string{"group", "list", "--subscription", oldSub}, []string{"in-the-old-one"}, false},
		"both at once":   {[]string{"account", "list"}, []string{"Acme", "Acme old"}, false},
		"a group":        {[]string{"ad", "group", "show", "--group", group}, []string{"Readers"}, false},
		"every page":     {[]string{"ad", "group", "member", "list", "--group", group}, []string{"m1", "m2"}, false},
		"a guest":        {[]string{"ad", "user", "show", "--id", "guest_example.org#EXT#@example.com"}, []string{"A guest"}, false},
		"Intune's":       {[]string{"rest", "--url", "https://" + graph + "/beta/deviceManagement/deviceConfigurations?$expand=assignments"}, []string{"Disk encryption"}, false},
		"a long job":     {[]string{"vm", "run-command", "invoke", "-g", "g", "-n", "vm", "--command-id", "RunShellScript", "--scripts", "true"}, []string{"it ran"}, false},
		"a refused call": {[]string{"rest", "--method", "post", "--url", "https://" + graph + "/v1.0/groups", "--body", "{}"}, []string{"graph reads only: POST changes something"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, err := run(c.args...)
			if (err != nil) != c.fails {
				t.Fatalf("%v\n%s", err, out)
			}
			for _, want := range c.holds {
				if !strings.Contains(out, want) {
					t.Errorf("no %q in\n%s", want, out)
				}
			}
		})
	}
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range calls {
			if !strings.Contains(c, "Bearer pass-for-") {
				t.Errorf("the product was called without the person's pass: %s", c)
			}
		}
	})
}
