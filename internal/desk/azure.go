package desk

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/runtime/claude"
)

// A cloud a tool serves (program.Serve.Azure) is reached by the Azure
// command line as on a laptop (GRF-2009 point 3): the sandbox's Azure
// configuration names a cloud whose endpoints are the tools' products, at
// their own addresses, and signs in as a managed identity whose endpoint
// is the gate's. A call to a served host is carried to the gate, which
// ends its TLS under the host's certificate (handletls.go), so an address
// the cloud answers with, such as a long operation's, is followed through
// the gate too. That endpoint answers a stand-in: a token shaped as Entra's
// that carries the session's secret where Entra's signature would be,
// encoded as a signature is, so it
// is worth nothing past the gate. The gate knows the session by it, and
// lends each call the person's own pass for that cloud, held to the tool's
// level, so the cloud's own roles decide what they may do.

// identityPath is where on the handle port the gate answers a managed
// identity's token request, as App Service's endpoint does.
const identityPath = "/identity"

// standInKind marks a stand-in's header, so the gate reads only its own.
const standInKind = "graft-stand-in"

// StandIn is the token the gate's managed identity endpoint answers a
// session with: Entra's shape, with the tenant and audience the Azure
// command line reads, and the session's secret in place of a signature.
func StandIn(secret, tenant, resource string, expires time.Time) string {
	part := func(v map[string]any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	return part(map[string]any{"alg": "none", "typ": "JWT", "kid": standInKind}) + "." +
		part(map[string]any{"iss": "graft", "sub": standInKind, "tid": tenant, "aud": resource, "exp": expires.Unix(), "iat": expires.Add(-standInLife).Unix()}) +
		"." + base64.RawURLEncoding.EncodeToString([]byte(secret))
}

// standInLife is how long the Azure command line keeps a stand-in before
// it asks again; the person's pass behind it is the gate's, and renews on
// its own.
const standInLife = time.Hour

// SecretOfStandIn is the session's secret a stand-in carries, or bearer
// itself where it is none.
func SecretOfStandIn(bearer string) string {
	secret, _, ok := readStandIn(bearer)
	if !ok {
		return bearer
	}
	return secret
}

// TenantOfStandIn is the id of the tenant a stand-in was made for, or
// empty where bearer is none. A sandbox can write any it likes: it picks
// among the tools its session holds, and gives it no other.
func TenantOfStandIn(bearer string) string {
	_, tenant, _ := readStandIn(bearer)
	return tenant
}

func readStandIn(bearer string) (secret, tenant string, ok bool) {
	parts := strings.SplitN(bearer, ".", 3)
	if len(parts) != 3 {
		return "", "", false
	}
	var h struct {
		Kid string `json:"kid"`
	}
	var claims struct {
		Tid string `json:"tid"`
	}
	for i, into := range []any{&h, &claims} {
		raw, err := base64.RawURLEncoding.DecodeString(parts[i])
		if err != nil || json.Unmarshal(raw, into) != nil || h.Kid != standInKind {
			return "", "", false
		}
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[2])
	return string(raw), claims.Tid, err == nil
}

// IdentityToken is the gate's managed identity's answer, as App Service's
// endpoint answers.
type IdentityToken struct {
	AccessToken string `json:"access_token"`
	ExpiresOn   string `json:"expires_on"`
	Resource    string `json:"resource"`
	TokenType   string `json:"token_type"`
	ClientID    string `json:"client_id"`
}

// Identity answers the session a stand-in for resource, in the tenant the
// client names: empty for the estate's own, else one of the program's other
// tenants. Only a session that serves a cloud there gets one; the person's
// pass stays at the gate.
func (d *Desk) Identity(ctx context.Context, secret, resource, client string) (IdentityToken, error) {
	session, err := d.Session(ctx, secret)
	if err != nil {
		return IdentityToken{}, err
	}
	conversation, ok := strings.CutPrefix(session, hostedSession)
	if !ok {
		return IdentityToken{}, ErrNoHandle
	}
	v, err := d.gateViewOf(ctx, conversation)
	if err != nil {
		return IdentityToken{}, err
	}
	var hosts, tenants []string
	if v.template != nil {
		for _, tool := range v.template.Served() {
			host := tool.CloudHost()
			switch {
			case host == "":
			case tool.Tenant == client:
				hosts = append(hosts, host)
			default:
				tenants = append(tenants, tool.Tenant)
			}
		}
	}
	if len(hosts) == 0 && len(tenants) > 0 {
		slices.Sort(tenants)
		return IdentityToken{}, &Refusal{Status: http.StatusBadRequest, Why: "no tool of this conversation reaches that tenant. Sign in with " + strings.Join(signIns(slices.Compact(tenants)), " or ")}
	}
	if len(hosts) == 0 {
		return IdentityToken{}, &Refusal{Status: http.StatusNotFound, Why: "this session's template serves no cloud, so the gate has no identity for it"}
	}
	// A stand-in carries the session's secret, so none is made for a
	// product no tool serves: its calls would leave past the gate.
	if u, err := url.Parse(resource); err != nil || (strings.TrimRight(resource, "/") != strings.TrimRight(claude.ManagementAudience, "/") && !slices.Contains(hosts, strings.ToLower(u.Hostname()))) {
		return IdentityToken{}, &Refusal{Status: http.StatusBadRequest, Why: fmt.Sprintf("no tool of this conversation reaches %s: its az acts as its person at %s alone", resource, strings.Join(hosts, ", "))}
	}
	tenant := d.cfg.SignInTenant
	if client != "" {
		tenant = d.prog.Tenants[client].ID
	}
	expires := d.now().Add(standInLife)
	return IdentityToken{AccessToken: StandIn(secret, tenant, resource, expires), ExpiresOn: fmt.Sprint(expires.Unix()), Resource: resource, TokenType: "Bearer", ClientID: standInKind}, nil
}

// signIns are how the Azure command line signs in to each tenant, the
// estate's own by an empty name.
func signIns(tenants []string) []string {
	out := make([]string, 0, len(tenants))
	for _, name := range tenants {
		if name == "" {
			out = append(out, "`az login --identity`")
			continue
		}
		out = append(out, "`az login --identity --client-id "+name+"`")
	}
	return out
}

// CloudTool is the tool of the session's template that serves the Azure
// command line host, in the tenant whose id the call's stand-in carries:
// the estate's own where it is no other.
func (d *Desk) CloudTool(ctx context.Context, session, host, tenant string) (string, error) {
	conversation, ok := strings.CutPrefix(session, hostedSession)
	if !ok {
		return "", ErrNoHandle
	}
	v, err := d.gateViewOf(ctx, conversation)
	if err != nil {
		return "", err
	}
	name := d.prog.TenantNamed(tenant)
	if v.template != nil {
		for _, tool := range v.template.Served() {
			if tool.CloudHost() == strings.ToLower(host) && tool.Tenant == name {
				return tool.ID, nil
			}
		}
	}
	return "", CloudRefusal{&Refusal{Status: http.StatusForbidden, Why: "no tool of this conversation reaches " + inTenant(host, name)}}
}

// azureNames are the clouds' names, in order.
func azureNames(cli claude.AzureCLI) []string {
	var out []string
	for _, c := range cli.Clouds {
		out = append(out, c.Name)
	}
	return out
}

// inTenant is host, and the other tenant it was called in.
func inTenant(host, tenant string) string {
	if tenant == "" {
		return host
	}
	return host + " in tenant " + tenant
}

// azureInstructions tell the agent its Azure command line acts as its
// person, and the one step that signs it in.
func azureInstructions(cli claude.AzureCLI) string {
	return `## The Azure command line

Your az acts as your person in ` + strings.Join(azureNames(cli), ", ") + `, through Graft's gate: you hold no Azure credential, and need none. Sign in once with ` + "`az login --identity`" + ` before your first az command; it lists the subscriptions your person may reach. Never run ` + "`az login`" + ` any way but with --identity. It reaches ` + strings.Join(cli.Hosts, " and ") + ` alone, at their own addresses, so ` + "`az rest --url`" + ` takes a full one. A call the gate refuses says why: that is final.

` + otherTenants(cli.Tenants)
}

// otherTenants tell the agent how its Azure command line reaches each
// other tenant it holds a tool in.
func otherTenants(tenants []string) string {
	if len(tenants) == 0 {
		return ""
	}
	return "It reaches another tenant too: " + strings.Join(tenants, ", ") + ". Sign in there as well with " + strings.Join(signIns(tenants), ", ") + `, once. Every subscription you signed in for is then in ` + "`az account list`" + `, and az works in the tenant of the current one, which the last sign-in changed: name ` + "`--subscription`" + ` on a call, or set it with ` + "`az account set`" + `. The directory (az ad, az rest on Graph) is that of the current subscription's tenant.

`
}
