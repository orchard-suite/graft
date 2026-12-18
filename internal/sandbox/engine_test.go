package sandbox

import (
	"context"
	"slices"
	"testing"

	"github.com/orchard-suite/graft/internal/desk"
)

// A template's image is built on whatever Graft its estate last built it
// on, so its engine runs Graft's own binary, copied in from Graft's image:
// the template's image gives the tools, and the engine always speaks this
// Graft's contract (ORC-0075).
func TestATemplatesEngineRunsGraftsOwnBinaryOnTheTemplatesImage(t *testing.T) {
	engine := map[string]any{
		"name":           "engine",
		"image":          "registry.example.com/graft:1",
		"command":        []any{"/usr/bin/tini", "--", "graft", "engine", "serve"},
		"volumeMounts":   []any{map[string]any{"name": "work", "mountPath": "/work"}},
		"readinessProbe": map[string]any{"exec": map[string]any{"command": []any{"graft", "engine", "health"}}},
	}
	pod := map[string]any{"spec": map[string]any{"containers": []any{engine}, "volumes": []any{map[string]any{"name": "work"}}}}
	onOwnEngine(pod, engine, "registry.example.com/house:2", "registry.example.com/graft:20")

	if engine["image"] != "registry.example.com/house:2" {
		t.Fatalf("the engine does not start from the template's image: %v", engine["image"])
	}
	wantCmd := []any{"/usr/bin/tini", "--", ownGraft, "engine", "serve"}
	if !slices.Equal(engine["command"].([]any), wantCmd) {
		t.Fatalf("the engine's command calls the image's Graft: %v", engine["command"])
	}
	if probe := at(engine, "readinessProbe", "exec", "command").([]any); probe[0] != ownGraft {
		t.Fatalf("the engine's probe calls the image's Graft: %v", probe)
	}
	init, err := container(pod, ownGraftContainer)
	if err != nil || init["image"] != "registry.example.com/graft:20" || !slices.Equal(init["command"].([]any), []any{"cp", imageGraft, ownGraft}) {
		t.Fatalf("no init container copies Graft's own binary: %v %v", init, err)
	}
	mounts := engine["volumeMounts"].([]any)
	if last := mounts[len(mounts)-1].(map[string]any); last["mountPath"] != ownGraftDir || last["readOnly"] != true || len(mounts) != 2 {
		t.Fatalf("the engine does not see the copy, read-only, beside its own mounts: %v", mounts)
	}
	volumes := at(pod, "spec").(map[string]any)["volumes"].([]any)
	own := volumes[len(volumes)-1].(map[string]any)
	if own["name"] != ownGraftVolume || at(own, "emptyDir", "medium") != "Memory" || at(own, "emptyDir", "sizeLimit") != ownGraftSize {
		t.Fatalf("the copy's volume is not in memory, so a VM runtime hides it from the engine: %v", own)
	}
}

// An engine on Graft's own image needs no copy, and is left as the estate
// made it.
func TestAnEngineOnGraftsOwnImageIsLeftAsTheEstateMadeIt(t *testing.T) {
	for _, image := range []string{"registry.example.com/graft:20", ""} {
		engine := map[string]any{"name": "engine", "image": "registry.example.com/graft:20", "command": []any{"graft", "engine", "serve"}}
		pod := map[string]any{"spec": map[string]any{"containers": []any{engine}}}
		onOwnEngine(pod, engine, image, "registry.example.com/graft:20")
		if _, err := container(pod, ownGraftContainer); err == nil || engine["command"].([]any)[0] != "graft" {
			t.Fatalf("image %q: an engine on Graft's own image was changed: %v", image, pod)
		}
	}
}

// A template that names no image runs on the estate's own, the image
// Graft's own sessions start from, with no copy of Graft added.
func TestATemplateThatNamesNoImageRunsOnTheEstatesOwn(t *testing.T) {
	a, e := newEstate(t)
	a.Prog.Template("brief-writer").Image = ""
	box, err := a.Open(context.Background(), desk.BoxFor{Request: "r1", Stage: "work", Template: "brief-writer", Entity: "agent_template:brief-writer"})
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close(context.Background())
	pod := at(e.made[0], "spec", "podTemplate").(map[string]any)
	engine, _ := container(pod, EngineContainer)
	if engine["image"] != a.Image {
		t.Fatalf("the engine starts from %v, not the estate's own %s", engine["image"], a.Image)
	}
	if _, err := container(pod, ownGraftContainer); err == nil {
		t.Fatal("an engine on Graft's own image was given a copy of Graft")
	}
}
