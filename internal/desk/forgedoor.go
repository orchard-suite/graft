package desk

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	kit "github.com/orchard-suite/platformkit/v3/annals"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/store"
)

// The forge door lends a run the forge's read of every repository its
// program names (GRF-2013), as a laptop conversation reads them: git in
// the sandbox fetches through the gate, which adds the forge's token for
// that repository. Only a fetch passes, never a push: only the runner
// pushes, from its own clone.

// forgePath is where on the handle port the forge door is.
const forgePath = "/forge/"

// forgeEnv tells git in the agent's run to fetch the forge through the
// gate: an address under the forge is rewritten to the door, and the
// session's secret rides as the gate's key, where the run has one.
func (d *Desk) forgeEnv(r *store.Request, env map[string]string) map[string]string {
	if d.forge == nil || d.cfg.HandleURL == "" || len(d.prog.Repositories) == 0 {
		return env
	}
	if env == nil {
		env = map[string]string{}
	}
	door := strings.TrimRight(d.cfg.HandleURL, "/") + forgePath
	pairs := [][2]string{{"url." + door + ".insteadOf", d.forgeBase()}}
	if secret := d.secret(r); secret != "" {
		pairs = append(pairs, [2]string{"http." + door + ".extraHeader", "Authorization: Bearer " + secret})
	}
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

// ForgeRead lends a fetch of one of the program's repositories its
// forge's read: the session must be a run that works now, the repository
// one its program names, and the call a fetch. at is the call's path
// after the repository's `.git`.
func (d *Desk) ForgeRead(ctx context.Context, session, repo, method, at, query string) (*Lent, error) {
	r, err := d.store.Get(ctx, session)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNoHandle
	}
	if err != nil {
		return nil, err
	}
	if r.State != store.StateInvestigating && r.State != store.StateBuilding && r.State != store.StateWorking {
		return nil, ErrNoHandle
	}
	step := annals.Step{Verb: "request.forge_read", Items: []kit.Item{{System: "graft", Kind: "repository", ID: repo, Access: "read"}},
		Labels: map[string]string{"repository": repo, "item": item(r), "stage": r.State}}
	lent, err := d.forgeRead(ctx, repo, method, at, query)
	var refused *Refusal
	switch {
	case errors.As(err, &refused):
		step.Outcome, step.Reason = annals.Refused, refused.Why
	case err != nil:
		step.Outcome, step.Reason = annals.Failed, "the gate could not lend the fetch the forge's read"
	}
	if at != "/info/refs" {
		// A fetch is two calls; Annals gets the one that carries its pack.
		d.annals.Post(ctx, r, "forge", step)
	}
	return lent, err
}

func (d *Desk) forgeRead(ctx context.Context, repo, method, at, query string) (*Lent, error) {
	if d.prog.Repository(repo) == nil {
		return nil, &Refusal{http.StatusNotFound, fmt.Sprintf("%s is not a repository of %s", repo, d.prog.Name)}
	}
	fetch := (method == http.MethodGet && at == "/info/refs" && query == "service=git-upload-pack") ||
		(method == http.MethodPost && at == "/git-upload-pack")
	if !fetch {
		return nil, &Refusal{http.StatusForbidden, "the gate lends the forge's read alone: a fetch passes, and only the runner pushes"}
	}
	user, token, err := d.forge.Basic(ctx, repo)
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
