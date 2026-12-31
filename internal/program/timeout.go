package program

import (
	"fmt"
	"strings"
	"time"
)

// CallTimeout is how long an agent waits for one call of a served tool
// whose shelf entry names no timeout.
const CallTimeout = 5 * time.Minute

// The bounds of a shelf tool's timeout: Claude Code reads no limit under a
// second, and a call holds its agent's turn, and its sandbox, until it
// answers.
const (
	minCallTimeout = time.Second
	maxCallTimeout = 30 * time.Minute
)

// checkTimeout checks how long a call of the tool may take, and that the
// product's own limit, on its card, runs out first: the product then says
// why it gave up, where an agent that stopped waiting knows nothing.
func (s *ShelfTool) checkTimeout() error {
	wait := CallTimeout
	if s.Timeout != "" {
		d, err := time.ParseDuration(strings.TrimSpace(s.Timeout))
		if err != nil || d < minCallTimeout || d > maxCallTimeout {
			return fmt.Errorf("tool %s: timeout %q: want how long an agent waits for one call, from 1s to 30m, as 10m", s.ID, s.Timeout)
		}
		switch {
		case s.HubOnly:
			return fmt.Errorf("tool %s: timeout: only the hub calls a hub_only tool, and it waits as long as it chooses", s.ID)
		case s.Authority == AsForge || s.Serve != nil && (s.Serve.Kubeconfig != "" || s.Serve.Azure != ""):
			return fmt.Errorf("tool %s: timeout: its client is a command line, which sets its own limit; drop timeout", s.ID)
		case s.Authority == AsPublic:
			return fmt.Errorf("tool %s: timeout: the gate bounds each read of the public web itself; drop timeout", s.ID)
		}
		wait = d
	}
	if s.Card == nil {
		return nil
	}
	if limit, _ := s.Card.LimitOf(); limit >= wait {
		said := "timeout " + strings.TrimSpace(s.Timeout)
		if s.Timeout == "" {
			said = "the 5m an agent waits where the tool names no timeout"
		}
		return fmt.Errorf("tool %s: card limit %s is the product's own limit on one call, and %s ends the call no later than that; set the tool's timeout past it, with room for a wait in the product's queue", s.ID, strings.TrimSpace(s.Card.Limit), said)
	}
	return nil
}

// CallTimeout is how long an agent waits for one call of the tool.
func (tool *TemplateTool) CallTimeout() time.Duration {
	if tool.Timeout > 0 {
		return tool.Timeout
	}
	return CallTimeout
}
