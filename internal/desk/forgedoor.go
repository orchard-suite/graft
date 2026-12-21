package desk

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	kit "github.com/orchard-suite/platformkit/v3/annals"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/program"
)

// The forge door lends git in a sandbox the forge, for every repository
// its program names, as a laptop conversation reaches them: git fetches
// and pushes through the gate, which adds a credential for that
// repository to the one call and keeps it. A conversation on a template
// that changes repositories is lent fetch and push for those with the
// forge's token, and lands its own change the way its repository says
// (ORC-0077 point 7). One whose person holds a forge tool is lent every
// repository of the program with the person's own sign-in at the forge,
// which holds the call to what they may do there. One on any other
// template is lent nothing.

// forgePath is where on the handle port the forge door is.
const forgePath = "/forge/"

// forgeEnv tells git in a sandbox to reach the forge through the gate:
// an address under the forge is rewritten to the door, and the session's
// secret rides as the gate's key, where it has one. more are further git
// settings the session gets.
func (d *Desk) forgeEnv(secret string, env map[string]string, more ...[2]string) map[string]string {
	if d.forge == nil || d.cfg.HandleURL == "" || len(d.prog.Repositories) == 0 {
		return env
	}
	if env == nil {
		env = map[string]string{}
	}
	door := strings.TrimRight(d.cfg.HandleURL, "/") + forgePath
	pairs := [][2]string{{"url." + door + ".insteadOf", d.forgeBase()}}
	if secret != "" {
		pairs = append(pairs, [2]string{"http." + door + ".extraHeader", "Authorization: Bearer " + secret})
	}
	pairs = append(pairs, more...)
	env["GIT_CONFIG_COUNT"] = fmt.Sprint(len(pairs))
	for i, p := range pairs {
		env[fmt.Sprintf("GIT_CONFIG_KEY_%d", i)] = p[0]
		env[fmt.Sprintf("GIT_CONFIG_VALUE_%d", i)] = p[1]
	}
	return env
}

// forgeBase is the forge's address that every repository's clone address
// starts with.
func (d *Desk) forgeBase() string {
	const probe = "owner/repository"
	return strings.TrimSuffix(d.forge.CloneURL(probe), probe+".git")
}

// Forge lends a git call to one of the program's repositories the forge's
// token: the session must be a run that works now, or a conversation open
// on the shared host, and the repository one its program names. A run is
// lent a fetch; a conversation whose template changes repositories a fetch
// or a push. at is the call's path after the repository's `.git`.
func (d *Desk) Forge(ctx context.Context, session, repo, method, at, query string) (*Lent, error) {
	if conversation, ok := strings.CutPrefix(session, hostedSession); ok {
		return d.forgeHosted(ctx, conversation, repo, method, at, query)
	}
	return nil, ErrNoHandle
}

// forgeHosted lends a shared conversation's git call the forge, when its
// template changes repositories.
func (d *Desk) forgeHosted(ctx context.Context, conversation, repo, method, at, query string) (*Lent, error) {
	t, person, err := d.hostedChange(conversation)
	if err != nil {
		return nil, err
	}
	push := gitService(method, at, query) == receivePack
	access := "read"
	if push {
		access = "write"
	}
	session := hostedSession + conversation
	step := annals.Step{Verb: "conversation.forge", Items: []kit.Item{{System: "graft", Kind: "repository", ID: repo, Access: access}},
		Labels: map[string]string{"repository": repo, "template": t.Key(), "agent": t.Name, "conversation": conversation}}
	var lent *Lent
	switch {
	case slices.ContainsFunc(t.Repositories, func(r string) bool { return strings.EqualFold(r, strings.Trim(repo, "/")) }):
		lent, err = d.forgeLend(ctx, repo, method, at, query, true, d.forge.Basic)
	case t.ForgesAsPerson():
		step.Labels["as"] = "person"
		lent, err = d.forgeLend(ctx, repo, method, at, query, true, func(ctx context.Context, _ string) (string, string, error) {
			return d.forgeAsPerson(ctx, person)
		})
	default:
		err = &Refusal{http.StatusForbidden, fmt.Sprintf("this conversation's agent template, %s, changes %s alone; the gate lends it no other repository", t.Key(), strings.Join(t.Repositories, ", "))}
	}
	if at != "/info/refs" {
		// A fetch or a push is two calls; Annals gets the one that carries its pack.
		d.annals.PostLive(ctx, session, person, d.liveStep(), forgeJudged(step, err))
	}
	return lent, err
}

// hostedChange is the template and person of a conversation open on the
// shared host whose template changes repositories. Any other is refused,
// in words its agent reads.
func (d *Desk) hostedChange(conversation string) (*program.Template, string, error) {
	d.mu.Lock()
	h := d.hosted[conversation]
	var t *program.Template
	person := ""
	if h != nil && h.box != nil && !h.over {
		t, person = h.template, h.person
	}
	d.mu.Unlock()
	if person == "" {
		return nil, "", ErrNoHandle
	}
	if t == nil || !t.ChangesRepositories() {
		name := sharedAgent
		if t != nil {
			name = t.Key()
		}
		return nil, "", &Refusal{http.StatusForbidden, fmt.Sprintf("this conversation's agent template, %s, grants no forge: it changes no repository, and its person holds no forge tool, so the gate lends it no fetch, push, or landing. A person starts a conversation on a template that changes repositories for that, or holds the forge in a pack", name)}
	}
	return t, person, nil
}

// The git services a call to the forge door is for.
const (
	uploadPack  = "git-upload-pack"
	receivePack = "git-receive-pack"
)

// gitService is the smart HTTP service a git call is part of, or "" for
// any other call.
func gitService(method, at, query string) string {
	for _, service := range []string{uploadPack, receivePack} {
		if (method == http.MethodGet && at == "/info/refs" && query == "service="+service) || (method == http.MethodPost && at == "/"+service) {
			return service
		}
	}
	return ""
}

// forgeJudged is a forge call's step with how the gate answered it.
func forgeJudged(step annals.Step, err error) annals.Step {
	var refused *Refusal
	switch {
	case errors.As(err, &refused):
		step.Outcome, step.Reason = annals.Refused, refused.Why
	case err != nil:
		step.Outcome, step.Reason = annals.Failed, "the gate could not lend the call the forge's token"
	}
	return step
}

// forgeLend gives a git call to one of the program's repositories the
// credential basic names: a fetch, or a push where push is lent.
func (d *Desk) forgeLend(ctx context.Context, repo, method, at, query string, push bool, basic func(context.Context, string) (string, string, error)) (*Lent, error) {
	if d.prog.Repository(repo) == nil {
		return nil, &Refusal{http.StatusNotFound, fmt.Sprintf("%s is not a repository of %s", repo, d.prog.Name)}
	}
	switch gitService(method, at, query) {
	case uploadPack:
	case receivePack:
		if !push {
			return nil, &Refusal{http.StatusForbidden, "the gate lends a run the forge's read alone: a fetch passes, and only the runner pushes"}
		}
	default:
		return nil, &Refusal{http.StatusForbidden, "the forge door lends git's fetch and push alone"}
	}
	user, token, err := basic(ctx, repo)
	if err != nil {
		return nil, err
	}
	target, err := url.Parse(strings.TrimSuffix(d.forge.CloneURL(repo), "/") + at)
	if err != nil {
		return nil, err
	}
	target.RawQuery = query
	h := http.Header{}
	h.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+token)))
	return &Lent{Target: target, Header: h}, nil
}
