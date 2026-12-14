package claude

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/orchard-suite/graft/internal/runtime"
)

// Request is one prompt to a keyed session, as the engine takes it.
type Request struct {
	Dir      string        `json:"dir"`
	Key      string        `json:"key,omitempty"`
	Model    string        `json:"model"`
	MaxTurns int           `json:"maxTurns,omitempty"`
	Timeout  time.Duration `json:"timeout"`
	Prompt   string        `json:"prompt"`
	// Token is the session's secret, Claude Code's key to the gate. Empty,
	// the engine's own environment's stands, or none where the gate knows
	// the sandbox by its address.
	Token string `json:"token,omitempty"`
	// Env are variables the agent is given besides the engine's own.
	Env map[string]string `json:"env,omitempty"`
	// Private writes only the tools the agent called to the log (GRF-5014).
	Private bool `json:"private,omitempty"`
	// Events writes every event of the run whole, as event lines (GRF-6011).
	Events bool `json:"events,omitempty"`
}

// Attach takes up the key's run where its reader left it: from byte From
// of what it printed.
type Attach struct {
	Key  string `json:"key"`
	From int64  `json:"from,omitempty"`
}

// Extend moves a running prompt's time limit by Seconds.
type Extend struct {
	Key     string `json:"key"`
	Seconds int64  `json:"seconds"`
}

// Extended is the new end of a run's time limit.
type Extended struct {
	Until time.Time `json:"until"`
}

func requestOf(s runtime.Session) Request {
	return Request{Dir: s.Dir, Key: s.Key, Model: s.Model, MaxTurns: s.MaxTurns, Timeout: s.Timeout, Prompt: s.Prompt, Token: s.Token, Env: s.Env, Private: s.Private, Events: s.Events}
}

// How a run ended.
const (
	EndDone    = "done"
	EndTimeout = "timeout"
	EndFailed  = "failed"
)

// Report is what the engine says of one prompt's run, once Claude Code
// closed it: what its results said it consumed, and how it ended. It is
// the last line of the run's output, so a line the agent wrote is never
// read as the engine's.
type Report struct {
	// Results counts Claude Code's result events: none means it reported
	// nothing.
	Results             int     `json:"results"`
	Model               string  `json:"model,omitempty"`
	CostUSD             float64 `json:"costUsd"`
	Turns               int     `json:"turns"`
	DurationMs          int64   `json:"durationMs"`
	InputTokens         int     `json:"inputTokens"`
	OutputTokens        int     `json:"outputTokens"`
	CacheReadTokens     int     `json:"cacheReadTokens"`
	CacheCreationTokens int     `json:"cacheCreationTokens"`
	// Reason is how Claude Code says its last result ended.
	Reason string `json:"reason,omitempty"`
	End    string `json:"end"`
	Error  string `json:"error,omitempty"`
	// Answer is the last result's text: what the model wrote last.
	Answer string `json:"answer,omitempty"`
}

// reportPrefix starts the report's line.
const reportPrefix = "Run: "

func (r Report) line() string {
	b, _ := json.Marshal(r)
	return reportPrefix + string(b) + "\n"
}

// ReportOf is the report on the output's last line, if it has one.
func ReportOf(out string) (Report, bool) {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if !strings.HasPrefix(last, reportPrefix+"{") {
		return Report{}, false
	}
	var r Report
	if err := json.Unmarshal([]byte(strings.TrimPrefix(last, reportPrefix)), &r); err != nil {
		return Report{}, false
	}
	return r, true
}

// outcome is what the runtime answers of a run's output: what it consumed,
// and how it ended. Output with no report is a run the engine never
// closed: it spent nothing known, and failed.
func outcome(out string, took time.Duration) (runtime.Usage, error) {
	r, ok := ReportOf(out)
	if !ok {
		return runtime.Usage{Duration: took}, fmt.Errorf("claude code: the engine reported nothing of the run")
	}
	u := runtime.Usage{Duration: time.Duration(r.DurationMs) * time.Millisecond}
	if u.Duration <= 0 {
		u.Duration = took
	}
	if r.Results > 0 {
		u.From, u.Model, u.CostUSD, u.Turns, u.Reason = runtime.FromRun, r.Model, r.CostUSD, r.Turns, r.Reason
		u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheCreationTokens = r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheCreationTokens
	}
	switch r.End {
	case EndDone:
		return u, nil
	case EndTimeout:
		return u, runtime.ErrTimeout
	}
	return u, fmt.Errorf("claude code: %s", r.Error)
}
