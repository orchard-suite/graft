// Package config reads Graft's settings from the environment: where it
// listens, where it keeps things, and the addresses and credentials of what
// it talks to. How it works (repositories, lanes, limits) is the program
// file's, not the environment's.
package config

import (
	"fmt"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/auth"
	"github.com/orchard-suite/graft/internal/program"
)

// How Graft signs in to its database.
const (
	DatabasePassword = "password"
	DatabaseAzure    = "azure"
)

// The sign-in providers and seals Graft has adapters for.
const (
	SignInEntra = "entra"
	SealFile    = "file"
	SealAzure   = "azure"
)

// Where an agent session runs.
const (
	SandboxShared     = "shared"
	SandboxKubernetes = "kubernetes"
	SandboxAgent      = "agent-sandbox"
)

// sandboxStarter is the kind that asked the hub's job starter for each
// sandbox, which Graft runs no more (GRF-1007).
const sandboxStarter = "starter"

type Config struct {
	// Program is the program file, read once at start.
	Program *program.Program

	// Listen is the page's port, behind the front door. APIListen is the
	// token port, for intake apps. HandleListen is the loopback port the
	// agent's CLI calls, and HandleURL is how the CLI reaches it.
	Listen       string
	APIListen    string
	HandleListen string
	HandleURL    string
	// AuthMode says how the page's person is known.
	AuthMode auth.Mode
	// IntakeTokenDir holds one file per intake app, named for the app,
	// whose content is the app's token. Empty serves no token port.
	IntakeTokenDir string
	// EventsListen is the events port, where the estate's broker delivers
	// the events Graft hears (GRF-5010). EventsTokenDir holds one file per
	// sender, named for it, whose content is the bearer token it sends.
	// Empty serves no events port.
	EventsListen   string
	EventsTokenDir string
	// LiveSender names the one sender on the events port that may open,
	// end, and answer the acts of live sessions: the Vantage hub, by its
	// token file's name in EventsTokenDir (ORC-0063). An open answers a
	// session's secret, so no other sender may ask for one. Empty opens no
	// live session.
	LiveSender string
	// SeatEngine is the seats' engine, host:port, where Sprout's turns run
	// with no sandbox (ORC-0071); SeatTokenFile holds the token Graft
	// calls it with. SeatGate is the gate's model door as that engine
	// reaches it, and SeatSlots how many turns run at once. An empty
	// SeatEngine runs no seat.
	SeatEngine string
	// SeatTemplate is the agent template Sprout's turns run on, each
	// conversation in a sandbox of its own (ORC-0077); it takes the place
	// of SeatEngine. Empty runs seats on SeatEngine, where one is set.
	SeatTemplate string
	// SharedHost makes this Graft its hub's shared host (ORC-0077 point
	// 4): the leader holds the hub's shared line and runs each person's
	// conversation in a sandbox of its own, on the estate's own sandbox
	// image, whose engine is always this Graft's.
	SharedHost    bool
	SeatTokenFile string
	SeatGate      string
	SeatSlots     int
	// ConsentReturn are the origins Graft may send a person back to after
	// their pass through the sign-in provider: the Vantage hub's, unless
	// GRAFT_CONSENT_RETURN names others.
	ConsentReturn []string

	// DatabaseURL is the Postgres database Graft keeps everything in
	// (ORC-3002). DatabaseAuth says how it signs in: with the URL's own
	// password, or as the pod's Azure workload identity, whose token is
	// the password.
	DatabaseURL  string
	DatabaseAuth string

	// DataDir is where a Graft before Postgres kept its SQLite file, its
	// files, and its logs; the mover reads it once. RepoDir holds the runner's
	// own clones, the only place it runs git. WorkDir is the agent's: the
	// runner reaches it only through the workspace at WorkspaceURL.
	DataDir string
	RepoDir string
	// EngineSocket is where the agents' engine answers, in the shared
	// kind: its container's socket. Unset, as on a laptop, the engine runs
	// in Graft's own process.
	EngineSocket string
	WorkDir      string
	WorkspaceURL string

	// Sandbox says where an agent session runs. "shared": the engine and
	// the workspace beside Graft in one pod, one directory per session.
	// "kubernetes": a pod of its own per session, made from SandboxPodFile
	// in SandboxNamespace, reached at SandboxPort, and deleted when the
	// session ends.
	Sandbox          string
	SandboxPodFile   string
	SandboxNamespace string
	SandboxPort      int
	SandboxStartWait time.Duration
	// SandboxIdle is how long a sandbox Graft asked for may stand with no
	// session of the leading Graft holding it and no waiting run keeping
	// it, before Graft ends it (GRF-1004).
	SandboxIdle time.Duration
	// With the agent-sandbox kind, Graft makes each sandbox itself, in
	// SandboxNamespace, from a SandboxTemplate the estate owns there
	// (GRF-1007): SandboxTemplate names the one for Graft's own sessions
	// (an agent template's is SandboxTemplate-<discipline>, or the one its
	// file names), SandboxImage their engine's image where the estate's
	// template leaves it to Graft, and SandboxLives how long one may live.
	SandboxTemplate string
	SandboxImage    string
	SandboxLives    time.Duration
	// SandboxSpares is how many sandboxes of the estate's own template and
	// image wait ready for a start to take (GRF-1008); zero keeps none.
	SandboxSpares int
	// SandboxScratchTemplate is the SandboxTemplate a Sprout seat's
	// computer starts from: no network, no engine, no secret (GRF-1004).
	// Empty gives seats no computer.
	SandboxScratchTemplate string
	// SandboxScratchImage is the image a seat's computer starts from, such
	// as Graft's lean runtime base (ORC-0075); empty is SandboxImage.
	SandboxScratchImage string
	// SandboxWarmTemplate is the SandboxTemplate a repository's warm
	// build runs in: the one sandbox that mounts the warm archives to
	// write (GRF-1006).
	SandboxWarmTemplate string
	// WarmDir is where the warm archives sit inside every sandbox; empty
	// makes no warm build. WarmKeep is how many each repository keeps, and
	// WarmLimit how long one warm build may run.
	WarmDir   string
	WarmKeep  int
	WarmLimit time.Duration

	// The forge credential: a GitHub App, or one token in a file.
	GitHubAppID      string
	GitHubAppKeyFile string
	ForgeTokenFile   string

	// SigningKeyFile is the SSH private key the runner signs landing proofs
	// with, a mounted file. Empty, a repository whose release config names
	// a check does not land.
	SigningKeyFile string

	// The gate (GRF-2009). ModelURL is the model provider's API, and
	// ModelKeyFile its credential, which only Graft's container mounts;
	// ModelKeyHeader carries it, x-api-key or authorization. A sandbox's
	// engine calls the model through the handle port.
	ModelURL       string
	ModelKeyFile   string
	ModelKeyHeader string
	// SignIn is the estate's sign-in provider, for a tool that acts as the
	// person: entra, or empty for none. SignInTenant, SignInAuthority,
	// SignInBlueprint, SignInClient, and SignInScope describe it.
	SignIn          string
	SignInTenant    string
	SignInAuthority string
	SignInBlueprint string
	SignInClient    string
	SignInScope     string
	// Seal is what seals a person's grants: azure (a Key Vault key at
	// SealKeyURL) or file (a key at SealKeyFile).
	Seal        string
	SealKeyFile string
	SealKeyURL  string

	ScreenModel        string
	InvestigateModel   string
	BuildModel         string
	InvestigateTurns   int
	BuildTurns         int
	InvestigateTimeout time.Duration
	BuildTimeout       time.Duration
	// RunCeiling is the longest a person may give one agent run, all its
	// time added up (GRF-6011 point 5).
	RunCeiling time.Duration
	// QuietAfter is how long a run may go with no event and almost no CPU
	// before it is quiet (GRF-6011 point 4).
	QuietAfter time.Duration
	// BuildRounds is how many times a build may go back to its agent.
	BuildRounds int
	// PipelineWait is how long a landed commit's pipeline may take.
	PipelineWait time.Duration

	// OrreryURL is the catalog hub's machine port. OrreryToken is a machine
	// access token that asks, lends, reports, and reads targets.
	// OrreryPushToken is a source token that declares actions and writes
	// entities. OrreryPublicURL is where a person opens the hub.
	OrreryURL       string
	OrreryToken     string
	OrreryPushToken string
	OrreryPublicURL string

	// VantageURL is the Vantage hub where a request's ticket is kept as
	// an item; VantageToken is Graft's own automation token there, pinned
	// to the workspace its work kinds live in, signing in Graft's agent
	// (GRF-5007).
	VantageURL   string
	VantageToken string
	// AgentTokenDir holds one file for each agent template run on items,
	// and for each workspace job with a hub tool, named for it, holding an
	// automation token that signs in the template's own agent: pinned to
	// its workspace for a template run on items (GRF-5009), made with
	// `workspace: installs` for a job (GRF-5012). Required when the program
	// names such a template.
	AgentTokenDir string
	// DispatchURL is the incident desk's API port and DispatchToken a token
	// it issued. Either empty, Graft checks no incident and tells nobody.
	DispatchURL   string
	DispatchToken string

	// AnnalsURL is the API of Annals, the audit log, and AnnalsToken its token for
	// Graft. Either empty, no event is posted.
	AnnalsURL   string
	AnnalsToken string

	// OTLPEndpoint is the OTLP/HTTP receiver the requests' metrics go to;
	// empty sends none. MetricsEvery is how often.
	OTLPEndpoint string
	MetricsEvery time.Duration

	// FaroURL and FaroKey are where the page's browser telemetry is
	// relayed, and its key; either empty, each batch is taken and dropped.
	FaroURL string
	FaroKey string

	// PublicURL is where a person opens Graft.
	PublicURL string
}

// FromEnv reads every setting and the program file. It fails on anything
// Graft cannot work without, so a half-configured Graft never starts.
func FromEnv() (Config, error) {
	c := Config{
		Listen:                 env("GRAFT_LISTEN", ":8080"),
		APIListen:              env("GRAFT_API_LISTEN", ":8081"),
		HandleListen:           env("GRAFT_HANDLE_LISTEN", "127.0.0.1:8082"),
		IntakeTokenDir:         os.Getenv("GRAFT_INTAKE_TOKEN_DIR"),
		EventsListen:           env("GRAFT_EVENTS_LISTEN", ":8083"),
		EventsTokenDir:         os.Getenv("GRAFT_EVENTS_TOKEN_DIR"),
		LiveSender:             os.Getenv("GRAFT_LIVE_SENDER"),
		SeatEngine:             os.Getenv("GRAFT_SEAT_ENGINE"),
		SeatTemplate:           os.Getenv("GRAFT_SEAT_TEMPLATE"),
		SharedHost:             os.Getenv("GRAFT_SHARED_HOST") == "true",
		SeatTokenFile:          os.Getenv("GRAFT_SEAT_TOKEN_FILE"),
		SeatGate:               os.Getenv("GRAFT_SEAT_GATE"),
		DatabaseURL:            os.Getenv("GRAFT_DATABASE_URL"),
		DatabaseAuth:           env("GRAFT_DATABASE_AUTH", DatabasePassword),
		DataDir:                env("GRAFT_DATA_DIR", "data"),
		EngineSocket:           os.Getenv("GRAFT_ENGINE_SOCKET"),
		RepoDir:                env("GRAFT_REPO_DIR", "repos"),
		WorkDir:                env("GRAFT_WORK_DIR", "work"),
		WorkspaceURL:           env("GRAFT_WORKSPACE_URL", "http://127.0.0.1:8090"),
		Sandbox:                env("GRAFT_SANDBOX", SandboxShared),
		SandboxPodFile:         os.Getenv("GRAFT_SANDBOX_POD_FILE"),
		SandboxNamespace:       os.Getenv("GRAFT_SANDBOX_NAMESPACE"),
		SandboxTemplate:        env("GRAFT_SANDBOX_TEMPLATE", "graft"),
		SandboxImage:           os.Getenv("GRAFT_SANDBOX_IMAGE"),
		SandboxScratchTemplate: os.Getenv("GRAFT_SANDBOX_SCRATCH_TEMPLATE"),
		SandboxScratchImage:    os.Getenv("GRAFT_SANDBOX_SCRATCH_IMAGE"),
		SandboxWarmTemplate:    os.Getenv("GRAFT_SANDBOX_WARM_TEMPLATE"),
		WarmDir:                os.Getenv("GRAFT_WARM_DIR"),
		GitHubAppID:            os.Getenv("GRAFT_GITHUB_APP_ID"),
		GitHubAppKeyFile:       os.Getenv("GRAFT_GITHUB_APP_KEY_FILE"),
		ForgeTokenFile:         os.Getenv("GRAFT_FORGE_TOKEN_FILE"),
		SigningKeyFile:         os.Getenv("GRAFT_SIGNING_KEY_FILE"),
		ModelURL:               strings.TrimRight(env("GRAFT_MODEL_URL", "https://api.anthropic.com"), "/"),
		ModelKeyFile:           os.Getenv("GRAFT_MODEL_KEY_FILE"),
		ModelKeyHeader:         strings.ToLower(env("GRAFT_MODEL_KEY_HEADER", "x-api-key")),
		SignIn:                 os.Getenv("GRAFT_SIGNIN"),
		SignInTenant:           os.Getenv("GRAFT_SIGNIN_TENANT"),
		SignInAuthority:        os.Getenv("GRAFT_SIGNIN_AUTHORITY"),
		SignInBlueprint:        os.Getenv("GRAFT_SIGNIN_BLUEPRINT"),
		SignInClient:           os.Getenv("GRAFT_SIGNIN_CLIENT"),
		SignInScope:            os.Getenv("GRAFT_SIGNIN_SCOPE"),
		Seal:                   os.Getenv("GRAFT_SEAL"),
		SealKeyFile:            os.Getenv("GRAFT_SEAL_KEY_FILE"),
		SealKeyURL:             os.Getenv("GRAFT_SEAL_KEY_URL"),
		ScreenModel:            env("GRAFT_SCREEN_MODEL", "claude-haiku-5-5"),
		InvestigateModel:       env("GRAFT_INVESTIGATE_MODEL", "claude-sonnet-5-5"),
		BuildModel:             env("GRAFT_BUILD_MODEL", "claude-sonnet-5-5"),
		OrreryURL:              strings.TrimRight(os.Getenv("GRAFT_ORRERY_URL"), "/"),
		OrreryToken:            os.Getenv("GRAFT_ORRERY_TOKEN"),
		OrreryPushToken:        os.Getenv("ORRERY_PUSH_TOKEN"),
		OrreryPublicURL:        strings.TrimRight(os.Getenv("GRAFT_ORRERY_PUBLIC_URL"), "/"),
		VantageURL:             strings.TrimRight(os.Getenv("GRAFT_VANTAGE_URL"), "/"),
		VantageToken:           os.Getenv("GRAFT_VANTAGE_TOKEN"),
		AgentTokenDir:          os.Getenv("GRAFT_VANTAGE_AGENT_TOKEN_DIR"),
		DispatchURL:            strings.TrimRight(os.Getenv("GRAFT_DISPATCH_URL"), "/"),
		DispatchToken:          os.Getenv("GRAFT_DISPATCH_TOKEN"),
		AnnalsURL:              os.Getenv("GRAFT_ANNALS_URL"),
		AnnalsToken:            os.Getenv("GRAFT_ANNALS_TOKEN"),
		OTLPEndpoint:           os.Getenv("GRAFT_OTLP_ENDPOINT"),
		FaroURL:                os.Getenv("FARO_URL"),
		FaroKey:                os.Getenv("FARO_API_KEY"),
		PublicURL:              strings.TrimRight(os.Getenv("GRAFT_PUBLIC_URL"), "/"),
	}
	c.HandleURL = env("GRAFT_HANDLE_URL", "http://"+c.HandleListen)
	c.ConsentReturn = origins(os.Getenv("GRAFT_CONSENT_RETURN"), c.VantageURL)
	var err error
	if c.AuthMode, err = auth.ParseMode(os.Getenv("GRAFT_AUTH_MODE")); err != nil {
		return c, err
	}
	if c.InvestigateTimeout, err = durationEnv("GRAFT_INVESTIGATE_TIMEOUT", 45*time.Minute); err != nil {
		return c, err
	}
	if c.BuildTimeout, err = durationEnv("GRAFT_BUILD_TIMEOUT", 2*time.Hour); err != nil {
		return c, err
	}
	if c.RunCeiling, err = durationEnv("GRAFT_RUN_CEILING", 4*time.Hour); err != nil {
		return c, err
	}
	if c.QuietAfter, err = durationEnv("GRAFT_QUIET_AFTER", 10*time.Minute); err != nil {
		return c, err
	}
	if c.WarmKeep, err = intEnv("GRAFT_WARM_KEEP", 3); err != nil {
		return c, err
	}
	if c.WarmLimit, err = durationEnv("GRAFT_WARM_LIMIT", 90*time.Minute); err != nil {
		return c, err
	}
	if c.PipelineWait, err = durationEnv("GRAFT_PIPELINE_WAIT", 30*time.Minute); err != nil {
		return c, err
	}
	if c.MetricsEvery, err = durationEnv("GRAFT_METRICS_EVERY", 30*time.Second); err != nil {
		return c, err
	}
	if c.InvestigateTurns, err = intEnv("GRAFT_INVESTIGATE_TURNS", 150); err != nil {
		return c, err
	}
	if c.BuildTurns, err = intEnv("GRAFT_BUILD_TURNS", 400); err != nil {
		return c, err
	}
	if c.BuildRounds, err = intEnv("GRAFT_BUILD_ROUNDS", 3); err != nil {
		return c, err
	}
	if c.SeatSlots, err = intEnv("GRAFT_SEAT_SLOTS", 4); err != nil {
		return c, err
	}
	if c.SandboxPort, err = intEnv("GRAFT_SANDBOX_PORT", 8090); err != nil {
		return c, err
	}
	if c.SandboxStartWait, err = durationEnv("GRAFT_SANDBOX_START_WAIT", 5*time.Minute); err != nil {
		return c, err
	}
	if c.SandboxSpares, err = intEnv("GRAFT_SANDBOX_SPARES", 0); err != nil {
		return c, err
	}
	if c.SandboxLives, err = durationEnv("GRAFT_SANDBOX_LIVES", 24*time.Hour); err != nil {
		return c, err
	}
	// A sandbox still starting for a live session is not idle: the
	// default stands past the start wait.
	if c.SandboxIdle, err = durationEnv("GRAFT_SANDBOX_IDLE", max(15*time.Minute, c.SandboxStartWait+5*time.Minute)); err != nil {
		return c, err
	}
	if c.SandboxIdle <= c.SandboxStartWait {
		return c, fmt.Errorf("GRAFT_SANDBOX_IDLE (%s) must be longer than GRAFT_SANDBOX_START_WAIT (%s)", c.SandboxIdle, c.SandboxStartWait)
	}
	file := os.Getenv("GRAFT_PROGRAM_FILE")
	if file == "" {
		return c, fmt.Errorf("GRAFT_PROGRAM_FILE is required: the program file's path")
	}
	if c.Program, err = program.Load(file); err != nil {
		return c, err
	}
	return c, c.check()
}

// check refuses a setup Graft cannot work in.
func (c Config) check() error {
	var missing []string
	need := func(name, value string) {
		if value == "" {
			missing = append(missing, name)
		}
	}
	need("GRAFT_DATABASE_URL", c.DatabaseURL)
	if c.DatabaseAuth != DatabasePassword && c.DatabaseAuth != DatabaseAzure {
		return fmt.Errorf("GRAFT_DATABASE_AUTH %q: want %s or %s", c.DatabaseAuth, DatabasePassword, DatabaseAzure)
	}
	need("GRAFT_MODEL_KEY_FILE", c.ModelKeyFile)
	for name, model := range map[string]string{"GRAFT_SCREEN_MODEL": c.ScreenModel, "GRAFT_INVESTIGATE_MODEL": c.InvestigateModel, "GRAFT_BUILD_MODEL": c.BuildModel} {
		if err := program.ClaudeModel(model); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if c.ModelKeyHeader != "x-api-key" && c.ModelKeyHeader != "authorization" {
		return fmt.Errorf("GRAFT_MODEL_KEY_HEADER %q: want x-api-key or authorization", c.ModelKeyHeader)
	}
	switch c.SignIn {
	case "":
	case SignInEntra:
		need("GRAFT_SIGNIN_TENANT", c.SignInTenant)
		need("GRAFT_SIGNIN_BLUEPRINT", c.SignInBlueprint)
		need("GRAFT_SIGNIN_CLIENT", c.SignInClient)
		need("GRAFT_SIGNIN_SCOPE", c.SignInScope)
	default:
		return fmt.Errorf("GRAFT_SIGNIN %q: want %s, or leave it unset", c.SignIn, SignInEntra)
	}
	switch c.Seal {
	case "":
	case SealFile:
		need("GRAFT_SEAL_KEY_FILE", c.SealKeyFile)
	case SealAzure:
		need("GRAFT_SEAL_KEY_URL", c.SealKeyURL)
	default:
		return fmt.Errorf("GRAFT_SEAL %q: want %s or %s", c.Seal, SealAzure, SealFile)
	}
	for _, t := range c.Program.Agents {
		if t.PersonTools() && (c.SignIn == "" || c.Seal == "") {
			return fmt.Errorf("template %s has a tool that acts as the person, so GRAFT_SIGNIN and GRAFT_SEAL are required", t.Name)
		}
	}
	need("GRAFT_ORRERY_URL", c.OrreryURL)
	need("GRAFT_ORRERY_TOKEN", c.OrreryToken)
	need("ORRERY_PUSH_TOKEN", c.OrreryPushToken)
	need("GRAFT_VANTAGE_URL", c.VantageURL)
	need("GRAFT_VANTAGE_TOKEN", c.VantageToken)
	items, jobs, lives := false, false, false
	for _, t := range c.Program.Agents {
		if t.Live() {
			lives = true
			continue
		}
		// A workspace job that calls the hub signs in as its own agent too.
		items, jobs = items || !t.Job() || t.HubTools(), jobs || t.Job()
	}
	if items {
		need("GRAFT_VANTAGE_AGENT_TOKEN_DIR", c.AgentTokenDir)
	}
	if jobs {
		// A job runs only when the broker's fired event reaches Graft.
		need("GRAFT_EVENTS_TOKEN_DIR", c.EventsTokenDir)
	}
	if c.SeatTemplate != "" {
		// A seat's turn opens only on the hub's call, in a sandbox of its
		// conversation's own, which reaches the model only through the gate.
		need("GRAFT_EVENTS_TOKEN_DIR", c.EventsTokenDir)
		need("GRAFT_LIVE_SENDER", c.LiveSender)
		if c.Sandbox == SandboxShared {
			return fmt.Errorf("GRAFT_SEAT_TEMPLATE runs each conversation in a sandbox of its own: it needs GRAFT_SANDBOX=%s or %s", SandboxAgent, SandboxKubernetes)
		}
	}
	if c.SharedHost && c.Sandbox == SandboxShared {
		return fmt.Errorf("GRAFT_SHARED_HOST runs each conversation in a sandbox of its own: it needs GRAFT_SANDBOX=%s or %s", SandboxAgent, SandboxKubernetes)
	}
	if c.SeatEngine != "" && c.SeatTemplate == "" {
		// A seat's turn opens only on the hub's call, and reaches the
		// model only through the gate.
		need("GRAFT_EVENTS_TOKEN_DIR", c.EventsTokenDir)
		need("GRAFT_LIVE_SENDER", c.LiveSender)
		need("GRAFT_SEAT_TOKEN_FILE", c.SeatTokenFile)
		need("GRAFT_SEAT_GATE", c.SeatGate)
	}
	if lives || c.LiveSender != "" {
		// A live session opens only when the hub's call reaches Graft, and
		// only the hub may ask for a session's secret.
		need("GRAFT_EVENTS_TOKEN_DIR", c.EventsTokenDir)
		need("GRAFT_LIVE_SENDER", c.LiveSender)
	}
	app := c.GitHubAppID != "" && c.GitHubAppKeyFile != ""
	switch {
	case app && c.ForgeTokenFile != "":
		return fmt.Errorf("set the GitHub App or GRAFT_FORGE_TOKEN_FILE, not both")
	case app && c.Program.Forge.Kind != "github":
		return fmt.Errorf("a GitHub App signs in to github only; the program's forge is %s: set GRAFT_FORGE_TOKEN_FILE", c.Program.Forge.Kind)
	case !app && c.ForgeTokenFile == "":
		missing = append(missing, "GRAFT_FORGE_TOKEN_FILE (or GRAFT_GITHUB_APP_ID and GRAFT_GITHUB_APP_KEY_FILE)")
	}
	if c.Program.Hours.Schedule != "" && (c.DispatchURL == "" || c.DispatchToken == "") {
		return fmt.Errorf("hours.schedule names an on-call schedule, so GRAFT_DISPATCH_URL and GRAFT_DISPATCH_TOKEN are required")
	}
	if c.SandboxScratchTemplate != "" && (c.Sandbox != SandboxAgent || c.SeatEngine == "") {
		return fmt.Errorf("GRAFT_SANDBOX_SCRATCH_TEMPLATE gives Sprout's seats a computer: it needs GRAFT_SANDBOX=%s and GRAFT_SEAT_ENGINE", SandboxAgent)
	}
	if c.SandboxSpares < 0 || (c.SandboxSpares > 0 && c.Sandbox != SandboxAgent) {
		return fmt.Errorf("GRAFT_SANDBOX_SPARES %d keeps sandboxes ready: it needs GRAFT_SANDBOX=%s and a number from 0", c.SandboxSpares, SandboxAgent)
	}
	if c.WarmDir != "" && !path.IsAbs(c.WarmDir) {
		return fmt.Errorf("GRAFT_WARM_DIR %q: want an absolute path", c.WarmDir)
	}
	if c.WarmDir != "" && c.WarmKeep < 1 {
		return fmt.Errorf("GRAFT_WARM_KEEP %d: keep at least one warm build", c.WarmKeep)
	}
	if c.WarmDir != "" && c.Sandbox == SandboxKubernetes {
		return fmt.Errorf("GRAFT_WARM_DIR makes warm builds, which need GRAFT_SANDBOX=%s or %s", SandboxAgent, SandboxShared)
	}
	if c.WarmDir != "" && c.Sandbox == SandboxAgent && c.SandboxWarmTemplate == "" {
		return fmt.Errorf("GRAFT_WARM_DIR makes warm builds: GRAFT_SANDBOX_WARM_TEMPLATE names the one template that may write them")
	}
	switch c.Sandbox {
	case SandboxShared:
	case SandboxKubernetes:
		need("GRAFT_SANDBOX_POD_FILE", c.SandboxPodFile)
	case SandboxAgent:
	case sandboxStarter:
		return fmt.Errorf("GRAFT_SANDBOX=%s is gone: Graft starts its own sandboxes (GRF-1007). Set GRAFT_SANDBOX=%s, name the sandboxes' namespace in GRAFT_SANDBOX_NAMESPACE and the estate's SandboxTemplate in GRAFT_SANDBOX_TEMPLATE where GRAFT_SANDBOX_JOB_TEMPLATE named it, and drop GRAFT_SANDBOX_STARTER", sandboxStarter, SandboxAgent)
	default:
		return fmt.Errorf("GRAFT_SANDBOX %q: want %s, %s, or %s", c.Sandbox, SandboxShared, SandboxKubernetes, SandboxAgent)
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing: %s", strings.Join(missing, ", "))
	}
	return nil
}

// Workspace is all `graft workspace` reads. Its container holds none of
// the runner's settings, so it must start with none of them set.
type Workspace struct {
	WorkDir string
	Listen  string
	// Claimable lets a workspace that starts with no token take one from
	// the first runner that claims it: a sandbox from a warm pool.
	Claimable bool
	// Token, when set, is the bearer token every call must carry. A
	// sandbox pod's workspace is given one.
	Token string
}

func WorkspaceFromEnv() Workspace {
	return Workspace{
		WorkDir:   env("GRAFT_WORK_DIR", "work"),
		Listen:    env("GRAFT_WORKSPACE_LISTEN", "127.0.0.1:8090"),
		Token:     os.Getenv("GRAFT_WORKSPACE_TOKEN"),
		Claimable: os.Getenv("GRAFT_WORKSPACE_CLAIMABLE") == "true",
	}
}

// origins are the origins of a comma-separated list of addresses, or of
// def alone when the list is empty.
func origins(list, def string) []string {
	if strings.TrimSpace(list) == "" {
		list = def
	}
	var out []string
	for _, a := range strings.Split(list, ",") {
		u, err := url.Parse(strings.TrimSpace(a))
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			continue
		}
		out = append(out, u.Scheme+"://"+u.Host)
	}
	return out
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func durationEnv(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return d, nil
}

func intEnv(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return n, nil
}
