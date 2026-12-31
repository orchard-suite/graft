// Package entra is the sign-in provider adapter for Microsoft Entra agent
// identities (GRF-2009). Each agent template is an agent identity under
// one agent identity blueprint.
//
// A person passes through once: they sign in to Graft's sign-in client, an
// ordinary app registration, for the blueprint's delegated scope, which
// shows no prompt where an admin consented for the tenant, and the
// refresh token that yields is the one renewing grant Graft seals for them
// (GRF-5010). Entra lets neither a blueprint nor an agent identity sign a
// person in (AADSTS82018), so the client does it. A pass is the agent
// on-behalf-of flow: the grant renews the person's token to the blueprint
// at the client; the blueprint gets an exchange token for the template's
// agent identity; and the agent identity trades the person's token for one
// to the product, which names the agent and the person.
//
// The blueprint and the client each prove themselves with the token
// Kubernetes projects into the pod, which a federated credential on each
// trusts. Neither takes the pod's managed identity token: that token was
// itself got through a federated credential, and Entra refuses such a
// token as another app's assertion (AADSTS700231). So Graft keeps no
// secret for either.
package entra

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/orchard-suite/graft/internal/azure"
	"github.com/orchard-suite/graft/internal/signin"
)

// exchangeScope is the audience of a federated credential's assertion,
// and of the token a blueprint gets for one of its agent identities.
const exchangeScope = "api://AzureADTokenExchange/.default"

const jwtBearer = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"

// Provider is an agent identity blueprint in the estate's own tenant.
type Provider struct {
	// Tenant is where a person signs in. An agent identity in another
	// tenant is under the same blueprint, which has a principal there, and
	// a person's one grant renews there too: Entra ties a refresh token to
	// the person and the client, not to a tenant.
	Tenant string
	// Authority is the sign-in host, ending in a slash.
	Authority string
	// Blueprint is the agent identity blueprint's client id.
	Blueprint string
	// Client is the sign-in client's client id: the app registration a
	// person signs in to, which holds their renewing grant.
	Client string
	// Scope is the delegated scope of the blueprint a person consents to,
	// such as api://<blueprint>/access_as_user.
	Scope string
	// Credential is the client assertion of the blueprint and of the
	// sign-in client: the pod's projected service account token.
	Credential func(ctx context.Context) (string, error)
	HTTP       *http.Client

	mu       sync.Mutex
	exchange map[string]token
}

type token struct {
	value string
	until time.Time
}

// FromWorkload is the provider whose apps prove themselves with the pod's
// projected service account token, read afresh each time: it rotates.
func FromWorkload(w *azure.Workload, tenant, authority, blueprint, client, scope string) *Provider {
	if authority == "" {
		authority = "https://login.microsoftonline.com/"
	}
	if !strings.HasSuffix(authority, "/") {
		authority += "/"
	}
	return &Provider{Tenant: tenant, Authority: authority, Blueprint: blueprint, Client: client, Scope: scope,
		Credential: func(context.Context) (string, error) { return w.Assertion() }}
}

func (p *Provider) Name() string { return "entra" }

func (p *Provider) endpoint(tenant, op string) string {
	return p.Authority + url.PathEscape(tenant) + "/oauth2/v2.0/" + op
}

func (p *Provider) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (p *Provider) ConsentURL(c signin.Consent) (string, error) {
	q := url.Values{
		"client_id":     {p.Client},
		"response_type": {"code"},
		"redirect_uri":  {c.Redirect},
		"response_mode": {"query"},
		"scope":         {p.Scope + " offline_access openid profile"},
		"state":         {c.State},
	}
	if c.Person != "" {
		q.Set("login_hint", c.Person)
	}
	if c.Silent {
		q.Set("prompt", "none")
	}
	return p.endpoint(p.Tenant, "authorize") + "?" + q.Encode(), nil
}

// asBlueprint adds the blueprint's own client assertion to a form.
func (p *Provider) asBlueprint(ctx context.Context, form url.Values) error {
	return p.as(ctx, p.Blueprint, form)
}

// asClient adds the sign-in client's client assertion to a form.
func (p *Provider) asClient(ctx context.Context, form url.Values) error {
	return p.as(ctx, p.Client, form)
}

// as adds the pod's own assertion to a form, for the app whose federated
// credential trusts it.
func (p *Provider) as(ctx context.Context, app string, form url.Values) error {
	cred, err := p.Credential(ctx)
	if err != nil {
		return fmt.Errorf("the pod's own credential: %w", err)
	}
	form.Set("client_id", app)
	form.Set("client_assertion_type", jwtBearer)
	form.Set("client_assertion", cred)
	return nil
}

func (p *Provider) Redeem(ctx context.Context, c signin.Consent, code string) (signin.Grant, error) {
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {c.Redirect}, "scope": {p.Scope + " offline_access openid profile"}}
	if err := p.asClient(ctx, form); err != nil {
		return signin.Grant{}, err
	}
	t, err := p.post(ctx, p.Tenant, form)
	if err != nil {
		return signin.Grant{}, err
	}
	if t.RefreshToken == "" {
		return signin.Grant{}, errors.New("the provider gave no renewing grant: the blueprint's scope needs offline_access")
	}
	return signin.Grant{Refresh: t.RefreshToken, Person: personOf(t.IDToken)}, nil
}

func (p *Provider) Pass(ctx context.Context, g signin.Grant, agent signin.Agent, product string, scopes []string) (signin.Pass, signin.Grant, error) {
	tenant, away := p.Tenant, agent.Tenant != "" && agent.Tenant != p.Tenant
	if away {
		tenant = agent.Tenant
	}
	// The person's own token to the blueprint, renewed by the grant at the
	// sign-in client that holds it.
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {g.Refresh}, "scope": {p.Scope + " offline_access"}}
	if err := p.asClient(ctx, form); err != nil {
		return signin.Pass{}, g, err
	}
	user, err := p.post(ctx, tenant, form)
	var refused *azure.Refusal
	if away && errors.As(err, &refused) {
		// The other tenant lets this person or the client in, or it does
		// not. The grant is the home tenant's, and stands either way.
		return signin.Pass{}, g, notGranted(agent, scopes, err)
	}
	if azure.Refused(err, "invalid_grant") || azure.Refused(err, "interaction_required") {
		return signin.Pass{}, g, signin.ErrConsent
	}
	if err != nil {
		return signin.Pass{}, g, err
	}
	if user.RefreshToken != "" && !away {
		g.Refresh = user.RefreshToken
	}
	// The blueprint's exchange token for the template's agent identity.
	t1, err := p.exchangeFor(ctx, tenant, agent.ID)
	if err != nil {
		return signin.Pass{}, g, err
	}
	// The agent identity, on behalf of the person, for the product.
	obo := url.Values{
		"client_id":             {agent.ID},
		"client_assertion_type": {jwtBearer},
		"client_assertion":      {t1},
		"grant_type":            {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
		"assertion":             {user.AccessToken},
		"requested_token_use":   {"on_behalf_of"},
		"scope":                 {strings.Join(signin.Scopes(product, scopes), " ")},
	}
	pass, err := p.post(ctx, tenant, obo)
	// The person's grant was just renewed, so it stands. Only a challenge
	// they must meet themselves sends them back through the provider; any
	// other refusal here is the agent's, which an admin grants.
	if !away && azure.Refused(err, "interaction_required") {
		return signin.Pass{}, g, signin.ErrConsent
	}
	if errors.As(err, &refused) {
		return signin.Pass{}, g, notGranted(agent, scopes, err)
	}
	if err != nil {
		return signin.Pass{}, g, err
	}
	return signin.Pass{Token: pass.AccessToken, Until: time.Now().Add(pass.ExpiresIn)}, g, nil
}

// notGranted is a refusal an admin of the agent's tenant puts right.
func notGranted(agent signin.Agent, scopes []string, err error) error {
	return fmt.Errorf("%w: %s for %s (%w)", signin.ErrNotGranted, agent.ID, strings.Join(scopes, " "), err)
}

// exchangeFor is the blueprint's exchange token for one agent identity, in
// the tenant that holds it, kept until five minutes before it ends.
func (p *Provider) exchangeFor(ctx context.Context, tenant, agent string) (string, error) {
	p.mu.Lock()
	if t, ok := p.exchange[agent]; ok && time.Now().Before(t.until) {
		p.mu.Unlock()
		return t.value, nil
	}
	p.mu.Unlock()
	form := url.Values{"grant_type": {"client_credentials"}, "scope": {exchangeScope}, "fmi_path": {agent}}
	if err := p.asBlueprint(ctx, form); err != nil {
		return "", err
	}
	t, err := p.post(ctx, tenant, form)
	if err != nil {
		return "", fmt.Errorf("the agent identity's exchange token: %w", err)
	}
	p.mu.Lock()
	if p.exchange == nil {
		p.exchange = map[string]token{}
	}
	p.exchange[agent] = token{value: t.AccessToken, until: time.Now().Add(t.ExpiresIn - 5*time.Minute)}
	p.mu.Unlock()
	return t.AccessToken, nil
}

type granted struct {
	AccessToken  string
	RefreshToken string
	IDToken      string
	ExpiresIn    time.Duration
}

func (p *Provider) post(ctx context.Context, tenant string, form url.Values) (granted, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint(tenant, "token"), strings.NewReader(form.Encode()))
	if err != nil {
		return granted{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := p.client().Do(req)
	if err != nil {
		return granted{}, err
	}
	defer resp.Body.Close()
	var body struct {
		AccessToken  string          `json:"access_token"`
		RefreshToken string          `json:"refresh_token"`
		IDToken      string          `json:"id_token"`
		ExpiresIn    json.RawMessage `json:"expires_in"`
		Error        string          `json:"error"`
		Codes        []int           `json:"error_codes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return granted{}, fmt.Errorf("token endpoint answered %d: %w", resp.StatusCode, err)
	}
	if resp.StatusCode != http.StatusOK || body.AccessToken == "" {
		if body.Error == "" {
			body.Error = "no token"
		}
		return granted{}, &azure.Refusal{Status: resp.StatusCode, Code: body.Error, Codes: body.Codes}
	}
	var secs int
	_, _ = fmt.Sscan(strings.Trim(string(body.ExpiresIn), `"`), &secs)
	if secs <= 0 {
		secs = 3600
	}
	return granted{AccessToken: body.AccessToken, RefreshToken: body.RefreshToken, IDToken: body.IDToken, ExpiresIn: time.Duration(secs) * time.Second}, nil
}

// personOf is who an ID token names. It came straight from the provider's
// token endpoint over TLS, as the answer to Graft's own redemption, so its
// claims are read as the provider sent them.
func personOf(idToken string) string {
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Email             string `json:"email"`
		PreferredUsername string `json:"preferred_username"`
		UPN               string `json:"upn"`
	}
	if json.Unmarshal(raw, &claims) != nil {
		return ""
	}
	for _, who := range []string{claims.Email, claims.UPN, claims.PreferredUsername} {
		if strings.Contains(who, "@") {
			return strings.ToLower(who)
		}
	}
	return ""
}
