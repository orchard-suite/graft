package program

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestThePriceSheetPricesTokensAndSandboxTimeAndLeavesTheRestUnknown(t *testing.T) {
	p := parse(t, sample+`
prices:
  models:
    model-a: { input: 3, output: 15, cache_read: 0.3, cache_write: 3.75 }
  sandbox:
    hour: 0.12
`)
	usd, ok := p.Prices.ModelCost("model-a", Tokens{Input: 1_000_000, Output: 200_000, CacheRead: 2_000_000, CacheWrite: 100_000})
	if want := 3 + 3 + 0.6 + 0.375; !ok || math.Abs(usd-want) > 1e-9 {
		t.Fatalf("model-a = %v, %v; want %v", usd, ok, want)
	}
	if usd, ok := p.Prices.ModelCost("model-b", Tokens{Input: 10}); ok {
		t.Fatalf("a model with no price cost %v; want unknown", usd)
	}
	if usd, ok := p.Prices.SandboxCost("brief-writer", 90*time.Minute); !ok || math.Abs(usd-0.18) > 1e-9 {
		t.Fatalf("sandbox = %v, %v", usd, ok)
	}

	// A program with no sheet knows no cost at all.
	bare := parse(t, sample)
	if _, ok := bare.Prices.ModelCost("model-a", Tokens{Input: 1}); ok {
		t.Fatal("no price sheet, yet a model cost")
	}
	if _, ok := bare.Prices.SandboxCost("brief-writer", time.Hour); ok {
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

func TestAPriceSheetMissingAKindIsRefused(t *testing.T) {
	for doc, want := range map[string]string{
		"prices:\n  models:\n    model-a: { input: 3, output: 15, cache_read: 0.3 }\n":                  "prices.models.model-a.cache_write is required",
		"prices:\n  models:\n    model-a: { input: -1, output: 15, cache_read: 0.3, cache_write: 1 }\n": "not below zero",
		"prices:\n  sandbox: { hour: -1 }\n":                                                            "prices.sandbox.hour",
		"prices:\n  sandbox: { per_hour: 1 }\n":                                                         "per_hour",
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
