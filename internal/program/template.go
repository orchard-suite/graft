package program

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// An agent template is the agent (GRF-5009, ORC-0077 point 10): its
// image, its tools and how each gets its authority, what its sandbox
// reaches, the repositories it may change, its instructions, its model
// and budget, how long a run lives, and how its jobs run. Where a job runs is never the template's: an estate's
// Vantage hub holds each install (GRF-5010). The program file names the
// folder an estate keeps its templates in; each is one file, changed by
// review, and may build on a base in the same folder (ORC-0075). Graft
// ships none.

// Whom a job acts for, or that a template has no agent of its own
// (GRF-5010). Left out, the template is an agent a conversation runs on:
// a chat, or an item a person dispatches to it (ORC-0077 point 10).
const (
	// RunsWorkspace is a workspace job: an install in a workspace fires it,
	// and it works on the workspace, for no one person in it.
	RunsWorkspace = "workspace"
	// RunsPersonal is a personal job: an install fires it for one person it
	// names, and it acts for that person.
	RunsPersonal = "personal"
	// RunsLive serves a person who is there, in the hub's own agent
	// (ORC-0063): tools, their authority and what each reaches, and nothing
	// else. It has no agent of its own, so no image, sandbox, model,
	// instructions, budget, or test tasks. The hub opens a live session for
	// the person, and the gate gives each call its authority.
	RunsLive = "live"
)

var runsKinds = []string{RunsWorkspace, RunsPersonal, RunsLive}

// Whose tools a live template names (ORC-0067).
const (
	// CoversPersonal names tools over what belongs to one person: their
	// mail, their calendar, their chat, their files. An admin switches it
	// on for the whole organization, once, and that is each person's consent.
	CoversPersonal = "personal"
	// CoversWorkspace names tools over a system a team uses. An admin
	// installs it into one workspace, and the install is the consent.
	CoversWorkspace = "workspace"
)

// What a job says of itself to the hub that installs it (GRF-5010).
const (
	// WorkEach runs a job at every time its person picked, work or not.
	WorkEach = "each"
	// FenceOwn holds a job's writes to its person's own space, which the
	// hub that holds the install enforces.
	FenceOwn = "own"
)

// sandboxName is a name a cluster knows a SandboxTemplate by.
var sandboxName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// SandboxTemplate is the estate's SandboxTemplate a sandbox of this
// template starts from: its own, or the program's base.
func (t *Template) SandboxTemplate(base string) string {
	if t.Sandbox != "" {
		return t.Sandbox
	}
	return base
}

// fitKind is a kind of space a job may be installed in, as the hub reads it.
var fitKind = regexp.MustCompile(`^(personal|team|program|(program|scope|workspace):[A-Za-z0-9][A-Za-z0-9._-]*)$`)

// How a tool gets its authority (GRF-2009).
const (
	// AsPerson trades the person's consent at the estate's sign-in
	// provider for a pass naming the agent and the person, for one product.
	AsPerson = "person"
	// AsMachine calls a catalog hub action through the hub's tool door,
	// run by a runner that holds its credentials: lent to the person who
	// is there, on a live template, or to the template's own agent, served
	// on the gate, on a workspace job (GRF-2018).
	AsMachine = "machine"
	// AsHub calls the Vantage hub's API as the template's own agent, with
	// its token, which only the gate holds: a workspace job's way to read
	// and work the items of the workspace its install is in, and no other
	// (GRF-5012).
	AsHub = "hub"
	// AsPublic reads the public web for nobody: the gate fetches a page
	// with no credential, by GET alone, and only at an address the
	// conversation already holds (GRF-2015).
	AsPublic = "public"
	// AsForge lends git in a conversation the person's own sign-in at the
	// forge, for every repository the program names: the forge holds the
	// call to what the person may do there, and the gate to the program's
	// repositories. A job keeps its template's repositories.
	AsForge = "forge"
)

// Template is one kind of agent.
type Template struct {
	// Name is its slug, and the name of its agent in the hub.
	Name string `yaml:"name"`
	// Base says the template is only built on: never offered, tested, or
	// run (ORC-0075).
	Base bool `yaml:"base"`
	// Extends names the base the template builds on, in the same folder.
	Extends string `yaml:"extends"`
	// Wires names a job a suite member ships, as product/name, that this
	// file wires for the estate: who answers for it, who its agent signs in
	// as, its model, image, and budget (ORC-0060 point 5). What the job does
	// is the member's.
	Wires string `yaml:"wires"`
	// Judge says the job grades other runs, so it may run on a model of
	// another maker that the program names in judges (GRF-4001 point 4).
	Judge bool `yaml:"judge"`
	// Version is raised by each change to the file.
	Version int `yaml:"version"`
	// Owner is who answers for it, by sign-in address.
	Owner string `yaml:"owner"`
	// Identity is its agent's own identity at the estate's sign-in
	// provider, which a pass names (GRF-2009). A template with a tool that
	// acts as the person names one.
	Identity string `yaml:"identity"`
	// Runs is whom a job acts for, RunsWorkspace or RunsPersonal, or
	// RunsLive for tools alone. Left out, it is an agent a conversation
	// runs on.
	Runs string `yaml:"runs"`
	// Repositories are the program's repositories its conversations may
	// fetch and push, through the gate's forge door. None, and the gate
	// lends it no forge.
	Repositories []string `yaml:"repositories"`
	// Plugins are the plugins its conversations load from a repository,
	// read as their person at the forge (plugins.go).
	Plugins []PluginSource `yaml:"plugins"`
	// Covers is whose tools a live template names, CoversPersonal or
	// CoversWorkspace. Only a live template says.
	Covers string `yaml:"covers"`
	// Image is the image its sandbox's engine starts from: an estate's
	// layers built on Graft's base (ORC-0075). Empty is the estate's own,
	// the image Graft's own sessions start from.
	Image        string         `yaml:"image"`
	Model        string         `yaml:"model"`
	Instructions string         `yaml:"instructions"`
	Budget       TemplateBudget `yaml:"budget"`
	// Lives is how long one run may work.
	Lives Wait `yaml:"lives"`
	// Ceiling is the most memory and CPU a conversation's sandbox on it
	// may use; a part left out is the program's (ORC-0077 point 15).
	Ceiling Ceiling `yaml:"ceiling"`
	// Reach are the hosts its sandbox reaches besides Graft, such as the
	// package registries a build needs. None of them gets a credential.
	Reach []string `yaml:"reach"`
	// Picks are the shelf tools it names, each at a level; it writes no
	// tool out (ORC-1023 point 5). Tools are those tools as it holds them.
	Picks Picks          `yaml:"tools"`
	Tools []TemplateTool `yaml:"-"`
	// WaitsFor are the tools whose every act waits for a person; no other
	// act does (GRF-2010).
	WaitsFor []string `yaml:"waits_for"`
	// Risks are the three it declares; with strangers and private data, a
	// tool that sends out must wait (GRF-2010).
	Risks Risks `yaml:"risks"`
	// Systems is ReadOnly where its conversations change no repository,
	// cluster, or cloud, whatever level their person's packs hold: each
	// such tool is held at its highest level that changes nothing
	// (ORC-0080). A template above may set it, and never take it off.
	Systems string `yaml:"systems"`
	// Release is the small group a released version serves first, until
	// its test tasks pass.
	Release []Grant `yaml:"release"`
	// Tests are the version's test tasks, each with a known answer.
	Tests []TestTask `yaml:"tests"`
	// Fits are the kinds of space a job may be installed in: personal,
	// team, program, program:<key>, scope:<key>, or workspace:<slug>. A
	// job that names none fits anywhere.
	Fits []string `yaml:"fits"`
	// Settings are what each person picks values for, in the hub.
	Settings []Setting `yaml:"settings"`
	// Work says what counts as work for a job: WorkEach, or left out for
	// only when something changed.
	Work string `yaml:"work"`
	// Fence says where a job's runs may write: FenceOwn, or left out for
	// wherever its person may.
	Fence string `yaml:"fence"`
	// After names the personal job of the same person a personal job
	// starts after: at a time its person picked, the hub waits for their
	// run of that job at the time of the same name to end. Left out, it
	// runs on the clock alone.
	After string `yaml:"after"`
	// Sandbox names the estate's SandboxTemplate its sandbox starts from,
	// where Graft makes its sandboxes from one (GRF-1007). Left out, it is
	// the program's base; a template names its own only when its sandbox
	// needs a shape or a fence of its own.
	Sandbox string `yaml:"sandbox"`

	// File is where the template was read from.
	File string `yaml:"-"`
	// Stack are the bases it was built on, as name@version, lowest first;
	// a wired job's is the shipped job, as product/name@version.
	Stack []string `yaml:"-"`
}

// TemplateBudget caps what its runs spend, in US dollars: one run, and
// every run of the template in a window.
type TemplateBudget struct {
	Run    float64 `yaml:"run"`
	Window float64 `yaml:"window"`
	Per    Wait    `yaml:"per"`
}

// TemplateTool is one tool a template's agent may call: a shelf tool at
// the level the template or its person's pack names (ORC-1023).
type TemplateTool struct {
	ID string
	// Level is the shelf level it is held at.
	Level       string
	Description string
	// Authority is AsPerson or AsMachine.
	Authority string
	// Product is the address of what an AsPerson tool's pass is for, as
	// the sign-in provider names it; Scopes are what the pass may do there,
	// and Paths the paths under the product a call may reach. An AsHub
	// tool's Paths are under the hub's API, /api/v1.
	Product string
	Scopes  []string
	Paths   []string
	// Tenant names the other tenant of the sign-in provider the tool's
	// passes are got in; empty is the estate's own (Program.Tenants).
	Tenant string
	// Calls names each call past a read that an AsPerson tool may make,
	// exactly: a method and a path, as `POST /v1.0/me/messages`, where `*`
	// stands for one part of the path. A tool that names any makes no other
	// call that is not a read, so a tool that writes a draft cannot send it.
	// A call named here may be a read the product takes as a POST, on a
	// tool that changes nothing.
	Calls []string
	// Action is the hub action an AsMachine tool calls through the door.
	Action string
	// Changes says the tool changes something outside the hub; Undo that
	// what it changes can be undone; SendsOut that it sends something out
	// of the estate.
	Changes  bool
	Undo     bool
	SendsOut bool
	// HubOnly says the tool's answer is the hub's alone, such as a link
	// that opens a file in the person's browser, which is a key (VAN-5028
	// point 10): no agent's list names the tool, and the hub calls it for
	// its person.
	HubOnly bool
	// Inputs names the tool's inputs, for the agent.
	Inputs map[string]string
	// Serve opens the tool to a plain client in the sandbox, such as a
	// plugin's MCP server or a command line, at an address on the gate:
	// the tool's grant, held by the gate (GRF-2012). Every tool of a
	// template with an agent is served: it is how a conversation reaches
	// one.
	Serve *Serve
	// MCP says an AsPerson tool's product is one MCP server, Streamable
	// HTTP at the tool's one path: the session's Claude Code reaches it
	// through the gate as that server. Any other served tool reaches it as
	// an MCP server the gate runs, whose one tool makes a call the tool's
	// grant holds.
	MCP bool
	// Tools are the MCP server's own tools the level holds, by name
	// (ORC-1023 point 4). The gate refuses a call of any other, and lists
	// no other.
	Tools []string
	// CA is the certificate, as PEM, that signs an AsPerson tool's product
	// where no public authority does, such as a cluster's own API server.
	// The gate trusts it for that product alone.
	CA string
	// Card is how a call reads on its live card, from the shelf alone.
	Card *Card
	// Timeout is how long an agent waits for one call, where the shelf
	// says; CallTimeout reads it.
	Timeout time.Duration
}

// ServedAt says the tool is served at an address of its own on the gate.
// git reaches a forge tool through the forge door instead.
func (tool *TemplateTool) ServedAt() bool {
	return tool.Serve != nil && tool.Authority != AsForge
}

// Serve names the variables that tell a sandbox where a served tool is.
// URL gets the tool's address on the gate, and Token, where named, the
// session's own secret, the one thing the sandbox holds (GRF-2009).
// Kubeconfig names the context a Kubernetes client finds the tool by
// instead: the sandbox's kubeconfig points that context at the tool's
// address on the gate, with the session's secret as its token. Azure
// names the cloud the Azure command line finds the tool by, and Endpoint
// which of that cloud's endpoints the tool's product is (cloudEndpoints):
// Resource Manager where it names none. The command line calls the product
// at its own address, carried to the gate, and its managed identity is the
// gate's stand-in.
// Git names the addresses git finds the tool's repositories under, on a
// forge whose own sign-in is the person's at the sign-in provider: git in
// the sandbox reads each as the same path at the tool's address on the
// gate, so a repository is cloned by its usual address.
type Serve struct {
	URL        string   `yaml:"url"`
	Token      string   `yaml:"token"`
	Kubeconfig string   `yaml:"kubeconfig"`
	Azure      string   `yaml:"azure"`
	Endpoint   string   `yaml:"endpoint"`
	Git        []string `yaml:"git"`
}

// Named is the name a client finds the tool by in its own configuration,
// as kind:name, such as kubeconfig:prod, azure:acme, azure:acme/graph, or
// the first of its git addresses; empty where the tool is found by a
// variable.
func (s *Serve) Named() string {
	switch {
	case s.Kubeconfig != "":
		return "kubeconfig:" + s.Kubeconfig
	case s.Azure != "":
		if s.Endpoint != "" {
			return "azure:" + s.Azure + "/" + s.Endpoint
		}
		return "azure:" + s.Azure
	case len(s.Git) > 0:
		return "git:" + s.Git[0]
	}
	return ""
}

// resourceManager is what the Azure command line's configuration calls a
// cloud's Resource Manager, and cloudEndpoints what it calls each endpoint
// a served tool may be, by the name the shelf gives it.
const resourceManager = "resource_manager"

var cloudEndpoints = map[string]string{"": resourceManager, "graph": "microsoft_graph_resource_id"}

// AzureEndpoint is what the Azure command line's configuration calls the
// endpoint the tool is, or empty where it is none Graft knows.
func (s *Serve) AzureEndpoint() string { return cloudEndpoints[s.Endpoint] }

// CloudHost is the host of a tool that serves the Azure command line, by
// which the gate knows a call for it; empty where the tool serves none, or
// its product is not an https address of a host alone.
func (tool *TemplateTool) CloudHost() string { return cloudHost(tool.Product, tool.Serve) }

func cloudHost(product string, s *Serve) string {
	if s == nil || s.Azure == "" {
		return ""
	}
	u, err := url.Parse(product)
	if err != nil || u.Scheme != "https" || u.Port() != "" || strings.Trim(u.Path, "/") != "" {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// inTenant is what a cloud's name or host is claimed as: the Azure command
// line reaches the same ones in each tenant it signs in to, so a tool in
// another tenant takes them there alone.
func inTenant(name, tenant string) string {
	if tenant == "" {
		return name
	}
	return name + "@" + tenant
}

// claims are what a served tool on product, in tenant, takes for itself
// alone in a sandbox: its variables, the name its client finds it by, and
// its host on the Azure command line.
func (s *Serve) claims(product, tenant string) []string {
	if s == nil {
		return nil
	}
	out := s.Vars()
	host := cloudHost(product, s)
	if host == "" {
		tenant = "" // any other client knows a tool by its name alone
	}
	if s.Named() != "" {
		out = append(out, inTenant(s.Named(), tenant))
	}
	if host != "" {
		out = append(out, inTenant("host:"+host, tenant))
	}
	return out
}

// cloudless is tools without each that serves an endpoint of a cloud whose
// Resource Manager none of them serves in its tenant, and why each is left out: the
// Azure command line signs in at Resource Manager first.
func cloudless(tools []TemplateTool) (kept []TemplateTool, off []string) {
	managed := map[string]bool{}
	for _, tool := range tools {
		if tool.Serve != nil && tool.Serve.Azure != "" && tool.Serve.Endpoint == "" {
			managed[inTenant(tool.Serve.Azure, tool.Tenant)] = true
		}
	}
	for _, tool := range tools {
		if tool.Serve != nil && tool.Serve.Azure != "" && !managed[inTenant(tool.Serve.Azure, tool.Tenant)] {
			off = append(off, fmt.Sprintf("%s: it is the %s of cloud %s, whose Resource Manager no tool here serves, and the Azure command line signs in there first", tool.ID, tool.Serve.Endpoint, inTenant(tool.Serve.Azure, tool.Tenant)))
			continue
		}
		kept = append(kept, tool)
	}
	return kept, off
}

// Vars are the variables the tool sets in the sandbox.
func (s *Serve) Vars() []string {
	var out []string
	for _, v := range []string{s.URL, s.Token} {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// serveEnv is a variable a served tool may set: upper case, and none that
// names a credential or what the engine runs by.
var serveEnv = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// reservedEnv are prefixes and names a served tool may never set.
var reservedEnv = []string{"ANTHROPIC_", "GRAFT_", "CLAUDE_", "GIT_", "AZURE_", "IDENTITY_", "HOME", "PATH", "SHELL", "USER", "KUBECONFIG", "REQUESTS_CA_BUNDLE"}

func reserved(name string) bool {
	for _, r := range reservedEnv {
		if name == r || (strings.HasSuffix(r, "_") && strings.HasPrefix(name, r)) {
			return true
		}
	}
	return false
}

// Hosted says the shared host runs the template's job as a conversation
// (ORC-0077 point 1): every template with an agent.
func (t *Template) Hosted() bool { return !t.Live() }

// Served are the template's tools a plain client in the sandbox reaches.
func (t *Template) Served() []TemplateTool {
	var out []TemplateTool
	for _, tool := range t.Tools {
		if tool.ServedAt() {
			out = append(out, tool)
		}
	}
	return out
}

// Setting is one thing each person picks for a job, and its choices. A
// choice of the setting `times` ends in the clock time it runs at, as
// `morning 07:00`.
type Setting struct {
	Name    string   `yaml:"name"`
	Choices []string `yaml:"choices"`
}

// SettingsLine is the settings as the catalog entry says them:
// `times: morning 07:00, end of day 17:00; tone: short, full`.
func (t *Template) SettingsLine() string {
	var parts []string
	for _, s := range t.Settings {
		parts = append(parts, s.Name+": "+strings.Join(s.Choices, ", "))
	}
	return strings.Join(parts, "; ")
}

// Reaches is what a run of the template can touch and how, as one text that
// changes when any of it does (GRF-5016): its sandbox's hosts, each tool's
// authority and what it may do, which acts wait, who hands it work, what it
// is offered, its risks, its identity, how it runs, whose tools it names,
// and its fence. Its words, model, image, and limits are not reach, a
// base's own included: what a base adds to reach is in the template's own
// fields, so a base names only which it is, never its version. What a
// template may leave out is left out of the text, so a template that says
// nothing new keeps the reach it had.
func (t *Template) Reaches() string {
	type tool struct {
		ID, Authority, Product, Action string
		Scopes, Paths                  []string
		Calls                          []string `json:",omitempty"`
		// Tools are an MCP server's own, by name.
		Tools                            []string `json:",omitempty"`
		Changes, Undo, SendsOut, HubOnly bool
		Tenant                           string `json:",omitempty"`
		// Served is a tool a plain client in the sandbox reaches too.
		Served bool `json:",omitempty"`
	}
	r := struct {
		Identity, Runs, Fence string
		Covers                string `json:",omitempty"`
		Hosts, WaitsFor       []string
		Tools                 []tool
		Repositories          []string       `json:",omitempty"`
		Plugins               []PluginSource `json:",omitempty"`
		Systems               string         `json:",omitempty"`
		Risks                 Risks
		// Stack is each base it stands on, so moving to another base
		// waits for an admin's yes (ORC-0075).
		Stack []string `json:",omitempty"`
	}{Stack: baseNames(t.Stack), Identity: t.Identity, Runs: t.Runs, Fence: t.Fence, Covers: t.Covers, Hosts: t.Reach, WaitsFor: t.WaitsFor, Repositories: t.Repositories, Plugins: t.Plugins, Systems: t.Systems, Risks: t.Risks}
	for _, x := range t.Tools {
		r.Tools = append(r.Tools, tool{ID: x.ID, Authority: x.Authority, Product: x.Product, Tenant: x.Tenant, Action: x.Action, Scopes: x.Scopes, Paths: x.Paths, Calls: x.Calls, Tools: x.Tools, Changes: x.Changes, Undo: x.Undo, SendsOut: x.SendsOut, HubOnly: x.HubOnly, Served: x.Serve != nil})
	}
	b, _ := json.Marshal(r)
	return string(b)
}

// baseNames are the bases of stack, each name@version, by name alone.
func baseNames(stack []string) []string {
	out := make([]string, 0, len(stack))
	for _, b := range stack {
		name, _, _ := strings.Cut(b, "@")
		out = append(out, name)
	}
	return out
}

// Risks are the three a template declares: it reads text from strangers,
// it reaches private data, and it can change or send something.
type Risks struct {
	Strangers bool `yaml:"strangers"`
	Private   bool `yaml:"private"`
	Acts      bool `yaml:"acts"`
}

// All says the template carries all three.
func (r Risks) All() bool { return r.Strangers && r.Private && r.Acts }

// TestTask is one test of a template's version: a task, and words its
// answer must hold.
type TestTask struct {
	Task   string   `yaml:"task"`
	Expect []string `yaml:"expect"`
}

// Brief is what the agent is told of the tool: its description, and for a
// tool that acts as the person, that the gate writes an MCP request's
// headers.
func (tool *TemplateTool) Brief() string {
	if tool.Authority != AsPerson {
		return tool.Description
	}
	if tool.MCP {
		return strings.TrimSpace(tool.Description + " Send its MCP server one JSON-RPC request as `body` (with `method=POST`); Graft sets the MCP headers. Call `tools/list` first for the arguments each tool takes. You hold these of its tools: " + strings.Join(tool.Tools, ", ") + ".")
	}
	return strings.TrimSpace(tool.Description + " When its product is an MCP server, send only the JSON-RPC request as `body` (with `method=POST`): Graft sets the MCP headers (MCP-Protocol-Version, Mcp-Method, Mcp-Name) from it, and the protocol version the server speaks in `params._meta` when the body names none. Call `tools/list` first: it names every tool the server offers and the arguments each takes, which the description may not.")
}

// PersonTools says a tool of the template acts as the person.
func (t *Template) PersonTools() bool {
	for _, tool := range t.Tools {
		if tool.Authority == AsPerson {
			return true
		}
	}
	return false
}

// ReadOnly is the one value of a template's systems.
const ReadOnly = "read"

// System says the tool reaches a system an estate's changes land in: its
// forge, a cluster, or a cloud.
func (tool *TemplateTool) System() bool {
	return tool.Authority == AsForge || tool.ServesGit() || (tool.Serve != nil && (tool.Serve.Kubeconfig != "" || tool.Serve.Azure != ""))
}

// ServesGit says git in the sandbox reaches the tool's repositories as
// the person, by the tool's own address on the gate.
func (tool *TemplateTool) ServesGit() bool { return tool.Serve != nil && len(tool.Serve.Git) > 0 }

// ServesGitPushes says a tool of the template serves git at a level that
// changes, so its conversations commit and push there.
func (t *Template) ServesGitPushes() bool {
	return slices.ContainsFunc(t.Tools, func(tool TemplateTool) bool { return tool.ServesGit() && tool.Changes })
}

// ForgesAsPerson says a tool of the template lends git the person's own
// sign-in at the forge, to fetch at least.
func (t *Template) ForgesAsPerson() bool {
	return slices.ContainsFunc(t.Tools, func(tool TemplateTool) bool { return tool.Authority == AsForge })
}

// PushesAsPerson says a tool of the template lends git the person's own
// sign-in at the forge at a level that changes.
func (t *Template) PushesAsPerson() bool {
	return slices.ContainsFunc(t.Tools, func(tool TemplateTool) bool { return tool.Authority == AsForge && tool.Changes })
}

// ReachesForge says a conversation on the template fetches: the
// repositories it names, or as its person at the forge.
func (t *Template) ReachesForge() bool {
	return len(t.Repositories) > 0 || t.ForgesAsPerson()
}

// ChangesRepositories says a conversation on the template pushes: to the
// repositories it names, or as its person at the forge.
func (t *Template) ChangesRepositories() bool {
	return len(t.Repositories) > 0 || t.PushesAsPerson()
}

// HubTools says a tool of the template calls the hub as its own agent.
func (t *Template) HubTools() bool {
	for _, tool := range t.Tools {
		if tool.Authority == AsHub {
			return true
		}
	}
	return false
}

// Tool is the template's tool with this id, or nil.
func (t *Template) Tool(id string) *TemplateTool {
	for i := range t.Tools {
		if t.Tools[i].ID == id {
			return &t.Tools[i]
		}
	}
	return nil
}

// ActWaits says an act of the tool waits for a person: only when the
// template names it in waits_for. Inside its grant an agent acts without
// asking, and an act that needs a yes gets it where it lands (GRF-2010).
func (t *Template) ActWaits(tool *TemplateTool) bool {
	return slices.Contains(t.WaitsFor, tool.ID)
}

// Job says an install fires the template's runs, with no item handed.
func (t *Template) Job() bool { return t.Runs == RunsWorkspace || t.Runs == RunsPersonal }

// Live says the template serves a person who is there, through a live
// session, and runs no agent of its own (ORC-0063).
func (t *Template) Live() bool { return t.Runs == RunsLive }

// LivePersonal says a live template names one person's own tools, which
// the organization's switch gives to everyone (ORC-0067).
func (t *Template) LivePersonal() bool { return t.Live() && t.Covers == CoversPersonal }

// Fenced says the template is a job that works in its person's own space,
// whose agent's words stay with that person (GRF-5014).
func (t *Template) Fenced() bool { return t.Job() && t.Fence == FenceOwn }

// Key is the template's name and version, as the catalog names it.
func (t *Template) Key() string { return fmt.Sprintf("%s@%d", t.Name, t.Version) }

// RunLives is how long one run may work.
func (t *Template) RunLives() time.Duration { return time.Duration(t.Lives) }

// ParseTemplate reads and checks one template, holding the tools it names
// from shelf. A key it does not know is an error.
func ParseTemplate(raw []byte, shelf []ShelfTool) (*Template, error) {
	t, err := decodeTemplate(raw)
	if err != nil {
		return nil, err
	}
	switch {
	case t.Base:
		err = t.baseOnly(shelf)
	case t.Extends != "":
		err = fmt.Errorf("extends %s: a template on a base loads with its folder", t.Extends)
	default:
		if err = t.equip(shelf); err == nil {
			err = t.check()
		}
	}
	if err != nil {
		return nil, fmt.Errorf("template %s: %w", t.Name, err)
	}
	return t, nil
}

// decodeTemplate reads one template file strictly, and checks nothing
// else: a template on a base is whole only once its chain is stacked.
func decodeTemplate(raw []byte) (*Template, error) {
	if err := refuseGoneTemplate(raw); err != nil {
		return nil, err
	}
	var t Template
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&t); err != nil {
		return nil, err
	}
	return &t, nil
}

func (t *Template) check() error {
	switch {
	case !slug.MatchString(t.Name):
		return fmt.Errorf("name %q: want a slug", t.Name)
	case t.Version <= 0:
		return fmt.Errorf("version: a whole number above 0, raised by each change")
	case !email.MatchString(t.Owner):
		return fmt.Errorf("owner: the sign-in address of who answers for it")
	case t.Runs != "" && !slices.Contains(runsKinds, t.Runs):
		return fmt.Errorf("runs %q: want %s", t.Runs, strings.Join(runsKinds, ", "))
	case !t.Live() && t.Covers != "":
		return fmt.Errorf("covers: only a template that runs %s says whose tools it names", RunsLive)
	case t.Live():
		return t.checkLive()
	case t.Job() && len(t.Repositories) > 0:
		return fmt.Errorf("runs %s: a job changes no repository, so it names no repositories", t.Runs)
	case t.Job() && len(t.Plugins) > 0:
		return fmt.Errorf("runs %s: a job has no person there to read a plugin's repository as, so it names no plugins", t.Runs)
	case t.Runs == RunsWorkspace && t.PersonTools():
		return fmt.Errorf("runs %s: a workspace job acts for no one person, so no tool acts as the person", t.Runs)
	case t.Runs != RunsWorkspace && t.HubTools():
		return fmt.Errorf("runs %s: only a workspace job calls the hub as its own agent; a run for a person reaches the hub as them", t.Runs)
	case strings.TrimSpace(t.Model) == "":
		return fmt.Errorf("model: the model its runs use")
	case t.Model == Strongest && !t.Job():
		return fmt.Errorf("model: only a job names %s, which its install answers; a conversation runs on a model it names by its id", Strongest)
	case t.Judge && !t.Job():
		return fmt.Errorf("judge: only a job grades other runs")
	case t.Model != Strongest && !t.Judge && ClaudeModel(t.Model) != nil:
		return fmt.Errorf("model: %w", ClaudeModel(t.Model))
	case strings.TrimSpace(t.Instructions) == "":
		return fmt.Errorf("instructions: what its agent is told")
	case t.Budget.Run <= 0:
		return fmt.Errorf("budget.run: the most one run may spend, in US dollars")
	case t.Budget.Window < t.Budget.Run:
		return fmt.Errorf("budget.window: what every run in a window may spend, at least budget.run")
	case t.Budget.Per <= 0:
		return fmt.Errorf("budget.per: the window, as 7d")
	case t.Lives <= 0:
		return fmt.Errorf("lives: how long a run may work")
	case len(t.Tests) == 0:
		return fmt.Errorf("tests: at least one test task with a known answer")
	case t.Systems != "" && t.Systems != ReadOnly:
		return fmt.Errorf("systems %q: want %s, where its conversations change no repository, cluster, or cloud; leave it out otherwise", t.Systems, ReadOnly)
	case t.Systems == ReadOnly && len(t.Repositories) > 0:
		return fmt.Errorf("systems %s: it changes no repository, so it names no repositories", ReadOnly)
	case t.Sandbox != "" && !sandboxName.MatchString(t.Sandbox):
		return fmt.Errorf("sandbox %q: a SandboxTemplate, by name: lowercase letters, digits, and -", t.Sandbox)
	}
	if err := checkGrants("release", t.Release); err != nil {
		return err
	}
	for _, r := range t.Repositories {
		if !strings.Contains(r, "/") || strings.Trim(r, "/") != r {
			return fmt.Errorf("repositories %q: a repository as the forge names it, such as acme/api", r)
		}
	}
	if err := checkPlugins(t.Plugins); err != nil {
		return err
	}
	for _, h := range t.Reach {
		if h == "" || strings.ContainsAny(h, "/:* ") {
			return fmt.Errorf("reach %q: a host name, such as registry.npmjs.org", h)
		}
	}
	if err := t.checkTools(); err != nil {
		return err
	}
	if _, alone := cloudless(t.Tools); len(alone) > 0 {
		return fmt.Errorf("tool %s", alone[0])
	}
	if err := t.Ceiling.check(); err != nil {
		return err
	}
	if err := t.checkJobFields(); err != nil {
		return err
	}
	for i, tt := range t.Tests {
		if strings.TrimSpace(tt.Task) == "" || len(tt.Expect) == 0 {
			return fmt.Errorf("test %d: a task and the words its answer must hold", i+1)
		}
	}
	return nil
}

// checkLive checks a live template: tools and what each reaches, and none
// of what an agent of its own would need.
func (t *Template) checkLive() error {
	switch {
	case t.Covers != CoversPersonal && t.Covers != CoversWorkspace:
		return fmt.Errorf("covers %q: a template that runs %s says whose tools it names: %s, one person's own things, or %s, a system a team uses", t.Covers, t.Runs, CoversPersonal, CoversWorkspace)
	case strings.TrimSpace(t.Image) != "" || strings.TrimSpace(t.Model) != "" || strings.TrimSpace(t.Instructions) != "":
		return fmt.Errorf("runs %s: the hub's own agent calls its tools, so it names no image, model, or instructions", t.Runs)
	case t.Budget != (TemplateBudget{}) || t.Lives != 0:
		return fmt.Errorf("runs %s: it has no run of its own, so it names no budget or lives", t.Runs)
	case len(t.Reach) > 0:
		return fmt.Errorf("runs %s: it has no sandbox, so it names no reach", t.Runs)
	case len(t.Repositories) > 0:
		return fmt.Errorf("runs %s: it has no agent to change a repository, so it names no repositories", t.Runs)
	case len(t.Plugins) > 0:
		return fmt.Errorf("runs %s: it has no agent to load a plugin, so it names no plugins", t.Runs)
	case len(t.Tests) > 0 || len(t.Release) > 0:
		return fmt.Errorf("runs %s: it has no agent to test, so it names no tests and no release group; the catalog's vetting holds a new version", t.Runs)
	case len(t.Settings) > 0 || t.Work != "" || t.Fence != "" || t.After != "":
		return fmt.Errorf("runs %s: settings, work, fence, and after are a job's", t.Runs)
	case t.Sandbox != "":
		return fmt.Errorf("runs %s: it has no sandbox, so it names no sandbox", t.Runs)
	case len(t.Tools) == 0:
		return fmt.Errorf("runs %s: its tools are all it is, so it names at least one", t.Runs)
	case t.HubTools():
		return fmt.Errorf("runs %s: the hub's agent holds the hub's own tools, so no tool here calls the hub", t.Runs)
	}
	if t.LivePersonal() && len(t.Fits) > 0 {
		return fmt.Errorf("covers %s: the organization's switch gives it to everyone, so it names no fits", t.Covers)
	}
	for _, f := range t.Fits {
		if !fitKind.MatchString(f) {
			return fmt.Errorf("fits %q: want personal, team, program, program:<key>, scope:<key>, or workspace:<slug>", f)
		}
	}
	return t.checkTools()
}

// checkTools checks each tool, which acts wait, and the three risks.
func (t *Template) checkTools() error {
	seen := map[string]bool{}
	envs := map[string]bool{}
	acts := false
	for _, tool := range t.Tools {
		if !slug.MatchString(tool.ID) || seen[tool.ID] {
			return fmt.Errorf("tool %q: want a slug, once", tool.ID)
		}
		seen[tool.ID] = true
		switch tool.Authority {
		case AsPerson:
			if !strings.HasPrefix(tool.Product, "https://") || len(tool.Scopes) == 0 || len(tool.Paths) == 0 || tool.Action != "" {
				return fmt.Errorf("tool %s: a tool that acts as the person names its product's https address, its scopes, and the paths it may reach, and no action", tool.ID)
			}
			for _, p := range tool.Paths {
				if !strings.HasPrefix(p, "/") || strings.Contains(p, "..") {
					return fmt.Errorf("tool %s: path %q: a path under the product, starting with /", tool.ID, p)
				}
			}
			if t.Identity == "" {
				return fmt.Errorf("tool %s acts as the person, so identity names the template's agent at the sign-in provider", tool.ID)
			}
			if err := tool.checkCalls(); err != nil {
				return err
			}
		case AsMachine:
			if !actionID.MatchString(tool.Action) || tool.Product != "" || len(tool.Scopes) > 0 || len(tool.Paths) > 0 {
				return fmt.Errorf("tool %s: a tool that acts as a machine identity names its hub action, and no product or scopes", tool.ID)
			}
		case AsHub:
			if len(tool.Paths) == 0 || tool.Product != "" || len(tool.Scopes) > 0 || tool.Action != "" {
				return fmt.Errorf("tool %s: a tool that calls the hub names the paths under /api/v1 it may reach, and no product, scopes, or action", tool.ID)
			}
			for _, p := range tool.Paths {
				if !strings.HasPrefix(p, "/") || strings.Contains(p, "..") || strings.HasPrefix(p, "/api/") {
					return fmt.Errorf("tool %s: path %q: a path under the hub's /api/v1, starting with /, such as /items", tool.ID, p)
				}
			}
		case AsPublic:
			switch {
			case tool.Product != "" || len(tool.Scopes) > 0 || len(tool.Paths) > 0 || tool.Action != "" || len(tool.Calls) > 0:
				return fmt.Errorf("tool %s: a tool that reads the public web reaches any public address the conversation holds, so it names no product, scopes, paths, calls, or action", tool.ID)
			case tool.Changes || tool.Undo || tool.SendsOut || tool.MCP || tool.HubOnly:
				return fmt.Errorf("tool %s: a tool that reads the public web only reads, by GET with no credential, so it names none of changes, undo, sends_out, mcp, or hub_only", tool.ID)
			case tool.Serve == nil:
				return fmt.Errorf("tool %s: a tool that reads the public web is a conversation's, served on the gate; name serve: {}", tool.ID)
			case !t.Risks.Strangers:
				return fmt.Errorf("tool %s: the public web is strangers' text; declare risks: { strangers: true } (GRF-2010)", tool.ID)
			}
		case AsForge:
			switch {
			case tool.Product != "" || len(tool.Scopes) > 0 || len(tool.Paths) > 0 || tool.Action != "" || len(tool.Calls) > 0 || tool.CA != "":
				return fmt.Errorf("tool %s: a tool that lends git the person's sign-in at the forge reaches the program's repositories, so it names no product, scopes, paths, calls, action, or ca", tool.ID)
			case tool.SendsOut || tool.Undo || tool.MCP || tool.HubOnly:
				return fmt.Errorf("tool %s: a tool that lends git the forge fetches the estate's own repositories, and pushes to them at a level with changes: true, so it names none of sends_out, undo, mcp, or hub_only", tool.ID)
			case tool.Serve == nil:
				return fmt.Errorf("tool %s: git reaches the forge through the gate's forge door; name serve: {}", tool.ID)
			case t.Job():
				return fmt.Errorf("tool %s: a job pushes to its template's repositories, never as a person; take it off", tool.ID)
			}
		default:
			return fmt.Errorf("tool %s: authority %q: want %s, %s, %s, %s, or %s", tool.ID, tool.Authority, AsPerson, AsMachine, AsHub, AsPublic, AsForge)
		}
		if tool.CA != "" {
			if tool.Authority != AsPerson {
				return fmt.Errorf("tool %s: ca is the authority that signs a product's certificate, for a tool that acts as the person", tool.ID)
			}
			if !x509.NewCertPool().AppendCertsFromPEM([]byte(tool.CA)) {
				return fmt.Errorf("tool %s: ca holds no certificate in PEM", tool.ID)
			}
		}
		if tool.Tenant != "" && tool.Authority != AsPerson {
			return fmt.Errorf("tool %s: tenant is where a tool that acts as the person gets its passes", tool.ID)
		}
		if tool.HubOnly && (tool.Authority != AsPerson || tool.SendsOut) {
			return fmt.Errorf("tool %s: hub_only is a tool that acts as the person and sends nothing out, whose answer only the hub reads", tool.ID)
		}
		if tool.Authority != AsPerson && len(tool.Calls) > 0 {
			return fmt.Errorf("tool %s: calls names what a tool that acts as the person may call at its product", tool.ID)
		}
		if tool.Undo && !tool.Changes {
			return fmt.Errorf("tool %s: undo says what it changes can be undone, and it changes nothing", tool.ID)
		}
		if err := t.checkServe(tool, envs); err != nil {
			return err
		}
		if err := tool.checkServer(); err != nil {
			return err
		}
		if t.Systems == ReadOnly && tool.System() && (tool.Changes || tool.SendsOut) {
			return fmt.Errorf("tool %s at %s: it changes a system, and the template says systems: %s; name a level that only reads", tool.ID, tool.Level, ReadOnly)
		}
		acts = acts || tool.Changes || tool.SendsOut
	}
	if acts && !t.Risks.Acts {
		return fmt.Errorf("risks.acts: a tool changes or sends something, so the template declares it can")
	}
	for _, id := range t.WaitsFor {
		if !seen[id] {
			return fmt.Errorf("waits_for: %s is not one of its tools", id)
		}
	}
	// The three risks are checked here, once, not on each act (GRF-2010).
	if t.Risks.Strangers && t.Risks.Private {
		for _, tool := range t.Tools {
			if tool.SendsOut && !slices.Contains(t.WaitsFor, tool.ID) {
				return fmt.Errorf("tool %s: it sends something out of the estate, and this template reads text from strangers and reaches private data; %s", tool.ID, sendOutFix(t))
			}
		}
	}
	return nil
}

// sendOutFix is what a template that may not send out does about a tool
// that does: a live template or a conversation holds the send for its
// person, and a job has nobody to send it.
func sendOutFix(t *Template) string {
	if !t.Job() {
		return "name it in waits_for, or take it off"
	}
	return "take it off"
}

// checkServe checks a tool a plain client reaches: one that acts as the
// person or as the template's agent at the hub, in a sandbox of the
// template's own, that no act of waits for a person, since a plain client
// has no way to wait; each variable it sets is its own.
func (t *Template) checkServe(tool TemplateTool, envs map[string]bool) error {
	if tool.Serve == nil {
		switch {
		case t.Runs == RunsLive:
			return nil
		case tool.Authority == AsMachine && t.Runs == RunsWorkspace:
			return fmt.Errorf("tool %s: a workspace job reaches its machine tool only served on the gate, which calls it through the hub's tool door as the job's own agent (GRF-2018); name serve: { url: <VARIABLE> }, the variable that tells its client where", tool.ID)
		}
		return fmt.Errorf("tool %s: a conversation reaches its tools only served on the gate (ORC-0077 point 10); name serve, with the variable that tells its client where", tool.ID)
	}
	switch {
	case t.Runs == RunsLive:
		return fmt.Errorf("tool %s: serve opens a tool to a client in a sandbox, and a live template has none", tool.ID)
	case tool.Authority == AsMachine && t.Runs == RunsPersonal:
		return fmt.Errorf("tool %s: a machine tool is lent to the person who is there, on a live template, or to a workspace job's own agent (GRF-2018); a personal job works for its person while they are away, so it holds none", tool.ID)
	case tool.Authority == AsMachine && !t.Job():
		return fmt.Errorf("tool %s: a machine tool is lent to the person who is there, on a live template, or to a workspace job's own agent (GRF-2018); a conversation's tools act as its person, so it holds none", tool.ID)
	case tool.HubOnly:
		return fmt.Errorf("tool %s: a tool whose answer only the hub reads is served to no client", tool.ID)
	case slices.Contains(t.WaitsFor, tool.ID) && t.Job():
		return fmt.Errorf("tool %s: every act of it waits for a person, and a job has nobody to send it (GRF-2014); take it out of waits_for, or leave serve off", tool.ID)
	}
	if tool.Serve.Endpoint != "" && tool.Serve.Azure == "" {
		return fmt.Errorf("tool %s: endpoint says which of a cloud's endpoints the tool is, so it goes with azure, the cloud", tool.ID)
	}
	if clients := []bool{tool.Serve.Kubeconfig != "", tool.Serve.Azure != "", tool.ServesGit()}; len(slices.DeleteFunc(clients, func(named bool) bool { return !named })) > 1 {
		return fmt.Errorf("tool %s: serve names one of kubeconfig, azure, and git", tool.ID)
	}
	if k := tool.Serve.Kubeconfig; k != "" {
		switch {
		case tool.Authority != AsPerson || tool.MCP:
			return fmt.Errorf("tool %s: kubeconfig serves a Kubernetes cluster's API, which acts as the person and is no MCP server", tool.ID)
		case !slug.MatchString(k) || envs["kubeconfig:"+k]:
			return fmt.Errorf("tool %s: kubeconfig %q: a context name, lowercase letters, digits, and -, once across the template", tool.ID, k)
		}
		envs["kubeconfig:"+k] = true
	} else if a := tool.Serve.Azure; a != "" {
		switch {
		case tool.Authority != AsPerson || tool.MCP:
			return fmt.Errorf("tool %s: azure serves a cloud's API, such as its Resource Manager, which acts as the person and is no MCP server", tool.ID)
		case tool.CloudHost() == "":
			return fmt.Errorf("tool %s: azure serves a cloud's API, so its product is that API's https address with no port or path, such as https://management.azure.com", tool.ID)
		case tool.Serve.AzureEndpoint() == "":
			return fmt.Errorf("tool %s: endpoint %q: want graph, the cloud's Microsoft Graph; leave it out for its Resource Manager", tool.ID, tool.Serve.Endpoint)
		case !slug.MatchString(a) || envs[inTenant(tool.Serve.Named(), tool.Tenant)]:
			return fmt.Errorf("tool %s: azure %q: a cloud name, lowercase letters, digits, and -, once across the template for each of its endpoints", tool.ID, a)
		case envs[inTenant("host:"+tool.CloudHost(), tool.Tenant)]:
			return fmt.Errorf("tool %s: another tool serves the Azure command line %s already", tool.ID, tool.CloudHost())
		}
		envs[inTenant(tool.Serve.Named(), tool.Tenant)], envs[inTenant("host:"+tool.CloudHost(), tool.Tenant)] = true, true
	} else if tool.ServesGit() {
		if err := tool.checkGit(envs); err != nil {
			return err
		}
	} else if tool.Authority == AsPublic {
		if len(tool.Serve.Vars()) > 0 {
			return fmt.Errorf("tool %s: a tool that reads the public web is the agent's alone, as an MCP server the gate runs, so serve names no variable", tool.ID)
		}
	} else if tool.Authority == AsForge {
		if len(tool.Serve.Vars()) > 0 {
			return fmt.Errorf("tool %s: git finds the forge door by its own settings, so serve names no variable", tool.ID)
		}
	} else if tool.Serve.URL == "" {
		return fmt.Errorf("tool %s: serve names url, the variable that tells its client where, kubeconfig, the context a Kubernetes client finds it by, azure, the cloud the Azure command line finds it by, or git, the addresses git finds its repositories under", tool.ID)
	}
	for _, name := range tool.Serve.Vars() {
		if !serveEnv.MatchString(name) || reserved(name) || envs[name] {
			return fmt.Errorf("tool %s: serve variable %q: an upper-case name, once across the template, and none the engine runs by (ANTHROPIC_, AZURE_, CLAUDE_, GIT_, GRAFT_, IDENTITY_, HOME, KUBECONFIG, PATH, REQUESTS_CA_BUNDLE, SHELL, USER)", tool.ID, name)
		}
		envs[name] = true
	}
	return nil
}

// checkGit checks a tool git reaches by its own address on the gate: a
// forge that takes the person's pass over https, and under it each
// address a repository is cloned from, on the product's own host and
// inside the tool's paths.
func (tool *TemplateTool) checkGit(envs map[string]bool) error {
	if tool.Authority != AsPerson || tool.MCP {
		return fmt.Errorf("tool %s: git serves a forge that takes the person's pass, so it acts as the person and is no MCP server", tool.ID)
	}
	product, err := url.Parse(tool.Product)
	if err != nil || product.Scheme != "https" || strings.Trim(product.Path, "/") != "" {
		return fmt.Errorf("tool %s: git serves a forge, so its product is that forge's https address with no path, such as https://dev.azure.com", tool.ID)
	}
	for _, address := range tool.Serve.Git {
		u, err := url.Parse(address)
		switch {
		case err != nil || u.Scheme != "https" || u.Host != product.Host || !strings.HasSuffix(u.Path, "/") || u.RawQuery != "" || u.Fragment != "":
			return fmt.Errorf("tool %s: git %q: an address on %s that repositories are cloned from, ending in /", tool.ID, address, product.Host)
		case !slices.ContainsFunc(tool.Paths, func(p string) bool { return strings.HasPrefix(u.Path, p) }):
			return fmt.Errorf("tool %s: git %q: the tool reaches only %s", tool.ID, address, strings.Join(tool.Paths, ", "))
		case envs["git:"+address]:
			return fmt.Errorf("tool %s: git %q: once across the template", tool.ID, address)
		}
		if _, secret := u.User.Password(); secret {
			return fmt.Errorf("tool %s: git %q: an address holds no password", tool.ID, address)
		}
		envs["git:"+address] = true
	}
	return nil
}

// checkJobFields checks what a job says of itself to the hub: where it
// fits, what each person picks, what counts as work, and its fence.
func (t *Template) checkJobFields() error {
	if !t.Job() && (len(t.Fits) > 0 || len(t.Settings) > 0 || t.Work != "" || t.Fence != "" || t.After != "") {
		return fmt.Errorf("runs %s: fits, settings, work, fence, and after are a job's", t.Runs)
	}
	if t.After != "" && (t.Runs != RunsPersonal || !slug.MatchString(t.After) || t.After == t.Name) {
		return fmt.Errorf("after %q: want another personal job's name, on a personal job", t.After)
	}
	for _, f := range t.Fits {
		if !fitKind.MatchString(f) {
			return fmt.Errorf("fits %q: want personal, team, program, program:<key>, scope:<key>, or workspace:<slug>", f)
		}
	}
	names := map[string]bool{}
	for _, s := range t.Settings {
		if !slug.MatchString(s.Name) || names[s.Name] || len(s.Choices) == 0 {
			return fmt.Errorf("setting %q: want a slug, once, with its choices", s.Name)
		}
		names[s.Name] = true
		for _, c := range s.Choices {
			if strings.TrimSpace(c) == "" || strings.ContainsAny(c, ";,") {
				return fmt.Errorf("setting %s: choice %q: a few words, with no comma or semicolon", s.Name, c)
			}
		}
	}
	if t.Work != "" && t.Work != WorkEach {
		return fmt.Errorf("work %q: want %s, or leave it out", t.Work, WorkEach)
	}
	if t.Fence != "" && (t.Fence != FenceOwn || t.Runs != RunsPersonal) {
		return fmt.Errorf("fence %q: want %s, on a personal job", t.Fence, FenceOwn)
	}
	return nil
}

// LoadTemplates reads every template in dir: each .yaml or .yml file is
// one, and each that extends a base is stacked on its chain (ORC-0075).
// A file that does not parse, the second of two of one name, a broken
// base, every template on it, and a template that loosens its base are
// set aside with why, so one bad file stops only itself and what stands
// on it; only a folder that cannot be read is an error. A base is never
// among the templates it returns. A file that wires a job a member in
// ships ships lies on that job.
func LoadTemplates(dir string, shelf []ShelfTool, ships Ships) ([]*Template, []Broken, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("templates: %w", err)
	}
	var out []*Template
	var broken []Broken
	names := map[string]string{}
	for _, e := range entries {
		ext := filepath.Ext(e.Name())
		if e.IsDir() || (ext != ".yaml" && ext != ".yml") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		stem := strings.TrimSuffix(e.Name(), ext)
		raw, err := os.ReadFile(path)
		if err != nil {
			broken = append(broken, Broken{Name: stem, File: path, Why: err.Error()})
			continue
		}
		t, err := decodeTemplate(raw)
		if err != nil {
			broken = append(broken, Broken{Name: nameIn(raw, stem), File: path, Why: err.Error()})
			continue
		}
		if other, ok := names[t.Name]; ok {
			broken = append(broken, Broken{Name: t.Name, File: path, Why: fmt.Sprintf("template %s is in both %s and %s", t.Name, other, path)})
			continue
		}
		names[t.Name] = path
		t.File = path
		out = append(out, t)
	}
	run, aside := resolve(out, shelf, ships)
	return run, append(broken, aside...), nil
}

// nameIn is the name a template file gives itself, where its top level
// reads as YAML with a name that is a slug, else its file's.
func nameIn(raw []byte, file string) string {
	var top struct {
		Name string `yaml:"name"`
	}
	if yaml.Unmarshal(raw, &top) == nil && slug.MatchString(top.Name) {
		return top.Name
	}
	return file
}

// Pick is a shelf tool a template names, at a level (ORC-1023 point 5).
type Pick struct {
	Tool, Level string
}

// Picks are a template's tools, written as a map from each shelf tool's
// name to its level, as `tools: { mail: draft, files: read }`. A tool
// written out in full is refused with where it goes.
type Picks []Pick

func (p *Picks) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.SequenceNode {
		return fmt.Errorf("tools: a template names each tool from the shelf by name and level, as tools: { mail: draft }, and writes none out (ORC-1023 point 5); move each tool to a file in the program's shelf folder")
	}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("tools: name each tool from the shelf by name and level, as tools: { mail: draft }")
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		k, v := node.Content[i], node.Content[i+1]
		if v.Kind != yaml.ScalarNode || !slug.MatchString(k.Value) || !slug.MatchString(v.Value) || seen[k.Value] {
			return fmt.Errorf("tools: %q: a shelf tool's name, once, and one of its levels, as mail: draft", k.Value)
		}
		seen[k.Value] = true
		*p = append(*p, Pick{Tool: k.Value, Level: v.Value})
	}
	return nil
}

// equip holds each tool the template names, from shelf, at its level. A
// live template has no sandbox, so it holds its tools unserved.
func (t *Template) equip(shelf []ShelfTool) error {
	t.Tools = nil
	for _, p := range t.Picks {
		s := onShelf(shelf, p.Tool)
		if s == nil {
			return fmt.Errorf("tool %s: the shelf holds no such tool, or Graft set its file aside", p.Tool)
		}
		tool, ok := s.At(p.Level)
		if !ok {
			return fmt.Errorf("tool %s: it has no level %s (%s)", p.Tool, p.Level, levelNames(s))
		}
		if t.Live() {
			tool.Serve = nil
		}
		t.Tools = append(t.Tools, tool)
	}
	return nil
}

// Wait is a span of time in a template: whole days, as 7d, or a Go
// duration, as 36h.
type Wait time.Duration

func (w *Wait) UnmarshalYAML(node *yaml.Node) error {
	var s string
	if err := node.Decode(&s); err != nil {
		return err
	}
	got, err := ParseWait(s)
	if err != nil {
		return err
	}
	*w = got
	return nil
}

// ParseWait reads a wait as whole days, as 7d, or a duration, as 36h.
func ParseWait(s string) (Wait, error) {
	s = strings.TrimSpace(s)
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("%q: want whole days, as 7d, or a duration, as 36h", s)
		}
		return Wait(time.Duration(n) * 24 * time.Hour), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%q: want whole days, as 7d, or a duration, as 36h", s)
	}
	return Wait(d), nil
}
