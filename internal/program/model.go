package program

import (
	"fmt"
	"slices"
	"strings"
)

// Strongest is the model a job template names to run on whichever model
// its estate calls strongest at each run: the hub's install answers
// which.
const Strongest = "strongest"

// ClaudeModel refuses a model that is not a Claude model: Graft's agents
// run on Claude Code, which runs no other provider's (GRF-4001). A model
// is named by its id, as the catalog keys it.
func ClaudeModel(model string) error {
	if !strings.HasPrefix(model, "claude-") {
		return fmt.Errorf("%q is not a Claude model: Graft's agents run on Claude Code, which runs Claude models alone; name one by its id, such as claude-sonnet-5-5 (GRF-4001)", model)
	}
	return nil
}

// Serves refuses a model t may not run on: a Claude model for every
// template, and for a judge also one of the models of other makers the
// program names in judges (GRF-4001 point 4).
func (p *Program) Serves(t *Template, model string) error {
	err := ClaudeModel(model)
	if err == nil || (t != nil && t.Judge && slices.Contains(p.Judges, model)) {
		return nil
	}
	if t != nil && t.Judge {
		return fmt.Errorf("%q is neither a Claude model nor one the program file's judges names (GRF-4001 point 4)", model)
	}
	return err
}
