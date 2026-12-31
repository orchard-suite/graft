// Package desk hosts agent conversations (ORC-0077 point 7): each in a
// sandbox of its own, on the agent template its person picked, with every
// call out of the sandbox passing the gate, which adds its authority after.
// It also opens live sessions for the hub's own agent and tests each template's version. It plans, approves, and lands nothing:
// a conversation lands its own work, the way its repository says.
package desk

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/orchard-suite/platformkit/v3/orrery"
	"golang.org/x/crypto/ssh"

	"github.com/orchard-suite/graft/internal/annals"
	"github.com/orchard-suite/graft/internal/config"
	"github.com/orchard-suite/graft/internal/forge"
	"github.com/orchard-suite/graft/internal/hub"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/seal"
	"github.com/orchard-suite/graft/internal/shell"
	"github.com/orchard-suite/graft/internal/signin"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// Hub is what the desk asks the catalog hub.
type Hub interface {
	Admits(ctx context.Context, address string, grants []program.Grant) (bool, error)
	Report(ctx context.Context, id string, report orrery.ActionReport) error
	CallTool(ctx context.Context, action string, inputs map[string]any, l hub.Lend) (*orrery.ToolAnswer, error)
	PutTemplate(ctx context.Context, t *program.Template, e hub.Entry) error
	SetAside(ctx context.Context, b program.Broken) error
	PutRun(ctx context.Context, r hub.Run) error
	// ModelPrice is a model's price from its catalog entry (GRF-6007).
	ModelPrice(ctx context.Context, model string) (hub.ModelPrice, error)
	RunURL(run string) string
	// AskSandbox asks the run that is a sandbox's record (GRF-1007), which
	// Graft then reports into.
	AskSandbox(ctx context.Context, action, entity, person string, inputs map[string]any) (string, error)
}

// Vantage is what Graft reads back from the Vantage hub before it acts:
// a conversation on the shared host, a live session, an
// install, and a person's switch for a template; and where a quiet
// conversation's files are kept (GRF-1009).
type Vantage interface {
	Shared(ctx context.Context, id string) (vantage.Shared, error)
	Opening(ctx context.Context, id string) (vantage.Shared, error)
	Live(ctx context.Context, id string) (vantage.Live, error)
	Install(ctx context.Context, id, person string) (vantage.Install, error)
	Strongest(ctx context.Context) (string, error)
	Switch(ctx context.Context, template, person string) (vantage.Switch, error)
	// Announce tells the hub which templates exist.
	Announce(ctx context.Context, t vantage.Templates) error
	KeepFiles(ctx context.Context, id string, pack io.Reader) error
	KeptFiles(ctx context.Context, id string) (io.ReadCloser, error)
	HoldAct(ctx context.Context, id string, h vantage.Held) error
	// ToolProgress tells the hub a fact of a carded call (ORC-0085).
	ToolProgress(ctx context.Context, id, call string, p vantage.Progress) error
	// SproutMCP, File, and PutPicture are a chat's Sprout tools, the files
	// its person sent, and the pictures its tools handed its agent
	// (ORC-0063 point 11).
	SproutMCP(ctx context.Context, id string, message []byte) ([]byte, error)
	File(ctx context.Context, path string) (io.ReadCloser, error)
	PutPicture(ctx context.Context, id, typ string, b []byte) (vantage.File, error)
}

// Workspace is where an agent's clone lives and where every command that
// reads it runs. It holds no credential.
type Workspace interface {
	Run(ctx context.Context, log io.Writer, cmd shell.Cmd) (shell.Result, error)
	Put(ctx context.Context, path string, r io.Reader) error
	Get(ctx context.Context, path string, w io.Writer) error
	Remove(ctx context.Context, path string) error
}

// Deps are the things a desk works with.
type Deps struct {
	Store *store.Store
	Forge forge.Forge
	// Vantage is the hub Graft reads conversations, live sessions,
	// and installs back from.
	Vantage Vantage
	// Doors are each workspace job template's own agent at the hub, by
	// the template's name, for its hub tools (GRF-5012).
	Doors map[string]vantage.Door
	// SignIn is the estate's sign-in provider, and Seal what seals the
	// grants a person's consent gives (GRF-2009). Either nil, no tool acts
	// as a person.
	SignIn signin.Provider
	// ForgeSignIn is the forge's own sign-in, which lends git in a
	// conversation its person's sign-in there; nil, none is.
	ForgeSignIn signin.Provider
	Seal        seal.Wrapper
	Sandboxes   Sandboxes
	Hub         Hub
	Annals      *annals.Client
	// Line is the hub's shared line, which the shared host holds where
	// GRAFT_SHARED_HOST is set (ORC-0077 point 4).
	Line SharedLine
	// Packs is what each person holds in their sessions (ORC-0080); nil,
	// a session loads its template alone.
	Packs Packs
	Log   *slog.Logger
}

type Desk struct {
	cfg     config.Config
	prog    *program.Program
	store   *store.Store
	forge   forge.Forge
	vantage Vantage
	doors   map[string]vantage.Door
	signin  signin.Provider
	sealer  seal.Wrapper
	// forgeSignIn is the forge's sign-in; forgePasses each person's pass
	// there, traded one at a time under forgeTrade, since the forge's
	// renewing token is good for one use.
	forgeSignIn signin.Provider
	forgePasses map[string]signin.Pass
	forgeTrade  sync.Mutex
	// passes are the passes the gate holds, until shortly before each ends;
	// products is the client the gate calls a product with. It sets no
	// limit of its own on an answer: a call lasts as long as its caller
	// waits for it, as a call the gate passes through does.
	passes   map[passKey]signin.Pass
	products *http.Client
	// web is the client the gate fetches the public web with (GRF-2015).
	web    *http.Client
	boxes  Sandboxes
	hub    Hub
	annals *annals.Client
	packs  Packs
	log    *slog.Logger
	now    func() time.Time

	// liveKept are the kept copies of live templates that open sessions
	// call by name, version, and mark: a copy never changes under those.
	liveKept sync.Map

	mu sync.Mutex
	// loose are the sandboxes no conversation holds, by their id at the
	// sandbox service: a template's tests.
	loose map[string]bool
	// hosted are the conversations on the shared host whose sandboxes
	// live now, by conversation; line is the hub's shared line.
	hosted map[string]*hosted
	// killed are the conversations whose last sandbox passed its memory
	// ceiling, with that ceiling, until their next sandbox's agent is told.
	killed map[string]string
	// kills are the late ones, as the room tells them.
	kills []RoomKill
	// landKey is the deployment's landing key, which the sign door
	// signs with, read once.
	keyOnce sync.Once
	landKey ssh.Signer
	keyErr  error
	// handleTLS is the handle port's own certificate, read once
	// (HandleTLS): nil until it is, or where this Graft seals nothing.
	handleTLS *HandleTLS
	// hostTLS are the certificates of the hosts the shelf serves the Azure
	// command line, by host, read with it.
	hostTLS map[string]*HandleTLS
	line    SharedLine
	// up is what waits to go up the shared line, while it is held.
	up *upLine
	// askWent is how the newest ask of each sandbox action went, and
	// unasked when the catalog last refused Graft one (GRF-1007).
	askWent map[string]int64
	unasked map[string]time.Time
	// mcpVersions is the protocol version each MCP server a person tool
	// calls said it speaks, by its URL.
	mcpVersions map[string]string
	// mcpNewer says, for each MCP server asked, whether it takes requests
	// with no handshake (Bridge).
	mcpNewer map[string]bool
	// workers are the goroutines Serve started that may hold a sandbox:
	// a conversation's worker, and an admin's asked tests.
	workers sync.WaitGroup
	// testing is held while a template's tests run, so two passes never
	// open the same test sandbox at once; keeping while a pass over the
	// templates runs beside the main loop.
	testing sync.Mutex
	keeping atomic.Bool
	// announced says the conversations' hub took the list of templates since
	// its line last opened.
	announced atomic.Bool
	// testsWait is how often a job's open looks again for its version's
	// tests, while it waits for them.
	testsWait time.Duration
	// roomEvery is how often the room is told; tests shorten it.
	roomEvery time.Duration
	// lookers is whether someone looks at the room now.
	lookers lookers
}

func New(cfg config.Config, deps Deps) *Desk {
	return &Desk{cfg: cfg, prog: cfg.Program, store: deps.Store, forge: deps.Forge, vantage: deps.Vantage, doors: deps.Doors, signin: deps.SignIn, sealer: deps.Seal, passes: map[passKey]signin.Pass{},
		forgeSignIn: deps.ForgeSignIn, forgePasses: map[string]signin.Pass{},
		products: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, web: publicWeb(publicTo(cfg.PrivateRanges)), boxes: deps.Sandboxes, hub: deps.Hub,
		annals: deps.Annals, packs: deps.Packs, log: deps.Log, now: time.Now, loose: map[string]bool{}, hosted: map[string]*hosted{}, killed: map[string]string{}, line: deps.Line, mcpVersions: map[string]string{}, mcpNewer: map[string]bool{},
		askWent: map[string]int64{}, unasked: map[string]time.Time{}, testsWait: 15 * time.Second, roomEvery: roomEvery, lookers: lookers{came: make(chan struct{}, 1)}}
}

// Admin says the person is one of the program's admins: its admins'
// grants let them in, as the hub judged it within the last minute. Nobody
// is where none are named.
func (d *Desk) Admin(ctx context.Context, person string) (bool, error) {
	if len(d.prog.Admins) == 0 {
		return false, nil
	}
	return d.hub.Admits(ctx, person, d.prog.Admins)
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}

// clip cuts s to at most n bytes, the ellipsis it ends with included, at a
// rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n < len("...") {
		return "..."[:max(n, 0)]
	}
	n -= len("...")
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n] + "..."
}
