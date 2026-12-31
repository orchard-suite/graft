package desk

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/program/programtest"
	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/toolshed"
	"github.com/orchard-suite/graft/internal/vantage"
	kit "github.com/orchard-suite/platformkit/v3/annals"
)

// Annals refuses a label of 64 characters or more, so a person with
// several packs and a full stack still gets their equipping kept: each
// pack and layer is an item, and its label is a count.
func TestASessionsEquippingFitsAnnalsLabels(t *testing.T) {
	packs := []string{"applied-tech", "everyone", "developers", "person-someone-example"}
	stack := &vantage.SharedStack{Version: "sha256:" + strings.Repeat("ab", 32), Parts: []vantage.StackPart{
		{Layer: "estate", Name: "estate", Version: "2"},
		{Layer: "domain", Name: "engineering", Version: "7"},
		{Layer: "person", Name: "standing", Version: "40d2a896fdc6"},
	}}
	labels := map[string]string{"template": "sprout", "packs": strings.Join(packs, ","), "layers": stack.Layers(), "stack": stack.Version, "shed": "sha256:" + strings.Repeat("cd", 32)}
	s := equipped(labels, []kit.Item{{System: "toolshed", Kind: "shed", ID: labels["shed"]}}, packs, stack)

	for k, v := range s.Labels {
		if len(v) >= 64 {
			t.Fatalf("label %s is too long for Annals: %q", k, v)
		}
	}
	if s.Labels["packs"] != "4" || s.Labels["layers"] != "3" || s.Labels["template"] != "sprout" {
		t.Fatalf("the labels do not count the packs and layers: %v", s.Labels)
	}
	if len(s.Items) != 9 || s.Items[1].Kind != "pack" || s.Items[1].ID != "applied-tech" || s.Items[5].Kind != "stack" || s.Items[8].ID != "person:standing" || s.Items[8].Title != "40d2a896fdc6" {
		t.Fatalf("each pack and layer is not its own item: %v", s.Items)
	}
	if !strings.Contains(labels["packs"], ",") {
		t.Fatalf("the log's own labels were changed: %v", labels)
	}
}

// A builder holds its own entry's packs and reads its own stack, whoever
// started it: nothing of the starter's comes with them. A job reads its
// stack too, and holds no packs.
func TestABuilderHoldsItsEntrysPacksAndItsOwnStackAndAJobItsStackAlone(t *testing.T) {
	fx, boxes := conversationFixture(t)
	line := &sharedLine{down: make(chan string), up: make(chan string, 1000)}
	boxes.work = filepath.Join(t.TempDir(), "work")
	fx.d.line, fx.d.cfg.SharedHost, fx.d.cfg.WorkDir = line, true, boxes.work
	fx.d.prog.Shelf = programtest.Shelf(t, strings.ReplaceAll(packShelf, "PRODUCT", "https://graph.example.com"))
	pack := func(name, tool, level, skill string) toolshed.Packs {
		return toolshed.Packs{Packs: []toolshed.Pack{{Pack: name, Shelf: []toolshed.Shelf{{Tool: tool, Level: level}}, Tools: []toolshed.Tool{{Name: skill, Kind: toolshed.KindSkill}}}}}
	}
	fx.d.packs = &shed{packs: map[string]toolshed.Packs{"ana@example.com": pack("mine", "post", "post", "my-skill")}, builders: map[string]toolshed.Packs{"platform-builder": pack("platform", "notes", "read", "their-skill")}}
	stack := &vantage.SharedStack{Text: "Name every resource.", Version: "v1", Parts: []vantage.StackPart{{Layer: "domain", Name: "platform", Version: "1"}}}
	fx.vantage.PutSharedOn(vantage.Shared{ID: "conv-b", Person: "ana@example.com", Open: true, BudgetUSD: 2, Builder: "platform-builder", Stack: stack}, "brief-writer")
	fx.vantage.PutSharedOn(vantage.Shared{ID: "conv-j", Person: "ana@example.com", Open: true, BudgetUSD: 2, Stack: stack, Job: &vantage.SharedJob{Install: "ins_1", Run: "run_1", Workspace: "sales", Mode: "workspace"}}, "brief-writer")
	fx.vantage.PutInstall(vantage.Install{ID: "ins_1", Template: "brief-writer", Workspace: "sales", Mode: "workspace", On: true}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		fx.d.workers.Wait()
	}()
	go fx.d.HostShared(ctx)

	start := func(id string) (claude.RunnerStart, *program.Template) {
		t.Helper()
		line.down <- `{"id":"` + id + `","do":"start","conversation":"` + id + `","person":"ana@example.com","name":"","template":"brief-writer"}`
		if r := line.heard(t, re(id)); r["ok"] != true {
			t.Fatalf("%s did not start: %v", id, r)
		}
		v, err := fx.d.gateViewOf(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		boxes.mu.Lock()
		defer boxes.mu.Unlock()
		return boxes.runners[len(boxes.runners)-1], v.template
	}
	b, holds := start("conv-b")
	if holds.Tool("notes") == nil || holds.Tool("post") != nil || b.Holds == nil || strings.Join(b.Holds.Skills, " ") != "their-skill" {
		t.Errorf("the builder holds %+v, and its entry holds notes and their-skill", b.Holds)
	}
	if !strings.Contains(b.Instructions, "Name every resource.") || !b.Handed {
		t.Errorf("the builder reads %q", b.Instructions)
	}
	j, holds := start("conv-j")
	if holds.Tool("notes") != nil || holds.Tool("post") != nil || j.Holds != nil {
		t.Errorf("the job holds %+v, and it holds no packs", j.Holds)
	}
	if !strings.Contains(j.Instructions, "Name every resource.") || !j.Handed {
		t.Errorf("the job reads %q", j.Instructions)
	}
}
