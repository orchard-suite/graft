package desk

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/sweep"
	"github.com/orchard-suite/graft/internal/vantage"
)

// A workspace job works the hub's items as its template's own agent
// (GRF-5012). Its token reaches each workspace the template is installed
// in, and only the gate holds it. Every call names the run's install and
// the hub's run, and
// the hub narrows the token to that install's workspace; before the run
// starts, Graft asks the hub what the token reaches for the install and
// runs nothing unless it is that workspace alone. An act the hub refuses
// is kept, and the same act asked again in the run is refused by the gate
// without reaching the hub.

// ErrNotConfined is a hub that does not confine a job's agent to its
// install's workspace.
var ErrNotConfined = errors.New("the hub does not confine the job's agent to its install's workspace")

// confined says the hub confines the job's template agent to the run's
// install's workspace, or why it does not.
func (d *Desk) confined(ctx context.Context, r *store.Request, t *program.Template) error {
	door := d.doors[t.Name]
	if door == nil {
		return fmt.Errorf("%s calls the hub as its own agent, and this Graft holds no token for it", t.Name)
	}
	reaches, err := door.Reaches(ctx, r.Job.Install)
	if err != nil {
		return err
	}
	if len(reaches) != 1 || reaches[0] != r.Job.Workspace {
		return fmt.Errorf("%w: for install %s it reaches %s, not %s alone; the hub must narrow a template agent's installs token to the install it names in %s",
			ErrNotConfined, r.Job.Install, strings.Join(reaches, ", "), r.Job.Workspace, vantage.InstallHeader)
	}
	return nil
}

// refusedBefore says why the hub refused this act earlier in the run, if
// it did.
func (d *Desk) refusedBefore(r *store.Request, shape string) (string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	why, ok := d.refused[r.ID][shape]
	return why, ok
}

func (d *Desk) keepRefused(r *store.Request, shape, why string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.refused[r.ID] == nil {
		d.refused[r.ID] = map[string]string{}
	}
	d.refused[r.ID][shape] = why
}

// forgetRefused drops what the hub refused in a run, once it ends.
func (d *Desk) forgetRefused(r *store.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.refused, r.ID)
}

// refusedLeft says when a refused act goes in what a job's run left: only
// when part of the job went undone for it. Anything left ends the run
// failed, so a refused call the job got done without is not left.
const refusedLeft = "When part of the job could not be done without it, say in what is left which act was refused, and the hub's reason. A refused call the job got done without is not left."

// refusals are the statuses with which the hub refuses an act: asking the
// same again gets the same answer.
var refusals = []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusGone, http.StatusPreconditionFailed, http.StatusUnprocessableEntity}

// callAsHub calls the hub as the template's own agent, for the run's
// install, at a path the tool reaches, with a method it may use. why says
// what was refused, by the gate or the hub.
func (d *Desk) callAsHub(ctx context.Context, r *store.Request, t *program.Template, tool *program.TemplateTool, inputs map[string]any) (*ToolResult, string, error) {
	if r.Job == nil || r.Job.Install == "" {
		why := "only a workspace job's run calls the hub as its agent"
		return &ToolResult{State: "refused", Text: why}, why, nil
	}
	door := d.doors[t.Name]
	if door == nil {
		why := fmt.Sprintf("this Graft holds no hub token for %s's agent", t.Name)
		return &ToolResult{State: "refused", Text: why}, why, nil
	}
	method, at, query, body, why := toolCall(tool, inputs)
	if why != "" {
		return &ToolResult{State: "refused", Text: why}, why, nil
	}
	call := vantage.HubCall{Method: method, Path: at, Query: query, Body: body, Run: r.Job.Run}
	shaped := string(body)
	if sent, why := fileSent(inputs["file"]); why != "" {
		return &ToolResult{State: "refused", Text: why}, why, nil
	} else if sent != nil {
		if body != nil {
			why := "a call sends a body or a file, never both"
			return &ToolResult{State: "refused", Text: why}, why, nil
		}
		if kinds, _ := sweep.Scan(string(sent.data)); len(kinds) > 0 {
			d.log.Warn("a job's file looked like it held a secret; not sent to the hub", "request", r.ID, "secrets", strings.Join(kinds, ","))
			why := fmt.Sprintf("the file looked like it held a secret (%s), so it was not sent", strings.Join(kinds, ", "))
			return &ToolResult{State: "refused", Text: why}, why, nil
		}
		sum := sha256.Sum256(sent.data)
		call.Body, call.Type, shaped = sent.data, sent.kind, "file:"+hex.EncodeToString(sum[:])
	}
	save := inputs["save"] != nil && inputs["save"] != "" && inputs["save"] != false
	max := int64(maxAnswer)
	if save {
		call.Accept, max = "*/*", maxWorkFile
	}
	shape, _ := shapeOf(tool.ID, map[string]any{"method": method, "path": at, "query": query.Encode(), "body": shaped})
	if before, ok := d.refusedBefore(r, shape); ok {
		text := "The hub refused this exact act earlier in this run: " + before + " It is not sent again. Do not try it another way. " + refusedLeft
		return &ToolResult{State: "refused", Text: text}, "the hub refused this act before", nil
	}
	ans, err := door.Call(ctx, r.Job.Install, call, max)
	if err != nil {
		return &ToolResult{State: "failed", Text: "the hub did not answer: " + firstLine(err.Error())}, "", nil
	}
	res := &ToolResult{State: "succeeded", Text: fmt.Sprintf("%d %s\n%s", ans.Status, http.StatusText(ans.Status), ans.Body), Truncated: ans.Truncated}
	if save && ans.Status < 300 {
		// The answer is a file for the sandbox's disk: the agent reads its size and type, never its bytes.
		if ans.Truncated {
			res.State, res.Text, res.Truncated = "failed", fmt.Sprintf("the answer is larger than %d MB, so it was not saved", maxWorkFile>>20), false
			return res, "", nil
		}
		res.File = &ToolFile{Type: ans.Type, Data: base64.StdEncoding.EncodeToString(ans.Body)}
		res.Text = fmt.Sprintf("%d %s\n%d bytes of %s", ans.Status, http.StatusText(ans.Status), len(ans.Body), ans.Type)
	}
	switch {
	case slices.Contains(refusals, ans.Status):
		why := fmt.Sprintf("%d %s: %s", ans.Status, http.StatusText(ans.Status), firstLine(string(ans.Body)))
		d.keepRefused(r, shape, why)
		// Its first line is why, as the run's catalog entry lists it.
		res.State = "refused"
		res.Text = why + "\n" + string(ans.Body) + "\n\nThe hub refused this act. It is final for this run: do not send it again, or try it another way. " + refusedLeft
		return res, "the hub refused the act", nil
	case ans.Status >= 300:
		res.State = "failed"
	}
	return res, "", nil
}

// MaxToolFile is the largest file a hub tool's call carries either way.
const MaxToolFile = maxWorkFile

// sentFile is a file a call sends as its body.
type sentFile struct {
	data []byte
	kind string
}

// fileSent is the file a call's `file` input carries, as the sandbox's
// command packs it: its bytes in base64 and its content type, at most 10
// MB. why says what is wrong with it; no file is nil.
func fileSent(in any) (*sentFile, string) {
	if in == nil || in == "" {
		return nil, ""
	}
	f, ok := in.(map[string]any)
	if !ok {
		return nil, "file is a file on the sandbox's disk, sent by `graft tool call <id> file=<path>`"
	}
	text, _ := f["data"].(string)
	data, err := base64.StdEncoding.DecodeString(text)
	if err != nil || len(data) == 0 {
		return nil, "the file is empty or could not be read"
	}
	if len(data) > maxWorkFile {
		return nil, fmt.Sprintf("the file is larger than %d MB", maxWorkFile>>20)
	}
	kind, _ := f["type"].(string)
	if kind == "" {
		kind = "application/octet-stream"
	}
	return &sentFile{data: data, kind: kind}, ""
}
