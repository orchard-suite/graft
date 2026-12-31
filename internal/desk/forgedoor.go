package desk

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	kit "github.com/orchard-suite/platformkit/v3/annals"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/program"
)

// The forge door lends git in a sandbox the forge, as a laptop
// conversation reaches it: git fetches and pushes through the gate, which
// adds a credential for that repository to the one call and keeps it. A
// conversation on a template that changes repositories is lent fetch and
// push for those with the forge's token, and lands its own change the way
// its repository says (ORC-0077 point 7). One whose person holds a forge
// tool is lent every repository the program reaches, under the owners its
// forge names, with the person's own sign-in at the forge, which holds the
// call to what they may do there (GRF-2016); held at a level that only
// reads, it is lent the fetch alone. One whose template loads a plugin
// from a repository is lent the fetch of that one the same way, wherever
// it is at the forge. One on any other template is lent
// nothing, and a repository the program withholds is fetched and never
// pushed to. What a forge's own command line asks beside git is in
// forgeapi.go.

// forgePath is where on the handle port the forge door is.
const forgePath = "/forge/"

// gitEnv tells git in a sandbox to reach each forge through the gate: an
// address under the program's forge is rewritten to the forge door, and
// one t's tool serves to the tool's own address, with the session's
// secret as the gate's key, where it has one. more are further git
// settings the session gets.
func (d *Desk) gitEnv(t *program.Template, secret string, env map[string]string, more ...[2]string) map[string]string {
	if d.cfg.HandleURL == "" {
		return env
	}
	var pairs [][2]string
	forge := d.forge != nil && d.prog.HasReach()
	if forge {
		door := strings.TrimRight(d.cfg.HandleURL, "/") + forgePath
		pairs = append(pairs, [2]string{"url." + door + ".insteadOf", d.forgeBase()})
		pairs = append(pairs, gateKey(door, secret)...)
	}
	pairs = append(pairs, d.servedGit(t, secret)...)
	if len(pairs) == 0 {
		return env
	}
	if env == nil {
		env = map[string]string{}
	}
	pairs = append(pairs, more...)
	env["GIT_CONFIG_COUNT"] = fmt.Sprint(len(pairs))
	for i, p := range pairs {
		env[fmt.Sprintf("GIT_CONFIG_KEY_%d", i)] = p[0]
		env[fmt.Sprintf("GIT_CONFIG_VALUE_%d", i)] = p[1]
	}
	if forge {
		d.forgeCLI(secret, env)
	}
	return env
}

// forgeBase is the forge's address that every repository's clone address
// starts with.
func (d *Desk) forgeBase() string {
	const probe = "owner/repository"
	return strings.TrimSuffix(d.forge.CloneURL(probe), probe+".git")
}

// Forge lends a git call to a repository the program reaches: the session
// must be a conversation open on the shared host whose template changes
// repositories, and the repository one its template names, or, for one
// that forges as its person, one the program reaches. at is the call's
// path after the repository's `.git`.
func (d *Desk) Forge(ctx context.Context, session, repo, method, at, query string) (*Lent, error) {
	if conversation, ok := strings.CutPrefix(session, hostedSession); ok {
		if !plainRepo.MatchString(repo) || climbs(repo) || strings.HasSuffix(strings.ToLower(repo), ".git") {
			return nil, &Refusal{http.StatusNotFound, "name a repository by its plain path at the forge, such as acme/api"}
		}
		return d.forgeHosted(ctx, conversation, repo, method, at, query)
	}
	return nil, ErrNoHandle
}

// plainRepo is a repository's path as its forge writes it. Every rule here
// reads a repository by its name, so one written another way is refused.
var plainRepo = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)

// forgeHosted lends a shared conversation's git call the forge, when its
// template changes repositories.
func (d *Desk) forgeHosted(ctx context.Context, conversation, repo, method, at, query string) (*Lent, error) {
	t, person, err := d.hostedReach(ctx, conversation)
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
	asPerson := func(ctx context.Context, _ string) (string, string, error) { return d.forgeAsPerson(ctx, person) }
	var lent *Lent
	switch {
	case slices.ContainsFunc(t.Repositories, func(r string) bool { return strings.EqualFold(r, strings.Trim(repo, "/")) }):
		lent, err = d.forgeLend(ctx, repo, method, at, query, d.prog.Repository(repo) != nil, d.forge.Basic)
	case !push && t.LoadsPlugin(repo):
		step.Labels["as"], step.Labels["for"] = "person", "plugin"
		lent, err = d.forgeLend(ctx, repo, method, at, query, true, asPerson)
	case push && t.ForgesAsPerson() && !t.PushesAsPerson():
		err = readsOnly(t)
	case t.ForgesAsPerson():
		step.Labels["as"] = "person"
		lent, err = d.forgeLend(ctx, repo, method, at, query, d.prog.Reaches(repo), asPerson)
	case !t.ReachesForge():
		err = lendsNone(t)
	default:
		err = &Refusal{http.StatusForbidden, fmt.Sprintf("this conversation's agent template, %s, changes %s alone; the gate lends it no other repository", t.Key(), strings.Join(t.Repositories, ", "))}
	}
	if at != infoRefs {
		// A fetch or a push is two calls; Annals gets the one that carries its pack.
		d.annals.PostLive(ctx, session, person, d.liveStep(), forgeJudged(step, err))
	}
	return lent, err
}

// readsOnly refuses a change on a template whose conversations read
// repositories and change none, with where a change goes.
func readsOnly(t *program.Template) *Refusal {
	return &Refusal{http.StatusForbidden, fmt.Sprintf("this conversation's agent template, %s, reads repositories and changes none. A change goes out as a work item, which starts an agent that changes code in a sandbox of its own", t.Key())}
}

// hostedChange is hostedReach for a conversation whose template changes
// repositories; one that only reads them is refused.
func (d *Desk) hostedChange(ctx context.Context, conversation string) (*program.Template, string, error) {
	t, person, err := d.hostedReach(ctx, conversation)
	if err == nil && !t.ChangesRepositories() {
		return nil, "", readsOnly(t)
	}
	return t, person, err
}

// hostedReach is the template and person of a conversation open on the
// shared host whose template reaches the forge. Any other is refused, in
// words its agent reads.
func (d *Desk) hostedReach(ctx context.Context, conversation string) (*program.Template, string, error) {
	v, err := d.gateViewOf(ctx, conversation)
	if err != nil {
		return nil, "", err
	}
	t, person := v.template, v.person
	if t == nil || !t.ReachesForge() && len(t.Plugins) == 0 {
		return nil, "", lendsNone(t)
	}
	return t, person, nil
}

// lendsNone refuses a conversation whose template, or no template, reaches
// no forge.
func lendsNone(t *program.Template) *Refusal {
	name := sharedAgent
	if t != nil {
		name = t.Key()
	}
	return &Refusal{http.StatusForbidden, fmt.Sprintf("this conversation's agent template, %s, grants no forge: it changes no repository, and its person holds no forge tool, so the gate lends it no fetch, push, or landing. A person starts a conversation on a template that changes repositories for that, or holds the forge in a pack", name)}
}

// The git services a call to the forge door is for.
const (
	uploadPack  = "git-upload-pack"
	receivePack = "git-receive-pack"
	// infoRefs is the first call of either, which names its service.
	infoRefs = "/info/refs"
)

// gitService is the smart HTTP service a git call is part of, or "" for
// any other call.
func gitService(method, at, query string) string {
	for _, service := range []string{uploadPack, receivePack} {
		if (method == http.MethodGet && at == infoRefs && query == "service="+service) || (method == http.MethodPost && at == "/"+service) {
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

// withheld refuses a change to a repository the program withholds.
func (d *Desk) withheld(repo string) *Refusal {
	return &Refusal{http.StatusForbidden, fmt.Sprintf("%s withholds changes to %s from every sandbox: read it here, and a person changes it from their own machine", d.prog.Name, repo)}
}

// forgeLend gives a git call to a repository the program reaches the
// credential basic names: a fetch, or a push to one the program does not
// withhold. reached says the program
// lends this conversation that repository.
func (d *Desk) forgeLend(ctx context.Context, repo, method, at, query string, reached bool, basic func(context.Context, string) (string, string, error)) (*Lent, error) {
	switch {
	case d.prog.Withholds(repo) && gitService(method, at, query) != uploadPack:
		return nil, d.withheld(repo)
	case !reached:
		return nil, &Refusal{http.StatusNotFound, fmt.Sprintf("%s is not a repository of %s: it is under none of the owners its program file names, and the file does not list it", repo, d.prog.Name)}
	}
	switch gitService(method, at, query) {
	case uploadPack, receivePack:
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
