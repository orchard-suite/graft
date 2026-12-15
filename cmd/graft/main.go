// Graft: a request desk for software that already exists. A person
// reports a problem or asks for a change; Graft investigates, plans,
// builds, lands, and answers.
//
//	graft                  serve the ports and work requests
//	graft workspace        serve the agent's clones to the runner
//	graft git-credential   answer git with the forge's credential
//	graft tool ...         an agent's handle on the repository's tools
//	graft evidence ...     an agent's way to keep what it found
//	graft engine ...       the agents' engine: Claude Code behind a socket
//	graft version
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/orchard-suite/platformkit/v3/dispatch"
	"github.com/orchard-suite/platformkit/v3/faro"
	kittelemetry "github.com/orchard-suite/platformkit/v3/telemetry"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/auth"
	"github.com/orchard-suite/graft/internal/azure"
	"github.com/orchard-suite/graft/internal/config"
	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/forge"
	"github.com/orchard-suite/graft/internal/forge/github"
	"github.com/orchard-suite/graft/internal/forge/gitlab"
	"github.com/orchard-suite/graft/internal/ghapp"
	"github.com/orchard-suite/graft/internal/host"
	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/sandbox"
	"github.com/orchard-suite/graft/internal/seal"
	"github.com/orchard-suite/graft/internal/signin"
	"github.com/orchard-suite/graft/internal/signin/entra"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/telemetry"
	"github.com/orchard-suite/graft/internal/vantage"
	"github.com/orchard-suite/graft/internal/web"
	"github.com/orchard-suite/graft/internal/workspace"
)

var version = "dev"

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve(logger())
	case "workspace":
		err = serveWorkspace(logger())
	case "git-credential":
		err = gitCredential(os.Args[2:])
	case "tool":
		err = toolCommand(os.Args[2:], os.Stdout)
	case "evidence":
		err = evidenceCommand(os.Args[2:], os.Stdout)
	case "report":
		err = reportCommand(os.Args[2:], os.Stdout)
	case "engine":
		err = engineCommand(os.Args[2:], os.Stdin, os.Stdout)
	case "runner":
		// The runner of the host contract (ORC-0077), as it is in a sandbox;
		// a person's own machine has it as graft-runner.
		err = host.Run(os.Args[2:], os.Stdin, os.Stdout)
	case "version":
		fmt.Println(version)
	default:
		err = fmt.Errorf("unknown command %q", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func logger() *slog.Logger {
	return kittelemetry.NewLogger(os.Stdout, "graft", version, kittelemetry.ParseLevel(os.Getenv("LOG_LEVEL")))
}

// newForge builds the program's forge adapter and its credential: a GitHub
// App that mints a short token per repository, or one token read from a
// file on every use, so a rotated token works at once.
func newForge(cfg config.Config) (forge.Forge, error) {
	prog := cfg.Program
	var tokens forge.Tokens
	if cfg.GitHubAppID != "" {
		key, err := os.ReadFile(cfg.GitHubAppKeyFile)
		if err != nil {
			return nil, err
		}
		var owners []string
		for _, r := range prog.Repositories {
			owner, _, _ := strings.Cut(r.Path, "/")
			owners = append(owners, owner)
		}
		app, err := ghapp.New(cfg.GitHubAppID, key, owners)
		if err != nil {
			return nil, err
		}
		app.API = github.APIBase(prog.Forge.URL)
		tokens = func(ctx context.Context, repo string) (string, error) {
			owner, name, ok := strings.Cut(repo, "/")
			if !ok {
				return "", fmt.Errorf("%q is not owner/name", repo)
			}
			return app.Token(ctx, owner, name)
		}
	} else {
		file := cfg.ForgeTokenFile
		tokens = func(_ context.Context, repo string) (string, error) {
			// The one token reaches only the program's own repositories.
			if prog.Repository(repo) == nil {
				return "", fmt.Errorf("%s is not a repository of %s", repo, prog.Name)
			}
			raw, err := os.ReadFile(file)
			if err != nil {
				return "", fmt.Errorf("forge token: %w", err)
			}
			tok := strings.TrimSpace(string(raw))
			if tok == "" {
				return "", fmt.Errorf("forge token: %s is empty", file)
			}
			return tok, nil
		}
	}
	if prog.Forge.Kind == "gitlab" {
		return gitlab.New(prog.Forge.URL, tokens), nil
	}
	return github.New(prog.Forge.URL, tokens), nil
}

func serve(log *slog.Logger) error {
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	for _, dir := range []string{cfg.WorkDir, cfg.RepoDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer st.Close()
	// A Graft that kept a SQLite file moves it in once, and leaves it as
	// it was (ORC-3002).
	if _, err := st.Move(ctx, cfg.DataDir, log); err != nil {
		return fmt.Errorf("move the SQLite file: %w", err)
	}

	flush, err := kittelemetry.Setup(ctx, "graft", version)
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = flush(ctx)
	}()

	if cfg.AuthMode == auth.ModeNone {
		log.Warn("authentication is off; every request is the local user", "user", auth.LocalUser)
	}
	prog := cfg.Program
	fg, err := newForge(cfg)
	if err != nil {
		return err
	}
	// Every git the runner starts, release-damnit's among them, asks this
	// binary for the forge's credential.
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	for _, kv := range forge.GitEnv(prog.Forge.URL, "!'"+exe+"' git-credential") {
		k, v, _ := strings.Cut(kv, "=")
		os.Setenv(k, v)
	}
	h, err := hub.New(prog, cfg.OrreryURL, cfg.OrreryToken, cfg.OrreryPushToken, cfg.OrreryPublicURL, log)
	if err != nil {
		return err
	}
	// Where each request's ticket is kept, as an item (GRF-5007). The token
	// says which workspace the items' pages live in.
	vt := vantage.New(cfg.VantageURL, cfg.VantageToken)
	if err := vt.Open(ctx); err != nil {
		return fmt.Errorf("vantage: %w", err)
	}
	agents, doors := templateAgents(ctx, cfg)
	// A template set aside stops only itself: the rest run, and its
	// catalog entry says why (GRF-6009).
	for _, b := range prog.Broken {
		log.Error("agent template set aside", "template", b.Name, "file", b.File, "why", b.Why)
	}
	if cfg.SigningKeyFile == "" {
		log.Warn("no landing key: a repository whose release config names a check does not land", "reason", "GRAFT_SIGNING_KEY_FILE unset")
	}
	incidents := dispatch.New(cfg.DispatchURL, cfg.DispatchToken)
	if incidents == nil {
		log.Warn("no incident desk: no incident is checked or opened, and nobody is told", "reason", "GRAFT_DISPATCH_URL or GRAFT_DISPATCH_TOKEN unset")
	}
	// Where agent sessions run: beside Graft in this pod, each in a pod of
	// its own, or each in a Sandbox Graft makes from the estate's template.
	rt := claude.New(cfg.EngineSocket, filepath.Join(cfg.DataDir, "engine"))
	var boxes desk.Sandboxes = &desk.Shared{Workspace: workspace.NewClient(cfg.WorkspaceURL), Runtime: rt}
	switch cfg.Sandbox {
	case config.SandboxKubernetes:
		k, err := sandbox.InCluster(cfg.SandboxNamespace, cfg.SandboxPodFile, cfg.WorkDir, cfg.HandleURL, cfg.SandboxPort, cfg.SandboxStartWait, log)
		if err != nil {
			return err
		}
		boxes = k
	case config.SandboxAgent:
		// Graft makes each sandbox itself, and no call to the hub is in the
		// path (GRF-1007).
		cluster, err := sandbox.ThisCluster(cfg.SandboxNamespace)
		if err != nil {
			return err
		}
		boxes = &sandbox.AgentSandbox{Cluster: cluster, Prog: prog, Template: cfg.SandboxTemplate, Image: cfg.SandboxImage, Scratch: cfg.SandboxScratchTemplate, ScratchImage: cfg.SandboxScratchImage, Warm: cfg.SandboxWarmTemplate,
			Port: cfg.SandboxPort, StartWait: cfg.SandboxStartWait, Lives: cfg.SandboxLives, WorkDir: cfg.WorkDir, Spares: cfg.SandboxSpares, Log: log}
	}
	provider, sealer, err := gate(cfg)
	if err != nil {
		return err
	}
	// Sprout's seats run on an engine of their own, over the network (ORC-0071).
	var seats desk.SeatEngine
	if cfg.SeatEngine != "" {
		token, err := os.ReadFile(cfg.SeatTokenFile)
		if err != nil {
			return fmt.Errorf("the seats' engine token: %w", err)
		}
		seats = &claude.Client{Address: cfg.SeatEngine, Token: strings.TrimSpace(string(token))}
	} else {
		log.Info("no seats' engine: Sprout runs no turn here", "reason", "GRAFT_SEAT_ENGINE unset")
	}
	d := desk.New(cfg, desk.Deps{Store: st, Forge: fg, Vantage: vt, Agents: agents, Doors: doors, SignIn: provider, Seal: sealer, Sandboxes: boxes, Hub: h, Incidents: incidents,
		Annals: annals.New(cfg.AnnalsURL, cfg.AnnalsToken, rt.Name(), log), Seats: seats, Line: vt, Log: log})

	if cfg.OTLPEndpoint == "" {
		log.Info("request metrics off", "reason", "GRAFT_OTLP_ENDPOINT unset")
	}
	// Every copy answers the ports. Only the copy that holds the lead runs
	// the background work: the workers, the sweeps, and what Graft
	// declares to the suite (ORC-3002).
	led := make(chan struct{})
	go func() {
		defer close(led)
		st.Lead(ctx, log, func(ctx context.Context) {
			var wg sync.WaitGroup
			run := func(f func()) { wg.Add(1); go func() { defer wg.Done(); f() }() }
			// What Graft declares to the suite: its lanes to the hub, its
			// notice kinds and its heartbeat to the incident desk. Each is
			// tried again until it lands; requests are worked meanwhile.
			run(func() { declare(ctx, log, "lane actions", h.DeclareLanes) })
			run(func() { declare(ctx, log, "requests in the catalog", d.ShowAll) })
			run(func() { declare(ctx, log, "agent templates in the catalog", d.DeclareTemplates) })
			if cfg.Sandbox != config.SandboxShared {
				// The actions a sandbox's record is a run of (GRF-1007).
				run(func() {
					declare(ctx, log, "sandbox actions", func(ctx context.Context) error {
						return h.DeclareSandboxes(ctx, hub.Sandboxes{Lives: cfg.SandboxLives, Scratch: cfg.SandboxScratchTemplate != "", Warm: cfg.SandboxWarmTemplate != ""})
					})
				})
			}
			run(func() { every(ctx, log, "catalog heartbeat", 30*time.Minute, h.Alive) })
			if incidents != nil {
				run(func() {
					declare(ctx, log, "notice kinds", func(ctx context.Context) error { return incidents.DeclareKinds(ctx, desk.Kinds) })
				})
				// A Graft that stops is noticed at the incident desk.
				run(func() {
					every(ctx, log, "incident desk heartbeat", time.Minute, func(ctx context.Context) error { return incidents.Heartbeat(ctx, "graft", 5*time.Minute) })
				})
			}
			run(func() { d.Serve(ctx) })
			if cfg.OTLPEndpoint != "" {
				p := &telemetry.Pusher{Endpoint: cfg.OTLPEndpoint, Every: cfg.MetricsEvery, Store: st, Log: log, HTTP: &http.Client{Timeout: 15 * time.Second}}
				run(func() { p.Run(ctx) })
			}
			wg.Wait()
		})
	}()

	site := web.New(st, d, prog, log, version, cfg.PublicURL)
	site.WithSandbox(cfg.Sandbox)
	relay, err := faro.NewRelay(faro.Config{Service: "graft", Version: version, URL: cfg.FaroURL, Key: cfg.FaroKey}, log)
	if err != nil {
		return err
	}
	site.WithTelemetry(relay)
	upstream, err := url.Parse(cfg.ModelURL)
	if err != nil || upstream.Host == "" {
		return fmt.Errorf("GRAFT_MODEL_URL %q is not an address", cfg.ModelURL)
	}
	models := prog.ModelNames()
	for _, m := range []string{cfg.ScreenModel, cfg.InvestigateModel, cfg.BuildModel} {
		if m != "" {
			models[m] = true
		}
	}
	site.WithModel(&web.Model{Upstream: upstream, KeyFile: cfg.ModelKeyFile, Header: cfg.ModelKeyHeader, Shared: cfg.Sandbox == config.SandboxShared, Models: models})
	servers := []*http.Server{
		{Addr: cfg.Listen, Handler: kittelemetry.Handler(site.Session(auth.Middleware(cfg.AuthMode, log)), "session"), ReadHeaderTimeout: 10 * time.Second},
		// The agent's CLI reaches this one from inside the sandbox.
		{Addr: cfg.HandleListen, Handler: kittelemetry.Handler(site.Handle(), "handle"), ReadHeaderTimeout: 10 * time.Second},
	}
	if cfg.IntakeTokenDir != "" {
		servers = append(servers, &http.Server{Addr: cfg.APIListen, Handler: kittelemetry.Handler(site.Intake(auth.Apps(cfg.IntakeTokenDir, log)), "intake"), ReadHeaderTimeout: 10 * time.Second})
	} else {
		log.Info("token port off", "reason", "GRAFT_INTAKE_TOKEN_DIR unset")
	}
	if cfg.EventsTokenDir != "" {
		// The estate's broker delivers what Graft hears here (GRF-5010).
		servers = append(servers, &http.Server{Addr: cfg.EventsListen, Handler: kittelemetry.Handler(site.Events(auth.Apps(cfg.EventsTokenDir, log)), "events"), ReadHeaderTimeout: 10 * time.Second})
	} else {
		log.Info("events port off", "reason", "GRAFT_EVENTS_TOKEN_DIR unset")
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, srv := range servers {
			_ = srv.Shutdown(shutdown)
		}
	}()
	errs := make(chan error, len(servers))
	for _, srv := range servers {
		go func() {
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs <- fmt.Errorf("%s: %w", srv.Addr, err)
				return
			}
			errs <- nil
		}()
	}
	log.Info("listening", "session", cfg.Listen, "intake", cfg.IntakeTokenDir != "", "intakeAddr", cfg.APIListen, "handle", cfg.HandleListen,
		"events", cfg.EventsTokenDir != "", "eventsAddr", cfg.EventsListen, "version", version,
		"auth", cfg.AuthMode, "program", prog.Name, "forge", prog.Forge.Kind, "repositories", len(prog.Repositories), "lanes", len(prog.Lanes), "templates", len(prog.Agents), "templatesSetAside", len(prog.Broken), "sandbox", cfg.Sandbox,
		"notices", prog.Notices)
	if prog.Holding() {
		log.Warn("notices held: nothing is sent to the incident desk; each notice is kept on its request as an event", "notices", prog.Notices)
	}
	if prog.Models.Blueprint == "" {
		log.Warn("model costs unknown: the program file names no models.blueprint, whose entries carry each model's prices")
	}
	// The first server to stop ends the process; a port that fails to bind
	// is an error, not a half-served Graft.
	err = <-errs
	stop()
	// The lead's work lets go before the process ends: a builder round
	// goes on in its sandbox for the next Graft (GRF-1005), and every other
	// open session shuts its sandbox and ends its run (GRF-1004).
	select {
	case <-led:
	case <-time.After(letGoWithin):
		// What still held the lead, so a slow stop says why.
		stacks := make([]byte, 1<<20)
		stacks = stacks[:goruntime.Stack(stacks, true)]
		log.Warn("the lead did not let go in time; a build kept as going is read on by the next Graft, and every other sandbox ends when it leads",
			"within", letGoWithin, "stacks", string(stacks))
	}
	return err
}

// letGoWithin is how long a stopping Graft waits for its sessions to shut:
// inside the pod's grace period, which is 30 seconds unless the estate
// sets more.
const letGoWithin = 20 * time.Second

// gate builds the sign-in provider and the seal the gate trades a person's
// consent with (GRF-2009), each nil where the estate set none.
func gate(cfg config.Config) (signin.Provider, seal.Wrapper, error) {
	var provider signin.Provider
	var sealer seal.Wrapper
	var w *azure.Workload
	workload := func() (*azure.Workload, error) {
		if w != nil {
			return w, nil
		}
		var err error
		w, err = azure.FromEnv()
		return w, err
	}
	if cfg.SignIn == config.SignInEntra {
		wl, err := workload()
		if err != nil {
			return nil, nil, fmt.Errorf("GRAFT_SIGNIN=entra: the pod's workload identity: %w", err)
		}
		provider = entra.FromWorkload(wl, cfg.SignInTenant, cfg.SignInAuthority, cfg.SignInBlueprint, cfg.SignInClient, cfg.SignInScope)
	}
	switch cfg.Seal {
	case config.SealFile:
		f, err := seal.FromFile(cfg.SealKeyFile)
		if err != nil {
			return nil, nil, err
		}
		sealer = f
	case config.SealAzure:
		wl, err := workload()
		if err != nil {
			return nil, nil, fmt.Errorf("GRAFT_SEAL=azure: %w", err)
		}
		sealer = &seal.KeyVault{KeyURL: cfg.SealKeyURL, Token: wl.Token}
	}
	return provider, sealer, nil
}

// templateAgents signs in the own agent of each agent template at the hub,
// with the token kept for it in the agent token folder. A template run on
// items signs in pinned to its workspace, so what its runs write reads as
// that agent and the items handed to it are heard (GRF-5009). A workspace
// job with a hub tool signs in with a token made with `workspace:
// installs`, which the gate alone holds and confines to each run's
// install (GRF-5012). Any other job needs no token: its install says
// where it runs (GRF-5010). A template whose agent cannot sign in is set
// aside, and the rest run.
func templateAgents(ctx context.Context, cfg config.Config) (map[string]vantage.Tracker, map[string]vantage.Door) {
	agents, doors := map[string]vantage.Tracker{}, map[string]vantage.Door{}
	var aside []program.Broken
	for _, t := range cfg.Program.Agents {
		if t.Live() || (t.Job() && !t.HubTools()) {
			continue
		}
		fail := func(err error) { aside = append(aside, program.Broken{Name: t.Name, Why: err.Error()}) }
		file := filepath.Join(cfg.AgentTokenDir, t.Name)
		raw, err := os.ReadFile(file)
		if err != nil {
			// The entry says how to give it, as its setup (GRF-6010).
			kind := "a token for the template's own agent"
			if t.Job() {
				kind = "an automation token with workspace: installs"
			}
			fail(fmt.Errorf("its agent's token: make %s in the Vantage hub, and have the estate's secret store put it at %s, where Graft reads it when it starts: %w", kind, file, err))
			continue
		}
		token := strings.TrimSpace(string(raw))
		if t.Job() {
			a := vantage.NewAgent(cfg.VantageURL, token)
			if err := a.Open(ctx); err != nil {
				fail(fmt.Errorf("its agent's sign-in at vantage: %w", err))
				continue
			}
			doors[t.Name] = a
			continue
		}
		c := vantage.New(cfg.VantageURL, token)
		if err := c.Open(ctx); err != nil {
			fail(fmt.Errorf("its agent's sign-in at vantage: %w", err))
			continue
		}
		agents[t.Name] = c
	}
	for _, b := range aside {
		cfg.Program.SetAside(b.Name, b.Why)
	}
	return agents, doors
}

// openStore opens the database the environment names, signed in with the
// URL's password or as the pod's workload identity.
func openStore(ctx context.Context, cfg config.Config) (*store.Store, error) {
	opts := store.Options{URL: cfg.DatabaseURL}
	if cfg.DatabaseAuth == config.DatabaseAzure {
		w, err := azure.FromEnv()
		if err != nil {
			return nil, fmt.Errorf("GRAFT_DATABASE_AUTH=azure: %w", err)
		}
		opts.Password = func(ctx context.Context) (string, error) { return w.Token(ctx, azure.PostgresScope) }
	}
	return store.Open(ctx, opts)
}

// declare runs one declaration until it lands, a minute apart.
func declare(ctx context.Context, log *slog.Logger, what string, do func(context.Context) error) {
	for {
		err := do(ctx)
		if err == nil {
			log.Info("declared", "what", what)
			return
		}
		log.Warn("not declared; trying again in a minute", "what", what, "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

// every runs one call now and then once each period until the context
// ends. A call that fails is logged and tried at the next period.
func every(ctx context.Context, log *slog.Logger, what string, period time.Duration, do func(context.Context) error) {
	for {
		if err := do(ctx); err != nil && ctx.Err() == nil {
			log.Warn("not sent; trying again at the next period", "what", what, "period", period.String(), "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(period):
		}
	}
}

// gitCredential is git's credential helper: `get` answers with the forge's
// credential for the repository git asks about. Git stores and erases
// nothing here.
func gitCredential(args []string) error {
	if len(args) == 0 || args[0] != "get" {
		return nil
	}
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	fg, err := newForge(cfg)
	if err != nil {
		return err
	}
	return fg.Credential(context.Background(), os.Stdin, os.Stdout)
}

// serveWorkspace serves the work directory to the runner. It runs in a
// container of its own that holds no credential: beside the runner, or in a
// sandbox pod, where it takes the token the runner gave that pod.
func serveWorkspace(log *slog.Logger) error {
	cfg := config.WorkspaceFromEnv()
	if err := os.MkdirAll(cfg.WorkDir, 0o755); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{Addr: cfg.Listen, Handler: (&workspace.Server{Root: cfg.WorkDir, Token: cfg.Token, Claimable: cfg.Claimable}).Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Info("workspace listening", "addr", cfg.Listen, "root", cfg.WorkDir, "token", cfg.Token != "", "version", version)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
