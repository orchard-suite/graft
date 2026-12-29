package desk

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/orchard-suite/graft/internal/program"
)

// A forge a tool serves (program.Serve.Git) is one whose people sign in
// with the estate's own sign-in provider: git in the sandbox clones a
// repository by its usual address, which its settings point at the tool's
// address on the gate, and the gate lends each call the person's own pass
// for that forge (GRF-2009 point 3). The forge decides what they may do
// there. A tool held at a level that changes nothing is lent the fetch
// alone. The program's own forge is reached by the forge door instead
// (forgedoor.go).

// servedGit are the git settings that point each address t's tools serve
// at the gate, under the session's secret.
func (d *Desk) servedGit(t *program.Template, secret string) [][2]string {
	if t == nil {
		return nil
	}
	var out [][2]string
	for _, tool := range t.Served() {
		if !tool.ServesGit() {
			continue
		}
		at := ServedURL(d.cfg.HandleURL, tool.ID)
		for _, address := range tool.Serve.Git {
			_, rest, _ := strings.Cut(strings.TrimPrefix(address, "https://"), "/")
			out = append(out, [2]string{"url." + at + "/" + rest + ".insteadOf", address})
		}
		out = append(out, gateKey(at+"/", secret)...)
	}
	return out
}

// gateKey is the git setting that sends the session's secret to an
// address on the gate; none where the gate knows the sandbox by its own.
func gateKey(at, secret string) [][2]string {
	if secret == "" {
		return nil
	}
	return [][2]string{{"http." + at + ".extraHeader", "Authorization: Bearer " + secret}}
}

// servedGitCall is the repository and the smart HTTP service of a git
// call at a tool's address; the service is "" for any other call.
func servedGitCall(tool *program.TemplateTool, method, at, query string) (repo, service string) {
	if !tool.ServesGit() {
		return "", ""
	}
	for _, call := range []string{infoRefs, "/" + uploadPack, "/" + receivePack} {
		if repo, ok := strings.CutSuffix(at, call); ok {
			return strings.Trim(repo, "/"), gitService(method, call, query)
		}
	}
	return "", ""
}

// servedGitWords tell a conversation which repositories its tools reach
// through git, and what it may do there.
func servedGitWords(t *program.Template) string {
	var b strings.Builder
	for _, tool := range t.Served() {
		if !tool.ServesGit() {
			continue
		}
		does := "You read these and change none: the gate refuses a push. When your person wants a change, it goes out as a work item, which starts an agent that makes it in a sandbox of its own."
		if tool.Changes {
			does = "You commit and push as your person, and land your change the way the repository's own instructions and branch rules say: where a branch takes only pull requests, push a branch and open one with the " + tool.ID + " tool."
		}
		fmt.Fprintf(&b, "## Code you reach with %s\n\nGit reaches every repository under %s that your person may open there, as them, through Graft's gate; you hold no credential for it, and need none. Clone a repository by its usual address. %s A call the gate refuses says why: that is final.\n\n", tool.ID, tool.Serve.Git[0], does)
	}
	return b.String()
}

// servedReadsOnly refuses a push by a tool held at a level that changes
// nothing, with where a change goes.
func servedReadsOnly(tool *program.TemplateTool) *Refusal {
	return &Refusal{http.StatusForbidden, fmt.Sprintf("this conversation holds %s to read repositories, and changes none. A change goes out as a work item, which starts an agent that changes code in a sandbox of its own", tool.ID)}
}
