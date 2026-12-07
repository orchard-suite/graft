package desk

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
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
	shape, _ := shapeOf(tool.ID, map[string]any{"method": method, "path": at, "query": query.Encode(), "body": string(body)})
	if before, ok := d.refusedBefore(r, shape); ok {
		text := "The hub refused this exact act earlier in this run: " + before + " It is not sent again. Do not try it another way; say in what is left that it was refused, and why."
		return &ToolResult{State: "refused", Text: text}, "the hub refused this act before", nil
	}
	ans, err := door.Call(ctx, r.Job.Install, vantage.HubCall{Method: method, Path: at, Query: query, Body: body, Run: r.Job.Run}, maxAnswer)
	if err != nil {
		return &ToolResult{State: "failed", Text: "the hub did not answer: " + firstLine(err.Error())}, "", nil
	}
	res := &ToolResult{State: "succeeded", Text: fmt.Sprintf("%d %s\n%s", ans.Status, http.StatusText(ans.Status), ans.Body), Truncated: ans.Truncated}
	switch {
	case slices.Contains(refusals, ans.Status):
		why := fmt.Sprintf("%d %s: %s", ans.Status, http.StatusText(ans.Status), firstLine(string(ans.Body)))
		d.keepRefused(r, shape, why)
		res.State = "refused"
		res.Text += "\n\nThe hub refused this act. It is final for this run: do not send it again, or try it another way; say in what is left that it was refused, and why."
		return res, "the hub refused the act", nil
	case ans.Status >= 300:
		res.State = "failed"
	}
	return res, "", nil
}
