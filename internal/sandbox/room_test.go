package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
)

// onNode is the node a list of pods is asked for.
func onNode(r *http.Request) string {
	node, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Query().Get("fieldSelector"), "spec.nodeName="), ",")
	if strings.HasPrefix(r.URL.Query().Get("fieldSelector"), "spec.nodeName=") {
		return " on " + node
	}
	return ""
}

// boxPod is the pod of a sandbox on a node: an engine and a workspace, a
// sidecar that starts first, and a runtime of its own.
func boxPod(id, node string) string {
	return fmt.Sprintf(`{"metadata":{"name":%[1]q,"namespace":"graft-sandboxes","labels":{"graft.sandbox.users.io/sandbox":%[1]q},"ownerReferences":[{"kind":"Sandbox"}]},
	  "spec":{"nodeName":%[2]q,"overhead":{"cpu":"250m","memory":"600Mi"},
	    "initContainers":[{"name":"route","restartPolicy":"Always","resources":{"requests":{"cpu":"50m","memory":"64Mi"}}},{"name":"setup","resources":{"requests":{"cpu":"200m"}}}],
	    "containers":[{"name":"engine","resources":{"requests":{"cpu":"1","memory":"3Gi"},"limits":{"cpu":"2","memory":"7Gi"}}},{"name":"workspace","resources":{"limits":{"cpu":"200m","memory":"392Mi"}}}]}}`, id, node)
}

const autoscaler = `time: 2026-01-02 03:04:00.358037916 +0000 UTC
autoscalerStatus: Running
nodeGroups:
- name: pool-a-vmss
  health:
    status: Healthy
    nodeCounts: {registered: {total: 2, ready: 2}}
    cloudProviderTarget: %d
    minSize: 1
    maxSize: 3
  scaleUp: {status: %s, lastTransitionTime: "2026-01-02T03:01:00.5Z"}
- name: pool-other-vmss
  health: {cloudProviderTarget: 9, minSize: 9, maxSize: 9}
  scaleUp: {status: Backoff}
`

func autoscalerSays(target int, up string) string {
	b, _ := json.Marshal(map[string]any{"data": map[string]string{"status": fmt.Sprintf(autoscaler, target, up)}})
	return string(b)
}

// What a box keeps, and what others keep, decide what the page says still
// fits: a sum the scheduler would not make sends an admin to buy nodes
// they do not need.
func TestTheRoomSaysWhatEachBoxKeepsAndWhichNodesASandboxMayStandOn(t *testing.T) {
	a, e := newEstate(t)
	ctx := context.Background()
	a.Spares, a.SpareShare = 1, 25
	for _, tpl := range e.templates {
		spec := at(tpl, "spec", "podTemplate", "spec").(map[string]any)
		spec["nodeSelector"] = map[string]any{"workload": "sandbox"}
		spec["tolerations"] = []any{map[string]any{"key": "dedicated", "value": "sandbox", "effect": "NoSchedule"}}
	}
	box, err := a.Open(ctx, conversation(t, a, "brief-writer", "cnv-1"))
	if err != nil {
		t.Fatal(err)
	}
	a.KeepSpares(ctx)
	warm := slices.Collect(func(yield func(string) bool) {
		for id := range e.spareNames() {
			if !yield(id) {
				return
			}
		}
	})
	if len(warm) != 1 {
		t.Fatalf("warm %v", warm)
	}
	node := func(name, labels, more string) string {
		return fmt.Sprintf(`{"metadata":{"name":%q,"labels":{%s}},"spec":{%s},"status":{"allocatable":{"cpu":"3860m","memory":"27135144Ki"},"conditions":[{"type":"Ready","status":"True"}]}}`, name, labels, more)
	}
	const pool, mine = `"workload":"sandbox"`, `"taints":[{"key":"dedicated","value":"sandbox","effect":"NoSchedule"}]`
	const pods, metrics = "/api/v1/namespaces/graft-sandboxes/pods", "/apis/metrics.k8s.io/v1beta1/"
	e.serves = map[string]string{
		pods: `{"items":[` + boxPod(box.Run, "pool-a-vmss01") + `]}`,
		"/api/v1/nodes": `{"items":[` + strings.Join([]string{node("pool-a-vmss02", pool, mine), node("pool-a-vmss01", pool, mine),
			node("web-1", `"workload":"web"`, ""), node("pool-gpu-1", pool, `"taints":[{"key":"gpu","effect":"NoSchedule"}]`),
			node("pool-a-vmss03", pool, `"unschedulable":true,"taints":[{"key":"dedicated","value":"sandbox","effect":"NoSchedule"},{"key":"node.kubernetes.io/unschedulable","effect":"NoSchedule"}]`)}, ",") + `]}`,
		metrics + "nodes": `{"items":[{"metadata":{"name":"pool-a-vmss01"},"usage":{"cpu":"1300m","memory":"6Gi"}}]}`,
		metrics + "namespaces/graft-sandboxes/pods": `{"items":[{"metadata":{"labels":{"graft.sandbox.users.io/sandbox":"` + box.Run + `"}},"containers":[{"name":"engine","usage":{"cpu":"800m","memory":"2Gi"}},{"name":"workspace","usage":{"cpu":"100m","memory":"1Gi"}}]}]}`,
		"/api/v1/pods on pool-a-vmss01": `{"items":[` + boxPod(box.Run, "pool-a-vmss01") + `,
		  {"metadata":{"name":"proxy","namespace":"kube-system","ownerReferences":[{"kind":"DaemonSet"}]},"spec":{"containers":[{"resources":{"requests":{"cpu":"810m","memory":"1Gi"}}}]}}]}`,
		"/api/v1/pods on pool-a-vmss02":                                       `{"items":[{"metadata":{"name":"web","namespace":"shop","ownerReferences":[{"kind":"ReplicaSet"}]},"spec":{"containers":[{"resources":{"requests":{"cpu":2}}}]}}]}`,
		"/api/v1/pods on pool-a-vmss03":                                       `{"items":[]}`,
		"/api/v1/namespaces/kube-system/configmaps/cluster-autoscaler-status": autoscalerSays(3, "InProgress"),
	}
	room, err := a.Room(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(room.Unread) != 0 {
		t.Fatalf("unread %v", room.Unread)
	}
	var names []string
	for _, n := range room.Nodes {
		names = append(names, fmt.Sprintf("%s %t %.2f %t", n.Name, n.Ready, *n.OtherCPU, n.Shared))
	}
	if want := []string{"pool-a-vmss01 true 0.81 false", "pool-a-vmss02 true 2.00 true", "pool-a-vmss03 false 0.00 false"}; !slices.Equal(names, want) {
		t.Fatalf("nodes %q", names)
	}
	// 1 + 0.2 (a limit with no request) + the sidecar's 0.05 + the runtime's 0.25.
	i := slices.IndexFunc(room.Boxes, func(b desk.RoomBox) bool { return b.Kind == desk.BoxConversation })
	c := room.Boxes[i]
	if len(room.Boxes) != 2 || c.Conversation != "cnv-1" || c.Node != "pool-a-vmss01" || fmt.Sprintf("%.2f", c.KeepCPU) != "1.50" || c.KeepMemory != (3<<10+392+64+600)<<20 ||
		*c.UsedMemory != 3<<30 || *c.AgentMemory != 2<<30 || *c.AgentLimit != 7<<30 || *c.CPULimit != 2 {
		t.Fatalf("the conversation's box %+v", c)
	}
	if w := room.Boxes[1-i]; w.Kind != desk.BoxSpare || w.ID != warm[0] || w.Node != "" || w.Shape != c.Shape || w.Shape == "" {
		t.Fatalf("the warm box %+v beside %+v", w, c)
	}
	if len(room.Shapes) != 1 || room.Shapes[0].Held != 1 || room.Shapes[0].Want != 1 || room.Shapes[0].CPU != c.KeepCPU || !slices.Equal(room.Shapes[0].Agents, []string{"brief-writer"}) {
		t.Fatalf("shapes %+v", room.Shapes)
	}
	if s := room.Scale; s == nil || s.Min != 1 || s.Max != 3 || s.Target != 3 || s.State != desk.ScaleAdding || s.Since == nil {
		t.Fatalf("scale %+v", s)
	}
	for says, want := range map[string]string{autoscalerSays(2, "NoActivity"): desk.ScaleSteady, autoscalerSays(1, "NoActivity"): desk.ScaleRemoving, autoscalerSays(2, "Backoff"): desk.ScaleRefused} {
		e.serves["/api/v1/namespaces/kube-system/configmaps/cluster-autoscaler-status"] = says
		if room, err := a.Room(ctx, false); err != nil || room.Scale == nil || room.Scale.State != want {
			t.Fatalf("scale %+v %v, want %s", room.Scale, err, want)
		}
	}
	// While someone looks, a node's own word stands over the meter's, and a
	// node that does not answer keeps the meter's.
	kubelet := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/stats/summary" || r.Header.Get("Authorization") != "Bearer cluster-token" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		reads := func(name string, nano, set int) string {
			return fmt.Sprintf(`{"name":%q,"cpu":{"usageNanoCores":%d},"memory":{"workingSetBytes":%d}}`, name, nano, set)
		}
		fmt.Fprintf(w, `{"node":%s,"pods":[{"podRef":{"name":%[2]q,"namespace":"shop"},"containers":[%[3]s]},{"podRef":{"name":%[2]q,"namespace":"graft-sandboxes"},"containers":[%[4]s,%[5]s]}]}`,
			reads("", 2_000_000_000, 8<<30), box.Run, reads("engine", 9_000_000_000, 9<<30), reads("engine", 1_500_000_000, 5<<30), reads("workspace", 250_000_000, 1<<30))
	}))
	defer kubelet.Close()
	uses := func(room *desk.Room, at map[string]string) string {
		pods := map[string]pod{}
		var p pod
		if err := json.Unmarshal([]byte(boxPod(box.Run, "pool-a-vmss01")), &p); err != nil {
			t.Fatal(err)
		}
		pods[box.Run] = p
		a.direct(ctx, room, pods, at)
		c := room.Boxes[i]
		return fmt.Sprintf("%.2f %d %.2f %d %d", *room.Nodes[0].UsedCPU, int(*room.Nodes[0].UsedMemory)>>30, *c.UsedCPU, int(*c.UsedMemory)>>30, int(*c.AgentMemory)>>30)
	}
	if got := uses(room, map[string]string{"pool-a-vmss01": "http://127.0.0.1:1"}); got != "1.30 6 0.90 3 2" {
		t.Fatalf("a node that does not answer: %s", got)
	}
	a.directAfter.Store(0)
	if got := uses(room, map[string]string{"pool-a-vmss01": kubelet.URL}); got != "2.00 8 1.75 6 5" {
		t.Fatalf("a node's own word: %s", got)
	}
	// An estate that gives Graft none of the rights still hears of its boxes.
	e.serves = map[string]string{"/none": "{}"}
	room, err = a.Room(ctx, false)
	if err != nil || len(room.Boxes) != 2 || len(room.Nodes) != 0 || !slices.Equal(room.Unread, []string{desk.RoomNodes, desk.RoomUse, desk.RoomScaled}) {
		t.Fatalf("with no rights: %+v %v", room, err)
	}
}

// A node's heartbeat must not read every node again each second, a box a
// conversation took must tell though its pod stands as it did, and a watch
// the estate does not allow must end, or it asks the cluster again each
// second for as long as the page is open.
func TestTheRoomMovesAsTheClusterSaysAndARefusedWatchIsLeftOut(t *testing.T) {
	node := func(ready, beat string) roomThing {
		var s roomThing
		if err := json.Unmarshal([]byte(`{"metadata":{"name":"pool-a","annotations":{"other/beat":"`+beat+`"}},"status":{"conditions":[{"type":"Ready","status":"`+ready+`","lastHeartbeatTime":"`+beat+`"}]}}`), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	seen := told{}
	var moved []bool
	for _, s := range []roomThing{node("True", "1"), node("True", "2"), node("False", "3")} {
		moved = append(moved, seen.moves("MODIFIED", s))
	}
	if moved = append(moved, seen.moves("DELETED", node("False", "3")), seen.moves("ADDED", node("False", "4"))); !slices.Equal(moved, []bool{true, false, true, true, true}) {
		t.Fatalf("what moves the room: %v", moved)
	}
	a, e := newEstate(t)
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	e.serves = map[string]string{a.sandboxes(): `{"type":"ADDED","object":{"metadata":{"name":"box"}}}{"type":"MODIFIED","object":{"metadata":{"name":"box","annotations":{"graft/request":"conversation:c1"}}}}`}
	changes := make(chan struct{}, 8)
	watch, end := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { a.RoomMoves(watch, func() { changes <- struct{}{} }); close(done) }()
	for range 2 {
		select {
		case <-changes:
		case <-ctx.Done():
			t.Fatal("a change was not told")
		}
	}
	end()
	<-done
	e.mu.Lock()
	e.serves = map[string]string{"/none": "{}"}
	e.mu.Unlock()
	a.RoomMoves(ctx, func() { t.Error("a refused watch told of a change") })
	if ctx.Err() != nil {
		t.Fatal("a refused watch went on")
	}
}
