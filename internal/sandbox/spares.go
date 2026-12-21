package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
)

// Spares are Sandboxes made ahead, exactly as a session of the estate's
// own template and image is made, that wait ready until a start takes one
// (GRF-1008). A spare holds no token, no secret, and no session until it
// is taken, and the marks that make it a spare are on the Sandbox, so
// whichever Graft leads reads them.
const (
	// spareLabel marks a Sandbox that waits to be taken.
	spareLabel = "graft.sandbox.users.io/spare"
	// imageMark is the image and the ceiling a spare was made with: one
	// made with others is ended and made again.
	imageMark = "graft/image"
)

// spareMark is what a spare is made with: the image, and the ceiling of a
// conversation on no template.
func (a *AgentSandbox) spareMark() string {
	c := a.Prog.Ceiling(nil)
	return a.Image + " " + c.Memory + "/" + c.CPU
}

// spareFor says a start may take a spare: one of the estate's own
// template and image, under the ceiling of a conversation on no template.
func (a *AgentSandbox) spareFor(f desk.BoxFor) bool {
	return (a.Spares > 0 || a.SpareShare > 0) && f.Template == "" && (f.Image == "" || f.Image == a.Image) && f.Ceiling == a.Prog.Ceiling(nil)
}

// spareSelector picks this program's spares.
func (a *AgentSandbox) spareSelector() string {
	return "?labelSelector=" + url.QueryEscape(programLabel+"="+labelValue(a.Prog.Name)+","+spareLabel+"=true")
}

// spare is a spare as the cluster lists it.
type spare struct {
	Metadata struct {
		Name            string            `json:"name"`
		ResourceVersion string            `json:"resourceVersion"`
		Annotations     map[string]string `json:"annotations"`
	} `json:"metadata"`
	standing
}

func (a *AgentSandbox) spares(ctx context.Context) ([]spare, error) {
	var list struct {
		Items []spare `json:"items"`
	}
	_, err := a.call(ctx, http.MethodGet, a.sandboxes()+a.spareSelector(), nil, &list)
	return list.Items, err
}

// wanted is how many spares to keep: the estate's floor, or its share of
// the sandboxes sessions hold, rounded up, whichever is more. A spare the
// nodes have no room for waits to be placed, and that is what makes the
// cluster add a node before a start needs one; when use falls, the spares
// past the share end and the node empties (GRF-1008).
func (a *AgentSandbox) wanted(ctx context.Context) (int, error) {
	if a.SpareShare <= 0 {
		return a.Spares, nil
	}
	held, err := a.Standing(ctx)
	if err != nil {
		return 0, err
	}
	return max(a.Spares, (len(held)*a.SpareShare+99)/100), nil
}

// KeepSpares keeps as many spares standing as the estate asks for: it ends
// one made with another image, or one too many, and makes those missing.
// A spare is made and not waited for; the cluster starts its pod.
func (a *AgentSandbox) KeepSpares(ctx context.Context) {
	if (a.Spares <= 0 && a.SpareShare <= 0) || !a.keeping.TryLock() {
		return
	}
	defer a.keeping.Unlock()
	want, err := a.wanted(ctx)
	if err != nil {
		a.Log.Warn("sandboxes in use not read; keeping spares on the next pass", "error", err)
		return
	}
	have, err := a.spares(ctx)
	if err != nil {
		a.Log.Warn("spare sandboxes not read; reading again on the next pass", "error", err)
		return
	}
	kept := 0
	for _, s := range have {
		if s.Metadata.Annotations[imageMark] != a.spareMark() || kept == want || s.is("Finished") {
			if err := a.remove(ctx, s.Metadata.Name); err != nil {
				a.Log.Warn("spare sandbox not ended", "sandbox", s.Metadata.Name, "error", err)
			}
			continue
		}
		kept++
	}
	for ; kept < want; kept++ {
		if err := a.makeSpare(ctx); err != nil {
			a.Log.Warn("spare sandbox not made; making it on the next pass", "error", err)
			return
		}
	}
}

// makeSpare makes one spare from the estate's own template and image.
func (a *AgentSandbox) makeSpare(ctx context.Context) error {
	var tpl map[string]any
	if code, err := a.call(ctx, http.MethodGet, "/apis/extensions.agents.x-k8s.io/v1beta1/namespaces/"+a.Namespace+"/sandboxtemplates/"+a.Template, nil, &tpl); err != nil {
		return lacks(code, err)
	}
	id, err := sandboxID()
	if err != nil {
		return err
	}
	sb, err := a.build(tpl, id, a.Template, a.Image, desk.BoxFor{Request: "spare", Stage: "spare", Ceiling: a.Prog.Ceiling(nil)}, a.clock()().Add(a.Lives))
	if err != nil {
		return err
	}
	meta := sb["metadata"].(map[string]any)
	meta["labels"].(map[string]any)[spareLabel] = "true"
	meta["annotations"].(map[string]any)[imageMark] = a.spareMark()
	_, err = a.call(ctx, http.MethodPost, a.sandboxes(), sb, nil)
	return err
}

// takeSpare makes a ready spare the start's own, or answers none. The
// change names the spare's version, so two starts never take the same one.
// Each take makes a spare in its place.
func (a *AgentSandbox) takeSpare(ctx context.Context, f desk.BoxFor) *desk.Box {
	have, err := a.spares(ctx)
	if err != nil {
		a.Log.Warn("spare sandboxes not read; starting one", "error", err)
		return nil
	}
	for _, s := range have {
		if !s.is("Ready") || s.is("Finished") || s.Metadata.Annotations[imageMark] != a.spareMark() {
			continue
		}
		ip, err := a.ipOf(ctx, s.standing)
		if err != nil {
			continue
		}
		id := s.Metadata.Name
		took := map[string]any{
			"metadata": map[string]any{"resourceVersion": s.Metadata.ResourceVersion, "labels": map[string]any{spareLabel: nil},
				"annotations": map[string]any{"graft/request": f.Request, "graft/stage": f.Stage}},
			"spec": map[string]any{"shutdownTime": a.clock()().Add(a.Lives).UTC().Format(time.RFC3339)},
		}
		if code, err := a.callAs(ctx, http.MethodPatch, a.sandboxes()+"/"+id, "application/merge-patch+json", took, nil); err != nil {
			if code != http.StatusConflict && code != http.StatusNotFound {
				a.Log.Warn("spare sandbox not taken", "sandbox", id, "error", err)
			}
			continue
		}
		go a.KeepSpares(context.WithoutCancel(ctx))
		token, err := newToken()
		if err != nil {
			_ = a.remove(context.WithoutCancel(ctx), id)
			return nil
		}
		box, err := a.box(ctx, id, ip, token)
		if err != nil {
			a.Log.Warn("spare sandbox's workspace did not take Graft's claim; starting one", "sandbox", id, "error", err)
			_ = a.remove(context.WithoutCancel(ctx), id)
			return nil
		}
		a.Log.Info("sandbox taken ready", "sandbox", id, "stage", f.Stage, "template", a.Template)
		return box
	}
	return nil
}

// clock is the time, or the test's.
func (a *AgentSandbox) clock() func() time.Time {
	if a.now != nil {
		return a.now
	}
	return time.Now
}

// sandboxID is a new Sandbox's name.
func sandboxID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "graft-" + hex.EncodeToString(b), nil
}

// newToken is the token a sandbox's workspace takes from Graft.
func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", errors.New("no random token")
	}
	return hex.EncodeToString(b), nil
}
