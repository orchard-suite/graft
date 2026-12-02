package program

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestThePriceSheetPricesSandboxTimeAndLeavesTheRestUnknown(t *testing.T) {
	p := parse(t, sample+`
prices:
  sandbox:
    hour: 0.12
`)
	if usd, ok := p.Prices.SandboxCost("brief-writer", 90*time.Minute); !ok || math.Abs(usd-0.18) > 1e-9 {
		t.Fatalf("sandbox = %v, %v", usd, ok)
	}
	// A program with no sheet knows no sandbox cost.
	if _, ok := parse(t, sample).Prices.SandboxCost("brief-writer", time.Hour); ok {
		t.Fatal("no price sheet, yet a sandbox cost")
	}
}

func TestATemplatesOwnSandboxPriceWinsOverTheOneForAll(t *testing.T) {
	hour := 0.12
	p := Prices{Sandbox: SandboxPrice{Hour: &hour, Templates: map[string]float64{"big": 1.5}}}
	if usd, _ := p.SandboxCost("big", 2*time.Hour); math.Abs(usd-3) > 1e-9 {
		t.Fatalf("big = %v", usd)
	}
	if usd, _ := p.SandboxCost("small", 2*time.Hour); math.Abs(usd-0.24) > 1e-9 {
		t.Fatalf("small = %v", usd)
	}
	// A template priced alone, with no price for all, leaves the others unknown.
	only := Prices{Sandbox: SandboxPrice{Templates: map[string]float64{"big": 1.5}}}
	if _, ok := only.SandboxCost("small", time.Hour); ok {
		t.Fatal("a template with no price cost something")
	}
}

func TestAPriceSheetWithABadPriceIsRefused(t *testing.T) {
	for doc, want := range map[string]string{
		"prices:\n  sandbox: { hour: -1 }\n":    "prices.sandbox.hour",
		"prices:\n  sandbox: { per_hour: 1 }\n": "per_hour",
	} {
		if _, err := Parse([]byte(sample + doc)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", doc, err, want)
		}
	}
	p := parse(t, sample+"prices:\n  sandbox: { templates: { nobody: 1 } }\n")
	if err := p.UseTemplates(nil); err == nil || !strings.Contains(err.Error(), "nobody") {
		t.Fatalf("a price for a template the program lacks: %v", err)
	}
}

func TestAProgramFileThatStillPricesModelsDoesNotStart(t *testing.T) {
	_, err := Parse([]byte(sample + "prices:\n  models:\n    model-a: { input: 3, output: 15, cache_read: 0.3, cache_write: 3.75 }\n"))
	if err == nil || !strings.Contains(err.Error(), "prices.models is retired") || !strings.Contains(err.Error(), "model's catalog entry") {
		t.Fatalf("got %v, want a refusal that says the prices come from the model's catalog entry", err)
	}
}

func TestATemplatesModelAndImageAreEntitiesOfTheBlueprintsTheProgramNames(t *testing.T) {
	p := parse(t, sample+"models: { blueprint: llm_model }\nimages: { blueprint: container_image }\n")
	if got := p.ModelEntity("claude-sonnet-5-5"); got != "llm_model:claude-sonnet-5-5" {
		t.Fatalf("model entity %q", got)
	}
	// A digest the template pins after the tag is its own: the catalog keys the tag.
	if got := p.ImageEntity("registry.example.com/agents/brief-writer:4.1.0-1@sha256:0f1e2d"); got != "container_image:registry.example.com/agents/brief-writer:4.1.0-1" {
		t.Fatalf("image entity %q", got)
	}
	if got := p.ImageEntity("registry.example.com/agents/brief-writer:4.1.0-1"); got != "container_image:registry.example.com/agents/brief-writer:4.1.0-1" {
		t.Fatalf("image entity %q", got)
	}
	// A program that names no blueprint links nothing.
	bare := parse(t, sample)
	if bare.ModelEntity("claude-sonnet-5-5") != "" || bare.ImageEntity("registry.example.com/a:1") != "" {
		t.Fatal("a link with no blueprint")
	}
	if _, err := Parse([]byte(sample + "images: { blueprint: Container-Image }\n")); err == nil || !strings.Contains(err.Error(), "images.blueprint") {
		t.Fatalf("a blueprint id the catalog would not take: %v", err)
	}
}
