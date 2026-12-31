package sandbox

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime/claude"
)

// The labels of a sandbox Graft made, on the Sandbox and on its pod. A
// cluster's sandbox controller may take a pod's labels only under
// sandbox.users.io.
const (
	programLabel = "graft.sandbox.users.io/program"
	sandboxLabel = "graft.sandbox.users.io/sandbox"
)

// AgentSandbox makes each session's sandbox itself, through the cluster's
// agent sandbox interface (GRF-1007): one Sandbox from the estate's
// SandboxTemplate, with the session's image on its engine. Graft changes
// nothing else in the estate's pod, refuses one that holds a credential
// (GRF-2009), and gives every Sandbox a shutdown time, so the cluster ends
// one Graft never comes back for.
type AgentSandbox struct {
	// Cluster is where the sandboxes are made, in its namespace.
	Cluster
	Prog *program.Program
	// Template is the estate's SandboxTemplate Graft's own sessions start
	// from; an agent template's is Template-<discipline>, or the one its
	// file names (GRF-6010).
	Template string
	// Image is the image Graft's own sessions' engine starts from; empty
	// leaves the SandboxTemplate's own.
	Image string
	// Port is the workspace's port in the sandbox.
	Port int
	// StartWait is how long a sandbox may take to be ready, and Lives the
	// longest one of Graft's own sessions may live.
	StartWait, Lives time.Duration
	// WorkDir is the work directory inside the sandbox.
	WorkDir string
	// Spares is how many sandboxes of each shape in use wait ready for a
	// conversation whose sandbox would be that shape to take (GRF-1008);
	// zero keeps none.
	Spares int
	// SpareShare is the percent of a shape's own sandboxes in use that
	// also wait ready, when that is more than Spares (GRF-1008).
	SpareShare int
	// Uses keeps when each template was last started on, so the spares
	// outlive a restart; nil reads it from the sandboxes alone.
	Uses Uses
	Log  *slog.Logger
	// keeping lets one pass keep the spares at a time.
	keeping sync.Mutex
	// shapes are those the last pass over the spares found in use.
	shapes atomic.Pointer[[]madeShape]
	// directAfter is when the nodes may be asked again themselves, and
	// directSaid that none answered was told.
	directAfter atomic.Int64
	directSaid  sync.Once
	// every is how often a starting sandbox is read, address how a ready
	// one's workspace is reached, and now the time; tests set them.
	every   time.Duration
	address func(ip string, port int) string
	now     func() time.Time
}

var (
	_ desk.Strays   = (*AgentSandbox)(nil)
	_ desk.Measures = (*AgentSandbox)(nil)
	_ desk.Kills    = (*AgentSandbox)(nil)
	_ desk.Rejoins  = (*AgentSandbox)(nil)
)

func (a *AgentSandbox) sandboxes() string {
	return "/apis/agents.x-k8s.io/v1beta1/namespaces/" + a.Namespace + "/sandboxes"
}

// mine selects the sandboxes of this Graft's program.
func (a *AgentSandbox) mine() string {
	return "?labelSelector=" + url.QueryEscape(programLabel+"="+labelValue(a.Prog.Name))
}

// from is what a session's sandbox starts from: the estate's
// SandboxTemplate, the image, and how long it may live.
func (a *AgentSandbox) from(f desk.BoxFor) (template, image string, lives time.Duration, err error) {
	switch {
	case f.Template == "":
		return a.Template, cmp.Or(f.Image, a.Image), a.Lives, nil
	}
	t := a.Prog.Template(f.Template)
	if t == nil {
		return "", "", 0, fmt.Errorf("the program has no agent template %s", f.Template)
	}
	return t.SandboxTemplate(a.Template), cmp.Or(f.Image, t.Image, a.Image), t.RunLives() + time.Hour, nil
}

// build is the Sandbox of one session: the estate's SandboxTemplate's pod
// with the image on its engine, or on its workspace where it has no
// engine, under Graft's labels, to be shut down at until.
func (a *AgentSandbox) build(tpl map[string]any, id, template, image string, f desk.BoxFor, until time.Time) (map[string]any, error) {
	raw, err := json.Marshal(tpl["spec"])
	if err != nil {
		return nil, err
	}
	var spec map[string]any
	if err := json.Unmarshal(raw, &spec); err != nil || spec["podTemplate"] == nil {
		return nil, fmt.Errorf("sandbox template %s has no podTemplate", template)
	}
	pod, _ := spec["podTemplate"].(map[string]any)
	if _, err := container(pod, WorkspaceContainer); err != nil {
		return nil, fmt.Errorf("sandbox template %s: %w", template, err)
	}
	engine, err := container(pod, EngineContainer)
	switch {
	case err != nil:
		// A scratch computer has no engine: the image goes on its workspace.
		engine, _ = container(pod, WorkspaceContainer)
		if image != "" {
			engine["image"] = image
		}
	default:
		own, _ := engine["image"].(string)
		onOwnEngine(pod, engine, image, cmp.Or(a.Image, own))
	}
	if f.Ceiling != (program.Ceiling{}) {
		ceil(engine, f.Ceiling)
	}
	if err := noSecrets(pod); err != nil {
		return nil, fmt.Errorf("a sandbox holds no credential (GRF-2009): sandbox template %s: %w", template, err)
	}
	labels := map[string]any{programLabel: labelValue(a.Prog.Name), sandboxLabel: id}
	meta, _ := pod["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	podLabels, _ := meta["labels"].(map[string]any)
	if podLabels == nil {
		podLabels = map[string]any{}
	}
	for k, v := range labels {
		podLabels[k] = v
	}
	meta["labels"] = podLabels
	pod["metadata"] = meta
	out := map[string]any{"podTemplate": pod, "shutdownTime": until.UTC().Format(time.RFC3339), "shutdownPolicy": "Delete"}
	for _, key := range []string{"volumeClaimTemplates", "service", "failedPodPolicy"} {
		if v, ok := spec[key]; ok {
			out[key] = v
		}
	}
	return map[string]any{
		"apiVersion": "agents.x-k8s.io/v1beta1",
		"kind":       "Sandbox",
		"metadata": map[string]any{"name": id, "namespace": a.Namespace, "labels": labels,
			"annotations": map[string]any{"graft/request": f.Request, "graft/stage": f.Stage, "graft/template": template,
				agentMark: f.Template, startedMark: a.clock()().UTC().Format(time.RFC3339)}},
		"spec": out,
	}, nil
}

// ceil holds the container that runs the agent to a conversation's
// ceiling (ORC-0077 point 15): its limits are the ceiling, and a request
// the estate set above it comes down to it.
func ceil(c map[string]any, to program.Ceiling) {
	res, _ := c["resources"].(map[string]any)
	if res == nil {
		res = map[string]any{}
	}
	limits, _ := res["limits"].(map[string]any)
	if limits == nil {
		limits = map[string]any{}
	}
	requests, _ := res["requests"].(map[string]any)
	for name, v := range map[string]string{"memory": to.Memory, "cpu": to.CPU} {
		if v == "" {
			continue
		}
		limits[name] = v
		asked, _ := requests[name].(string)
		if a, ok := program.Quantity(asked); ok && requests != nil {
			if l, _ := program.Quantity(v); a > l {
				requests[name] = v
			}
		}
	}
	res["limits"] = limits
	c["resources"] = res
}

// standing is the part of a Sandbox's state Graft waits on.
type standing struct {
	Status struct {
		Conditions []struct {
			Type    string `json:"type"`
			Status  string `json:"status"`
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"conditions"`
		PodIPs      []string `json:"podIPs"`
		ServiceFQDN string   `json:"serviceFQDN"`
	} `json:"status"`
}

// is says a condition is true, and why answers its reason while it is not.
func (s standing) is(kind string) bool {
	for _, c := range s.Status.Conditions {
		if c.Type == kind {
			return c.Status == "True"
		}
	}
	return false
}

func (s standing) why(kind string) string {
	for _, c := range s.Status.Conditions {
		if c.Type == kind {
			return strings.Trim(c.Reason+": "+c.Message, ": ")
		}
	}
	return ""
}

// await reads a Sandbox until it is ready, and answers the address of its
// pod: the one the gate knows the sandbox by (GRF-2009).
func (a *AgentSandbox) await(ctx context.Context, id string) (string, error) {
	every := cmp.Or(a.every, 2*time.Second)
	wait, cancel := context.WithTimeout(ctx, a.StartWait)
	defer cancel()
	// st is the last the cluster said of it: a read the wait cut short
	// must not lose why it was not ready.
	var st standing
	for {
		var now standing
		code, err := a.call(wait, http.MethodGet, a.sandboxes()+"/"+id, nil, &now)
		if err == nil {
			st = now
		}
		switch {
		case code == http.StatusNotFound:
			return "", errors.New("the sandbox is gone")
		case err != nil && wait.Err() == nil:
			a.Log.Warn("sandbox not read; reading again", "sandbox", id, "error", err)
		case err == nil && st.is("Finished"):
			return "", fmt.Errorf("the sandbox ended before it was ready: %s", st.why("Finished"))
		case err == nil && st.is("Ready"):
			if ip, err := a.ipOf(wait, st); err == nil {
				return ip, nil
			}
		}
		select {
		case <-wait.Done():
			if err := ctx.Err(); err != nil {
				return "", err
			}
			return "", fmt.Errorf("the sandbox was not ready within %s: %s", a.StartWait, cmp.Or(st.why("Ready"), "it says nothing of why"))
		case <-time.After(every):
		}
	}
}

// ipOf is a ready Sandbox's pod address: the first it reports, or the
// first its service's name stands for.
func (a *AgentSandbox) ipOf(ctx context.Context, st standing) (string, error) {
	if len(st.Status.PodIPs) > 0 {
		return st.Status.PodIPs[0], nil
	}
	if st.Status.ServiceFQDN == "" {
		return "", errors.New("the sandbox reports no address yet")
	}
	ips, err := net.DefaultResolver.LookupHost(ctx, st.Status.ServiceFQDN)
	if err != nil || len(ips) == 0 {
		return "", fmt.Errorf("the sandbox's name %s stands for nothing: %v", st.Status.ServiceFQDN, err)
	}
	return ips[0], nil
}

// remove deletes a Sandbox; its pod goes with it.
func (a *AgentSandbox) remove(ctx context.Context, id string) error {
	code, err := a.call(ctx, http.MethodDelete, a.sandboxes()+"/"+id, map[string]any{"propagationPolicy": "Background"}, nil)
	if code == http.StatusNotFound {
		return nil
	}
	return err
}

// box is the box of a ready sandbox at ip, whose workspace takes the
// token, or already took it.
func (a *AgentSandbox) box(ctx context.Context, id, ip, token string) (*desk.Box, error) {
	address := a.address
	if address == nil {
		address = podAddress
	}
	ws, err := claim(ctx, address(ip, a.Port), token, a.WorkDir)
	if err != nil {
		return nil, err
	}
	return &desk.Box{WS: ws, RT: &claude.Remote{In: ws, Scratch: a.WorkDir}, Address: ip, Timed: true, Run: id, Lost: ws.lost.Load, Held: map[string]string{"run": id, "token": token},
		Close: func(ctx context.Context) {
			if err := a.remove(ctx, id); err != nil {
				a.Log.Error("sandbox not deleted; the stray sweep or its shutdown time takes it", "sandbox", id, "error", err)
				return
			}
			a.Log.Info("sandbox shut", "sandbox", id)
		}}, nil
}

// Open makes the session's Sandbox and waits until it is ready, or takes
// a spare of the same kind that waits ready (GRF-1008). No call leaves the
// cluster.
func (a *AgentSandbox) Open(ctx context.Context, f desk.BoxFor) (*desk.Box, error) {
	k, err := a.shapeOf(ctx, f)
	if err != nil {
		return nil, err
	}
	if a.spareFor(f) {
		a.used(ctx, f.Template)
		if box := a.takeSpare(ctx, f, k); box != nil {
			return box, nil
		}
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	id, token := "graft-"+hex.EncodeToString(b[:8]), hex.EncodeToString(b)
	sandbox, err := a.build(k.tpl, id, k.template, k.image, f, a.clock()().Add(k.lives))
	if err != nil {
		return nil, err
	}
	sandbox["metadata"].(map[string]any)["annotations"].(map[string]any)[kindMark] = k.mark
	if code, err := a.call(ctx, http.MethodPost, a.sandboxes(), sandbox, nil); err != nil {
		return nil, lacks(code, fmt.Errorf("sandbox %s from %s: %w", id, k.template, err))
	}
	gone := func() {
		if err := a.remove(context.WithoutCancel(ctx), id); err != nil {
			a.Log.Error("sandbox not deleted; the stray sweep or its shutdown time takes it", "sandbox", id, "error", err)
		}
	}
	ip, err := a.await(ctx, id)
	if err != nil {
		gone()
		return nil, fmt.Errorf("sandbox %s: %w", id, err)
	}
	box, err := a.box(ctx, id, ip, token)
	if err != nil {
		gone()
		return nil, fmt.Errorf("sandbox %s: its workspace did not take Graft's claim: %w", id, err)
	}
	a.Log.Info("sandbox ready", "sandbox", id, "stage", f.Stage, "template", k.template, "agent", f.Template)
	return box, nil
}

// Rejoin answers the box of a Sandbox a stopping Graft left standing
// (GRF-1005), with the token its workspace already took.
func (a *AgentSandbox) Rejoin(ctx context.Context, f desk.BoxFor, held map[string]string) (*desk.Box, error) {
	id, token := held["run"], held["token"]
	if id == "" || token == "" {
		return nil, errors.New("no sandbox to rejoin")
	}
	ip, err := a.await(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("sandbox %s: %w", id, err)
	}
	box, err := a.box(ctx, id, ip, token)
	if err != nil {
		return nil, fmt.Errorf("sandbox %s: its workspace did not take Graft's claim again: %w", id, err)
	}
	a.Log.Info("sandbox rejoined", "sandbox", id, "stage", f.Stage)
	return box, nil
}

// lacks names a start the cluster refused as the estate's setup missing a
// piece (GRF-6010): the SandboxTemplate is not there, Graft's service
// account may not read it or make a Sandbox, or the cluster admits no
// Sandbox that asks what this one does.
func lacks(code int, err error) error {
	switch code {
	case http.StatusNotFound, http.StatusForbidden, http.StatusBadRequest, http.StatusUnprocessableEntity:
		return &desk.Unready{Lacks: desk.LacksSandbox, Err: err}
	}
	return err
}

// Standing lists the Sandboxes of this Graft's program that still stand
// (GRF-1004).
func (a *AgentSandbox) Standing(ctx context.Context) ([]desk.Standing, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name              string            `json:"name"`
				CreationTimestamp time.Time         `json:"creationTimestamp"`
				Annotations       map[string]string `json:"annotations"`
			} `json:"metadata"`
		} `json:"items"`
	}
	// A spare is held by no session and is no stray (GRF-1008).
	mine := "?labelSelector=" + url.QueryEscape(programLabel+"="+labelValue(a.Prog.Name)+","+spareLabel+"!=true")
	if _, err := a.call(ctx, http.MethodGet, a.sandboxes()+mine, nil, &list); err != nil {
		return nil, err
	}
	out := make([]desk.Standing, 0, len(list.Items))
	for _, s := range list.Items {
		// One taken as a spare stood before anyone asked for it.
		asked := s.Metadata.CreationTimestamp
		if t, err := time.Parse(time.RFC3339, s.Metadata.Annotations[startedMark]); err == nil && t.After(asked) {
			asked = t
		}
		out = append(out, desk.Standing{ID: s.Metadata.Name, Asked: asked})
	}
	return out, nil
}

// EndStray deletes a Sandbox no session holds.
func (a *AgentSandbox) EndStray(ctx context.Context, id, why string) error {
	if err := a.remove(ctx, id); err != nil {
		return err
	}
	a.Log.Info("sandbox shut", "sandbox", id, "why", why)
	return nil
}

// Usage is what each standing sandbox's pod uses now, summed over its
// containers, by the sandbox's id, as the cluster's metrics last sampled
// it. A cluster that serves no pod metrics, or does not let Graft read
// them, answers nothing: a peak is a view, and a sandbox runs the same
// without it.
func (a *AgentSandbox) Usage(ctx context.Context) (map[string]desk.Usage, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Containers []struct {
				Usage struct {
					CPU    string `json:"cpu"`
					Memory string `json:"memory"`
				} `json:"usage"`
			} `json:"containers"`
		} `json:"items"`
	}
	code, err := a.call(ctx, http.MethodGet, "/apis/metrics.k8s.io/v1beta1/namespaces/"+a.Namespace+"/pods"+a.mine(), nil, &list)
	if code == http.StatusNotFound || code == http.StatusForbidden || code == http.StatusServiceUnavailable {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pod metrics in %s: %w", a.Namespace, err)
	}
	out := map[string]desk.Usage{}
	for _, pod := range list.Items {
		id := pod.Metadata.Labels[sandboxLabel]
		if id == "" {
			continue
		}
		u := out[id]
		for _, c := range pod.Containers {
			if v, ok := program.Quantity(c.Usage.Memory); ok {
				u.MemoryBytes += int64(v)
			}
			if v, ok := program.Quantity(c.Usage.CPU); ok {
				u.CPUMillicores += int64(v*1000 + 0.5)
			}
		}
		out[id] = u
	}
	return out, nil
}

// CeilingKilled says whether the container a sandbox's agent runs in was
// killed for passing its memory ceiling: the cluster ends every process
// in it at once, and starts it again empty.
func (a *AgentSandbox) CeilingKilled(ctx context.Context, run string) (bool, error) {
	type ended struct {
		Terminated *struct {
			Reason string `json:"reason"`
		} `json:"terminated"`
	}
	var list struct {
		Items []struct {
			Status struct {
				ContainerStatuses []struct {
					Name      string `json:"name"`
					State     ended  `json:"state"`
					LastState ended  `json:"lastState"`
				} `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	sel := "?labelSelector=" + url.QueryEscape(sandboxLabel+"="+run)
	if _, err := a.call(ctx, http.MethodGet, "/api/v1/namespaces/"+a.Namespace+"/pods"+sel, nil, &list); err != nil {
		return false, fmt.Errorf("the pod of sandbox %s: %w", run, err)
	}
	for _, pod := range list.Items {
		for _, c := range pod.Status.ContainerStatuses {
			if c.Name != EngineContainer && c.Name != WorkspaceContainer {
				continue
			}
			for _, e := range []ended{c.State, c.LastState} {
				if e.Terminated != nil && e.Terminated.Reason == "OOMKilled" {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

// labelValue is s as a label's value: its letters, digits, dashes, dots,
// and underscores, at most 63, starting and ending on a letter or digit.
func labelValue(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := b.String()
	if len(out) > 63 {
		out = out[:63]
	}
	return strings.Trim(out, "-_.")
}
