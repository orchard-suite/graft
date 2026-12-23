package desk

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/runtime/claude"
)

// A cloud a tool serves (program.Serve.Azure) is reached by the Azure
// command line as on a laptop (GRF-2009 point 3): the sandbox's Azure
// configuration names a cloud whose Resource Manager is the tool's address
// on the gate, over TLS, and signs in as a managed identity whose endpoint
// is the gate's. That endpoint answers a stand-in: a token shaped as Entra's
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
	head, rest, ok := strings.Cut(bearer, ".")
	if !ok {
		return bearer
	}
	_, signature, ok := strings.Cut(rest, ".")
	if !ok {
		return bearer
	}
	secret, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil {
		return bearer
	}
	raw, err := base64.RawURLEncoding.DecodeString(head)
	if err != nil {
		return bearer
	}
	var h struct {
		Kid string `json:"kid"`
	}
	if json.Unmarshal(raw, &h) != nil || h.Kid != standInKind {
		return bearer
	}
	return string(secret)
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

// Identity answers the session a stand-in for resource. Only a session that
// serves a cloud gets one; the person's pass stays at the gate.
func (d *Desk) Identity(ctx context.Context, secret, resource string) (IdentityToken, error) {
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
	serves := false
	if v.template != nil {
		for _, tool := range v.template.Served() {
			serves = serves || (tool.Serve != nil && tool.Serve.Azure != "")
		}
	}
	if !serves {
		return IdentityToken{}, &Refusal{Status: http.StatusNotFound, Why: "this session's template serves no cloud, so the gate has no identity for it"}
	}
	expires := d.now().Add(standInLife)
	return IdentityToken{AccessToken: StandIn(secret, d.cfg.SignInTenant, resource, expires), ExpiresOn: fmt.Sprint(expires.Unix()), Resource: resource, TokenType: "Bearer", ClientID: standInKind}, nil
}

// azureNames are the clouds' names, in order.
func azureNames(cli claude.AzureCLI) []string {
	var out []string
	for _, c := range cli.Clouds {
		out = append(out, c.Name)
	}
	return out
}

// azureInstructions tell the agent its Azure command line acts as its
// person, and the one step that signs it in.
func azureInstructions(cli claude.AzureCLI) string {
	return `## The Azure command line

Your az acts as your person in ` + strings.Join(azureNames(cli), ", ") + `, through Graft's gate: you hold no Azure credential, and need none. Sign in once with ` + "`az login --identity`" + ` before your first az command; it lists the subscriptions your person may reach. Never run ` + "`az login`" + ` any other way. A call the gate refuses says why: that is final.

`
}
