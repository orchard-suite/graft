package store

import (
	"time"
)

// States a run moves through.
const (
	// StateWorking is a run whose agent works now.
	StateWorking = "working"
	// StateDone is a run that finished.
	StateDone = "done"
	// StateFailed is a run that stopped short, its Error saying why.
	StateFailed = "failed"
)

// Run is one run of an agent template that Graft hosts, held while it
// runs: whom it acts for, the template it runs, and the install that fired
// it, for a job.
type Run struct {
	ID        string    `json:"id"`
	UpdatedAt time.Time `json:"updatedAt"`
	State     string    `json:"state"`
	// Person is the sign-in address of whom the run acts for.
	Person string `json:"person"`
	Error  string `json:"error,omitempty"`
	// Template is the agent template the run runs under, at the version it
	// was handed.
	Template *TemplateRef `json:"template,omitempty"`
	// Job is the install that fired the run; nil for a person's own
	// conversation.
	Job *Job `json:"job,omitempty"`
}

// Job is a run an install fired (GRF-5010): the install, as the hub that
// holds it answered when Graft read the conversation back.
type Job struct {
	// Install is the install's id in the hub; Workspace the workspace it
	// is installed in; Mode workspace or personal.
	Install   string `json:"install"`
	Workspace string `json:"workspace"`
	Mode      string `json:"mode"`
	// Person is who a personal job acts for; empty for a workspace job.
	Person string `json:"person,omitempty"`
	// By is who turned the job on: the person, or the workspace's owner.
	By string `json:"by"`
	// Run is the run id the hub gave the fire, which names the run in both
	// places.
	Run string `json:"run"`
	// Acts is how the install lets the job act, suggest or do (GRF-5012).
	Acts string `json:"acts,omitempty"`
}

// TemplateRef is the template a run runs under.
type TemplateRef struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
}

// Switch is a repository's stop switch.
type Switch struct {
	Repo    string    `json:"repo"`
	Stopped bool      `json:"stopped"`
	Reason  string    `json:"reason"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
}
