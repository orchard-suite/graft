package hub

import (
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/program"
)

// A plugin's code runs in a conversation, so a template that gains one, or
// loads it from another ref, is not the copy a person vetted.
func TestATemplatesPluginIsInWhatItsVetterReads(t *testing.T) {
	bare := &program.Template{}
	loads := &program.Template{Plugins: []program.PluginSource{{Repository: "acme/handbook"}}}
	pinned := &program.Template{Plugins: []program.PluginSource{{Repository: "acme/handbook", Ref: "released"}}}
	if !strings.Contains(ToolsLine(pinned), "plugin acme/handbook at released: person") {
		t.Fatalf("the entry says %q", ToolsLine(pinned))
	}
	if Mark(bare) == Mark(loads) || Mark(loads) == Mark(pinned) {
		t.Fatal("a new plugin or ref passes as the copy a person vetted")
	}
}
