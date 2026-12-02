package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/runtime/ion"
	"github.com/orchard-suite/graft/internal/shell"
	"github.com/orchard-suite/graft/internal/workspace"
)

// The Kubernetes agent-sandbox API's extensions: a SandboxTemplate is the
// shape of a sandbox, a SandboxWarmPool keeps some of them started, and a
// SandboxClaim takes one for a session.
const (
	extensionsGroup = "extensions.agents.x-k8s.io/v1beta1"
	sandboxGroup    = "agents.x-k8s.io/v1beta1"
)

// Claims claims a sandbox for each agent session from a warm pool, through
// the Kubernetes agent-sandbox API, and lets it go when the session ends
// (ORC-0060). The estate owns the pools and their templates: the runtime
// class a sandbox runs under, such as a micro virtual machine's, its
// image, its resources, and its network policy. Graft's own sessions are
// claimed from Pool, and a template's from Pool-<template>, whose
// SandboxTemplate must start the engine from the image the agent template
// names. Graft checks each pool's template once: it holds no secret, it
// has the workspace and the engine, and its workspace takes a claim.
//
// A sandbox from a pool was started before its session was named, so its
// engine holds no session secret: the gate takes its model calls from the
// sandbox's own address while the session runs, and its workspace takes
// its token from Graft's first call.
type Claims struct {
	Cluster
	// Pool is the warm pool Graft's own sessions are claimed from.
	Pool string
	// Port is the workspace's port in the sandbox.
	Port int
	// StartWait is how long a claim may take to be bound and ready.
	StartWait time.Duration
	// WorkDir is the work directory inside the sandbox.
	WorkDir string
	Log     *slog.Logger
	// address is how the workspace of a bound sandbox is reached; tests set it.
	address func(ip string, port int) string

	mu      sync.Mutex
	checked map[string]bool
}

// ClaimsInCluster returns a provider that claims sandboxes in namespace
// from the warm pools named for pool, as the pod Graft runs in.
func ClaimsInCluster(namespace, pool, workDir string, port int, startWait time.Duration, log *slog.Logger) (*Claims, error) {
	c, err := ThisCluster(namespace)
	if err != nil {
		return nil, err
	}
	return &Claims{Cluster: c, Pool: pool, Port: port, StartWait: startWait, WorkDir: workDir, Log: log}, nil
}

func (c *Claims) ext(kind string) string {
	return "/apis/" + extensionsGroup + "/namespaces/" + c.Namespace + "/" + kind
}

// PoolFor is the warm pool a session is claimed from.
func (c *Claims) PoolFor(f desk.BoxFor) string {
	if f.Template == "" {
		return c.Pool
	}
	return c.Pool + "-" + f.Template
}

// check reads a pool and its template once, and refuses one a sandbox
// could not be: a template that mounts a secret, lacks the workspace or
// the engine, takes no claim, or starts the engine from another image than
// the agent template names.
func (c *Claims) check(ctx context.Context, pool, image string) error {
	key := pool + "\x00" + image
	c.mu.Lock()
	ok := c.checked[key]
	c.mu.Unlock()
	if ok {
		return nil
	}
	var wp struct {
		Spec struct {
			SandboxTemplateRef struct {
				Name string `json:"name"`
			} `json:"sandboxTemplateRef"`
		} `json:"spec"`
	}
	if _, err := c.call(ctx, http.MethodGet, c.ext("sandboxwarmpools")+"/"+pool, nil, &wp); err != nil {
		return fmt.Errorf("warm pool %s: %w", pool, err)
	}
	var st struct {
		Spec struct {
			PodTemplate map[string]any `json:"podTemplate"`
		} `json:"spec"`
	}
	tmpl := wp.Spec.SandboxTemplateRef.Name
	if _, err := c.call(ctx, http.MethodGet, c.ext("sandboxtemplates")+"/"+tmpl, nil, &st); err != nil {
		return fmt.Errorf("sandbox template %s: %w", tmpl, err)
	}
	pod := map[string]any{"spec": st.Spec.PodTemplate["spec"]}
	if err := noSecrets(pod); err != nil {
		return fmt.Errorf("sandbox template %s: a sandbox holds no credential (GRF-2009): %w", tmpl, err)
	}
	ws, err := container(pod, WorkspaceContainer)
	if err != nil {
		return fmt.Errorf("sandbox template %s: %w", tmpl, err)
	}
	claimable := false
	env, _ := ws["env"].([]any)
	for _, e := range env {
		if m, _ := e.(map[string]any); m["name"] == ClaimableEnv && m["value"] == "true" {
			claimable = true
		}
	}
	if !claimable {
		return fmt.Errorf("sandbox template %s: its workspace takes its token from Graft's first call, so set %s to true there", tmpl, ClaimableEnv)
	}
	engine, err := container(pod, EngineContainer)
	if err != nil {
		return fmt.Errorf("sandbox template %s: %w", tmpl, err)
	}
	if image != "" && engine["image"] != image {
		return fmt.Errorf("sandbox template %s starts the engine from %v, and the agent template names %s", tmpl, engine["image"], image)
	}
	c.mu.Lock()
	if c.checked == nil {
		c.checked = map[string]bool{}
	}
	c.checked[key] = true
	c.mu.Unlock()
	return nil
}

// Claims suspends a sandbox and resumes the same one, where the cluster's
// agent sandbox service keeps pod snapshots (GRF-1002).
var _ desk.Suspends = (*Claims)(nil)

// ClaimableEnv is the setting that lets a sandbox's workspace take its
// token from Graft's first call.
const ClaimableEnv = "GRAFT_WORKSPACE_CLAIMABLE"

// claim is the part of a SandboxClaim a session waits on.
type claim struct {
	Status struct {
		Conditions []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
			Reason string `json:"reason"`
		} `json:"conditions"`
		Sandbox struct {
			Name   string   `json:"name"`
			PodIPs []string `json:"podIPs"`
		} `json:"sandbox"`
	} `json:"status"`
}

func (cl claim) ready() bool {
	if cl.Status.Sandbox.Name == "" || len(cl.Status.Sandbox.PodIPs) == 0 {
		return false
	}
	for _, c := range cl.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True"
		}
	}
	return false
}

// release lets a claim go and waits until it is gone.
func (c *Claims) release(ctx context.Context, name string) error {
	code, err := c.call(ctx, http.MethodDelete, c.ext("sandboxclaims")+"/"+name, nil, nil)
	if code == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	for {
		if code, _ := c.call(ctx, http.MethodGet, c.ext("sandboxclaims")+"/"+name, nil, nil); code == http.StatusNotFound {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// Open claims a sandbox for the session, waits until it is bound and
// ready, claims its workspace with a token made for it alone, and returns
// its box. A claim left from a run that was cut short is let go first.
func (c *Claims) Open(ctx context.Context, f desk.BoxFor) (*desk.Box, error) {
	pool := c.PoolFor(f)
	if err := c.check(ctx, pool, f.Image); err != nil {
		return nil, err
	}
	name := podName(f)
	if err := c.release(ctx, name); err != nil {
		return nil, fmt.Errorf("sandbox %s: %w", name, err)
	}
	spec := map[string]any{
		"warmPoolRef": map[string]any{"name": pool},
		// A claim outlives no session; one Graft lost track of ends.
		"lifecycle": map[string]any{"shutdownTime": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339), "shutdownPolicy": "Delete"},
	}
	if len(f.Reach) > 0 {
		spec["additionalPodMetadata"] = map[string]any{"annotations": map[string]string{"graft.reach": strings.Join(f.Reach, ",")}}
	}
	body := map[string]any{
		"apiVersion": extensionsGroup, "kind": "SandboxClaim",
		"metadata": map[string]any{"name": name, "namespace": c.Namespace, "labels": map[string]string{"graft.request": f.Request, "graft.stage": f.Stage}},
		"spec":     spec,
	}
	if _, err := c.call(ctx, http.MethodPost, c.ext("sandboxclaims"), body, nil); err != nil {
		return nil, fmt.Errorf("sandbox %s: %w", name, err)
	}
	shut := func(ctx context.Context) {
		if err := c.release(ctx, name); err != nil {
			c.Log.Error("sandbox not released", "claim", name, "error", err)
			return
		}
		c.Log.Info("sandbox released", "claim", name)
	}
	wait, cancel := context.WithTimeout(ctx, c.StartWait)
	defer cancel()
	var cl claim
	for !cl.ready() {
		code, err := c.call(wait, http.MethodGet, c.ext("sandboxclaims")+"/"+name, nil, &cl)
		if err != nil && code != http.StatusNotFound && wait.Err() == nil {
			c.Log.Warn("claim not read; reading again", "claim", name, "error", err)
		}
		if cl.ready() {
			break
		}
		select {
		case <-wait.Done():
			shut(context.WithoutCancel(ctx))
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("sandbox %s was not bound when its stage ran out of time: %w", name, err)
			}
			return nil, fmt.Errorf("sandbox %s was not bound and ready within %s, from pool %s", name, c.StartWait, pool)
		case <-time.After(2 * time.Second):
		}
	}
	ip := cl.Status.Sandbox.PodIPs[0]
	address := c.address
	if address == nil {
		address = podAddress
	}
	ws := workspace.NewClient(address(ip, c.Port))
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		shut(context.WithoutCancel(ctx))
		return nil, err
	}
	if err := ws.Claim(ctx, hex.EncodeToString(b)); err != nil {
		shut(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("sandbox %s: %w", name, err)
	}
	c.Log.Info("sandbox claimed", "claim", name, "sandbox", cl.Status.Sandbox.Name, "pool", pool, "stage", f.Stage)
	held := map[string]string{"claim": name, "sandbox": cl.Status.Sandbox.Name, "token": ws.Token}
	return &desk.Box{WS: ws, RT: &ion.Remote{In: ws, Scratch: c.WorkDir}, Address: ip, Held: held, Close: shut}, nil
}

func (c *Claims) sandboxes() string {
	return "/apis/" + sandboxGroup + "/namespaces/" + c.Namespace + "/sandboxes"
}

// mode sets a sandbox's operating mode: Suspended keeps its disk and its
// memory in a snapshot and runs nothing; Running restores the latest.
func (c *Claims) mode(ctx context.Context, sandbox, mode string) error {
	_, err := c.callAs(ctx, http.MethodPatch, c.sandboxes()+"/"+sandbox, "application/merge-patch+json",
		map[string]any{"spec": map[string]any{"operatingMode": mode}}, nil)
	return err
}

// Suspend suspends a claimed sandbox (GRF-1002), and moves its claim's end
// to until, so the sandbox and its snapshot end then should Graft not
// delete them first. The service restores a sandbox only from its own
// snapshots, so no other run starts from this one.
func (c *Claims) Suspend(ctx context.Context, held map[string]string, until time.Time) error {
	if held["claim"] == "" || held["sandbox"] == "" {
		return fmt.Errorf("no claimed sandbox to suspend")
	}
	if _, err := c.callAs(ctx, http.MethodPatch, c.ext("sandboxclaims")+"/"+held["claim"], "application/merge-patch+json",
		map[string]any{"spec": map[string]any{"lifecycle": map[string]any{"shutdownTime": until.Add(time.Hour).UTC().Format(time.RFC3339), "shutdownPolicy": "Delete"}}}, nil); err != nil {
		return fmt.Errorf("claim %s: %w", held["claim"], err)
	}
	if err := c.mode(ctx, held["sandbox"], "Suspended"); err != nil {
		return fmt.Errorf("sandbox %s: %w", held["sandbox"], err)
	}
	c.Log.Info("sandbox suspended", "claim", held["claim"], "until", until)
	return nil
}

// Resume runs the same sandbox again and answers its box. Its workspace
// kept the token it took, where its memory was restored; one started
// again takes the same token anew.
func (c *Claims) Resume(ctx context.Context, f desk.BoxFor, held map[string]string) (*desk.Box, error) {
	name := held["claim"]
	if name == "" || held["sandbox"] == "" || held["token"] == "" {
		return nil, fmt.Errorf("no suspended sandbox to resume")
	}
	if err := c.mode(ctx, held["sandbox"], "Running"); err != nil {
		return nil, fmt.Errorf("sandbox %s: %w", held["sandbox"], err)
	}
	wait, cancel := context.WithTimeout(ctx, c.StartWait)
	defer cancel()
	var cl claim
	for !cl.ready() {
		code, err := c.call(wait, http.MethodGet, c.ext("sandboxclaims")+"/"+name, nil, &cl)
		if code == http.StatusNotFound {
			return nil, fmt.Errorf("claim %s is gone", name)
		}
		if err != nil && wait.Err() == nil {
			c.Log.Warn("claim not read; reading again", "claim", name, "error", err)
		}
		if cl.ready() {
			break
		}
		select {
		case <-wait.Done():
			return nil, fmt.Errorf("sandbox %s did not run again within %s", held["sandbox"], c.StartWait)
		case <-time.After(2 * time.Second):
		}
	}
	if cl.Status.Sandbox.Name != held["sandbox"] {
		return nil, fmt.Errorf("claim %s is bound to another sandbox now", name)
	}
	ip := cl.Status.Sandbox.PodIPs[0]
	address := c.address
	if address == nil {
		address = podAddress
	}
	ws := workspace.NewClient(address(ip, c.Port))
	ws.Token = held["token"]
	if _, err := ws.Run(ctx, io.Discard, shell.Cmd{Dir: c.WorkDir, Args: []string{"true"}}); err != nil {
		// A workspace started again holds no token: it takes the same one.
		if err := ws.Claim(ctx, held["token"]); err != nil {
			return nil, fmt.Errorf("sandbox %s: %w", held["sandbox"], err)
		}
	}
	c.Log.Info("sandbox resumed", "claim", name, "stage", f.Stage)
	shut := func(ctx context.Context) {
		if err := c.release(ctx, name); err != nil {
			c.Log.Error("sandbox not released", "claim", name, "error", err)
		}
	}
	return &desk.Box{WS: ws, RT: &ion.Remote{In: ws, Scratch: c.WorkDir}, Address: ip, Held: held, Close: shut}, nil
}

// Drop lets a suspended sandbox go, and its snapshot with it.
func (c *Claims) Drop(ctx context.Context, held map[string]string) error {
	if held["claim"] == "" {
		return nil
	}
	return c.release(ctx, held["claim"])
}
