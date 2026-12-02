package program

import (
	"fmt"
	"strings"
)

// ClaudeModel refuses a model that is not a Claude model: Graft's agents
// run on Claude Code, which runs no other provider's (GRF-4001). A model
// is named by its id, as the catalog keys it.
func ClaudeModel(model string) error {
	if !strings.HasPrefix(model, "claude-") {
		return fmt.Errorf("%q is not a Claude model: Graft's agents run on Claude Code, which runs Claude models alone; name one by its id, such as claude-sonnet-5-5 (GRF-4001)", model)
	}
	return nil
}
