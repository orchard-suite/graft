package program

import (
	"fmt"
	"time"

	"gopkg.in/yaml.v3"
)

// Prices is the program's price sheet (GRF-6007): what a run's sandbox
// time costs, as a list price in US dollars. A sandbox with no price
// leaves its cost unknown; it is never guessed, and never zero. A model's
// price is its catalog entry's (Models).
type Prices struct {
	// Retired is prices.models, a model's price before it moved to the
	// model's catalog entry. A file that still has it does not start.
	Retired retired `yaml:"models"`
	// Sandbox is a sandbox's price per hour.
	Sandbox SandboxPrice `yaml:"sandbox"`
}

// retired is a key a program file may no longer hold: set when it does,
// whatever it holds, so the refusal can say why.
type retired bool

func (r *retired) UnmarshalYAML(*yaml.Node) error {
	*r = true
	return nil
}

// SandboxPrice is a sandbox's price per hour: Hour for every template's,
// and Templates for a template's own, where its size differs.
type SandboxPrice struct {
	Hour      *float64           `yaml:"hour"`
	Templates map[string]float64 `yaml:"templates"`
}

func (p *Prices) check() error {
	if p.Retired {
		return fmt.Errorf("prices.models is retired: a model's prices now come from the model's catalog entry, in the blueprint models.blueprint names (GRF-6007); drop prices.models and set models.blueprint")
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

// ModelNames are the models the program's templates name.
func (p *Program) ModelNames() map[string]bool {
	out := map[string]bool{}
	for _, t := range p.Agents {
		if t.Model != "" {
			out[t.Model] = true
		}
	}
	return out
}
