package sandbox

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/program"
)

// The room Graft's sandboxes stand in: the nodes they may stand on, what
// each box keeps and uses there, the shapes kept warm, and whether the
// cluster adds a node. It is a view: a right the estate did not give is
// named in the room as unread, and a sandbox runs the same without it.

var _ desk.Rooms = (*AgentSandbox)(nil)

// pageOf is how many things one read of the cluster lists: a page of pods
// stays well under what one answer may hold.
const pageOf = "50"

// refused says the cluster does not serve a read, or does not let Graft
// make it.
func refused(code int) bool {
	return code == http.StatusForbidden || code == http.StatusNotFound || code == http.StatusServiceUnavailable
}

// pages reads a whole list of the cluster's, a page at a time.
func pages[T any](ctx context.Context, k Cluster, path string, q url.Values) ([]T, int, error) {
	q.Set("limit", pageOf)
	var out []T
	for {
		var page struct {
			Metadata struct {
				Continue string `json:"continue"`
			} `json:"metadata"`
			Items []T `json:"items"`
		}
		code, err := k.call(ctx, http.MethodGet, path+"?"+q.Encode(), nil, &page)
		if err != nil {
			return nil, code, err
		}
		out = append(out, page.Items...)
		if page.Metadata.Continue == "" {
			return out, code, nil
		}
		q.Set("continue", page.Metadata.Continue)
	}
}

// amounts are a cluster's quantities by name, as text or as a number.
type amounts map[string]any

func (a amounts) of(name string) (float64, bool) {
	v, ok := a[name]
	if !ok {
		return 0, false
	}
	return program.Quantity(fmt.Sprint(v))
}

// size is an amount of a node: cores, and bytes.
type size struct{ cpu, memory float64 }

func (s size) plus(o size) size { return size{s.cpu + o.cpu, s.memory + o.memory} }
func (s size) most(o size) size { return size{max(s.cpu, o.cpu), max(s.memory, o.memory)} }

func (a amounts) size() size {
	cpu, _ := a.of("cpu")
	memory, _ := a.of("memory")
	return size{cpu, memory}
}

type containerSpec struct {
	Name          string `json:"name"`
	RestartPolicy string `json:"restartPolicy"`
	Resources     struct {
		Requests amounts `json:"requests"`
		Limits   amounts `json:"limits"`
	} `json:"resources"`
}

// keeps is what a container asks for; the cluster takes a limit with no
// request beside it as the request.
func (c containerSpec) keeps() size {
	asks := amounts{}
	for _, name := range []string{"cpu", "memory"} {
		if v, ok := c.Resources.Requests[name]; ok {
			asks[name] = v
		} else if v, ok := c.Resources.Limits[name]; ok {
			asks[name] = v
		}
	}
	return asks.size()
}

type podSpec struct {
	NodeName       string            `json:"nodeName"`
	Containers     []containerSpec   `json:"containers"`
	InitContainers []containerSpec   `json:"initContainers"`
	Overhead       amounts           `json:"overhead"`
	NodeSelector   map[string]string `json:"nodeSelector"`
	Affinity       struct {
		NodeAffinity struct {
			Required struct {
				Terms []nodeTerm `json:"nodeSelectorTerms"`
			} `json:"requiredDuringSchedulingIgnoredDuringExecution"`
		} `json:"nodeAffinity"`
	} `json:"affinity"`
	Tolerations []toleration `json:"tolerations"`
}

// keeps is what the scheduler sets aside for the pod: its containers and
// the sidecars that run beside them, or what a container that runs before
// them needs where that is more, and the runtime's own overhead.
func (p podSpec) keeps() size {
	var beside, before, run size
	for _, c := range p.InitContainers {
		if c.RestartPolicy == "Always" {
			beside = beside.plus(c.keeps())
			before = before.most(beside)
			continue
		}
		before = before.most(beside.plus(c.keeps()))
	}
	for _, c := range p.Containers {
		run = run.plus(c.keeps())
	}
	return run.plus(beside).most(before).plus(p.Overhead.size())
}

// agent is the container the agent runs in.
func (p podSpec) agent() *containerSpec {
	for _, name := range []string{EngineContainer, WorkspaceContainer} {
		for i := range p.Containers {
			if p.Containers[i].Name == name {
				return &p.Containers[i]
			}
		}
	}
	return nil
}

type nodeTerm struct {
	Labels []nodeRule `json:"matchExpressions"`
	Fields []nodeRule `json:"matchFields"`
}

type nodeRule struct {
	Key      string   `json:"key"`
	Operator string   `json:"operator"`
	Values   []string `json:"values"`
}

func (r nodeRule) holds(value string, there bool) bool {
	switch r.Operator {
	case "In":
		return there && slices.Contains(r.Values, value)
	case "NotIn":
		return !there || !slices.Contains(r.Values, value)
	case "Exists":
		return there
	case "DoesNotExist":
		return !there
	case "Gt", "Lt":
		have, err := strconv.ParseInt(value, 10, 64)
		if !there || err != nil || len(r.Values) != 1 {
			return false
		}
		than, err := strconv.ParseInt(r.Values[0], 10, 64)
		return err == nil && ((r.Operator == "Gt" && have > than) || (r.Operator == "Lt" && have < than))
	}
	return false
}

type toleration struct {
	Key      string `json:"key"`
	Operator string `json:"operator"`
	Value    string `json:"value"`
	Effect   string `json:"effect"`
}

type taint struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Effect string `json:"effect"`
}

func (t toleration) takes(n taint) bool {
	if t.Effect != "" && t.Effect != n.Effect {
		return false
	}
	if t.Operator == "Exists" {
		return t.Key == "" || t.Key == n.Key
	}
	return t.Key == n.Key && t.Value == n.Value
}

// removedTaint is what the cluster's autoscaler puts on a node it is
// taking away.
const removedTaint = "ToBeDeletedByClusterAutoscaler"

type node struct {
	Metadata struct {
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`
	Spec struct {
		Unschedulable bool    `json:"unschedulable"`
		Taints        []taint `json:"taints"`
	} `json:"spec"`
	Status struct {
		Allocatable amounts `json:"allocatable"`
		Conditions  []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
		Addresses []struct {
			Type    string `json:"type"`
			Address string `json:"address"`
		} `json:"addresses"`
		Daemons struct {
			Kubelet struct {
				Port int `json:"Port"`
			} `json:"kubeletEndpoint"`
		} `json:"daemonEndpoints"`
	} `json:"status"`
}

// ready says a new box may stand on the node now.
func (n node) ready() bool {
	if n.Spec.Unschedulable || slices.ContainsFunc(n.Spec.Taints, func(t taint) bool { return t.Key == removedTaint }) {
		return false
	}
	for _, c := range n.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True"
		}
	}
	return false
}

// takes says the node is one a pod may stand on by its labels and the
// taints an estate sets. A taint the cluster itself sets says how the node
// does now, which ready answers.
func (n node) takes(p podSpec) bool {
	for k, v := range p.NodeSelector {
		if have, ok := n.Metadata.Labels[k]; !ok || have != v {
			return false
		}
	}
	terms := p.Affinity.NodeAffinity.Required.Terms
	if len(terms) > 0 && !slices.ContainsFunc(terms, n.meets) {
		return false
	}
	for _, t := range n.Spec.Taints {
		if (t.Effect != "NoSchedule" && t.Effect != "NoExecute") || strings.HasPrefix(t.Key, "node.kubernetes.io/") || t.Key == removedTaint {
			continue
		}
		if !slices.ContainsFunc(p.Tolerations, func(o toleration) bool { return o.takes(t) }) {
			return false
		}
	}
	return true
}

func (n node) meets(t nodeTerm) bool {
	if len(t.Labels)+len(t.Fields) == 0 {
		return false
	}
	for _, r := range t.Labels {
		v, there := n.Metadata.Labels[r.Key]
		if !r.holds(v, there) {
			return false
		}
	}
	for _, r := range t.Fields {
		if r.Key != "metadata.name" || !r.holds(n.Metadata.Name, true) {
			return false
		}
	}
	return true
}

type pod struct {
	Metadata struct {
		Name      string            `json:"name"`
		Namespace string            `json:"namespace"`
		Labels    map[string]string `json:"labels"`
		Owners    []struct {
			Kind string `json:"kind"`
		} `json:"ownerReferences"`
	} `json:"metadata"`
	Spec podSpec `json:"spec"`
}

// ofTheNode says every node runs a pod like it: a daemon's, or the node's
// own.
func (p pod) ofTheNode() bool {
	return len(p.Metadata.Owners) > 0 && (p.Metadata.Owners[0].Kind == "DaemonSet" || p.Metadata.Owners[0].Kind == "Node")
}

// running leaves out the pods that ended and keep nothing.
const running = "status.phase!=Succeeded,status.phase!=Failed"

// used is what the cluster's metrics last sampled a node or a container
// at.
type used struct {
	Metadata struct {
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`
	Usage      amounts `json:"usage"`
	Containers []struct {
		Name  string  `json:"name"`
		Usage amounts `json:"usage"`
	} `json:"containers"`
}

func some(v float64) *float64 { return &v }

// Room reads the room; live, it asks each node itself what is used.
func (a *AgentSandbox) Room(ctx context.Context, live bool) (*desk.Room, error) {
	all, err := a.list(ctx, a.mine())
	if err != nil {
		return nil, fmt.Errorf("the sandboxes in %s: %w", a.Namespace, err)
	}
	room := &desk.Room{Nodes: []desk.RoomNode{}, Boxes: []desk.RoomBox{}, Shapes: []desk.RoomShape{}}
	unread := func(part string) {
		if !slices.Contains(room.Unread, part) {
			room.Unread = append(room.Unread, part)
		}
	}
	program := programLabel + "=" + labelValue(a.Prog.Name)
	mine, code, err := pages[pod](ctx, a.Cluster, "/api/v1/namespaces/"+a.Namespace+"/pods", url.Values{"labelSelector": {program}, "fieldSelector": {running}})
	if err != nil && !refused(code) {
		return nil, fmt.Errorf("the sandboxes' pods in %s: %w", a.Namespace, err)
	}
	if err != nil {
		// Where each box stands is not known, so no node is told either.
		unread(desk.RoomNodes)
	}
	pods := map[string]pod{}
	for _, p := range mine {
		pods[p.Metadata.Labels[sandboxLabel]] = p
	}
	shapes := a.shapesNow(ctx, all)
	if room.Boxes, err = a.boxes(ctx, all, pods, shapes, unread); err != nil {
		return nil, err
	}
	room.Shapes = a.shapesOf(all, room.Boxes, shapes)
	if a.keepsSpares() {
		room.Spares = &desk.RoomSpares{Floor: a.Spares, Share: a.SpareShare}
	}
	if !slices.Contains(room.Unread, desk.RoomNodes) {
		at, err := a.nodes(ctx, room, unread)
		if err != nil {
			return nil, err
		}
		if live {
			a.direct(ctx, room, pods, at)
		}
	}
	scale, read, err := a.scale(ctx, room.Nodes)
	if err != nil {
		return nil, err
	}
	if !read {
		unread(desk.RoomScaled)
	}
	room.Scale = scale
	return room, nil
}

// boxes is each standing sandbox, with what its pod keeps and uses.
func (a *AgentSandbox) boxes(ctx context.Context, all []listed, pods map[string]pod, shapes []madeShape, unread func(string)) ([]desk.RoomBox, error) {
	uses, code, err := pages[used](ctx, a.Cluster, "/apis/metrics.k8s.io/v1beta1/namespaces/"+a.Namespace+"/pods", url.Values{"labelSelector": {programLabel + "=" + labelValue(a.Prog.Name)}})
	if err != nil {
		if !refused(code) {
			return nil, fmt.Errorf("pod metrics in %s: %w", a.Namespace, err)
		}
		unread(desk.RoomUse)
	}
	of := map[string]used{}
	for _, u := range uses {
		of[u.Metadata.Labels[sandboxLabel]] = u
	}
	out := []desk.RoomBox{}
	for _, s := range all {
		if s.is("Finished") {
			continue
		}
		notes := s.Metadata.Annotations
		b := desk.RoomBox{ID: s.Metadata.Name, Kind: desk.BoxOther, Since: s.Metadata.CreationTimestamp, Shape: notes[kindMark]}
		switch {
		case s.spare():
			b.Kind = desk.BoxSpare
		case notes["graft/stage"] == stageConversation:
			b.Kind = desk.BoxConversation
			b.Conversation = strings.TrimPrefix(notes["graft/request"], "conversation:")
			if t := s.at(startedMark); !t.IsZero() {
				b.Since = t
			}
			if b.Shape == "" {
				b.Shape = markOf(shapes, notes[agentMark])
			}
		}
		spec := s.Spec.PodTemplate.Spec
		if p, ok := pods[b.ID]; ok {
			spec, b.Node = p.Spec, p.Spec.NodeName
		}
		keeps := spec.keeps()
		b.KeepCPU, b.KeepMemory = keeps.cpu, keeps.memory
		agent := spec.agent()
		if agent != nil {
			if v, ok := agent.Resources.Limits.of("memory"); ok {
				b.AgentLimit = &v
			}
			if v, ok := agent.Resources.Limits.of("cpu"); ok {
				b.CPULimit = &v
			}
		}
		if u, ok := of[b.ID]; ok {
			var sum size
			for _, c := range u.Containers {
				is := c.Usage.size()
				sum = sum.plus(is)
				if agent != nil && c.Name == agent.Name {
					b.AgentMemory = some(is.memory)
				}
			}
			b.UsedCPU, b.UsedMemory = some(sum.cpu), some(sum.memory)
		}
		out = append(out, b)
	}
	return out, nil
}

// madeShape is one shape a pass over the spares found in use, with what a
// box of it keeps as its template says.
type madeShape struct {
	mark   string
	agents []string
	size   size
}

func markOf(shapes []madeShape, agent string) string {
	for _, s := range shapes {
		if slices.Contains(s.agents, agent) {
			return s.mark
		}
	}
	return ""
}

// foundShapes keeps the shapes a pass found in use, for the room.
func (a *AgentSandbox) foundShapes(wanted map[string]*keep) []madeShape {
	out := make([]madeShape, 0, len(wanted))
	for _, w := range wanted {
		s := madeShape{mark: w.mark, agents: slices.Sorted(slices.Values(w.agents))}
		sb, err := a.build(w.tpl, "shape", w.template, w.image, desk.BoxFor{Ceiling: w.ceiling}, time.Time{})
		if err == nil {
			var made listed
			if raw, err := json.Marshal(map[string]any{"spec": sb["spec"]}); err == nil && json.Unmarshal(raw, &made) == nil {
				s.size = made.Spec.PodTemplate.Spec.keeps()
			}
		}
		out = append(out, s)
	}
	slices.SortFunc(out, func(x, y madeShape) int {
		return cmp.Or(slices.Compare(x.agents, y.agents), cmp.Compare(x.mark, y.mark))
	})
	a.shapes.Store(&out)
	return out
}

// shapesNow are the shapes in use: those the last pass over the spares
// found, or, where no pass runs, a reading of its own.
func (a *AgentSandbox) shapesNow(ctx context.Context, all []listed) []madeShape {
	if s := a.shapes.Load(); s != nil && a.keepsSpares() {
		return *s
	}
	wanted, _ := a.inUse(ctx, all)
	return a.foundShapes(wanted)
}

// shapesOf is each shape in use as the room tells it. What one box keeps
// is what a standing one of it does, which the cluster may have added to.
func (a *AgentSandbox) shapesOf(all []listed, boxes []desk.RoomBox, shapes []madeShape) []desk.RoomShape {
	held := standingUses(all)
	out := []desk.RoomShape{}
	for _, s := range shapes {
		r := desk.RoomShape{Mark: s.mark, Agents: s.agents, CPU: s.size.cpu, Memory: s.size.memory}
		for _, agent := range s.agents {
			if u := held[agent]; u != nil {
				r.Held += u.held
			}
		}
		r.Want = a.want(r.Held)
		for _, b := range boxes {
			if b.Shape == s.mark && b.Node != "" {
				r.CPU, r.Memory = b.KeepCPU, b.KeepMemory
			}
		}
		out = append(out, r)
	}
	return out
}

// nodes adds the nodes a sandbox of the program may stand on, and any that
// holds one, with what everything on each keeps and uses. It
// answers where each may be asked itself.
func (a *AgentSandbox) nodes(ctx context.Context, room *desk.Room, unread func(string)) (map[string]string, error) {
	all, code, err := pages[node](ctx, a.Cluster, "/api/v1/nodes", url.Values{})
	if err != nil {
		if refused(code) {
			unread(desk.RoomNodes)
			return nil, nil
		}
		return nil, fmt.Errorf("the cluster's nodes: %w", err)
	}
	uses, code, err := pages[used](ctx, a.Cluster, "/apis/metrics.k8s.io/v1beta1/nodes", url.Values{})
	if err != nil {
		if !refused(code) {
			return nil, fmt.Errorf("the nodes' metrics: %w", err)
		}
		unread(desk.RoomUse)
	}
	use := map[string]used{}
	for _, u := range uses {
		use[u.Metadata.Name] = u
	}
	specs := a.podSpecs(ctx)
	at := map[string]string{}
	for _, n := range all {
		name := n.Metadata.Name
		holds := slices.ContainsFunc(room.Boxes, func(b desk.RoomBox) bool { return b.Node == name })
		if !holds && !slices.ContainsFunc(specs, n.takes) {
			continue
		}
		has := n.Status.Allocatable.size()
		r := desk.RoomNode{Name: name, Ready: n.ready(), CPU: has.cpu, Memory: has.memory}
		if u, ok := use[name]; ok {
			is := u.Usage.size()
			r.UsedCPU, r.UsedMemory = some(is.cpu), some(is.memory)
		}
		on, code, err := pages[pod](ctx, a.Cluster, "/api/v1/pods", url.Values{"fieldSelector": {"spec.nodeName=" + name + "," + running}})
		switch {
		case err != nil && !refused(code):
			return nil, fmt.Errorf("the pods on %s: %w", name, err)
		case err != nil:
			unread(desk.RoomOthers)
		default:
			var every, apps size
			for _, p := range on {
				id := p.Metadata.Labels[sandboxLabel]
				if p.Metadata.Namespace == a.Namespace && id != "" && slices.ContainsFunc(room.Boxes, func(b desk.RoomBox) bool { return b.ID == id }) {
					continue
				}
				if p.ofTheNode() {
					every = every.plus(p.Spec.keeps())
				} else {
					apps = apps.plus(p.Spec.keeps())
				}
			}
			other := every.plus(apps)
			r.OtherCPU, r.OtherMemory = some(other.cpu), some(other.memory)
			r.Shared = apps.cpu > every.cpu || apps.memory > every.memory
		}
		at[name] = n.address()
		room.Nodes = append(room.Nodes, r)
	}
	slices.SortFunc(room.Nodes, func(x, y desk.RoomNode) int { return cmp.Compare(x.Name, y.Name) })
	return at, nil
}

// podSpecs is the pod of each SandboxTemplate a session of the program may
// start from; one that is not there gives no node.
func (a *AgentSandbox) podSpecs(ctx context.Context) []podSpec {
	names := []string{a.Template}
	for _, t := range a.Prog.Agents {
		if n := t.SandboxTemplate(a.Template); !t.Live() && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	var out []podSpec
	for _, n := range names {
		var tpl listed
		if _, err := a.call(ctx, http.MethodGet, "/apis/extensions.agents.x-k8s.io/v1beta1/namespaces/"+a.Namespace+"/sandboxtemplates/"+n, nil, &tpl); err != nil {
			a.Log.Debug("a sandbox template's nodes not read", "template", n, "error", err)
			continue
		}
		out = append(out, tpl.Spec.PodTemplate.Spec)
	}
	return out
}

// autoscaled is what the cluster's autoscaler keeps of itself.
type autoscaled struct {
	Time   string `yaml:"time"`
	Status string `yaml:"autoscalerStatus"`
	Groups []struct {
		Name   string `yaml:"name"`
		Health struct {
			Min    int `yaml:"minSize"`
			Max    int `yaml:"maxSize"`
			Target int `yaml:"cloudProviderTarget"`
			Counts struct {
				Registered struct {
					Ready int `yaml:"ready"`
				} `yaml:"registered"`
			} `yaml:"nodeCounts"`
		} `yaml:"health"`
		Up struct {
			Status string `yaml:"status"`
			Since  string `yaml:"lastTransitionTime"`
		} `yaml:"scaleUp"`
	} `yaml:"nodeGroups"`
}

// scaleOld is how old the autoscaler's word may be: it writes every few
// seconds while it runs.
const scaleOld = 10 * time.Minute

// scale is what the cluster's autoscaler does about the nodes: nil where
// none runs, and false where what it does cannot be told.
func (a *AgentSandbox) scale(ctx context.Context, nodes []desk.RoomNode) (*desk.RoomScale, bool, error) {
	var kept struct {
		Data map[string]string `json:"data"`
	}
	code, err := a.call(ctx, http.MethodGet, "/api/v1/namespaces/kube-system/configmaps/cluster-autoscaler-status", nil, &kept)
	switch {
	case code == http.StatusNotFound:
		return nil, true, nil
	case refused(code):
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("the autoscaler's status: %w", err)
	}
	var said autoscaled
	if err := yaml.Unmarshal([]byte(kept.Data["status"]), &said); err != nil {
		a.Log.Debug("the autoscaler's status is of a form Graft does not read", "error", err)
		return nil, false, nil
	}
	// It writes the time as Go prints one.
	wrote, err := time.Parse("2006-01-02 15:04:05.999999999 -0700 MST", said.Time)
	if err != nil || a.clock()().Sub(wrote) > scaleOld {
		return nil, false, nil
	}
	var out *desk.RoomScale
	rank := []string{desk.ScaleSteady, desk.ScaleRemoving, desk.ScaleAdding, desk.ScaleRefused}
	for _, g := range said.Groups {
		here := 0
		for _, n := range nodes {
			if g.Name != "" && strings.HasPrefix(n.Name, g.Name) {
				here++
			}
		}
		if here == 0 {
			continue
		}
		state, since := desk.ScaleSteady, ""
		switch {
		case g.Up.Status == "Backoff":
			state, since = desk.ScaleRefused, g.Up.Since
		case g.Up.Status == "InProgress" || g.Health.Target > max(here, g.Health.Counts.Registered.Ready):
			state, since = desk.ScaleAdding, g.Up.Since
		case g.Health.Target < g.Health.Counts.Registered.Ready:
			state = desk.ScaleRemoving
		}
		if out == nil {
			out = &desk.RoomScale{State: desk.ScaleSteady}
		}
		out.Min, out.Max, out.Target = out.Min+g.Health.Min, out.Max+g.Health.Max, out.Target+g.Health.Target
		if slices.Index(rank, state) > slices.Index(rank, out.State) {
			out.State, out.Since = state, nil
			if t, err := time.Parse(time.RFC3339Nano, since); err == nil && !t.IsZero() {
				out.Since = &t
			}
		}
	}
	return out, out != nil, nil
}
