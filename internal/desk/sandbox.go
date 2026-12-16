package desk

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"time"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/runtime"
	"github.com/orchard-suite/graft/internal/store"
)

// A box is the sandbox of one agent session: a conversation, a seat's
// turn, or a template's tests. It runs the agent and the commands the
// session asks of its workspace. It holds no credential of any kind
// (GRF-2009). A box is opened when its session starts and shut when the
// session ends; what a conversation keeps of it, the hub keeps.

// Box is one open sandbox.
type Box struct {
	WS Workspace
	RT runtime.Runtime
	// Address is the sandbox's own network address, where its engine was
	// started before its session was named and so holds no session secret:
	// the gate takes the engine's calls from that address while the
	// session runs (GRF-2009). Empty where the engine holds the secret.
	Address string
	// Timed says the sandbox was started for this session, so Graft keeps
	// its time (GRF-6007) and its record (GRF-1007); false for the one
	// engine beside Graft. Run is the sandbox's id at its service.
	Timed bool
	Run   string
	// Lost says the sandbox stopped answering; nil where nothing watches.
	Lost func() bool
	// Close shuts the sandbox and drops everything in it.
	Close func(ctx context.Context)
	// Held is what finds the sandbox again, for the next Graft to rejoin
	// after this one stops (GRF-1005); nil where the service cannot.
	Held map[string]string
}

// Rejoins is a sandbox service that finds a sandbox a stopping Graft left
// standing by what its box held, and answers its box without starting
// anything (GRF-1005).
type Rejoins interface {
	Rejoin(ctx context.Context, f BoxFor, held map[string]string) (*Box, error)
}

// BoxFor names the session a box is for.
type BoxFor struct {
	// Request is the session's key in the store: a conversation, a seat,
	// or a template's test.
	Request string
	// Stage is what the box is for: conversation, seat, scratch, or test.
	Stage string
	// Key is the agent session's key.
	Key string
	// Home is the session's directory inside the box.
	Home string
	// Image is the image the agent's sandbox starts from, where its
	// template names one (GRF-5009); empty for the estate's own. Template
	// names that template.
	Image    string
	Template string
	// For is who the session works for, and Entity the catalog entry it
	// is about: its template's.
	For    string
	Entity string
	// Secret is the session's own secret, the one thing the sandbox
	// presents to the gate: its engine calls the model with it, and the
	// agent's handle calls tools with it (GRF-2009). It reaches nothing
	// but Graft's handle port.
	Secret string
	// Reach are the hosts the session's template lets its sandbox reach
	// besides Graft, for the estate's network policy to read.
	Reach []string
	// Scratch is a seat's computer (GRF-1004): a sandbox from the estate's
	// scratch template, with no network, no engine, and no secret, on no
	// catalog entry. A service that cannot start one refuses it.
	Scratch bool
	// Ceiling is the most memory and CPU a conversation's sandbox may use
	// (ORC-0077 point 15), set on the container its agent runs in; zero
	// leaves the estate's own.
	Ceiling program.Ceiling
}

// ErrNoScratch is a scratch sandbox asked of a service that starts none.
var ErrNoScratch = errors.New("this Graft's sandboxes cannot start a scratch computer: it needs GRAFT_SANDBOX=agent-sandbox and GRAFT_SANDBOX_SCRATCH_TEMPLATE")

// What a sandbox could not start for lacking, of the setup an estate gives
// its agent templates (GRF-6010).
const (
	// LacksSandbox is the sandbox service refusing the sandbox: it holds
	// no template of that name, does not let Graft make one from it, or
	// refuses what the template asks for, such as its image.
	LacksSandbox = "sandbox"
)

// Unready is a sandbox that could not start for a piece of the estate's
// setup it lacks, which Lacks names.
type Unready struct {
	Lacks string
	Err   error
}

func (u *Unready) Error() string { return u.Err.Error() }
func (u *Unready) Unwrap() error { return u.Err }

// Sandboxes opens boxes.
type Sandboxes interface {
	Open(ctx context.Context, f BoxFor) (*Box, error)
}

// Usage is what a sandbox uses at one reading.
type Usage struct {
	MemoryBytes   int64
	CPUMillicores int64
}

// Measures is a sandbox service that reads what each standing sandbox
// uses now, by its id at the service. Graft keeps the most each used on
// its record (GRF-1007). A service that cannot leaves this out, and a
// record carries no peaks.
type Measures interface {
	Usage(ctx context.Context) (map[string]Usage, error)
}

// Kills is a sandbox service that says whether a sandbox's agent was
// killed for passing its memory ceiling (ORC-0077 point 15), by the
// sandbox's id at the service. A service that cannot leaves this out, and
// a sandbox that stops says only that it stopped.
type Kills interface {
	CeilingKilled(ctx context.Context, run string) (bool, error)
}

// sessionLives is the longest a session's secret is taken: past it, the
// gate refuses the session whatever it says.
const sessionLives = 24 * time.Hour

// How a template's newest sandbox start went, as its mark keeps it: the
// setup its entry lists reads it, so a piece the estate took away after
// its tests passed shows missing (GRF-6010).
const (
	startedFine        int64 = 1
	startLackedSandbox int64 = 3
)

// startMark names the mark of how a template's newest sandbox start went.
func startMark(template string) string { return "sandbox-start:" + template }

// openBox opens a session's box, and keeps how a template's start went.
func (d *Desk) openBox(ctx context.Context, f BoxFor, t *program.Template) (*Box, error) {
	box, err := d.newBox(ctx, f)
	if t == nil {
		return box, err
	}
	went := startedFine
	var unready *Unready
	switch {
	case errors.As(err, &unready) && unready.Lacks == LacksSandbox:
		went = startLackedSandbox
	case err != nil:
		// A start that failed for anything else says nothing of the setup.
		return box, err
	}
	if merr := d.store.SetMark(context.WithoutCancel(ctx), startMark(t.Name), went); merr != nil {
		d.log.Warn("how a template's sandbox started not kept", "template", t.Key(), "error", merr)
	}
	return box, err
}

// onTemplate names a conversation's box from its template's image, reach,
// and catalog entry, where it runs on one.
func onTemplate(f BoxFor, t *program.Template) BoxFor {
	if t != nil {
		f.Image, f.Template, f.Reach = t.Image, t.Name, t.Reach
		f.Entity = program.TemplateEntity(t.Name)
	}
	return f
}

// openSession makes a session's secret and keeps its hash, for owner.
func (d *Desk) openSession(ctx context.Context, owner string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	secret := hex.EncodeToString(b)
	return secret, d.store.OpenSession(ctx, HashSecret(secret), owner, d.now().Add(sessionLives))
}

// SessionAt is who the session that runs at a sandbox's address is for.
func (d *Desk) SessionAt(ctx context.Context, address string) (string, error) {
	owner, err := d.store.SessionAt(ctx, address)
	if errors.Is(err, store.ErrNotFound) {
		return "", ErrNoHandle
	}
	return owner, err
}

// Session is who a session's secret was given for, while the session runs.
func (d *Desk) Session(ctx context.Context, secret string) (string, error) {
	if secret == "" {
		return "", ErrNoHandle
	}
	owner, err := d.store.Session(ctx, HashSecret(secret))
	if errors.Is(err, store.ErrNotFound) {
		return "", ErrNoHandle
	}
	return owner, err
}

// Shared is the sandbox of a Graft that runs its engine and its workspace
// beside it in one pod: every session uses the same two, each in its own
// directory. It fits an estate where everyone who may ask is trusted with
// everything any conversation reads. Shutting a box stops its agent session and
// removes its directory.
type Shared struct {
	Workspace Workspace
	Runtime   runtime.Runtime
}

// ErrOneImage is a session that asks for an image of its own from the
// shared sandbox, which runs every session in the one engine beside Graft.
var ErrOneImage = errors.New("this Graft runs every agent in the one engine beside it, and a template names an image of its own: give it a sandbox service that starts one")

func (s *Shared) Open(_ context.Context, f BoxFor) (*Box, error) {
	if f.Scratch {
		return nil, ErrNoScratch
	}
	if f.Image != "" {
		return nil, ErrOneImage
	}
	return &Box{WS: s.Workspace, RT: localDirs{s.Runtime}, Close: func(ctx context.Context) {
		_ = s.Runtime.Stop(ctx, f.Key)
		_ = s.Workspace.Remove(ctx, f.Home)
	}}, nil
}

// localDirs makes a session's directory exist on the runner's side before
// the agent runs: a runtime driven from here names a session's directory
// by its own working directory. The directory stays empty here; the clone
// is the workspace's.
type localDirs struct{ runtime.Runtime }

func (l localDirs) Run(ctx context.Context, s runtime.Session, out io.Writer) (runtime.Usage, error) {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return runtime.Usage{}, err
	}
	return l.Runtime.Run(ctx, s, out)
}

// HashSecret is how a handle's secret is kept: never as itself.
func HashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}
