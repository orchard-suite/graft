package program

import (
	"os"
	"strings"
	"testing"
)

// live is a template that runs live: tools the hub's own agent calls for
// a person who is there (ORC-0063).
const live = `
name: desk
version: 1
owner: lead@example.com
runs: live
covers: workspace
identity: agent-desk
fits: [personal, team]
tools: { files: read, send-mail: send, lookup: use }
risks: { strangers: true, private: true, acts: true }
waits_for: [send-mail]
`

// liveOn is a workspace live template that names these tools.
func liveOn(tools string) string {
	return strings.Replace(live, "tools: { files: read, send-mail: send, lookup: use }", "tools: { "+tools+" }", 1)
}

func TestALiveTemplateNamesToolsAndNothingAnAgentOfItsOwnWouldNeed(t *testing.T) {
	tmpl, err := parseWriter(live)
	if err != nil {
		t.Fatal(err)
	}
	if !tmpl.Live() || tmpl.Job() || tmpl.Fenced() || !tmpl.PersonTools() || tmpl.Image != "" || tmpl.Model != "" || len(tmpl.Tests) != 0 {
		t.Fatalf("parsed: %+v", tmpl)
	}
	if !tmpl.ActWaits(tmpl.Tool("send-mail")) || tmpl.ActWaits(tmpl.Tool("files")) {
		t.Error("only the tool it holds waits")
	}
	for name, c := range map[string]struct{ add, want string }{
		"an image":         {"image: registry.example.com/agents/desk:1.0.0\n", "no image, model, or instructions"},
		"a model":          {"model: claude-sonnet-5-5\n", "no image, model, or instructions"},
		"instructions":     {"instructions: Help.\n", "no image, model, or instructions"},
		"repositories":     {"repositories: [acme/api]\n", "no repositories"},
		"a budget":         {"budget: { run: 1, window: 5, per: 7d }\n", "no budget or lives"},
		"a lifetime":       {"lives: 1h\n", "no budget or lives"},
		"a sandbox reach":  {"reach: [registry.npmjs.org]\n", "no sandbox"},
		"tests":            {"tests: [{ task: Say hello., expect: [hello] }]\n", "no agent to test"},
		"a release group":  {"release: [{ path: teams, values: [relations] }]\n", "no agent to test"},
		"a job's settings": {"settings: [{ name: tone, choices: [plain] }]\n", "are a job's"},
		"a fence":          {"fence: own\n", "are a job's"},
	} {
		if _, err := parseWriter(live + c.add); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	noTools := live[:strings.Index(live, "tools:")] + "risks: { private: true }\n"
	if _, err := parseWriter(noTools); err == nil || !strings.Contains(err.Error(), "at least one") {
		t.Errorf("no tools: %v", err)
	}
	hub := strings.Replace(live, "lookup: use", "hub: work", 1)
	if _, err := parseWriter(hub); err == nil || !strings.Contains(err.Error(), "no tool here calls the hub") {
		t.Errorf("a hub tool: %v", err)
	}
	if _, err := parseWriter(strings.Replace(live, "fits: [personal, team]", "fits: [everywhere]", 1)); err == nil || !strings.Contains(err.Error(), "fits") {
		t.Errorf("a fit that is none: %v", err)
	}
}

func TestALiveTemplatesOwnThreeRisksAreCheckedWhenItLoads(t *testing.T) {
	if _, err := parseWriter(strings.Replace(live, "waits_for: [send-mail]\n", "", 1)); err == nil || !strings.Contains(err.Error(), "name it in waits_for") {
		t.Fatalf("a live template with all three risks and a send nobody holds: %v", err)
	}
	if _, err := parseWriter(strings.Replace(live, "risks: { strangers: true, private: true, acts: true }", "risks: { private: true }", 1)); err == nil || !strings.Contains(err.Error(), "risks.acts") {
		t.Fatalf("a tool that sends, and no risks.acts: %v", err)
	}
	noIdentity := strings.Replace(live, "identity: agent-desk\n", "", 1)
	if _, err := parseWriter(noIdentity); err == nil || !strings.Contains(err.Error(), "identity") {
		t.Fatalf("a tool as the person and no identity: %v", err)
	}
}

// mailbox is a personal live template: tools over one person's own mail
// and calendar, which an admin switches on for everyone (ORC-0067).
const mailbox = `
name: mail
version: 3
owner: lead@example.com
runs: live
covers: personal
identity: agent-mail
tools: { mail: draft, free-time: find, invite: send }
risks: { strangers: true, private: true, acts: true }
waits_for: [invite]
`

// mailShelf holds the mailbox's tools: mail reads, then drafts, and never
// sends; an invite sends, and waits.
const mailShelf = `
- id: mail
  authority: person
  product: https://graph.example.com
  undo: true
  serve: { url: MAIL_URL }
  levels:
  - { name: read, scopes: [Mail.Read], paths: [/v1.0/me/messages, /v1.0/me/mailFolders] }
  - name: draft
    scopes: [Mail.ReadWrite]
    changes: true
    calls: [POST /v1.0/me/messages, PATCH /v1.0/me/messages/*, POST /v1.0/me/messages/*/createReply]
- { id: free-time, authority: person, product: https://graph.example.com, serve: { url: FREE_URL }, levels: [{ name: find, scopes: [Calendars.Read], paths: [/v1.0/me/findMeetingTimes], calls: [POST /v1.0/me/findMeetingTimes] }] }
- { id: invite, authority: person, product: https://graph.example.com, serve: { url: INVITE_URL }, levels: [{ name: send, scopes: [Calendars.ReadWrite], paths: [/v1.0/me/events], changes: true, sends_out: true, calls: [POST /v1.0/me/events] }] }
`

func parseMailbox(template string) (*Template, error) { return parseOn(template, mailShelf) }

func TestALiveTemplateSaysWhoseToolsItNames(t *testing.T) {
	personal, err := parseMailbox(mailbox)
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := parseWriter(live)
	if err != nil {
		t.Fatal(err)
	}
	if !personal.LivePersonal() || workspace.LivePersonal() || workspace.Covers != CoversWorkspace {
		t.Fatalf("covers: %q and %q", personal.Covers, workspace.Covers)
	}
	for name, c := range map[string]struct{ src, want string }{
		"a live template that does not say":  {strings.Replace(live, "covers: workspace\n", "", 1), "says whose tools it names"},
		"a kind that is none":                {strings.Replace(live, "covers: workspace", "covers: team", 1), "says whose tools it names"},
		"a personal template with fits":      {strings.Replace(live, "covers: workspace", "covers: personal", 1), "names no fits"},
		"a template with an agent that says": {strings.Replace(job, "runs: personal", "runs: personal\ncovers: personal", 1), "only a template that runs live"},
	} {
		if _, err := parseWriter(c.src); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

func TestAToolThatNamesItsCallsMakesNoOtherPastARead(t *testing.T) {
	tmpl, err := parseMailbox(mailbox)
	if err != nil {
		t.Fatal(err)
	}
	draft := tmpl.Tool("mail")
	for call, want := range map[string]bool{
		"POST /v1.0/me/messages":                         true,
		"POST /v1.0/me/messages/":                        true,
		"PATCH /v1.0/me/messages/AAA":                    true,
		"POST /v1.0/me/messages/AAA/createReply":         true,
		"POST /v1.0/me/messages/AAA/send":                false,
		"POST /v1.0/me/messages/AAA/createReply/send":    false,
		"POST /v1.0/me/messages/AAA":                     false,
		"DELETE /v1.0/me/messages/AAA":                   false,
		"PATCH /v1.0/me/messages":                        false,
		"PATCH /v1.0/me/messages/AAA%2Fsend":             false,
		"PATCH /v1.0/me/messages/AAA%5csend":             false,
		"POST /v1.0/me/messages//createReply":            false,
		"POST /v1.0/me/messages/AAA%2fsend/createReply":  false,
		"post /v1.0/me/messages":                         false,
		"POST /v1.0/me/Messages":                         false,
		"POST /v1.0/me/sendMail":                         false,
		"POST /v1.0/users/other@example.com/messages":    false,
		"POST /v1.0/me/messages/AAA/createReply/../send": false,
	} {
		method, at, _ := strings.Cut(call, " ")
		if got := draft.NamesCall(method, at); got != want {
			t.Errorf("%s: named %v, want %v", call, got, want)
		}
	}
	// A tool that names no call names none: the gate then goes by `changes`.
	if read, _ := mustShelf(t, mailShelf)[0].At("read"); read.NamesCall("POST", "/v1.0/me/messages") {
		t.Error("a tool with no calls named one")
	}
	for name, c := range map[string]struct{ old, new, want string }{
		"a read":                   {"POST /v1.0/me/findMeetingTimes", "GET /v1.0/me/findMeetingTimes", "a read needs no call"},
		"no method":                {"POST /v1.0/me/findMeetingTimes", "/v1.0/me/findMeetingTimes", "want a method and a path"},
		"a path past its paths":    {"POST /v1.0/me/findMeetingTimes", "POST /v1.0/me/sendMail", "under none of its paths"},
		"a part that is half star": {"PATCH /v1.0/me/messages/*", "PATCH /v1.0/me/messages/A*", "one whole part"},
		"a path that ends open":    {"POST /v1.0/me/events]", "POST /v1.0/me/events/]", "ending in a name"},
		"a query":                  {"POST /v1.0/me/events]", `"POST /v1.0/me/events?send=1"]`, "ending in a name"},
	} {
		if _, err := shelfOf(strings.Replace(mailShelf, c.old, c.new, 1)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// A call a tool gains is more reach, so the version is vetted again
	// (GRF-5016); so is a template that moves from a workspace to everyone.
	wider, err := parseOn(mailbox, strings.Replace(mailShelf, "POST /v1.0/me/messages/*/createReply]", "POST /v1.0/me/messages/*/createReply, POST /v1.0/me/messages/*/send]", 1))
	if err != nil {
		t.Fatal(err)
	}
	if wider.Reaches() == tmpl.Reaches() {
		t.Error("a tool that gained a call reaches what it did")
	}
	team, err := parseMailbox(strings.Replace(mailbox, "covers: personal", "covers: workspace", 1))
	if err != nil {
		t.Fatal(err)
	}
	if team.Reaches() == tmpl.Reaches() {
		t.Error("a template that covers everyone reaches what a workspace's did")
	}
	if agent, err := parseWriter(job); err != nil || strings.Contains(agent.Reaches(), "Calls") || strings.Contains(agent.Reaches(), "Covers") {
		t.Errorf("a template that names neither keeps the reach it had: %v", err)
	}
	machine := strings.Replace(shelf, "action: acme_lookup, levels: [{ name: use }]", "action: acme_lookup, levels: [{ name: use, calls: [POST /lookup] }]", 1)
	if _, err := shelfOf(machine); err == nil || !strings.Contains(err.Error(), "acts as the person") {
		t.Errorf("a machine tool that names calls: %v", err)
	}
}

// runbookTemplate is the runbook's template of this name, loaded on the
// shelf tools written beside it there, as an estate copies them.
func runbookTemplate(t *testing.T, name string) *Template {
	t.Helper()
	doc, err := os.ReadFile("../../docs/runbook.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(doc)
	at := strings.Index(text, "  # agents/"+name+".yaml\n")
	start := strings.LastIndex(text[:max(at, 0)], "  ```yaml\n")
	end := strings.Index(text[max(at, 0):], "  ```\n")
	if at < 0 || start < 0 || end < 0 {
		t.Fatalf("the runbook has no %s template", name)
	}
	var src strings.Builder
	for _, line := range strings.Split(text[start+len("  ```yaml\n"):at+end], "\n") {
		src.WriteString(strings.TrimPrefix(line, "  ") + "\n")
	}
	var shelf []ShelfTool
	var template string
	for _, part := range strings.Split(src.String(), "\n---\n") {
		if strings.Contains(part, "# agents/") {
			template = part
			continue
		}
		s, err := ParseShelfTool([]byte(part))
		if err != nil {
			t.Fatalf("the runbook's shelf tool: %v\n%s", err, part)
		}
		shelf = append(shelf, *s)
	}
	tmpl, err := ParseTemplate([]byte(template), shelf)
	if err != nil {
		t.Fatal(err)
	}
	return tmpl
}

func TestTheRunbooksMailAndCalendarTemplateLoads(t *testing.T) {
	tmpl := runbookTemplate(t, "mail")
	if !tmpl.LivePersonal() || len(tmpl.Tools) != 4 {
		t.Fatalf("parsed: %+v", tmpl)
	}
	if m := tmpl.Tool("meetings"); m == nil || m.Changes || m.SendsOut || len(m.Calls) != 0 {
		t.Error("the meetings tool reads meetings and transcripts and changes nothing")
	}
	draft, free, invite := tmpl.Tool("mail"), tmpl.Tool("calendar"), tmpl.Tool("invite")
	if !draft.NamesCall("POST", "/v1.0/me/messages/AAA/createForward") || draft.NamesCall("POST", "/v1.0/me/messages/AAA/send") || draft.SendsOut {
		t.Error("the draft tool writes a draft and cannot send one")
	}
	if free.Changes || !free.NamesCall("POST", "/v1.0/me/calendar/getSchedule") {
		t.Error("the free-time tool reads by POST and changes nothing")
	}
	if !tmpl.ActWaits(invite) || tmpl.ActWaits(draft) || invite.NamesCall("PATCH", "/v1.0/me/events/AAA") {
		t.Error("only the invite waits, and it makes one call")
	}
}

// The runbook's files template saves, changes cells, and restores a
// version, each by the calls it names, and its preview and share are the
// hub's alone.
func TestTheRunbooksFilesTemplateLoads(t *testing.T) {
	tmpl := runbookTemplate(t, "files")
	if !tmpl.LivePersonal() || len(tmpl.Tools) != 6 || len(tmpl.WaitsFor) != 0 {
		t.Fatalf("parsed: %+v", tmpl)
	}
	read, save, cells, restore, preview := tmpl.Tool("read"), tmpl.Tool("save"), tmpl.Tool("cells"), tmpl.Tool("restore"), tmpl.Tool("preview")
	if read.Changes || len(read.Calls) != 0 {
		t.Error("read reads only")
	}
	if !save.NamesCall("PUT", "/v1.0/me/drive/items/F1/content") || !save.NamesCall("PUT", "/v1.0/me/drive/items/D1:/plan.docx:/content") || save.NamesCall("DELETE", "/v1.0/me/drive/items/F1") || save.NamesCall("POST", "/v1.0/me/drive/items/F1/invite") {
		t.Error("save writes a file's content, and nothing else")
	}
	if !cells.NamesCall("PATCH", "/v1.0/me/drive/items/F1/workbook/worksheets/Sheet1/range(address='A1:B2')") || cells.NamesCall("PUT", "/v1.0/me/drive/items/F1/content") {
		t.Error("cells changes a range, and saves no file")
	}
	if !restore.NamesCall("POST", "/v1.0/me/drive/items/F1/versions/3.0/restoreVersion") || !restore.Undo {
		t.Error("restore puts a version back")
	}
	if !preview.HubOnly || preview.Changes || !preview.NamesCall("POST", "/v1.0/me/drive/items/F1/preview") {
		t.Error("the preview is the hub's alone, and changes nothing")
	}
	if share := tmpl.Tool("share"); !share.HubOnly || !share.Changes || !share.NamesCall("POST", "/v1.0/me/drive/items/F1/createLink") || share.NamesCall("POST", "/v1.0/me/drive/items/F1/invite") {
		t.Error("share is the hub's alone, and makes a link, never an invitation")
	}
}

// The runbook's chat template reads chats and channels, and a post waits
// for the person's Send.
func TestTheRunbooksChatTemplateLoads(t *testing.T) {
	tmpl := runbookTemplate(t, "chat")
	read, post := tmpl.Tool("chat"), tmpl.Tool("chat-post")
	if !tmpl.LivePersonal() || read.Changes || !tmpl.ActWaits(post) || tmpl.ActWaits(read) || !post.SendsOut {
		t.Fatalf("parsed: %+v", tmpl)
	}
	if !post.NamesCall("POST", "/v1.0/teams/T1/channels/C1/messages/M1/replies") || post.NamesCall("DELETE", "/v1.0/chats/C1/messages/M1") || post.NamesCall("POST", "/v1.0/chats/C1/members") {
		t.Error("post sends a message or a reply, and nothing else")
	}
}

// The runbook's Orrery template reads the catalog as the person, and the
// same shelf tool is what a conversation holds to change it.
func TestTheRunbooksOrreryTemplateLoads(t *testing.T) {
	tmpl := runbookTemplate(t, "orrery")
	o := tmpl.Tool("orrery")
	if !tmpl.LivePersonal() || o == nil || o.Changes || o.Serve != nil || !o.HoldsServerTool("search_entities") || o.HoldsServerTool("run_action") || o.Level != "read" {
		t.Fatalf("parsed: %+v", o)
	}
}

func TestOnlyAToolThatActsAsThePersonAndSendsNothingOutIsTheHubsAlone(t *testing.T) {
	for _, tool := range []string{
		"- { id: look, authority: machine, action: acme_lookup, hub_only: true, description: x, levels: [{ name: use }] }",
		"- { id: look, authority: person, product: https://p.example.com, hub_only: true, description: x, levels: [{ name: use, scopes: [A], paths: [/a], changes: true, sends_out: true }] }",
	} {
		if _, err := shelfOf(tool); err == nil || !strings.Contains(err.Error(), "hub_only") {
			t.Errorf("%s: %v", tool, err)
		}
	}
}

// live.packs_as names the template whose identity a live session's pack
// tools act through: one in the folder, a conversation's, with an
// identity (GRF-2017).
func TestLivePacksAsNamesAConversationsTemplateWithAnIdentity(t *testing.T) {
	conv, err := parseWriter(writer)
	if err != nil {
		t.Fatal(err)
	}
	desk, err := parseWriter(live)
	if err != nil {
		t.Fatal(err)
	}
	anon := *conv
	anon.Name, anon.Identity = "anon", ""
	for name, c := range map[string]struct {
		as     string
		broken bool
		want   string
	}{
		"a conversation's template": {as: "brief-writer"},
		"one Graft set aside":       {as: "garbled", broken: true},
		"none":                      {},
		"no such template":          {as: "nobody", want: "not a template in the program's folder"},
		"a live template":           {as: "desk", want: "a live template"},
		"one with no identity":      {as: "anon", want: "names no identity"},
	} {
		p := parse(t, sample)
		p.Live.PacksAs = c.as
		if c.broken {
			p.Broken = []Broken{{Name: "garbled", Why: "it does not parse"}}
		}
		err := p.UseTemplates([]*Template{conv, desk, &anon})
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	if _, err := Parse([]byte(sample + "live: { packs_as: Not A Name }\n")); err == nil || !strings.Contains(err.Error(), "live.packs_as") {
		t.Errorf("a packs_as that is no template's name: %v", err)
	}
}
