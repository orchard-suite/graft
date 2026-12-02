// Package signin is the crossing to the estate's sign-in provider
// (GRF-2009): a person's consent, once for each agent template; the
// renewing grant it yields, which Graft seals and keeps; and a pass traded
// for it, which names the template's agent and the person, for one
// product, for minutes. Graft names no provider: an adapter is each one,
// and Fake is one in memory for tests.
package signin

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Consent is what a person is asked once for one template: to let its
// agent act for them.
type Consent struct {
	Template string
	// Agent is the template's own identity at the provider.
	Agent string
	// Person is who is signed in to Graft's page, as a hint to the provider.
	Person string
	// State ties the provider's answer to this ask.
	State    string
	Redirect string
}

// Grant is what a person's consent yields: the renewing grant, and who the
// provider says consented.
type Grant struct {
	Refresh string `json:"refresh"`
	Person  string `json:"person"`
}

// Pass is a token that names the agent and the person, for one product,
// until it ends.
type Pass struct {
	Token string
	Until time.Time
}

// Provider is the estate's sign-in provider, as the gate uses it.
type Provider interface {
	// Name names the provider, for logs and Annals.
	Name() string
	// ConsentURL is where the person consents.
	ConsentURL(c Consent) (string, error)
	// Redeem trades the code the provider sent back for a grant.
	Redeem(ctx context.Context, c Consent, code string) (Grant, error)
	// Pass trades a grant for a pass for agent, with scopes on product. It
	// answers the grant as it stands after, which may be renewed.
	Pass(ctx context.Context, g Grant, agent, product string, scopes []string) (Pass, Grant, error)
}

// ErrConsent is a grant that no longer stands: the person took it back,
// their account ended, or the provider ended it. They consent again.
var ErrConsent = errors.New("the person's consent no longer stands")

// Scopes are a product's scopes as a provider names them: each scope
// under the product's address.
func Scopes(product string, scopes []string) []string {
	out := make([]string, 0, len(scopes))
	for _, s := range scopes {
		if strings.Contains(s, "://") {
			out = append(out, s)
			continue
		}
		out = append(out, strings.TrimRight(product, "/")+"/"+s)
	}
	return out
}

// Fake is a provider in memory: a consent's code is "code:" and who
// consents, each grant renews on every pass, and Revoke ends a person's.
type Fake struct {
	mu      sync.Mutex
	n       int
	revoked map[string]bool
	// Passes are each pass given, as agent, person, product, and scopes.
	Passes []string
}

func (f *Fake) Name() string { return "fake" }

func (f *Fake) ConsentURL(c Consent) (string, error) {
	return "https://signin.example.com/authorize?" + url.Values{"agent": {c.Agent}, "state": {c.State}, "login_hint": {c.Person}, "redirect_uri": {c.Redirect}}.Encode(), nil
}

func (f *Fake) Redeem(_ context.Context, c Consent, code string) (Grant, error) {
	who, ok := strings.CutPrefix(code, "code:")
	if !ok {
		return Grant{}, fmt.Errorf("the provider refused the code")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	delete(f.revoked, who)
	return Grant{Refresh: fmt.Sprintf("refresh-%d", f.n), Person: who}, nil
}

func (f *Fake) Pass(_ context.Context, g Grant, agent, product string, scopes []string) (Pass, Grant, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.revoked[g.Person] {
		return Pass{}, g, ErrConsent
	}
	f.n++
	f.Passes = append(f.Passes, strings.Join([]string{agent, g.Person, product, strings.Join(scopes, " ")}, "|"))
	return Pass{Token: fmt.Sprintf("pass-%d", f.n), Until: time.Now().Add(10 * time.Minute)}, Grant{Refresh: fmt.Sprintf("refresh-%d", f.n), Person: g.Person}, nil
}

// Revoke ends a person's grants, as they would at the provider.
func (f *Fake) Revoke(person string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.revoked == nil {
		f.revoked = map[string]bool{}
	}
	f.revoked[person] = true
}
