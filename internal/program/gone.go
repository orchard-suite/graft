package program

import (
	"fmt"
	"sort"

	"gopkg.in/yaml.v3"
)

// desk is why a key of the request desk is refused: Graft hosts
// conversations and runs no request desk (ORC-0077 point 7).
const desk = "Graft hosts conversations and plans, approves, and lands nothing (ORC-0077 point 7)"

// goneKeys are the program file's keys the request desk read, each with
// what took its place. A file that still names one is refused with why,
// so an estate learns what changed instead of a typo's answer.
var goneKeys = map[string]string{
	"approvers": desk + ": the hub's own rules decide who approves; drop it",
	"lanes":     desk + ": a template is the agent, and the hub says who may start it; drop it",
	"intake":    desk + ": an app reports through the hub, which starts a conversation; drop it",
	"items":     desk + ": a handed item enters a conversation at build; drop it",
	"hours":     desk + ": a conversation lands its own work; drop it",
	"incidents": desk + "; drop it",
	"notices":   desk + ": there is no request to notice; drop it",
	"ticket":    desk + ": a conversation writes on its item through the hub's tools; drop it",
	"owner":     desk + ": there is no request to tell an owner about; drop it",
	"runners":   desk + ": a repository's tools are a template's served tools; drop it",
}

// goneRepositoryKeys are a repository's keys the request desk read.
var goneRepositoryKeys = map[string]string{
	"service":   desk + "; drop it",
	"protected": desk + ": no lane changes a repository, and the forge's own rules protect a path; drop it",
	"owner":     desk + "; drop it",
	"approvers": desk + "; drop it",
	"work":      desk + ": the repository's vantage.yaml names its work kind; drop it",
	"entity":    desk + ": no sandbox is a run on a repository's entry; drop it",
}

// goneLimitKeys are the limits that bounded a request's stages and rounds.
var goneLimitKeys = map[string]string{
	"small_fix_lines":   desk + "; drop it",
	"spend_usd":         desk + ": a template's budget bounds its runs; drop it",
	"budget":            desk + ": a template's budget bounds its runs, and the token cap is limits.tokens",
	"working":           desk + "; drop it",
	"jobs":              desk + ": the hub starts the work; drop it",
	"plan_rounds":       desk + "; drop it",
	"requests_per_hour": desk + "; drop it",
	"context_days":      desk + ": there is no request's captured context to keep; drop it",
}

// goneTemplateKeys are a template's keys that named a kind of run.
var goneTemplateKeys = map[string]string{
	"discipline":      "a template is the agent, and there are no kinds of run (ORC-0077 point 10): name the repositories it may change in repositories, and its SandboxTemplate in sandbox where it needs its own",
	"offered":         "any item may go to any template its person may use (ORC-0077 point 10); drop it",
	"handed_by":       "the hub says who may use a template (ORC-0077 point 10); drop it",
	"proof":           "a conversation proves its own item's lines through the hub's tools (ORC-0077 point 10); drop it",
	"runs_per_person": "the hub caps the conversations a person holds open (ORC-0077 point 7); drop it",
	"waits":           "a conversation waits for its person in the hub, not in Graft (ORC-0077 point 7); drop it",
}

// onLevels is where a shelf tool's reach went in Graft 22 (ORC-1023).
const onLevels = "a shelf tool's reach is on its levels (ORC-1023): move it under levels, onto the lowest level that needs it, as each level holds every level below it"

// goneShelfKeys are a shelf tool's keys that said its reach before its
// reach moved onto its levels.
var goneShelfKeys = map[string]string{
	"scopes":    onLevels,
	"paths":     onLevels,
	"calls":     onLevels,
	"changes":   onLevels,
	"sends_out": onLevels,
}

// refuseGoneShelfTool refuses a shelf tool in the shape before its reach
// moved onto its levels, with where it goes.
func refuseGoneShelfTool(raw []byte) error {
	var keys map[string]yaml.Node
	if err := yaml.Unmarshal(raw, &keys); err != nil {
		return err
	}
	return named("", keys, goneShelfKeys)
}

// refuseGoneTemplate refuses a template that names a kind of run, with why.
func refuseGoneTemplate(raw []byte) error {
	var keys map[string]yaml.Node
	if err := yaml.Unmarshal(raw, &keys); err != nil {
		return err
	}
	if err := named("", keys, goneTemplateKeys); err != nil {
		return err
	}
	if n, ok := keys["runs"]; ok && n.Value == "item" {
		return fmt.Errorf("runs item is gone: a template is the agent, and there are no kinds of run (ORC-0077 point 10); leave runs out for an agent a conversation or an item runs on")
	}
	return nil
}

// refuseGone refuses a program file that names a key of the request desk,
// with what took its place.
func refuseGone(raw []byte) error {
	var f struct {
		Top          map[string]yaml.Node   `yaml:",inline"`
		Repositories []map[string]yaml.Node `yaml:"repositories"`
		Limits       map[string]yaml.Node   `yaml:"limits"`
	}
	if err := yaml.Unmarshal(raw, &f); err != nil {
		return err
	}
	if err := named("", f.Top, goneKeys); err != nil {
		return err
	}
	for i, r := range f.Repositories {
		if err := named(fmt.Sprintf("repositories %d: ", i+1), r, goneRepositoryKeys); err != nil {
			return err
		}
	}
	return named("limits.", f.Limits, goneLimitKeys)
}

func named(where string, keys map[string]yaml.Node, gone map[string]string) error {
	var hit []string
	for k := range keys {
		if _, ok := gone[k]; ok {
			hit = append(hit, k)
		}
	}
	if len(hit) == 0 {
		return nil
	}
	sort.Strings(hit)
	return fmt.Errorf("%s%s is gone: %s", where, hit[0], gone[hit[0]])
}
