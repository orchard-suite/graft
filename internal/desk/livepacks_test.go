package desk

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/program/programtest"
	"github.com/orchard-suite/graft/internal/signin"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/toolshed"
	"github.com/orchard-suite/graft/internal/vantage"
)

// shed is a Toolshed that answers each person's packs and each builder's,
// or does not answer at all while down.
type shed struct {
	packs, builders map[string]toolshed.Packs
	down            bool
}

func (s *shed) ForBuilder(ctx context.Context, name string) (toolshed.Packs, bool, error) {
	return (&shed{packs: s.builders, down: s.down}).For(ctx, name)
}

func (s *shed) For(_ context.Context, person string) (toolshed.Packs, bool, error) {
	if s.down {
		return toolshed.Packs{}, false, errors.New("toolshed: connection refused")
	}
	return s.packs[person], false, nil
}

// packShelf holds the tools a person's pack names beside the desk's: one
// that reads their notes, one that posts for them, and one that serves
// kubectl, which a live session has no sandbox for.
const packShelf = `
- { id: notes, authority: person, product: PRODUCT, description: Reads your notes., serve: { url: NOTES_URL }, levels: [{ name: read, scopes: [Notes.Read], paths: [/v1.0/me/notes/] }] }
- { id: post, authority: person, product: PRODUCT, description: Posts for you., serve: { url: POST_URL }, levels: [{ name: post, scopes: [Posts.Write], paths: [/v1.0/me/posts], changes: true, sends_out: true }] }
- { id: cluster, authority: person, product: PRODUCT, description: Your cluster., serve: { kubeconfig: lab }, levels: [{ name: read, scopes: [Cluster.Read], paths: [/api/] }] }
`

// livePacksFixture is the live fixture with the brief writer, a template
// a person's conversation runs on, named by live.packs_as, and a Toolshed
// that gives user@example.com a pack of notes, post, cluster, and the
// desk's own files. Nobody else holds a pack.
func livePacksFixture(t *testing.T) (*fixture, *shed, *product, *signin.Fake) {
	t.Helper()
	fx, provider, p := gateFixture(t)
	shelf := strings.ReplaceAll(deskShelf+packShelf, "PRODUCT", p.url)
	desk := programtest.Template(t, deskLive, shelf)
	writer := programtest.Template(t, briefWriter, writerShelf)
	fx.d.prog.Agents = []*program.Template{desk, writer}
	fx.d.prog.Shelf = programtest.Shelf(t, shelf)
	fx.d.prog.Live.PacksAs = "brief-writer"
	fx.vantage.PutInstall(vantage.Install{ID: "ins_live", Template: "desk", Workspace: "sales", Mode: vantage.ModeLive, On: true, By: "admin@example.com"},
		map[string]bool{"user@example.com": true, "other@example.com": true})
	s := &shed{packs: map[string]toolshed.Packs{"user@example.com": {Person: "user@example.com", ShedDigest: "sha256:ab", Packs: []toolshed.Pack{{Pack: "mine", Shelf: []toolshed.Shelf{
		{Tool: "notes", Level: "read"}, {Tool: "post", Level: "post"}, {Tool: "cluster", Level: "read"}, {Tool: "files", Level: "read"}}}}}}}
	fx.d.packs = s
	return fx, s, p, provider
}

func liveIDs(out *LiveOpened) string {
	var ids []string
	for _, tool := range out.Tools {
		ids = append(ids, tool.ID)
	}
	return strings.Join(ids, " ")
}

func TestALiveSessionHoldsTheToolsItsPersonsPacksNameAndNoOneElsesGetsThem(t *testing.T) {
	fx, s, _, _ := livePacksFixture(t)
	ctx := context.Background()

	out := fx.opened(hubLive("live-mine", "user@example.com"))
	// The desk's files is the template's already, so the pack does not
	// add it twice; a cluster tool needs a sandbox a live session lacks.
	if got := liveIDs(out); got != "desk.files desk.send desk.lookup brief-writer.notes brief-writer.post" {
		t.Fatalf("the person's tools: %s", got)
	}
	ls, err := fx.d.LiveBySecret(ctx, out.Secret)
	if err != nil || len(ls.Packs) != 2 || ls.Packs[0] != (store.LivePack{Tool: "notes", Level: "read"}) || ls.Packs[1] != (store.LivePack{Tool: "post", Level: "post"}) {
		t.Fatalf("the session keeps %+v %v", ls, err)
	}

	other := fx.opened(hubLive("live-other", "other@example.com"))
	if got := liveIDs(other); got != "desk.files desk.send desk.lookup" {
		t.Fatalf("someone whose packs name nothing: %s", got)
	}
	ols, _ := fx.d.LiveBySecret(ctx, other.Secret)
	if _, err := fx.d.CallLive(ctx, ols, "brief-writer.notes", nil); !errors.Is(err, ErrNoTool) {
		t.Fatalf("another person's pack tool: %v", err)
	}

	// A Toolshed that does not answer leaves the templates' tools alone.
	s.down = true
	if got := liveIDs(fx.opened(hubLive("live-down", "user@example.com"))); got != "desk.files desk.send desk.lookup" {
		t.Fatalf("with Toolshed down: %s", got)
	}
	s.down = false

	// With no live.packs_as, a pack adds nothing to a live session.
	fx.d.prog.Live.PacksAs = ""
	if got := liveIDs(fx.opened(hubLive("live-unnamed", "user@example.com"))); got != "desk.files desk.send desk.lookup" {
		t.Fatalf("with no live.packs_as: %s", got)
	}
}

func TestALiveSessionsPackToolIsCalledThroughTheGateAsThePersonAndItsSendWaits(t *testing.T) {
	fx, _, p, provider := livePacksFixture(t)
	ctx := context.Background()
	out := fx.opened(hubLive("live-1", "user@example.com"))
	inputs := map[string]any{"path": "/v1.0/me/notes/today"}

	if res := fx.calls(out.Secret, "brief-writer.notes", inputs); res.State != "refused" || !res.Consent || len(p.calls) != 0 {
		t.Fatalf("before the person's pass: %+v %v", res, p.calls)
	}
	fx.consents("user@example.com")
	res := fx.calls(out.Secret, "brief-writer.notes", inputs)
	if res.State != "succeeded" || len(p.calls) != 1 || !strings.HasPrefix(p.calls[0], "GET /v1.0/me/notes/today") || !strings.Contains(p.calls[0], " Bearer pass-") {
		t.Fatalf("the call as the person: %+v %v", res, p.calls)
	}
	// The pass is the person's, through the identity live.packs_as names.
	if last := provider.Passes[len(provider.Passes)-1]; !strings.HasPrefix(last, "agent-writer|user@example.com|") || !strings.HasSuffix(last, "|Notes.Read") {
		t.Fatalf("the pass was asked as %s", last)
	}
	if res := fx.calls(out.Secret, "brief-writer.notes", map[string]any{"path": "/v1.0/me/mail"}); res.State != "refused" || len(p.calls) != 1 {
		t.Fatalf("a path past the tool's reach: %+v %v", res, p.calls)
	}
	// The whole set reads strangers, reaches private data, and acts, so a
	// pack tool that sends out waits for the person's Send.
	var post *ToolInfo
	for i := range out.Tools {
		if out.Tools[i].ID == "brief-writer.post" {
			post = &out.Tools[i]
		}
	}
	if post == nil || !post.Waits {
		t.Fatalf("the pack's sending tool does not wait: %+v", post)
	}
	send := map[string]any{"method": "POST", "path": "/v1.0/me/posts", "body": map[string]any{"text": "hello"}}
	waits := fx.calls(out.Secret, "brief-writer.post", send)
	if waits.State != "waiting" || waits.Act == "" || len(p.calls) != 1 {
		t.Fatalf("the send went before the person's Send: %+v %v", waits, p.calls)
	}
	if err := fx.d.SendLiveAct(ctx, "live-1", waits.Act); err != nil {
		t.Fatal(err)
	}
	if res := fx.calls(out.Secret, "brief-writer.post", send); res.State != "succeeded" || len(p.calls) != 2 || !strings.HasPrefix(p.calls[1], "POST /v1.0/me/posts") {
		t.Fatalf("the send after the person's Send: %+v %v", res, p.calls)
	}
}
