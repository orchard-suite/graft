// Package oauth is the sign-in provider adapter for a forge: a GitHub App,
// or a GitLab application, that a person signs in to once, so git in
// their conversations reaches the forge as them. The grant is the
// forge's own: a token for the person, the renewing token that yields the
// next one, and the person's login there. The forge holds what the token
// may reach to what the person may do; the gate holds it to the
// program's repositories.
//
// A forge's renewing token is good for one use: each pass that renews it
// hands back the next, which the gate seals and keeps. A pass is the
// grant's own token while it stands.
package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/signin"
)

// Endpoints are where one forge signs a person in, and what its answer
// about them calls their login.
type Endpoints struct {
	Name string
	// Authorize is where the person signs in; Token trades a code or a
	// renewing token for a token; User answers who the token is for.
	Authorize, Token, User string
	// Login is the field of User's answer that names the person.
	Login string
	// Scope is what the token may do, where the forge asks it; empty
	// where the app's own settings say.
	Scope string
}

// GitHub is a GitHub App's user sign-in, for the GitHub at web whose API
// is at api. The token reaches what both the app and the person may.
func GitHub(web, api string) Endpoints {
	web = strings.TrimRight(web, "/")
	return Endpoints{Name: "github", Authorize: web + "/login/oauth/authorize", Token: web + "/login/oauth/access_token", User: strings.TrimRight(api, "/") + "/user", Login: "login"}
}

// GitLab is a GitLab application's sign-in, for the GitLab at web, with
// what git needs: read the person, and fetch and push.
func GitLab(web string) Endpoints {
	web = strings.TrimRight(web, "/")
	return Endpoints{Name: "gitlab", Authorize: web + "/oauth/authorize", Token: web + "/oauth/token", User: web + "/api/v4/user", Login: "username", Scope: "read_user read_repository write_repository"}
}

// Provider signs people in to one forge, as the app whose client id it
// holds; its secret is read from a file on each use, so a rotated secret
// works at once.
type Provider struct {
	Endpoints
	ClientID   string
	SecretFile string
	HTTP       *http.Client
	Now        func() time.Time
}

// early is how long before its end a token is renewed.
const early = 5 * time.Minute

// forever is how long a token that does not end is used before the
// forge is asked again whether it stands.
const forever = time.Hour

func (p *Provider) Name() string { return p.Endpoints.Name }

// ConsentURL is where the person signs in to the forge. The forge shows
// its own prompt the first time, and none after.
func (p *Provider) ConsentURL(c signin.Consent) (string, error) {
	q := url.Values{"client_id": {p.ClientID}, "redirect_uri": {c.Redirect}, "state": {c.State}, "response_type": {"code"}}
	if p.Scope != "" {
		q.Set("scope", p.Scope)
	}
	return p.Authorize + "?" + q.Encode(), nil
}

// Redeem trades the code the forge sent back for the person's grant, and
// names them by their login there.
func (p *Provider) Redeem(ctx context.Context, c signin.Consent, code string) (signin.Grant, error) {
	g, err := p.trade(ctx, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {c.Redirect}})
	if err != nil {
		return signin.Grant{}, err
	}
	login, err := p.login(ctx, g.Access)
	if err != nil {
		return signin.Grant{}, err
	}
	g.Person = login
	return g, nil
}

// Pass is the grant's token while it stands, else the next, from the
// renewing token. The agent, product, and scopes are the forge's own to
// hold: the token reaches what the person and the app may.
func (p *Provider) Pass(ctx context.Context, g signin.Grant, _, _ string, _ []string) (signin.Pass, signin.Grant, error) {
	now := p.now()
	switch {
	case g.Access != "" && g.Until.IsZero():
		// A token that does not end: the forge answers 401 once the
		// person takes it back, and they sign in again.
		return signin.Pass{Token: g.Access, Until: now.Add(forever)}, g, nil
	case g.Access != "" && now.Add(early).Before(g.Until):
		return signin.Pass{Token: g.Access, Until: g.Until}, g, nil
	case g.Refresh == "":
		return signin.Pass{}, g, signin.ErrConsent
	}
	next, err := p.trade(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {g.Refresh}})
	if err != nil {
		return signin.Pass{}, g, err
	}
	next.Person = g.Person
	if next.Refresh == "" {
		next.Refresh = g.Refresh
	}
	until := next.Until
	if until.IsZero() {
		until = now.Add(forever)
	}
	return signin.Pass{Token: next.Access, Until: until}, next, nil
}

// answer is a forge's token answer, or its error.
type answer struct {
	Access    string `json:"access_token"`
	Refresh   string `json:"refresh_token"`
	ExpiresIn int64  `json:"expires_in"`
	Error     string `json:"error"`
}

// refused are the errors a forge answers for a code or a renewing token
// that no longer stands: used, taken back, or past its end.
var refused = map[string]bool{"bad_refresh_token": true, "bad_verification_code": true, "invalid_grant": true}

func (p *Provider) trade(ctx context.Context, form url.Values) (signin.Grant, error) {
	secret, err := os.ReadFile(p.SecretFile)
	if err != nil {
		return signin.Grant{}, fmt.Errorf("%s client secret: %w", p.Endpoints.Name, err)
	}
	form.Set("client_id", p.ClientID)
	form.Set("client_secret", strings.TrimSpace(string(secret)))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Token, strings.NewReader(form.Encode()))
	if err != nil {
		return signin.Grant{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := p.client().Do(req)
	if err != nil {
		return signin.Grant{}, err
	}
	defer resp.Body.Close()
	var a answer
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&a); err != nil {
		return signin.Grant{}, fmt.Errorf("%s token answer (%d): %w", p.Endpoints.Name, resp.StatusCode, err)
	}
	switch {
	case refused[a.Error]:
		return signin.Grant{}, fmt.Errorf("%w: %s", signin.ErrConsent, a.Error)
	case a.Error != "" || a.Access == "":
		return signin.Grant{}, fmt.Errorf("%s refused the token (%d): %s", p.Endpoints.Name, resp.StatusCode, a.Error)
	}
	g := signin.Grant{Refresh: a.Refresh, Access: a.Access}
	if a.ExpiresIn > 0 {
		g.Until = p.now().Add(time.Duration(a.ExpiresIn) * time.Second)
	}
	return g, nil
}

// ErrNoLogin is a forge's answer about a person that names no login.
var ErrNoLogin = errors.New("the forge named no login for the person")

func (p *Provider) login(ctx context.Context, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.User, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := p.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s answered %d about the person", p.Endpoints.Name, resp.StatusCode)
	}
	var who map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&who); err != nil {
		return "", err
	}
	login, _ := who[p.Login].(string)
	if login == "" {
		return "", ErrNoLogin
	}
	return login, nil
}

func (p *Provider) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return http.DefaultClient
}

func (p *Provider) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}
