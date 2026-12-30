package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
)

// The room while someone looks at it: what is used is asked of each node
// itself, whose answer is seconds old where the cluster's meter's may be a
// minute, and the cluster says when a node or a box moves. Both rest on
// rights the estate may leave out; without them the room is told as the
// meter has it, on the clock alone.

const (
	// directWait is how long one node may take to answer, and directRests
	// how long none is asked again after none did: a path the estate keeps
	// closed must not slow each telling.
	directWait  = 3 * time.Second
	directRests = time.Minute
	// watchLasts is how long one watch stays open before it opens again.
	watchLasts = 5 * time.Minute
)

// stat is one of a node's own readings, of itself or of a container.
type stat struct {
	Name string `json:"name"`
	CPU  struct {
		Nano *float64 `json:"usageNanoCores"`
	} `json:"cpu"`
	Memory struct {
		Set *float64 `json:"workingSetBytes"`
	} `json:"memory"`
}

func (s stat) size() (size, bool) {
	if s.CPU.Nano == nil || s.Memory.Set == nil {
		return size{}, false
	}
	return size{*s.CPU.Nano / 1e9, *s.Memory.Set}, true
}

// summary is what a node says of itself and its pods.
type summary struct {
	Node stat `json:"node"`
	Pods []struct {
		Ref struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"podRef"`
		Containers []stat `json:"containers"`
	} `json:"pods"`
}

// address is where a node answers for itself; empty where it does not say.
func (n node) address() string {
	port := n.Status.Daemons.Kubelet.Port
	for _, a := range n.Status.Addresses {
		if a.Type == "InternalIP" && port != 0 {
			host := a.Address
			if strings.Contains(host, ":") {
				host = "[" + host + "]"
			}
			return "https://" + host + ":" + strconv.Itoa(port)
		}
	}
	return ""
}

// direct puts what each node says of itself and its boxes over what the
// meter said. A node that does not answer keeps the meter's.
func (a *AgentSandbox) direct(ctx context.Context, room *desk.Room, pods map[string]pod, at map[string]string) {
	if a.clock()().UnixNano() < a.directAfter.Load() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, directWait)
	defer cancel()
	said := make([]*summary, len(room.Nodes))
	var asks sync.WaitGroup
	for i, n := range room.Nodes {
		if at[n.Name] == "" {
			continue
		}
		asks.Add(1)
		go func() {
			defer asks.Done()
			var s summary
			on := Cluster{API: at[n.Name], Token: a.Token, HTTP: a.HTTP}
			if _, err := on.call(ctx, http.MethodGet, "/stats/summary?only_cpu_and_memory=true", nil, &s); err != nil {
				a.Log.Debug("a node did not say what is used on it; the cluster's meter does", "node", n.Name, "error", err)
				return
			}
			said[i] = &s
		}()
	}
	asks.Wait()
	answered := false
	for i, s := range said {
		if s == nil {
			continue
		}
		answered = true
		n := &room.Nodes[i]
		if is, ok := s.Node.size(); ok {
			n.UsedCPU, n.UsedMemory = some(is.cpu), some(is.memory)
		}
		uses := map[string][]stat{}
		for _, p := range s.Pods {
			if p.Ref.Namespace == a.Namespace {
				uses[p.Ref.Name] = p.Containers
			}
		}
		for j := range room.Boxes {
			if b := &room.Boxes[j]; b.Node == n.Name {
				boxUses(b, pods[b.ID], uses[pods[b.ID].Metadata.Name])
			}
		}
	}
	if !answered && len(room.Nodes) > 0 {
		a.directAfter.Store(a.clock()().Add(directRests).UnixNano())
		a.directSaid.Do(func() {
			a.Log.Info("no node says what is used on it, so the room has only the cluster's meter; the runbook names the right and the path this needs")
		})
	}
}

// boxUses puts what a box's containers use on it, once the node has a
// reading of each: a part of a box is never told as the whole.
func boxUses(b *desk.RoomBox, p pod, containers []stat) {
	var sum size
	var agent *float64
	spec := p.Spec.agent()
	for _, c := range containers {
		is, ok := c.size()
		if !ok {
			return
		}
		sum = sum.plus(is)
		if spec != nil && c.Name == spec.Name {
			agent = some(is.memory)
		}
	}
	if len(containers) == 0 {
		return
	}
	b.UsedCPU, b.UsedMemory, b.AgentMemory = some(sum.cpu), some(sum.memory), agent
}

// roomThing is what the room is read from in a node, a sandbox, or its pod.
// A heartbeat, and what other programs note on it, are no part of it.
type roomThing struct {
	Metadata struct {
		Name    string            `json:"name"`
		Labels  map[string]string `json:"labels"`
		Notes   map[string]string `json:"annotations"`
		Deleted string            `json:"deletionTimestamp"`
	} `json:"metadata"`
	Spec struct {
		NodeName      string  `json:"nodeName"`
		Unschedulable bool    `json:"unschedulable"`
		Taints        []taint `json:"taints"`
	} `json:"spec"`
	Status struct {
		Phase       string  `json:"phase"`
		Allocatable amounts `json:"allocatable"`
		Conditions  []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
	} `json:"status"`
}

// told keeps how each thing of one kind stood when the cluster last said it.
type told map[string]string

// moves takes in one word of the cluster's and says whether it changes the
// room. A watch that opens again says everything once more, which moves
// nothing that stands as it did.
func (t told) moves(kind string, s roomThing) bool {
	if kind == "DELETED" {
		delete(t, s.Metadata.Name)
		return true
	}
	maps.DeleteFunc(s.Metadata.Notes, func(k, _ string) bool { return !strings.HasPrefix(k, "graft/") })
	raw, err := json.Marshal(s)
	if err != nil || t[s.Metadata.Name] == string(raw) {
		return err != nil
	}
	t[s.Metadata.Name] = string(raw)
	return true
}

// RoomMoves calls moved each time the cluster says a node, a sandbox of the
// program's, or its pod came, went, or stands otherwise, until ctx ends. A
// watch the estate does not allow is left out.
func (a *AgentSandbox) RoomMoves(ctx context.Context, moved func()) {
	var watches sync.WaitGroup
	mine := func() url.Values { return url.Values{"labelSelector": {programLabel + "=" + labelValue(a.Prog.Name)}} }
	for path, q := range map[string]url.Values{
		"/api/v1/nodes": {},
		"/api/v1/namespaces/" + a.Namespace + "/pods": mine(),
		a.sandboxes(): mine(),
	} {
		watches.Add(1)
		go func() {
			defer watches.Done()
			seen := told{}
			for ctx.Err() == nil {
				code, err := a.watch(ctx, path, q, func(kind string, s roomThing) {
					if seen.moves(kind, s) {
						moved()
					}
				})
				if refused(code) {
					a.Log.Debug("the cluster does not say when these change; the room is told on the clock", "path", path, "error", err)
					return
				}
				select {
				case <-ctx.Done():
				case <-time.After(time.Second):
				}
			}
		}()
	}
	watches.Wait()
}

// watch holds one watch open until it ends, and calls each on every change.
func (k Cluster) watch(ctx context.Context, path string, q url.Values, each func(kind string, s roomThing)) (int, error) {
	q.Set("watch", "true")
	q.Set("timeoutSeconds", strconv.Itoa(int(watchLasts/time.Second)))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.API+path+"?"+q.Encode(), nil)
	if err != nil {
		return 0, err
	}
	tok, err := k.Token()
	if err != nil {
		return 0, fmt.Errorf("the cluster token: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	// The cluster ends a watch itself, long after any other answer is due.
	res, err := (&http.Client{Transport: k.HTTP.Transport}).Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 400))
		return res.StatusCode, fmt.Errorf("watch %s: %d: %s", path, res.StatusCode, strings.TrimSpace(string(raw)))
	}
	for in := json.NewDecoder(res.Body); ; {
		var change struct {
			Type   string    `json:"type"`
			Object roomThing `json:"object"`
		}
		if err := in.Decode(&change); err != nil {
			return res.StatusCode, err
		}
		if change.Type == "ERROR" {
			return res.StatusCode, nil
		}
		each(change.Type, change.Object)
	}
}
