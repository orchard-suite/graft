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
tools:
- { id: files, authority: person, product: https://graph.example.com, scopes: [Files.Read.All], paths: [/v1.0/me/drive/] }
- { id: send, authority: person, product: https://graph.example.com, scopes: [Mail.Send], paths: [/v1.0/me/sendMail], changes: true, sends_out: true }
- { id: lookup, authority: machine, action: acme_lookup }
risks: { strangers: true, private: true, acts: true }
waits_for: [send]
`

func TestALiveTemplateNamesToolsAndNothingAnAgentOfItsOwnWouldNeed(t *testing.T) {
	tmpl, err := ParseTemplate([]byte(live))
	if err != nil {
		t.Fatal(err)
	}
	if !tmpl.Live() || tmpl.Job() || tmpl.Fenced() || !tmpl.PersonTools() || tmpl.Image != "" || tmpl.Model != "" || len(tmpl.Tests) != 0 {
		t.Fatalf("parsed: %+v", tmpl)
	}
	if !tmpl.ActWaits(tmpl.Tool("send")) || tmpl.ActWaits(tmpl.Tool("files")) {
		t.Error("only the tool it holds waits")
	}
	for name, c := range map[string]struct{ add, want string }{
		"an image":         {"image: registry.example.com/agents/desk:1.0.0\n", "no discipline, image, model, or instructions"},
		"a model":          {"model: claude-sonnet-5-5\n", "no discipline, image, model, or instructions"},
		"instructions":     {"instructions: Help.\n", "no discipline, image, model, or instructions"},
		"a discipline":     {"discipline: work\n", "no discipline, image, model, or instructions"},
		"a budget":         {"budget: { run: 1, window: 5, per: 7d }\n", "no budget, runs_per_person, lives, or waits"},
		"a lifetime":       {"lives: 1h\n", "no budget, runs_per_person, lives, or waits"},
		"a sandbox reach":  {"reach: [registry.npmjs.org]\n", "no sandbox"},
		"who hands it":     {"handed_by: [{ path: teams, values: [relations] }]\n", "nobody hands it an item"},
		"kinds":            {"offered: { kinds: [cr] }\n", "nobody hands it an item"},
		"proof":            {"proof: [file]\n", "nobody hands it an item"},
		"tests":            {"tests: [{ task: Say hello., expect: [hello] }]\n", "no agent to test"},
		"a release group":  {"release: [{ path: teams, values: [relations] }]\n", "no agent to test"},
		"a job's settings": {"settings: [{ name: tone, choices: [plain] }]\n", "are a job's"},
		"a fence":          {"fence: own\n", "are a job's"},
	} {
		if _, err := ParseTemplate([]byte(live + c.add)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	noTools := live[:strings.Index(live, "tools:")] + "risks: { private: true }\n"
	if _, err := ParseTemplate([]byte(noTools)); err == nil || !strings.Contains(err.Error(), "at least one") {
		t.Errorf("no tools: %v", err)
	}
	hub := strings.Replace(live, "- { id: lookup, authority: machine, action: acme_lookup }", "- { id: items, authority: hub, paths: [/items] }", 1)
	if _, err := ParseTemplate([]byte(hub)); err == nil || !strings.Contains(err.Error(), "no tool here calls the hub") {
		t.Errorf("a hub tool: %v", err)
	}
	if _, err := ParseTemplate([]byte(strings.Replace(live, "fits: [personal, team]", "fits: [everywhere]", 1))); err == nil || !strings.Contains(err.Error(), "fits") {
		t.Errorf("a fit that is none: %v", err)
	}
}

func TestALiveTemplatesOwnThreeRisksAreCheckedWhenItLoads(t *testing.T) {
	if _, err := ParseTemplate([]byte(strings.Replace(live, "waits_for: [send]\n", "", 1))); err == nil || !strings.Contains(err.Error(), "name it in waits_for") {
		t.Fatalf("a live template with all three risks and a send nobody holds: %v", err)
	}
	if _, err := ParseTemplate([]byte(strings.Replace(live, "risks: { strangers: true, private: true, acts: true }", "risks: { private: true }", 1))); err == nil || !strings.Contains(err.Error(), "risks.acts") {
		t.Fatalf("a tool that sends, and no risks.acts: %v", err)
	}
	noIdentity := strings.Replace(live, "identity: agent-desk\n", "", 1)
	if _, err := ParseTemplate([]byte(noIdentity)); err == nil || !strings.Contains(err.Error(), "identity") {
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
tools:
- { id: read, authority: person, product: https://graph.example.com, scopes: [Mail.Read], paths: [/v1.0/me/messages, /v1.0/me/mailFolders] }
- id: draft
  authority: person
  product: https://graph.example.com
  scopes: [Mail.ReadWrite]
  paths: [/v1.0/me/messages]
  changes: true
  undo: true
  calls: [POST /v1.0/me/messages, PATCH /v1.0/me/messages/*, POST /v1.0/me/messages/*/createReply]
- { id: free-time, authority: person, product: https://graph.example.com, scopes: [Calendars.Read], paths: [/v1.0/me/findMeetingTimes], calls: [POST /v1.0/me/findMeetingTimes] }
- { id: invite, authority: person, product: https://graph.example.com, scopes: [Calendars.ReadWrite], paths: [/v1.0/me/events], changes: true, sends_out: true, calls: [POST /v1.0/me/events] }
risks: { strangers: true, private: true, acts: true }
waits_for: [invite]
`

func TestALiveTemplateSaysWhoseToolsItNames(t *testing.T) {
	personal, err := ParseTemplate([]byte(mailbox))
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := ParseTemplate([]byte(live))
	if err != nil {
		t.Fatal(err)
	}
	if !personal.LivePersonal() || workspace.LivePersonal() || workspace.Covers != CoversWorkspace {
		t.Fatalf("covers: %q and %q", personal.Covers, workspace.Covers)
	}
	for name, c := range map[string]struct{ src, want string }{
		"a live template that does not say":  {strings.Replace(live, "covers: workspace\n", "", 1), "says whose tools it names"},
		"a kind that is none":                {strings.Replace(live, "covers: workspace", "covers: team", 1), "says whose tools it names"},
		"a personal template with fits":      {mailbox + "fits: [team]\n", "names no fits"},
		"a template with an agent that says": {strings.Replace(job, "runs: personal", "runs: personal\ncovers: personal", 1), "only a template that runs live"},
	} {
		if _, err := ParseTemplate([]byte(c.src)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

func TestAToolThatNamesItsCallsMakesNoOtherPastARead(t *testing.T) {
	tmpl, err := ParseTemplate([]byte(mailbox))
	if err != nil {
		t.Fatal(err)
	}
	draft := tmpl.Tool("draft")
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
	if tmpl.Tool("read").NamesCall("POST", "/v1.0/me/messages") {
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
		if _, err := ParseTemplate([]byte(strings.Replace(mailbox, c.old, c.new, 1))); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// A call a tool gains is more reach, so the version is vetted again
	// (GRF-5016); so is a template that moves from a workspace to everyone.
	wider, err := ParseTemplate([]byte(strings.Replace(mailbox, "POST /v1.0/me/messages/*/createReply]", "POST /v1.0/me/messages/*/createReply, POST /v1.0/me/messages/*/send]", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if wider.Reaches() == tmpl.Reaches() {
		t.Error("a tool that gained a call reaches what it did")
	}
	team, err := ParseTemplate([]byte(strings.Replace(mailbox, "covers: personal", "covers: workspace", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if team.Reaches() == tmpl.Reaches() {
		t.Error("a template that covers everyone reaches what a workspace's did")
	}
	if agent, err := ParseTemplate([]byte(job)); err != nil || strings.Contains(agent.Reaches(), "Calls") || strings.Contains(agent.Reaches(), "Covers") {
		t.Errorf("a template that names neither keeps the reach it had: %v", err)
	}
	machine := strings.Replace(live, "- { id: lookup, authority: machine, action: acme_lookup }", "- { id: lookup, authority: machine, action: acme_lookup, calls: [POST /lookup] }", 1)
	if _, err := ParseTemplate([]byte(machine)); err == nil || !strings.Contains(err.Error(), "acts as the person") {
		t.Errorf("a machine tool that names calls: %v", err)
	}
}

// The runbook's mail and calendar template is what an estate copies, so it
// loads as it is written there, and holds what the runbook says it holds.
// runbookTemplate is the runbook's template of this name, as it is written there.
func runbookTemplate(t *testing.T, name string) *Template {
	t.Helper()
	doc, err := os.ReadFile("../../docs/runbook.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, found := strings.Cut(string(doc), "  ```yaml\n  name: "+name+"\n")
	block, _, closed := strings.Cut(rest, "  ```\n")
	if !found || !closed {
		t.Fatalf("the runbook has no %s template", name)
	}
	var src strings.Builder
	for _, line := range strings.Split("  name: "+name+"\n"+block, "\n") {
		src.WriteString(strings.TrimPrefix(line, "  ") + "\n")
	}
	tmpl, err := ParseTemplate([]byte(src.String()))
	if err != nil {
		t.Fatal(err)
	}
	return tmpl
}

func TestTheRunbooksMailAndCalendarTemplateLoads(t *testing.T) {
	tmpl := runbookTemplate(t, "mail")
	if !tmpl.LivePersonal() || len(tmpl.Tools) != 6 {
		t.Fatalf("parsed: %+v", tmpl)
	}
	if m := tmpl.Tool("meetings"); m == nil || m.Changes || m.SendsOut || len(m.Calls) != 0 {
		t.Error("the meetings tool reads meetings and transcripts and changes nothing")
	}
	draft, free, invite := tmpl.Tool("draft"), tmpl.Tool("free-time"), tmpl.Tool("invite")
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
	read, post := tmpl.Tool("read"), tmpl.Tool("post")
	if !tmpl.LivePersonal() || read.Changes || !tmpl.ActWaits(post) || tmpl.ActWaits(read) || !post.SendsOut {
		t.Fatalf("parsed: %+v", tmpl)
	}
	if !post.NamesCall("POST", "/v1.0/teams/T1/channels/C1/messages/M1/replies") || post.NamesCall("DELETE", "/v1.0/chats/C1/messages/M1") || post.NamesCall("POST", "/v1.0/chats/C1/members") {
		t.Error("post sends a message or a reply, and nothing else")
	}
}

func TestOnlyAToolThatActsAsThePersonAndSendsNothingOutIsTheHubsAlone(t *testing.T) {
	for _, tool := range []string{
		"- { id: look, authority: machine, action: acme_lookup, hub_only: true, description: x }",
		"- { id: look, authority: person, product: https://p.example.com, scopes: [A], paths: [/a], changes: true, sends_out: true, hub_only: true, description: x }",
	} {
		src := "name: t\nversion: 1\nowner: lead@example.com\nruns: live\ncovers: personal\nidentity: agent\ntools:\n" + tool + "\nrisks: { acts: true }\nwaits_for: [look]\n"
		if _, err := ParseTemplate([]byte(src)); err == nil || !strings.Contains(err.Error(), "hub_only") {
			t.Errorf("%s: %v", tool, err)
		}
	}
}
