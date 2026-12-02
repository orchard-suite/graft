package program

import (
	"fmt"
	"sort"
	"time"
)

// Prices is the program's price sheet (GRF-6007): what a run's model
// tokens and its sandbox's time cost, as list prices in US dollars. A
// model or a sandbox with no price leaves its cost unknown; it is never
// guessed, and never zero.
type Prices struct {
	// Models are each model's price, by the name its answers give.
	Models map[string]ModelPrice `yaml:"models"`
	// Sandbox is a sandbox's price per hour.
	Sandbox SandboxPrice `yaml:"sandbox"`
}

// ModelPrice is a model's price per million tokens of each kind. Every
// kind is required, so a kind left out is an error, never a free one.
type ModelPrice struct {
	Input      *float64 `yaml:"input"`
	Output     *float64 `yaml:"output"`
	CacheRead  *float64 `yaml:"cache_read"`
	CacheWrite *float64 `yaml:"cache_write"`
}

// SandboxPrice is a sandbox's price per hour: Hour for every template's,
// and Templates for a template's own, where its size differs.
type SandboxPrice struct {
	Hour      *float64           `yaml:"hour"`
	Templates map[string]float64 `yaml:"templates"`
}

// Tokens are a count of each kind of token, as the price sheet prices them.
type Tokens struct {
	Input, Output, CacheRead, CacheWrite int64
}

func (p *Prices) check() error {
	names := make([]string, 0, len(p.Models))
	for name := range p.Models {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		m := p.Models[name]
		for key, v := range map[string]*float64{"input": m.Input, "output": m.Output, "cache_read": m.CacheRead, "cache_write": m.CacheWrite} {
			switch {
			case v == nil:
				return fmt.Errorf("prices.models.%s.%s is required: a kind with no price would count as free", name, key)
			case *v < 0:
				return fmt.Errorf("prices.models.%s.%s: a price is not below zero", name, key)
			}
		}
	}
	if h := p.Sandbox.Hour; h != nil && *h < 0 {
		return fmt.Errorf("prices.sandbox.hour: a price is not below zero")
	}
	for name, v := range p.Sandbox.Templates {
		if v < 0 {
			return fmt.Errorf("prices.sandbox.templates.%s: a price is not below zero", name)
		}
	}
	return nil
}

// ModelCost is what tokens of a model cost, in US dollars, or false when
// the sheet has no price for the model.
func (p *Prices) ModelCost(model string, t Tokens) (float64, bool) {
	m, ok := p.Models[model]
	if !ok {
		return 0, false
	}
	return (float64(t.Input)**m.Input + float64(t.Output)**m.Output + float64(t.CacheRead)**m.CacheRead + float64(t.CacheWrite)**m.CacheWrite) / 1e6, true
}

// SandboxCost is what a template's sandbox costs for d, in US dollars, or
// false when the sheet gives it no price.
func (p *Prices) SandboxCost(template string, d time.Duration) (float64, bool) {
	hour, ok := p.Sandbox.Templates[template]
	if !ok {
		if p.Sandbox.Hour == nil {
			return 0, false
		}
		hour = *p.Sandbox.Hour
	}
	return d.Hours() * hour, true
}

// Models are the models the program names: each template's, and each the
// price sheet prices.
func (p *Program) Models() map[string]bool {
	out := map[string]bool{}
	for _, t := range p.Agents {
		if t.Model != "" {
			out[t.Model] = true
		}
	}
	for name := range p.Prices.Models {
		out[name] = true
	}
	return out
}
