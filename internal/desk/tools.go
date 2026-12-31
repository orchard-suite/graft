package desk

import (
	"errors"
)

// ErrNoHandle is a handle no conversation holds now.
var ErrNoHandle = errors.New("no conversation holds this handle")

// ErrNoTool is a tool the repository does not declare, or not for that
// environment.
var ErrNoTool = errors.New("the repository declares no such tool")

// ToolInfo is one declared tool, as the agent's CLI lists it.
type ToolInfo struct {
	ID          string                    `json:"id"`
	Title       string                    `json:"title,omitempty"`
	Description string                    `json:"description,omitempty"`
	Tier        string                    `json:"tier"`
	Inputs      map[string]map[string]any `json:"inputs,omitempty"`
	// Environments are the tiers the tool can be called in.
	Environments []string `json:"environments"`
	// Waits says each act of the tool waits for the person's Send, in a
	// live session (ORC-0068).
	Waits bool `json:"waits,omitempty"`
	// Product is the host of the product a tool that acts as the person
	// calls, such as graph.microsoft.com: never its scopes, paths, or
	// credential (ORC-1023 point 10). A caller finds its tools by it.
	Product string `json:"product,omitempty"`
	// Changes says the tool changes something outside the hub; a tool
	// without it only reads.
	Changes bool `json:"changes,omitempty"`
	// TimeoutMs is how long the caller waits for one call, in milliseconds,
	// where the tool's shelf entry says; the gate itself sets no limit.
	TimeoutMs int64 `json:"timeout_ms,omitempty"`
}

// ToolList is the tools a session may call.
type ToolList struct {
	// Default is the environment a call goes to when it names none.
	Default string     `json:"default"`
	Tools   []ToolInfo `json:"tools"`
}

// ToolResult is what one tool call came to.
type ToolResult struct {
	// Evidence is the number the answer was kept under.
	Evidence  int    `json:"evidence"`
	State     string `json:"state"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
	// Act names the act a live session's call waits on, for the hub to
	// send or cancel when its person answers the card (ORC-0068).
	Act string `json:"act,omitempty"`
	// Consent says a live session's call was refused because Graft holds
	// no grant for its person: the hub sends them through the sign-in.
	Consent bool `json:"consent,omitempty"`
	// File is the answer's body where the call asked to save it: the
	// sandbox's command writes it to disk, and the agent never reads it.
	File *ToolFile `json:"file,omitempty"`
}

// ToolFile is a file that crosses between a sandbox and the hub in a hub
// tool's call: its bytes in base64, and its content type.
type ToolFile struct {
	Name string `json:"name,omitempty"`
	Type string `json:"type"`
	Data string `json:"data"`
}
