// Package signin is the crossing to the estate's sign-in provider
// (GRF-2009, GRF-5010): a person's pass through it, once; the renewing
// grant it yields, which Graft seals and keeps; and a pass traded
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

// Consent is a person's one pass through the provider, which lets the
// agents of every template act for them.
type Consent struct {
	// Template is the template the pass was asked from, or empty.
	Template string
	// Agent is that template's own identity at the provider, or empty.
	Agent string
	// Person is who the pass is for, as a hint to the provider, or empty.
	Person string
	// State ties the provider's answer to this ask.
	State    string
	Redirect string
	// Silent asks the provider to show nothing, and to answer with an
	// error at once when it needs the person.
	Silent bool
}

// Grant is what a person's consent yields: the renewing grant, and who the
// provider says consented. A provider whose renewing grant is good for
// one use keeps the token it last gave beside it, and its end, to use
// until then.
type Grant struct {
	Refresh string    `json:"refresh"`
	Person  string    `json:"person"`
	Access  string    `json:"access,omitempty"`
	Until   time.Time `json:"until,omitzero"`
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
	// answers the grant as it stands after, which may be renewed. A refusal
	// in an agent's other tenant is ErrNotGranted, never ErrConsent: it says
	// nothing of the grant, which is the estate's own tenant's.
	Pass(ctx context.Context, g Grant, agent Agent, product string, scopes []string) (Pass, Grant, error)
}

// Agent is a template's own identity at the provider, by its id there, and
// the tenant it is in: empty for the estate's own, else another's id.
type Agent struct {
	ID     string
	Tenant string
}

// ErrConsent is a grant that no longer stands: the person took it back,
// their account ended, or the provider ended it. They consent again.
var ErrConsent = errors.New("the person's consent no longer stands")

// ErrNotGranted is a pass the organization has not granted: the agent may
// not hold these scopes on the person's behalf. The person's grant still
// stands, and only an admin can grant the agent the scopes.
var ErrNotGranted = errors.New("the organization has not granted the agent these scopes")

// Scopes are a product's scopes as a provider names them: a bare scope
// under the product's address, and one that names its own resource
// (api://…/x, https://…/x, or an app's id as <id>/x) as it is written, for
// a product whose address is not its audience, such as a cluster's API
// server.
func Scopes(product string, scopes []string) []string {
	out := make([]string, 0, len(scopes))
	for _, s := range scopes {
		if strings.Contains(s, "/") {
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
	// Withheld are the agents the organization has not granted their scopes.
	Withheld map[string]bool
	// Passes are each pass given, as agent, person, product, and scopes.
	Passes []string
}

func (f *Fake) Name() string { return "fake" }

func (f *Fake) ConsentURL(c Consent) (string, error) {
	q := url.Values{"agent": {c.Agent}, "state": {c.State}, "login_hint": {c.Person}, "redirect_uri": {c.Redirect}}
	if c.Silent {
		q.Set("prompt", "none")
	}
	return "https://signin.example.com/authorize?" + q.Encode(), nil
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

func (f *Fake) Pass(_ context.Context, g Grant, agent Agent, product string, scopes []string) (Pass, Grant, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.revoked[g.Person] && agent.Tenant == "" {
		return Pass{}, g, ErrConsent
	}
	if f.revoked[g.Person] || f.Withheld[agent.ID] {
		return Pass{}, g, ErrNotGranted
	}
	f.n++
	named := []string{agent.ID, g.Person, product, strings.Join(scopes, " ")}
	if agent.Tenant != "" {
		f.Passes = append(f.Passes, strings.Join(append(named, agent.Tenant), "|"))
		return Pass{Token: fmt.Sprintf("pass-%d", f.n), Until: time.Now().Add(10 * time.Minute)}, g, nil
	}
	f.Passes = append(f.Passes, strings.Join(named, "|"))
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
