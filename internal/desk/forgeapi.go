package desk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	kit "github.com/orchard-suite/platformkit/v3/annals"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/program"
)

// The forge's own command line, glab, works in a sandbox as git does
// (GRF-2016): it calls the forge's API at the gate, and the gate adds the
// person's own sign-in to a call it lends. What it lends is a list, never
// the API: a project's code, pipelines, jobs, merge requests, issues, and
// releases to read, and at a level that changes, a merge request to open
// or edit and a pipeline or job to retry or cancel. A CI variable, a
// token, a key, a hook, a runner, or a project's settings is never lent,
// whoever asks, and nothing here starts a pipeline or merges.

// ForgeAPIPath is where on the handle port the forge's API is: where glab
// calls it on any GitLab.
const ForgeAPIPath = "/api/v4/"

// forgeSpeaks is the kind of forge whose API the gate lends.
const forgeSpeaks = "gitlab"

// forgeCLI sets glab to reach the forge through the gate. Its host is the
// gate's, since git shows each remote at the gate's address. The host it
// calls is the gate's too, whatever host a script names: one written for a
// laptop names the forge's own, which a sandbox cannot reach.
func (d *Desk) forgeCLI(secret string, env map[string]string) {
	gate, err := url.Parse(d.cfg.HandleURL)
	if err != nil || d.prog.Forge.Kind != forgeSpeaks {
		return
	}
	if secret == "" {
		// The gate knows this sandbox by its address; glab wants a token.
		secret = "gate"
	}
	env["GITLAB_HOST"], env["API_PROTOCOL"], env["GITLAB_TOKEN"] = gate.Host, gate.Scheme, secret
	env["GITLAB_API_HOST"] = gate.Host
	env["GLAB_SEND_TELEMETRY"], env["GLAB_CHECK_UPDATE"] = "false", "false"
}

// forgeCLIWords tell a conversation that forges as its person that glab
// works, and what it may not ask.
func (d *Desk) forgeCLIWords(t *program.Template) string {
	if d.prog.Forge.Kind != forgeSpeaks || !t.ForgesAsPerson() {
		return ""
	}
	acts := ""
	if t.PushesAsPerson() {
		acts = ", opens and edits a merge request, and retries or cancels a pipeline or a job"
	}
	return "Where glab is installed it works as your person too, signed in already: it reads projects, pipelines, jobs and their logs, merge requests, issues, and releases" + acts + ". CI variables, tokens, keys, and settings are never lent.\n\n"
}

// projectReads are the calls under a project the gate lends to read.
var projectReads = regexp.MustCompile(`^(` + strings.Join([]string{
	``,
	`/pipelines(/latest|/\d+(/(jobs|bridges|test_report|test_report_summary))?)?`,
	`/jobs(/\d+(/(trace|artifacts(/.+)?))?|/artifacts/.+)?`,
	`/merge_requests(/.+)?`,
	`/issues(/.+)?`,
	`/repository/.+`,
	`/releases(/.+)?`,
	`/(labels|milestones|languages|search|environments|deployments)`,
}, "|") + `)$`)

// projectActs are the calls under a project the gate lends at a level that
// changes, each its method and path.
var projectActs = regexp.MustCompile(`^(` + strings.Join([]string{
	`POST /merge_requests`,
	`PUT /merge_requests/\d+`,
	`POST /merge_requests/\d+/notes`,
	`POST /pipelines/\d+/(retry|cancel)`,
	`POST /jobs/\d+/(retry|cancel)`,
}, "|") + `)$`)

var (
	groupReads    = regexp.MustCompile(`^/(projects|subgroups)$`)
	projectNumber = regexp.MustCompile(`^\d+$`)
)

// ForgeAPI lends a call to the forge's API to a conversation open on the
// shared host that forges as its person. at is the call's path after
// ForgeAPIPath, as the client escaped it.
func (d *Desk) ForgeAPI(ctx context.Context, session, method, at, query string) (*Lent, error) {
	conversation, ok := strings.CutPrefix(session, hostedSession)
	if !ok {
		return nil, ErrNoHandle
	}
	t, person, err := d.hostedReach(ctx, conversation)
	switch {
	case err != nil:
		return nil, err
	case d.prog.Forge.Kind != forgeSpeaks:
		return nil, &Refusal{http.StatusNotFound, "the gate lends git at this forge, and none of its API"}
	case !t.ForgesAsPerson():
		return nil, &Refusal{http.StatusForbidden, fmt.Sprintf("this conversation's agent template, %s, holds no forge tool, so the gate lends it git and none of the forge's API", t.Key())}
	}
	token, err := d.forgeToken(ctx, person)
	if err != nil {
		return nil, err
	}
	if at == "user" || at == "version" || at == "metadata" {
		if method != http.MethodGet {
			return nil, notLent(method, at)
		}
		return d.apiLent(token, at, query, false)
	}
	kind, rest, _ := strings.Cut(at, "/")
	id, rest, more := strings.Cut(rest, "/")
	if more {
		rest = "/" + rest
	}
	name, err := url.PathUnescape(id)
	if err != nil || name == "" || climbs(rest) {
		return nil, notLent(method, at)
	}
	reads := method == http.MethodGet || method == http.MethodHead
	switch {
	case kind == "groups" && reads && groupReads.MatchString(rest):
		if !slices.ContainsFunc(d.prog.Forge.Owners, func(o string) bool { return program.Beneath(o, name) }) {
			return nil, &Refusal{http.StatusNotFound, fmt.Sprintf("%s is under none of the owners %s names; name a group by its path", name, d.prog.Name)}
		}
		return d.apiLent(token, "groups/"+url.PathEscape(name)+rest, query, true)
	case kind != "projects":
		return nil, notLent(method, at)
	}
	repo, err := d.projectNamed(ctx, token, name)
	if err != nil {
		return nil, err
	}
	step := annals.Step{Verb: "conversation.forge_api", Items: []kit.Item{{System: "graft", Kind: "repository", ID: repo, Access: "write"}},
		Labels: map[string]string{"repository": repo, "template": t.Key(), "agent": t.Name, "conversation": conversation, "as": "person", "call": method + " " + rest}}
	acts := projectActs.MatchString(method + " " + rest)
	var lent *Lent
	switch {
	case !d.prog.Reaches(repo):
		err = &Refusal{http.StatusNotFound, fmt.Sprintf("%s is not a repository of %s: it is under none of the owners its program file names, and the file does not list it", repo, d.prog.Name)}
	case reads && projectReads.MatchString(rest):
		// A read is the forge's own to log, as each of glab's screens
		// makes several.
		return d.apiLent(token, "projects/"+url.PathEscape(repo)+rest, query, rest == "")
	case !acts:
		err = notLent(method, at)
	case !t.PushesAsPerson():
		err = readsOnly(t)
	case d.prog.Withholds(repo):
		err = d.withheld(repo)
	default:
		lent, err = d.apiLent(token, "projects/"+url.PathEscape(repo)+rest, query, false)
	}
	d.annals.PostLive(ctx, session, person, d.liveStep(), forgeJudged(step, err))
	return lent, err
}

// climbs says a path leaves where it starts, however many times it was
// escaped.
func climbs(path string) bool {
	for {
		if slices.ContainsFunc(strings.Split(path, "/"), func(s string) bool { return s == ".." || s == "." }) {
			return true
		}
		plain, err := url.PathUnescape(path)
		if err != nil {
			return true
		}
		if plain == path {
			return false
		}
		path = plain
	}
}

// hidden are the ways a path writes a dot or a separator without showing it.
var hidden = strings.NewReplacer("%2e", ".", "%2E", ".", "%2f", "/", "%2F", "/", "%5c", "/", "%5C", "/", "%25", "%", "\\", "/")

// climbsHidden says a path leaves where it starts once what it hides is
// written out. A % that hides neither is a name's own.
func climbsHidden(path string) bool {
	for {
		if slices.ContainsFunc(strings.Split(path, "/"), func(s string) bool { return s == ".." || s == "." }) {
			return true
		}
		plain := hidden.Replace(path)
		if plain == path {
			return false
		}
		path = plain
	}
}

func notLent(method, at string) *Refusal {
	return &Refusal{http.StatusForbidden, fmt.Sprintf("the gate lends no %s %s: it lends the forge's projects, pipelines, jobs, merge requests, issues, and releases, and never a CI variable, a token, a key, or a setting", method, at)}
}

// projectNamed is the path of the project a call names: its path, as the
// person's glab gives it, or the gate's own address before it, as git
// shows a remote here; or its number, which the forge answers for.
func (d *Desk) projectNamed(ctx context.Context, token, name string) (string, error) {
	if !projectNumber.MatchString(name) {
		if under, ok := strings.CutPrefix(name, strings.TrimPrefix(forgePath, "/")); ok && !d.prog.Reaches(name) {
			name = under
		}
		if climbs(name) {
			return "", &Refusal{http.StatusNotFound, "name a project by its path at the forge, such as acme/api"}
		}
		return strings.TrimSuffix(name, ".git"), nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.forgeBase()+strings.TrimPrefix(ForgeAPIPath, "/")+"projects/"+name, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := d.products.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var project struct {
		Path string `json:"path_with_namespace"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&project) != nil || project.Path == "" {
		return "", &Refusal{http.StatusNotFound, "the forge has no project " + name + " its person may see, or their sign-in there lends no API; name a project by its path"}
	}
	return project.Path, nil
}

// apiLent is a call to the forge's API as the person. describes says its
// answer describes projects, which the gate reads.
func (d *Desk) apiLent(token, at, query string, describes bool) (*Lent, error) {
	target, err := url.Parse(d.forgeBase() + strings.TrimPrefix(ForgeAPIPath, "/") + at)
	if err != nil {
		return nil, err
	}
	target.RawQuery = query
	// The gate reads some answers, so it asks for them unpacked.
	h := http.Header{"Authorization": {"Bearer " + token}, "Accept-Encoding": {"identity"}}
	return &Lent{Target: target, Header: h, Answer: func(resp *http.Response) error { return d.apiAnswer(resp, describes) }}, nil
}

// apiAnswer takes a runner's token out of a project the forge describes
// to someone who maintains it, and says how to mend a sign-in the forge
// gave before it lent its API.
func (d *Desk) apiAnswer(resp *http.Response, describes bool) error {
	if !describes && resp.StatusCode != http.StatusForbidden {
		return nil
	}
	const most = 16 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, most+1))
	_ = resp.Body.Close()
	if err != nil {
		return err
	}
	if len(raw) > most {
		return errors.New("the forge's answer is over 16 MB")
	}
	switch {
	case resp.StatusCode == http.StatusForbidden && bytes.Contains(raw, []byte("insufficient_scope")):
		raw, err = json.Marshal(map[string]string{"message": "the person's sign-in at the forge does not lend its API. Give them this link to sign in again, once: " + d.cfg.PublicURL + ForgeConnectPath + ". When it says so still, the forge's application or GRAFT_FORGE_SCOPES lacks the api scope"})
	case bytes.Contains(raw, []byte(runnersToken)):
		raw, err = withoutRunners(raw)
	}
	if err != nil {
		return err
	}
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	resp.ContentLength = int64(len(raw))
	resp.Header.Set("Content-Length", fmt.Sprint(len(raw)))
	return nil
}

// runnersToken is the field of a project that registers a runner to it.
const runnersToken = "runners_token"

func withoutRunners(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var strip func(any)
	strip = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			delete(v, runnersToken)
			for _, x := range v {
				strip(x)
			}
		case []any:
			for _, x := range v {
				strip(x)
			}
		}
	}
	strip(v)
	return json.Marshal(v)
}
