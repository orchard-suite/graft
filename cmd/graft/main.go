// Graft hosts agent conversations (ORC-0077 point 7): each runs in a
// sandbox of its own, on the agent template its person picked, and every
// call it makes out of the sandbox passes Graft's gate. It plans,
// approves, and lands nothing.
//
//	graft                  serve the ports and host conversations
//	graft workspace        serve a sandbox's work folder to Graft
//	graft engine ...       the agents' engine: Claude Code behind a socket
//	graft runner ...       the host contract's runner, in a sandbox
//	graft check ...        what this release would set aside of an estate's files
//	graft version
package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/orchard-suite/graft/internal/toolshed"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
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
	"github.com/orchard-suite/graft/internal/signin/oauth"
	"github.com/orchard-suite/graft/internal/store"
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
	case "engine":
		err = engineCommand(os.Args[2:], os.Stdin, os.Stdout)
	case "runner":
		// The runner of the host contract (ORC-0077), as it is in a sandbox;
		// a person's own machine has it as graft-runner.
		err = host.Run(os.Args[2:], os.Stdin, os.Stdout)
	case "check":
		err = checkCommand(os.Args[2:], os.Stdout)
	case "version":
		fmt.Println(version)
	default:
		err = fmt.Errorf("unknown command %q", cmd)
	}
	var usage usageError
	switch {
	case errors.Is(err, errCheckFound):
		os.Exit(1)
	case errors.As(err, &usage):
		fmt.Fprintln(os.Stderr, usage.error)
		os.Exit(2)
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
	if err := os.MkdirAll(cfg.WorkDir, 0o755); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer st.Close()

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
	h, err := hub.New(prog, cfg.OrreryURL, cfg.OrreryToken, cfg.OrreryPushToken, cfg.OrreryPublicURL, log)
	if err != nil {
		return err
	}
	// The hub Graft reads conversations, live sessions, and installs
	// back from.
	vt := vantage.New(cfg.VantageURL, cfg.VantageToken)
	if err := vt.Open(ctx); err != nil {
		return fmt.Errorf("vantage: %w", err)
	}
	doors := templateDoors(ctx, cfg)
	// A shelf tool or a template set aside stops only itself: the rest
	// run, and a template's catalog entry says why (GRF-6009).
	for product, ship := range prog.Shipped {
		if ship.Got == nil {
			log.Error("shipped jobs unread", "product", product, "why", ship.Why)
		} else {
			log.Info("shipped jobs read", "product", product, "release", ship.Got.Release, "templates", len(ship.Got.Templates), "tools", len(ship.Got.Shelf))
		}
	}
	if len(prog.Ships) > 0 {
		go watchShipped(ctx, log, vt, prog.Shipped.Hashes(), stop)
	}
	for _, b := range prog.ShelfAside {
		log.Error("shelf tool set aside", "tool", b.Name, "file", b.File, "why", b.Why)
	}
	for _, b := range prog.Broken {
		log.Error("agent template set aside", "template", b.Name, "file", b.File, "why", b.Why)
	}
	if cfg.SigningKeyFile == "" {
		log.Warn("no landing key: the gate signs no conversation's landing proof", "reason", "GRAFT_SIGNING_KEY_FILE unset")
	}
	incidents := dispatch.New(cfg.DispatchURL, cfg.DispatchToken)
	if incidents == nil {
		log.Warn("no incident desk: Graft sends it no heartbeat", "reason", "GRAFT_DISPATCH_URL or GRAFT_DISPATCH_TOKEN unset")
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
		boxes = &sandbox.AgentSandbox{Cluster: cluster, Prog: prog, Template: cfg.SandboxTemplate, Image: cfg.SandboxImage,
			Port: cfg.SandboxPort, StartWait: cfg.SandboxStartWait, Lives: cfg.SandboxLives, WorkDir: cfg.WorkDir, Spares: cfg.SandboxSpares, SpareShare: cfg.SandboxSpareShare, Uses: st, Log: log}
	}
	provider, sealer, err := gate(cfg)
	if err != nil {
		return err
	}
	d := desk.New(cfg, desk.Deps{Store: st, Forge: fg, Vantage: vt, Doors: doors, SignIn: provider, ForgeSignIn: forgeSignIn(cfg), Seal: sealer, Sandboxes: boxes, Hub: h,
		Annals: annals.New(cfg.AnnalsURL, cfg.AnnalsToken, rt.Name(), log), Line: vt, Packs: packs(cfg), Log: log})
	// The handle port answers TLS beside plain HTTP, with the gate's own
	// certificate, for a client that sends a credential only over TLS.
	handleTLS, err := d.HandleTLS(ctx)
	switch {
	case err != nil && prog.ServesCloud():
		return fmt.Errorf("the handle port's TLS, which the shelf's cloud tools need: %w", err)
	case errors.Is(err, desk.ErrNoSeal):
		log.Info("handle port answers no TLS", "reason", err.Error())
	case err != nil:
		log.Warn("handle port answers no TLS", "error", err)
	}

	// Every copy answers the ports. Only the copy that holds the lead runs
	// the background work: the workers, the sweeps, and what Graft
	// declares to the suite (ORC-3002).
	led := make(chan struct{})
	// warming ends as this copy leads: then nobody else is there to wait
	// for, and the lead's own work keeps the spares.
	warming, leads := context.WithCancel(ctx)
	defer leads()
	go func() {
		defer close(led)
		st.Lead(ctx, log, func(ctx context.Context) {
			leads()
			var wg sync.WaitGroup
			run := func(f func()) { wg.Add(1); go func() { defer wg.Done(); f() }() }
			// What Graft declares to the suite: its lanes to the hub, its
			// notice kinds and its heartbeat to the incident desk. Each is
			// tried again until it lands; requests are worked meanwhile.
			run(func() { declare(ctx, log, "agent templates in the catalog", d.DeclareTemplates) })
			if cfg.Sandbox != config.SandboxShared {
				// The actions a sandbox's record is a run of (GRF-1007).
				run(func() {
					declare(ctx, log, "sandbox actions", func(ctx context.Context) error {
						return h.DeclareSandboxes(ctx, hub.Sandboxes{Lives: cfg.SandboxLives})
					})
				})
			}
			run(func() { every(ctx, log, "catalog heartbeat", 30*time.Minute, h.Alive) })
			if incidents != nil {
				// A Graft that stops is noticed at the incident desk.
				run(func() {
					every(ctx, log, "incident desk heartbeat", time.Minute, func(ctx context.Context) error { return incidents.Heartbeat(ctx, "graft", 5*time.Minute) })
				})
			}
			run(func() { d.Serve(ctx) })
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
	site.WithModel(&web.Model{Upstream: upstream, KeyFile: cfg.ModelKeyFile, Header: cfg.ModelKeyHeader, Shared: cfg.Sandbox == config.SandboxShared, Models: models})
	servers := []*http.Server{
		{Addr: cfg.Listen, Handler: kittelemetry.Handler(auth.Port(cfg.AuthMode, site.Session(auth.Middleware(cfg.AuthMode, log))), "session"), ReadHeaderTimeout: 10 * time.Second},
		// The agent's CLI reaches this one from inside the sandbox.
		{Addr: cfg.HandleListen, Handler: kittelemetry.Handler(site.Handle(), "handle"), ReadHeaderTimeout: 10 * time.Second},
	}
	if cfg.EventsTokenDir != "" {
		// The hub asks for a person's pass and opens live sessions here.
		servers = append(servers, &http.Server{Addr: cfg.EventsListen, Handler: kittelemetry.Handler(site.Events(auth.Apps(cfg.EventsTokenDir, log)), "events"), ReadHeaderTimeout: 10 * time.Second})
	} else {
		log.Info("events port off", "reason", "GRAFT_EVENTS_TOKEN_DIR unset")
	}
	// A copy is ready once every port is bound, and it leads or its spare
	// sandboxes stand ready, and while its database answers: a rolling
	// release keeps the last copy until a conversation on this one starts
	// with no pod start (GRF-1008). A stopping copy says it is not ready first, and answers what
	// was sent to it for GRAFT_DRAIN before it closes its ports, so a
	// rolling release drops no call.
	var ready atomic.Bool
	site.WithReady(func(ctx context.Context) error {
		if !ready.Load() {
			return errors.New("starting or stopping")
		}
		return st.Ping(ctx)
	})
	listeners := make([]net.Listener, 0, len(servers))
	for _, srv := range servers {
		l, err := net.Listen("tcp", srv.Addr)
		if err != nil {
			for _, l := range listeners {
				l.Close()
			}
			return fmt.Errorf("%s: %w", srv.Addr, err)
		}
		if srv.Addr == cfg.HandleListen && handleTLS != nil {
			l = web.EitherTLS(l, &handleTLS.Certificate)
		}
		listeners = append(listeners, l)
	}
	go func() {
		<-ctx.Done()
		ready.Store(false)
		log.Info("stopping: not ready; draining", "drain", cfg.Drain)
		time.Sleep(cfg.Drain)
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, srv := range servers {
			_ = srv.Shutdown(shutdown)
		}
	}()
	errs := make(chan error, len(servers))
	for i, srv := range servers {
		go func() {
			if err := srv.Serve(listeners[i]); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs <- fmt.Errorf("%s: %w", srv.Addr, err)
				return
			}
			errs <- nil
		}()
	}
	go func() {
		d.WarmSpares(warming)
		ready.Store(true)
		// A stop said meanwhile is the last word.
		if ctx.Err() != nil {
			ready.Store(false)
		}
	}()
	log.Info("listening", "session", cfg.Listen, "handle", cfg.HandleListen,
		"events", cfg.EventsTokenDir != "", "eventsAddr", cfg.EventsListen, "version", version,
		"auth", cfg.AuthMode, "program", prog.Name, "forge", prog.Forge.Kind, "repositories", len(prog.Repositories), "templates", len(prog.Agents), "templatesSetAside", len(prog.Broken), "toolsSetAside", len(prog.ShelfAside), "sandbox", cfg.Sandbox)
	if prog.Models.Blueprint == "" {
		log.Warn("model costs unknown: the program file names no models.blueprint, whose entries carry each model's prices")
	}
	// The first server to stop ends the process; a port that fails to bind
	// is an error, not a half-served Graft.
	err = <-errs
	stop()
	// The lead's work lets go before the process ends: every open session
	// shuts its sandbox and ends its run (GRF-1004).
	select {
	case <-led:
	case <-time.After(letGoWithin):
		// What still held the lead, so a slow stop says why.
		stacks := make([]byte, 1<<20)
		stacks = stacks[:goruntime.Stack(stacks, true)]
		log.Warn("the lead did not let go in time; a conversation left going is picked up by the next Graft, and every other sandbox ends when it leads",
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

// forgeSignIn is the forge's sign-in for people, nil where the estate
// set none.
func forgeSignIn(cfg config.Config) signin.Provider {
	if cfg.ForgeClientID == "" {
		return nil
	}
	web := cfg.Program.Forge.URL
	ends := oauth.GitLab(web, cfg.ForgeScopes)
	if cfg.Program.Forge.Kind == "github" {
		ends = oauth.GitHub(web, github.APIBase(web))
	}
	return &oauth.Provider{Endpoints: ends, ClientID: cfg.ForgeClientID, SecretFile: cfg.ForgeClientSecretFile, HTTP: &http.Client{Timeout: 30 * time.Second}}
}

// templateDoors signs in, for each job template with a hub tool, its own
// agent at the hub, with the token kept for it in the agent token folder:
// a token made with `workspace: installs`, which the gate alone holds and
// confines to each run's install (GRF-5012). A template whose agent cannot
// sign in is set aside, and the rest run.
func templateDoors(ctx context.Context, cfg config.Config) map[string]vantage.Door {
	doors := map[string]vantage.Door{}
	var aside []program.Broken
	for _, t := range cfg.Program.Agents {
		if t.Live() || !t.HubTools() {
			continue
		}
		fail := func(err error) { aside = append(aside, program.Broken{Name: t.Name, Why: err.Error()}) }
		file := filepath.Join(cfg.AgentTokenDir, t.Name)
		raw, err := os.ReadFile(file)
		if err != nil {
			// The entry says how to give it, as its setup (GRF-6010).
			fail(fmt.Errorf("its agent's token: make an automation token with workspace: installs in the Vantage hub, and have the estate's secret store put it at %s, where Graft reads it when it starts: %w", file, err))
			continue
		}
		a := vantage.NewAgent(cfg.VantageURL, strings.TrimSpace(string(raw)))
		if err := a.Open(ctx); err != nil {
			fail(fmt.Errorf("its agent's sign-in at vantage: %w", err))
			continue
		}
		doors[t.Name] = a
	}
	for _, b := range aside {
		cfg.Program.SetAside(b.Name, b.Why)
	}
	return doors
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

// serveWorkspace serves the work directory to Graft. It runs in a
// container of its own that holds no credential: beside Graft, or in a
// sandbox, where it takes the token Graft gave that sandbox.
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

// packs is the estate's Toolshed, where Graft names one: what each person
// holds in their sessions (ORC-0080).
func packs(cfg config.Config) desk.Packs {
	if cfg.ToolshedURL == "" {
		return nil
	}
	return toolshed.New(cfg.ToolshedURL, cfg.ToolshedToken)
}

// watchShipped reads what Vantage ships every five minutes, and stops
// Graft when it changed since the load, so its next start loads the new
// jobs: the program is read once, at start. A read that fails changes
// nothing; a member that could not be read at start and now can is a
// change.
func watchShipped(ctx context.Context, log *slog.Logger, vt *vantage.Client, loaded map[string]string, stop func()) {
	tick := time.NewTicker(5 * time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		read, cancel := context.WithTimeout(ctx, 30*time.Second)
		got, err := vt.Shipped(read)
		cancel()
		if err != nil {
			log.Warn("shipped jobs unread", "product", "vantage", "err", err)
			continue
		}
		if was, ok := loaded["vantage"]; ok && got.Hash() != was {
			log.Info("shipped jobs changed; restarting to load them", "product", "vantage", "release", got.Release)
			stop()
			return
		}
	}
}
