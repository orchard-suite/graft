package program

import (
	"strings"
	"testing"
	"time"
)

func TestAShelfToolSaysHowLongOneCallMayTake(t *testing.T) {
	card := "card: { label: Ask, limit: %s }\n"
	for name, c := range map[string]struct {
		add  string
		want time.Duration
	}{
		"unset":                         {"", 5 * time.Minute},
		"ten minutes":                   {"timeout: 10m\n", 10 * time.Minute},
		"the most":                      {"timeout: 30m\n", 30 * time.Minute},
		"past the product's limit":      {"timeout: 10m\n" + strings.Replace(card, "%s", "6m30s", 1), 10 * time.Minute},
		"a limit inside the usual wait": {strings.Replace(card, "%s", "2m", 1), 5 * time.Minute},
	} {
		s, err := ParseShelfTool([]byte(c.add + shelfOrrery))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if tool, _ := s.At("write"); tool.CallTimeout() != c.want {
			t.Errorf("%s: a call waits %s, want %s", name, tool.CallTimeout(), c.want)
		}
	}
}

// The product gives up first, so its limit and the agent's wait never
// disagree in silence, whichever of the two the file names.
func TestATimeoutThatCannotHoldIsRefusedWithWhy(t *testing.T) {
	served := "serve: {url: CATALOG_URL}"
	for name, c := range map[string]struct{ add, old, new, why string }{
		"no duration":                        {"timeout: 10\n", "", "", "from 1s to 30m"},
		"nothing":                            {"timeout: 0s\n", "", "", "from 1s to 30m"},
		"past the ceiling":                   {"timeout: 31m\n", "", "", "from 1s to 30m"},
		"the product's limit past it":        {"timeout: 6m\ncard: { label: Ask, limit: 6m30s }\n", "", "", "timeout 6m ends the call no later"},
		"the product's limit at it":          {"timeout: 6m\ncard: { label: Ask, limit: 6m }\n", "", "", "timeout 6m ends the call no later"},
		"the product's limit past the usual": {"card: { label: Ask, limit: 6m30s }\n", "", "", "the 5m an agent waits"},
		"a command line's own limit":         {"timeout: 10m\n", served, "serve: {kubeconfig: catalog}", "sets its own limit"},
		"a tool the hub alone calls":         {"timeout: 10m\nhub_only: true\n", served + "\n", "", "only the hub calls"},
	} {
		src := c.add + strings.Replace(shelfOrrery, c.old, c.new, 1)
		if _, err := ParseShelfTool([]byte(src)); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAWiringSaysHowLongACallOfTheMembersToolMayTake(t *testing.T) {
	p := estate(t, "", nil, map[string]string{"hub": hubWiring + "timeout: 10m\n"}, shipsShop)
	hub := p.ShelfTool("hub")
	if hub == nil {
		t.Fatalf("hub set aside: %s", aside(p, "hub"))
	}
	if tool, _ := hub.At(hub.Levels[0].Name); tool.CallTimeout() != 10*time.Minute {
		t.Fatalf("a call waits %s", tool.CallTimeout())
	}
}
