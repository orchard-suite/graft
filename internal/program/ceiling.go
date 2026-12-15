package program

import (
	"fmt"
	"strconv"
	"strings"
)

// Ceiling is the most memory and CPU one sandbox of a conversation may use
// (ORC-0077 point 15), as the cluster writes a quantity: 1Gi, 1, 500m.
// Past its memory the sandbox's processes are killed, not slowed; past its
// CPU they are slowed. A template names its own; the program's limits name
// the one a template that names none runs under.
type Ceiling struct {
	Memory string `yaml:"memory"`
	CPU    string `yaml:"cpu"`
}

// The ceiling where neither the template nor the program names one: about
// twice what a conversation was measured to use at its peak.
const (
	DefaultMemory = "1Gi"
	DefaultCPU    = "1"
)

// Ceiling is the sandbox ceiling of a conversation on t, or on no template: the
// template's own, else the program's, else the default, part by part.
func (p *Program) Ceiling(t *Template) Ceiling {
	c := Ceiling{Memory: DefaultMemory, CPU: DefaultCPU}
	for _, layer := range []Ceiling{p.Limits.Ceiling, templateCeiling(t)} {
		if layer.Memory != "" {
			c.Memory = layer.Memory
		}
		if layer.CPU != "" {
			c.CPU = layer.CPU
		}
	}
	return c
}

func templateCeiling(t *Template) Ceiling {
	if t == nil {
		return Ceiling{}
	}
	return t.Ceiling
}

// check says what is wrong with a ceiling's quantities.
func (c Ceiling) check() error {
	if v, ok := Quantity(c.Memory); c.Memory != "" && (!ok || v < 1<<26) {
		return fmt.Errorf("ceiling.memory %q: a quantity of at least 64Mi, such as 1Gi", c.Memory)
	}
	if v, ok := Quantity(c.CPU); c.CPU != "" && (!ok || v < 0.1) {
		return fmt.Errorf("ceiling.cpu %q: a quantity of at least 100m, such as 1", c.CPU)
	}
	return nil
}

// loosens says whether upper raises a part of c that c sets.
func (c Ceiling) loosens(upper Ceiling) error {
	for _, part := range []struct{ name, base, upper string }{{"memory", c.Memory, upper.Memory}, {"cpu", c.CPU, upper.CPU}} {
		b, okB := Quantity(part.base)
		u, okU := Quantity(part.upper)
		if okB && okU && u > b {
			return fmt.Errorf("ceiling.%s %s: raises its base's %s", part.name, part.upper, part.base)
		}
	}
	return nil
}

// units are the suffixes of a cluster's quantity, longest first.
var units = []struct {
	suffix string
	times  float64
}{{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40}, {"n", 1e-9}, {"u", 1e-6}, {"m", 1e-3}, {"k", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12}}

// Quantity reads a cluster's quantity, such as 250m, 12345678n, or 512Mi,
// in its base unit: cores, or bytes.
func Quantity(s string) (float64, bool) {
	times := 1.0
	for _, u := range units {
		if rest, ok := strings.CutSuffix(s, u.suffix); ok {
			s, times = rest, u.times
			break
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	return v * times, err == nil && v >= 0
}
