// Package sandbox holds the adapters for the services an estate brings
// its sandboxes from (ORC-0060). The desk asks one port, desk.Sandboxes,
// for a box: a sandbox of its own for each agent session, holding the
// agent runtime's engine and a workspace, which Graft reaches over the
// cluster network with a token made for that box alone and drives the
// agent through. Each adapter is one service; the desk names none.
//
//   - AgentSandbox makes a Sandbox for each session through the cluster's
//     agent sandbox interface, from a SandboxTemplate the estate owns
//     (GRF-1007), and deletes it when the session ends.
//   - Kubernetes makes a pod for each session from a manifest the estate
//     owns, and deletes it when the session ends, for a cluster with no
//     agent sandbox interface.
//
// Either way Graft starts the sandbox itself, no session reads what
// another left, and nothing an agent wrote runs beside Graft's
// credentials.
package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/workspace"
)

// WorkspaceContainer is the container of the pod manifest that runs
// `graft workspace`. It is given the pod's token.
const WorkspaceContainer = "workspace"

// EngineContainer is the container the agent runtime runs in. A template
// that names an image starts it from that image.
const EngineContainer = "engine"

// The settings a sandbox's workspace reads from its environment.
const (
	TokenEnv  = "GRAFT_WORKSPACE_TOKEN"
	ListenEnv = "GRAFT_WORKSPACE_LISTEN"
)

// Kubernetes opens one pod per agent session.
type Kubernetes struct {
	// Cluster is where the pods are made.
	Cluster
	// Pod is the manifest every sandbox starts from.
	Pod map[string]any
	// Port is the workspace's port in the pod.
	Port int
	// StartWait is how long a pod may take to be ready.
	StartWait time.Duration
	// WorkDir is the work directory inside the pod.
	WorkDir string
	// HandleURL is how a sandbox reaches Graft's handle port: the gate its
	// engine calls the model through, and its agent calls tools through.
	HandleURL string
	Log       *slog.Logger
	// address is how the workspace of a ready pod is reached; tests set it.
	address func(podIP string, port int) string
}

// InCluster returns a provider that makes pods in namespace from the
// manifest at podFile, as the pod Graft itself runs in.
func InCluster(namespace, podFile, workDir, handleURL string, port int, startWait time.Duration, log *slog.Logger) (*Kubernetes, error) {
	raw, err := os.ReadFile(podFile)
	if err != nil {
		return nil, fmt.Errorf("sandbox pod file: %w", err)
	}
	pod, err := ParsePod(raw)
	if err != nil {
		return nil, fmt.Errorf("sandbox pod file %s: %w", podFile, err)
	}
	c, err := ThisCluster(namespace)
	if err != nil {
		return nil, err
	}
	return &Kubernetes{Cluster: c, Pod: pod, Port: port, StartWait: startWait, WorkDir: workDir, HandleURL: handleURL, Log: log}, nil
}

// ParsePod reads a Pod manifest and checks it has what a sandbox needs: a
// container named workspace, and nothing a sandbox must not hold. No
// secret of any kind is mounted in a sandbox (GRF-2009): no secret in an
// environment variable or a volume, no projected service account token,
// no secrets-store volume, and no model or cloud credential written into
// the manifest itself.
func ParsePod(raw []byte) (map[string]any, error) {
	var pod map[string]any
	if err := yaml.Unmarshal(raw, &pod); err != nil {
		return nil, err
	}
	if pod["kind"] != "Pod" {
		return nil, fmt.Errorf("kind is %v, want Pod", pod["kind"])
	}
	if _, err := container(pod, WorkspaceContainer); err != nil {
		return nil, err
	}
	if err := noSecrets(pod); err != nil {
		return nil, fmt.Errorf("a sandbox holds no credential (GRF-2009): %w", err)
	}
	return pod, nil
}

// credentialEnv are variables that would hand a sandbox a credential.
var credentialEnv = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "OPENAI_API_KEY", "AZURE_CLIENT_SECRET", "AZURE_FEDERATED_TOKEN_FILE",
	"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "GOOGLE_APPLICATION_CREDENTIALS", "GITHUB_TOKEN", "GH_TOKEN", "GITLAB_TOKEN"}

func noSecrets(pod map[string]any) error {
	spec, _ := pod["spec"].(map[string]any)
	if v, ok := spec["automountServiceAccountToken"]; !ok || v != false {
		return errors.New("set automountServiceAccountToken: false")
	}
	volumes, _ := spec["volumes"].([]any)
	for _, raw := range volumes {
		v, _ := raw.(map[string]any)
		switch {
		case v["secret"] != nil:
			return fmt.Errorf("volume %v mounts a secret", v["name"])
		case v["csi"] != nil:
			return fmt.Errorf("volume %v is a CSI volume, such as a secrets store", v["name"])
		case v["projected"] != nil:
			sources, _ := v["projected"].(map[string]any)["sources"].([]any)
			for _, s := range sources {
				if m, _ := s.(map[string]any); m["secret"] != nil || m["serviceAccountToken"] != nil {
					return fmt.Errorf("volume %v projects a secret or a service account token", v["name"])
				}
			}
		}
	}
	for _, list := range []string{"containers", "initContainers"} {
		items, _ := spec[list].([]any)
		for _, raw := range items {
			c, _ := raw.(map[string]any)
			envFrom, _ := c["envFrom"].([]any)
			for _, e := range envFrom {
				if m, _ := e.(map[string]any); m["secretRef"] != nil {
					return fmt.Errorf("container %v takes its environment from a secret", c["name"])
				}
			}
			env, _ := c["env"].([]any)
			for _, e := range env {
				m, _ := e.(map[string]any)
				if from, _ := m["valueFrom"].(map[string]any); from != nil && from["secretKeyRef"] != nil {
					return fmt.Errorf("container %v reads %v from a secret", c["name"], m["name"])
				}
				for _, name := range credentialEnv {
					if m["name"] == name {
						return fmt.Errorf("container %v sets %s: the gate adds every credential after a call leaves the sandbox", c["name"], name)
					}
				}
			}
		}
	}
	return nil
}

func container(pod map[string]any, name string) (map[string]any, error) {
	spec, _ := pod["spec"].(map[string]any)
	for _, list := range []string{"containers", "initContainers"} {
		items, _ := spec[list].([]any)
		for _, item := range items {
			if c, ok := item.(map[string]any); ok && c["name"] == name {
				return c, nil
			}
		}
	}
	return nil, fmt.Errorf("the pod has no container named %s", name)
}

// podName is the pod for one session of one request.
// requestLabel names the request a sandbox pod is for; every pod Graft
// makes carries it.
const requestLabel = "graft.request"

func podName(f desk.BoxFor) string { return "graft-" + f.Request + "-" + f.Stage }

// manifest is the pod for one session: the estate's manifest with its name,
// its labels, and the workspace's token and port.
func (k *Kubernetes) manifest(f desk.BoxFor, token string) (map[string]any, error) {
	raw, err := json.Marshal(k.Pod)
	if err != nil {
		return nil, err
	}
	var pod map[string]any
	if err := json.Unmarshal(raw, &pod); err != nil {
		return nil, err
	}
	meta, _ := pod["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	delete(meta, "generateName")
	meta["name"], meta["namespace"] = podName(f), k.Namespace
	labels, _ := meta["labels"].(map[string]any)
	if labels == nil {
		labels = map[string]any{}
	}
	labels[requestLabel], labels["graft.stage"] = f.Request, f.Stage
	meta["labels"] = labels
	pod["metadata"] = meta
	spec, _ := pod["spec"].(map[string]any)
	spec["restartPolicy"] = "Never"
	ws, err := container(pod, WorkspaceContainer)
	if err != nil {
		return nil, err
	}
	env, _ := ws["env"].([]any)
	kept := env[:0:0]
	for _, e := range env {
		if m, ok := e.(map[string]any); ok && (m["name"] == TokenEnv || m["name"] == ListenEnv) {
			continue
		}
		kept = append(kept, e)
	}
	ws["env"] = append(kept,
		map[string]any{"name": TokenEnv, "value": token},
		map[string]any{"name": ListenEnv, "value": fmt.Sprintf(":%d", k.Port)})
	engine, err := container(pod, EngineContainer)
	if err != nil {
		return nil, fmt.Errorf("the manifest needs its engine container, where the agent runtime runs: %w", err)
	}
	if f.Image != "" {
		// A template's agent runs in the image its template names
		// (GRF-5009): the engine's container starts from it.
		engine["image"] = f.Image
	}
	// The engine reaches the model only through the gate, with the
	// session's own secret; the gate adds the credential (GRF-2009).
	engineEnv, _ := engine["env"].([]any)
	engine["env"] = append(engineEnv,
		map[string]any{"name": "ANTHROPIC_BASE_URL", "value": strings.TrimRight(k.HandleURL, "/") + "/model"},
		map[string]any{"name": "ANTHROPIC_AUTH_TOKEN", "value": f.Secret})
	if len(f.Reach) > 0 {
		// The hosts the template lets the sandbox reach, for the estate's
		// network policy; none of them is given a credential.
		annotations, _ := meta["annotations"].(map[string]any)
		if annotations == nil {
			annotations = map[string]any{}
		}
		annotations["graft.reach"] = strings.Join(f.Reach, ",")
		meta["annotations"] = annotations
	}
	return pod, nil
}

func (k *Kubernetes) pods() string { return "/api/v1/namespaces/" + k.Namespace + "/pods" }

// status is the part of a pod's state a sandbox waits on.
type status struct {
	Status struct {
		Phase      string `json:"phase"`
		PodIP      string `json:"podIP"`
		Conditions []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"conditions"`
		ContainerStatuses []struct {
			Name  string `json:"name"`
			State struct {
				Terminated *struct {
					ExitCode int    `json:"exitCode"`
					Reason   string `json:"reason"`
				} `json:"terminated"`
			} `json:"state"`
		} `json:"containerStatuses"`
	} `json:"status"`
}

// stopped names a container that has ended. A sandbox pod never restarts
// one, so the pod can no longer become ready.
func (s status) stopped() string {
	for _, c := range s.Status.ContainerStatuses {
		if t := c.State.Terminated; t != nil {
			return fmt.Sprintf("container %s ended with code %d (%s)", c.Name, t.ExitCode, t.Reason)
		}
	}
	return ""
}

func (s status) ready() bool {
	if s.Status.Phase != "Running" || s.Status.PodIP == "" {
		return false
	}
	for _, c := range s.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True"
		}
	}
	return false
}

// remove deletes the session's pod and waits until it is gone.
func (k *Kubernetes) remove(ctx context.Context, name string) error {
	code, err := k.call(ctx, http.MethodDelete, k.pods()+"/"+name+"?gracePeriodSeconds=0", nil, nil)
	if code == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	for {
		if code, _ := k.call(ctx, http.MethodGet, k.pods()+"/"+name, nil, nil); code == http.StatusNotFound {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// Open makes the session's pod, waits until it is ready, and returns its
// box. A pod left from a run that was cut short is replaced.
func (k *Kubernetes) Open(ctx context.Context, f desk.BoxFor) (*desk.Box, error) {
	if f.Scratch {
		// Its pods reach the gate and their template's hosts: none has no network.
		return nil, desk.ErrNoScratch
	}
	if f.Warm {
		return nil, desk.ErrNoWarm
	}
	name := podName(f)
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(b)
	pod, err := k.manifest(f, token)
	if err != nil {
		return nil, err
	}
	if err := k.remove(ctx, name); err != nil {
		return nil, fmt.Errorf("sandbox %s: %w", name, err)
	}
	if _, err := k.call(ctx, http.MethodPost, k.pods(), pod, nil); err != nil {
		return nil, fmt.Errorf("sandbox %s: %w", name, err)
	}
	shut := func(ctx context.Context) {
		if err := k.remove(ctx, name); err != nil {
			k.Log.Error("sandbox not removed", "pod", name, "error", err)
			return
		}
		k.Log.Info("sandbox shut", "pod", name)
	}
	wait, cancel := context.WithTimeout(ctx, k.StartWait)
	defer cancel()
	var st status
	for {
		code, err := k.call(wait, http.MethodGet, k.pods()+"/"+name, nil, &st)
		if err != nil && code != http.StatusNotFound && wait.Err() == nil {
			k.Log.Warn("sandbox not read; reading again", "pod", name, "error", err)
		}
		if st.ready() {
			break
		}
		if st.Status.Phase == "Failed" || st.Status.Phase == "Succeeded" {
			shut(context.WithoutCancel(ctx))
			return nil, fmt.Errorf("sandbox %s ended %s before it was ready", name, st.Status.Phase)
		}
		if why := st.stopped(); why != "" {
			shut(context.WithoutCancel(ctx))
			return nil, fmt.Errorf("sandbox %s cannot start: %s", name, why)
		}
		select {
		case <-wait.Done():
			shut(context.WithoutCancel(ctx))
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("sandbox %s was not ready when its stage ran out of time (phase %s): %w", name, st.Status.Phase, err)
			}
			return nil, fmt.Errorf("sandbox %s was not ready within %s (phase %s)", name, k.StartWait, st.Status.Phase)
		case <-time.After(2 * time.Second):
		}
	}
	address := k.address
	if address == nil {
		address = func(ip string, port int) string {
			if strings.Contains(ip, ":") {
				ip = "[" + ip + "]"
			}
			return fmt.Sprintf("http://%s:%d", ip, port)
		}
	}
	ws := workspace.NewClient(address(st.Status.PodIP, k.Port))
	ws.Token = token
	k.Log.Info("sandbox open", "pod", name, "stage", f.Stage)
	return &desk.Box{WS: ws, RT: &claude.Remote{In: ws, Scratch: k.WorkDir}, Timed: true, Run: name, Close: shut}, nil
}

var _ desk.Strays = (*Kubernetes)(nil)

// Standing lists the sandbox pods Graft made that still stand, by name
// (GRF-1004).
func (k *Kubernetes) Standing(ctx context.Context) ([]desk.Standing, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name              string    `json:"name"`
				CreationTimestamp time.Time `json:"creationTimestamp"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if _, err := k.call(ctx, http.MethodGet, k.pods()+"?labelSelector="+requestLabel, nil, &list); err != nil {
		return nil, err
	}
	out := make([]desk.Standing, 0, len(list.Items))
	for _, p := range list.Items {
		out = append(out, desk.Standing{ID: p.Metadata.Name, Asked: p.Metadata.CreationTimestamp})
	}
	return out, nil
}

// EndStray deletes a sandbox pod no session holds.
func (k *Kubernetes) EndStray(ctx context.Context, name, why string) error {
	if err := k.remove(ctx, name); err != nil {
		return err
	}
	k.Log.Info("sandbox shut", "pod", name, "why", why)
	return nil
}
