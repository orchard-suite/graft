// Package program reads the program file, which the platform admin owns
// and Graft reads at start, and the agent templates it names.
package program

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// NonProduction is the environment tier a template's tool call belongs to.
const NonProduction = "nonproduction"

// Program is one program: its forge, the repositories its conversations
// may land in, and the templates it hosts. One Graft serves one program.
// It holds no stage, round, approver, or landing rule: Graft hosts
// conversations and runs no request desk (ORC-0077 point 7).
type Program struct {
	// Name is the program's slug. It is part of every hub action id.
	Name string `yaml:"program"`
	// Trusted is retired (GRF-2009): no key enters a sandbox. A program
	// file may still say false; true refuses to start.
	Trusted   bool      `yaml:"trusted"`
	Forge     Forge     `yaml:"forge"`
	Committer Committer `yaml:"committer"`
	// Admins are who run Graft's page and read every run on it (GRF-2011),
	// as the hub's grants on a person. None named, nobody does.
	Admins []Grant `yaml:"admins"`
	// Repositories are where a conversation may land its own work through
	// the forge door.
	Repositories []Repository `yaml:"repositories"`
	Limits       Limits       `yaml:"limits"`
	// Templates is the folder the estate keeps its agent templates in,
	// one file each, beside the program file when relative (GRF-5009).
	Templates string `yaml:"templates"`
	// ShelfDir is the folder of the shelf's tools, one file each, beside
	// the program file when relative (ORC-1023); Shelf are those tools.
	ShelfDir string      `yaml:"shelf"`
	Shelf    []ShelfTool `yaml:"-"`
	// ShelfAside are the shelf's tool files Graft set aside, each with
	// why, so one bad file stops only itself (GRF-6009).
	ShelfAside []Broken `yaml:"-"`
	// Agents are the templates read from it that Graft runs; Broken are
	// those it set aside, each with why, so one bad file stops only itself.
	Agents []*Template `yaml:"-"`
	Broken []Broken    `yaml:"-"`
	// Ships names the suite members whose shipped jobs and shelf tools the
	// estate's files wire (ORC-0060 point 5), such as vantage; Shipped is
	// what each answered at load.
	Ships   []string `yaml:"ships"`
	Shipped Ships    `yaml:"-"`
	// Judges are models of other makers the estate's model gateway serves
	// on Claude's wire, which a judge may run on (GRF-4001 point 4).
	Judges []string `yaml:"judges"`
	// Models and Images name the catalog blueprints of the models and the
	// images its templates use (GRF-5009, GRF-6007).
	Models Link `yaml:"models"`
	Images Link `yaml:"images"`
	// Prices is the price sheet a run's sandbox cost is read from
	// (GRF-6007).
	Prices Prices `yaml:"prices"`
	// Live is how a live session holds what a person's packs name.
	Live Live `yaml:"live"`
	// Tenants are the sign-in provider's other tenants a shelf tool may
	// reach, each by the name the tool gives it. The estate's own, where a
	// person signs in, is Graft's setting and is never one of them.
	Tenants map[string]Tenant `yaml:"tenants"`
}

// Live is how a live session holds the shelf tools a person's packs
// name (GRF-2017).
type Live struct {
	// PacksAs names the template whose agent identity a live session's
	// pack tools act through: a template a conversation runs on, which
	// names an identity. Left out, a live session holds no pack tools.
	PacksAs string `yaml:"packs_as"`
}

// Template is the agent template named name, or nil.
func (p *Program) Template(name string) *Template {
	for _, t := range p.Agents {
		if t.Name == name {
			return t
		}
	}
	return nil
}

// UseTemplates takes the templates read from the program's folder, and
// checks each against the program: a template changes only repositories
// the program lists. A template that fails its check is set aside, and
// the rest run.
func (p *Program) UseTemplates(ts []*Template) error {
	var use []*Template
	for _, t := range ts {
		if why := p.misfit(t); why != "" {
			p.Broken = append(p.Broken, Broken{Name: t.Name, File: t.File, Why: why})
			continue
		}
		use = append(use, t)
	}
	for name := range p.Prices.Sandbox.Templates {
		known := func(n string) bool { return n == name }
		if !slices.ContainsFunc(ts, func(t *Template) bool { return known(t.Name) }) && !slices.ContainsFunc(p.Broken, func(b Broken) bool { return known(b.Name) }) {
			return fmt.Errorf("prices.sandbox.templates names %s, which is not a template in the program's folder", name)
		}
	}
	if err := p.checkTenantAgents(ts); err != nil {
		return err
	}
	p.Agents = use
	return p.checkLive(ts)
}

// checkLive checks live.packs_as against the templates read: it names a
// template in the folder, and one that loaded is a conversation's
// template that names an identity. One set aside is no error here: a
// live session then holds no pack tools, and says why (GRF-2017).
func (p *Program) checkLive(ts []*Template) error {
	name := p.Live.PacksAs
	if name == "" {
		return nil
	}
	i := slices.IndexFunc(ts, func(t *Template) bool { return t.Name == name })
	if i < 0 {
		if slices.ContainsFunc(p.Broken, func(b Broken) bool { return b.Name == name }) {
			return nil
		}
		return fmt.Errorf("live.packs_as names %s, which is not a template in the program's folder", name)
	}
	switch t := ts[i]; {
	case t.Live():
		return fmt.Errorf("live.packs_as names %s, a live template; name the template a person's conversation runs on, whose identity holds the scopes of the shelf tools their packs name", name)
	case t.Identity == "":
		return fmt.Errorf("live.packs_as names %s, which names no identity; a pack's tools act as the person through a template's agent identity", name)
	}
	return nil
}

// misfit says why a template does not fit the program, or nothing.
func (p *Program) misfit(t *Template) string {
	if t.Model != "" && t.Model != Strongest {
		if err := p.Serves(t, t.Model); err != nil {
			return fmt.Sprintf("model: %v", err)
		}
	}
	for _, tool := range t.Tools {
		if _, ok := p.AgentIn(t, tool.Tenant); !ok && tool.Tenant != "" {
			return fmt.Sprintf("tool %s is in tenant %s, and the program file's tenants.%s.identities names no agent identity for this template there", tool.ID, tool.Tenant, tool.Tenant)
		}
	}
	for _, r := range t.Repositories {
		if p.Repository(r) == nil {
			return fmt.Sprintf("it changes %s, which the program file's repositories do not list", r)
		}
	}
	return ""
}

// Broken is a template Graft set aside: its file did not load, it does
// not fit the program, or its agent could not sign in. Name is the
// template's name, or its file's where the file named none Graft could
// read.
type Broken struct {
	Name, File, Why string
}

// SetAside takes a loaded template out of what Graft runs, and keeps why.
func (p *Program) SetAside(name, why string) {
	for i, t := range p.Agents {
		if t.Name == name {
			p.Agents = slices.Delete(p.Agents, i, i+1)
			p.Broken = append(p.Broken, Broken{Name: t.Name, File: t.File, Why: why})
			return
		}
	}
}

// Forge is where the program's repositories live.
type Forge struct {
	// Kind is github or gitlab.
	Kind string `yaml:"kind"`
	// URL is the forge's web address. GitHub's is the default for github.
	URL string `yaml:"url"`
	// Owners are the estate's own at the forge: a GitHub organization or
	// account, or a GitLab group, by path. A conversation that forges as
	// its person reaches every repository under them, as a laptop does,
	// and the forge decides what that person may do in each (GRF-2016).
	Owners []string `yaml:"owners"`
	// Withheld are repositories, or owners under the estate's, that no
	// sandbox changes, whoever asks: each is fetched as any other, and a
	// push to it is refused. One may end in a star, as a name's
	// start: acme/lz-* withholds every repository and group under acme
	// whose name starts lz-, those made later too.
	Withheld []string `yaml:"withheld"`
}

// Committer is the identity on a commit no person's conversation wrote: a
// job's. A person's conversation commits as its person (GRF-2016).
type Committer struct {
	Name  string `yaml:"name"`
	Email string `yaml:"email"`
}

// Repository is one repository a conversation may land in.
type Repository struct {
	// Path is the repository as the forge names it, such as acme/api.
	Path string `yaml:"path"`
}

// Grant names people as the catalog hub's access rules do, judged on each
// person's own catalog record: Values alone are sign-in addresses; with
// Path, the keys of what the person reaches by that relation path; with
// Field, the values of that field of the person.
type Grant struct {
	Path   string   `yaml:"path" json:"path,omitempty"`
	Field  string   `yaml:"field" json:"field,omitempty"`
	Values []string `yaml:"values" json:"values"`
}

func checkGrants(what string, grants []Grant) error {
	for i, g := range grants {
		if len(g.Values) == 0 {
			return fmt.Errorf("%s %d: values names who it lets in", what, i+1)
		}
		if g.Path != "" && g.Field != "" {
			return fmt.Errorf("%s %d: name a path or a field, not both", what, i+1)
		}
	}
	return nil
}

// Limits bound every conversation the program hosts.
type Limits struct {
	// Tokens is the most tokens of every kind one turn may spend on models
	// whose price the catalog does not give, which the gate counts in place
	// of dollars (GRF-4001). It defaults to ten million.
	Tokens int64 `yaml:"tokens"`
	// Ceiling is the ceiling of a conversation's sandbox on a template that
	// names none (ORC-0077 point 15).
	Ceiling Ceiling `yaml:"ceiling"`
}

var (
	slug     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	actionID = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	email    = regexp.MustCompile(`^[^\s@<>"']+@[^\s@<>"']+$`)
)

// Load reads and checks the program file at file, and reads what each
// member it names in ships ships with fetch. A member that cannot be read
// stops only the files that wire what it ships: each is set aside with
// why.
func Load(file string, fetch Fetch) (*Program, error) {
	return LoadFrom(file, fetch, Folders{})
}

// Folders reads the templates and the shelf from folders other than the
// program file names, as a check of an estate's files where they are kept
// rather than where Graft mounts them does. An empty one is the file's.
type Folders struct {
	Templates, Shelf string
}

// LoadFrom is Load, with the templates and the shelf read from at.
func LoadFrom(file string, fetch Fetch, at Folders) (*Program, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("program file: %w", err)
	}
	p, err := Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("program file %s: %w", file, err)
	}
	p.Shipped = Ships{}
	for _, product := range p.Ships {
		if fetch == nil {
			p.Shipped[product] = Ship{Why: "this Graft reads no member's shipped jobs"}
			continue
		}
		got, err := fetch(product)
		if err != nil {
			p.Shipped[product] = Ship{Why: err.Error()}
			continue
		}
		p.Shipped[product] = Ship{Got: got}
	}
	if at.Shelf != "" {
		p.ShelfDir = at.Shelf
	}
	if p.ShelfDir != "" {
		dir := p.ShelfDir
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(filepath.Dir(file), dir)
		}
		tools, aside, err := LoadShelf(dir)
		if err != nil {
			return nil, err
		}
		var unwired []Broken
		p.Shelf, unwired = wireShelf(tools, p.Shipped)
		var nowhere []Broken
		p.Shelf, nowhere = p.inTenants(p.Shelf)
		p.ShelfAside = append(append(aside, unwired...), nowhere...)
	}
	if at.Templates != "" {
		p.Templates = at.Templates
	}
	if p.Templates != "" {
		dir := p.Templates
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(filepath.Dir(file), dir)
		}
		ts, broken, err := LoadTemplates(dir, p.Shelf, p.Shipped)
		if err != nil {
			return nil, err
		}
		p.Broken = broken
		if err := p.UseTemplates(ts); err != nil {
			return nil, err
		}
	} else if p.Live.PacksAs != "" {
		return nil, fmt.Errorf("program file %s: live.packs_as names a template, and the program names no templates folder", file)
	} else if len(p.Prices.Sandbox.Templates) > 0 {
		return nil, fmt.Errorf("program file %s: prices.sandbox.templates prices templates, and the program names no templates folder", file)
	}
	return p, nil
}

// Parse reads and checks a program file. A key it does not know is an
// error: a typo must not silently switch a fence off.
func Parse(raw []byte) (*Program, error) {
	if err := refuseGone(raw); err != nil {
		return nil, err
	}
	var p Program
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		return nil, err
	}
	if err := p.check(); err != nil {
		return nil, err
	}
	return &p, nil
}

func (p *Program) check() error {
	if p.Trusted {
		return fmt.Errorf("trusted is retired: no key of any kind enters a sandbox, and a tool reaches a live system through the gate (GRF-2009); drop the key")
	}
	if !slug.MatchString(p.Name) || !actionID.MatchString(under(p.Name)) {
		return fmt.Errorf("program %q: want a slug that starts with a letter", p.Name)
	}
	if err := p.Limits.Ceiling.check(); err != nil {
		return fmt.Errorf("limits.%w", err)
	}
	switch p.Forge.Kind {
	case "github":
		if p.Forge.URL == "" {
			p.Forge.URL = "https://github.com"
		}
	case "gitlab":
		if p.Forge.URL == "" {
			return fmt.Errorf("forge.url is required for gitlab")
		}
	default:
		return fmt.Errorf("forge.kind %q: want github or gitlab", p.Forge.Kind)
	}
	if err := p.Prices.check(); err != nil {
		return err
	}
	if p.Live.PacksAs != "" && !slug.MatchString(p.Live.PacksAs) {
		return fmt.Errorf("live.packs_as %q: a template's name", p.Live.PacksAs)
	}
	if err := p.checkTenants(); err != nil {
		return err
	}
	for i, product := range p.Ships {
		if !slug.MatchString(product) || slices.Contains(p.Ships[:i], product) {
			return fmt.Errorf("ships %q: a member, by its product's slug, once", product)
		}
	}
	for _, m := range p.Judges {
		if ClaudeModel(m) == nil {
			return fmt.Errorf("judges %q: a judge runs on any Claude model already; judges names models of other makers", m)
		}
	}
	if err := p.Models.check("models"); err != nil {
		return err
	}
	if err := p.Images.check("images"); err != nil {
		return err
	}
	p.Forge.URL = strings.TrimRight(p.Forge.URL, "/")
	if !strings.HasPrefix(p.Forge.URL, "https://") && !strings.HasPrefix(p.Forge.URL, "http://") {
		return fmt.Errorf("forge.url %q: want an http address", p.Forge.URL)
	}
	if p.Committer.Name == "" {
		p.Committer.Name = "Graft"
	}
	if !email.MatchString(p.Committer.Email) {
		return fmt.Errorf("committer.email is required: the address on a job's commits")
	}
	if err := checkGrants("admins", p.Admins); err != nil {
		return err
	}
	if err := p.Forge.checkReach(); err != nil {
		return err
	}
	seen := map[string]bool{}
	for i := range p.Repositories {
		r := &p.Repositories[i]
		r.Path = strings.Trim(r.Path, "/")
		if r.Path == "" || !strings.Contains(r.Path, "/") {
			return fmt.Errorf("repository %q: want the path the forge names it by, such as acme/api", r.Path)
		}
		if seen[strings.ToLower(r.Path)] {
			return fmt.Errorf("repository %s is listed twice", r.Path)
		}
		seen[strings.ToLower(r.Path)] = true
		if p.Withholds(r.Path) {
			return fmt.Errorf("repository %s is both listed and withheld", r.Path)
		}
	}
	if p.Limits.Tokens < 0 {
		return fmt.Errorf("limits: tokens may not be negative")
	}
	if p.Limits.Tokens == 0 {
		p.Limits.Tokens = 10_000_000
	}
	return nil
}

// Reaches says a conversation that forges as its person may reach the
// repository at path: one the program lists, or one under an owner it
// names. One it withholds is reached to read, never to change.
func (p *Program) Reaches(repoPath string) bool {
	repoPath = strings.Trim(repoPath, "/")
	return p.Repository(repoPath) != nil || slices.ContainsFunc(p.Forge.Owners, func(o string) bool { return Beneath(o, repoPath) })
}

// HasReach says the program lends a conversation any repository: it lists
// one, names an owner, or has a template that loads a plugin from one.
func (p *Program) HasReach() bool {
	return len(p.Repositories) > 0 || len(p.Forge.Owners) > 0 || slices.ContainsFunc(p.Agents, func(t *Template) bool { return len(t.Plugins) > 0 })
}

// Withholds says no sandbox changes the repository at path: it is
// fetched, and never pushed to.
func (p *Program) Withholds(repoPath string) bool {
	repoPath = strings.Trim(repoPath, "/")
	return slices.ContainsFunc(p.Forge.Withheld, func(w string) bool {
		if start, ok := strings.CutSuffix(w, "*"); ok {
			return strings.HasPrefix(strings.ToLower(repoPath), strings.ToLower(start))
		}
		return Beneath(w, repoPath)
	})
}

// Beneath says path is at or below at, as the forge nests them, whatever the
// case.
func Beneath(at, path string) bool {
	at, path = strings.ToLower(at), strings.ToLower(path)
	return path == at || strings.HasPrefix(path, at+"/")
}

// checkReach checks the owners and what is withheld: each a path as the
// forge names it, once. Only a withheld path may end in a star, after the
// start of a name: a star takes reach away and never gives it.
func (f *Forge) checkReach() error {
	for _, set := range []struct {
		key   string
		paths []string
	}{{"forge.owners", f.Owners}, {"forge.withheld", f.Withheld}} {
		seen := map[string]bool{}
		for i, o := range set.paths {
			o = strings.Trim(o, "/")
			bare := o
			if start, ok := strings.CutSuffix(o, "*"); ok && set.key == "forge.withheld" && !strings.HasSuffix(start, "/") && strings.Contains(start, "/") {
				bare = start
			}
			if bare == "" || strings.ContainsAny(bare, " *:") {
				return fmt.Errorf("%s %q: want a path as the forge names it, such as acme or acme/platform%s", set.key, set.paths[i], starFix(set.key))
			}
			if seen[strings.ToLower(o)] {
				return fmt.Errorf("%s %s is named twice", set.key, o)
			}
			seen[strings.ToLower(o)] = true
			set.paths[i] = o
		}
	}
	return nil
}

// starFix says where a star may go in a path of key.
func starFix(key string) string {
	if key == "forge.withheld" {
		return ", or one that ends in a star after a name's start under an owner, such as acme/lz-*"
	}
	return ""
}

// Repository is the listed repository named path, whatever its case, or nil.
func (p *Program) Repository(repoPath string) *Repository {
	for i := range p.Repositories {
		if strings.EqualFold(p.Repositories[i].Path, strings.Trim(repoPath, "/")) {
			return &p.Repositories[i]
		}
	}
	return nil
}

// TemplateAction is the hub action of one agent template: whoever the hub
// lets ask it may hand the template work, and a tool call lent for one of
// its runs is judged on it (GRF-5009).
func (p *Program) TemplateAction(template string) string {
	return "graft_" + under(p.Name) + "_agent_" + under(template)
}

// AgentSandboxAction is the one action the record of every agent
// template's sandbox is a run of, on the template's entry (GRF-6010). An
// admin gives it access once.
func (p *Program) AgentSandboxAction() string {
	return "graft_" + under(p.Name) + "_sandbox_agents"
}

// TemplateEntity is an agent template's catalog record.
func TemplateEntity(template string) string { return TemplateBlueprint + ":" + template }

// TemplateBlueprint is the catalog blueprint of an agent template.
const TemplateBlueprint = "agent_template"

// under turns a slug or a catalog key into the part of a hub action id:
// lower case, with every other character an underscore.
func under(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}
