// Package runtime is the crossing to whatever runs an agent. Graft asks a
// runtime for four things: run a prompt in a directory under a model, a
// turn limit, and a time limit; hand a person's words to the run a session
// is working now; ask a model one question; and stop a session. Each run
// answers what the runtime says it consumed. A run's spend limit is held
// by the gate, not the runtime (GRF-4001).
package runtime

import (
	"context"
	"errors"
	"io"
	"time"
)

// ErrTimeout is a run that hit its time limit. What it left is still there.
var ErrTimeout = errors.New("runtime: the run hit its time limit")

// ErrBudget is a run stopped at its spend limit: the gate refused its next
// model call (GRF-4001). What it wrote is still there, and a later prompt
// with the same key continues the same conversation.
var ErrBudget = errors.New("runtime: the run reached its spend limit")

// Session is one prompt to a keyed session. A later prompt with the same
// key continues the same conversation while the runtime still holds it.
type Session struct {
	Dir      string
	Key      string
	Model    string
	MaxTurns int
	Timeout  time.Duration
	// Budget is the most this one prompt's run may spend, in US dollars; 0
	// sets none. A later prompt to the same session has a budget of its own.
	// The gate holds it; the runtime is never told.
	Budget float64
	Prompt string
	// Token is the session's secret: the engine's key to the gate, which
	// knows the session by it.
	Token string
	// Env are variables the run's agent is given besides the engine's
	// own: where each tool its template serves is on the gate.
	Env map[string]string
	// Private keeps the run's words out of its log: the log names each tool
	// the agent called, never what the agent wrote or sent it (GRF-5014).
	Private bool
	// Events asks for the run's every event whole, as event lines of its
	// output, for its kept conversation (GRF-6011).
	Events bool
	// Attach takes up the key's run already in flight, from byte From of
	// what it printed, rather than starting a prompt (GRF-1005).
	Attach bool
	From   int64
}

// Extends is a runtime that gives a keyed session's running prompt more
// time while it works (GRF-6011 point 5).
type Extends interface {
	// Extend moves the running prompt's time limit by more, and answers its
	// new end.
	Extend(ctx context.Context, key string, more time.Duration) (time.Time, error)
}

// Load is what an agent's computer uses: the CPU it has used in all, and the
// memory it holds now, read at At.
type Load struct {
	At          time.Time `json:"at"`
	CPUMicros   int64     `json:"cpuMicros"`
	MemoryBytes int64     `json:"memoryBytes"`
}

// Loads is a runtime that reads its computer's load (GRF-6011 point 4).
type Loads interface {
	Load(ctx context.Context) (Load, error)
}

// FromRun says a run's spend is the runtime's own report of the run, as it
// closed it.
const FromRun = "run"

// Usage is what the runtime says one prompt's run consumed. Graft never
// estimates it: a run whose end the runtime did not report has no From and
// no spend.
type Usage struct {
	// From says where the figures came from: FromRun, or empty when the
	// runtime reported nothing.
	From string
	// Model is the model the runtime ran, as it names it.
	Model   string
	CostUSD float64
	// The provider's token counts, summed across the run's turns.
	InputTokens         int
	OutputTokens        int
	CacheReadTokens     int
	CacheCreationTokens int
	Turns               int
	// Duration is the runtime's own, or the wall clock where it gave none.
	Duration time.Duration
	// Reason is how the runtime says the run completed, when it says.
	Reason string
}

// Reported says the runtime said what the run spent.
func (u Usage) Reported() bool { return u.From != "" }

// Runtime runs agents.
type Runtime interface {
	// Name is the runtime's name as Annals records it.
	Name() string
	// Run sends the prompt and streams the agent's output to out until the
	// run is idle, and answers what the run consumed, however it ended.
	Run(ctx context.Context, s Session, out io.Writer) (Usage, error)
	// Ask runs one prompt with no session to keep and returns what the
	// model wrote, and what the run consumed.
	Ask(ctx context.Context, s Session) (string, Usage, error)
	// Tell hands words to the run a keyed session is working now, which
	// reads them at its next turn, inside the same run, its budget, and its
	// turns. It is safe for a session that runs nothing: the words then
	// reach nobody, and the caller keeps them for the next prompt.
	Tell(ctx context.Context, key, words string) error
	// Stop ends a keyed session and every command still running in it. A
	// later prompt with the same key continues its conversation. It is safe
	// for a session that is gone.
	Stop(ctx context.Context, key string) error
}
