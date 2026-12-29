package desk

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/program/programtest"
	"github.com/orchard-suite/graft/internal/seal"
	"github.com/orchard-suite/graft/internal/signin"
	"github.com/orchard-suite/graft/internal/vantage"
)

// docx is a Word file whose custom properties name these labels, or none.
func docx(t *testing.T, words string, labels ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	put := func(name, body string) {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, body)
	}
	put("[Content_Types].xml", `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`)
	put("word/document.xml", "<w:document><w:t>"+words+"</w:t></w:document>")
	if len(labels) > 0 {
		var props strings.Builder
		for i, l := range labels {
			fmt.Fprintf(&props, `<property fmtid="{D5CDD505-2E9C-101B-9397-08002B2CF9AE}" pid="%d" name="MSIP_Label_%s_Enabled"><vt:lpwstr>true</vt:lpwstr></property>`, i+2, l)
			fmt.Fprintf(&props, `<property fmtid="{D5CDD505-2E9C-101B-9397-08002B2CF9AE}" pid="%d" name="MSIP_Label_%s_Name"><vt:lpwstr>Internal</vt:lpwstr></property>`, i+20, l)
		}
		put("docProps/custom.xml", `<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/custom-properties" xmlns:vt="http://schemas.openxmlformats.org/officeDocument/2006/docPropsVTypes">`+props.String()+`</Properties>`)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// drive is a stand-in for a person's file store: each file has its bytes
// and a version stamp, a save over one must name the stamp it has, and a
// file open somewhere refuses a save.
type drive struct {
	mu     sync.Mutex
	files  map[string][]byte
	stamps map[string]string
	open   map[string]bool
	// saves are the headers of each save the store took or refused.
	saves []http.Header
}

func (d *drive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1.0/me/drive/items/"), "/content")
	switch r.Method {
	case http.MethodGet:
		data, ok := d.files[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", d.stamps[id])
		w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.wordprocessingml.document")
		_, _ = w.Write(data)
	case http.MethodPut:
		d.saves = append(d.saves, r.Header.Clone())
		_, exists := d.files[id]
		switch {
		case d.open[id]:
			w.WriteHeader(http.StatusLocked)
			return
		case exists && r.Header.Get("If-Match") != d.stamps[id]:
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		case exists && r.Header.Get("If-None-Match") == "*":
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		data, _ := io.ReadAll(r.Body)
		d.files[id] = data
		d.stamps[id] = fmt.Sprintf(`"v%d"`, len(d.saves))
		w.Header().Set("ETag", d.stamps[id])
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, `{"id":%q,"eTag":%q}`, id, d.stamps[id])
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// driveCall calls the files tool as a person who consented, against the
// store, with the tool allowed to save.
func driveCall(t *testing.T, d *drive) func(inputs map[string]any) (*ToolResult, string) {
	t.Helper()
	fx, _ := workFixture(t, true)
	srv := httptest.NewTLSServer(d)
	t.Cleanup(srv.Close)
	tmpl := writerWith(t, "files", "save", "- { id: files, authority: person, product: "+srv.URL+", description: Your files., serve: { url: FILES_URL }, levels: [{ name: save, scopes: [Files.ReadWrite], paths: [/v1.0/me/drive/items], changes: true, calls: [PUT /v1.0/me/drive/items/*/content] }] }")
	fx.d.prog.Agents = []*program.Template{tmpl}
	key := filepath.Join(t.TempDir(), "seal")
	if err := os.WriteFile(key, []byte(strings.Repeat("ab", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	sealer, err := seal.FromFile(key)
	if err != nil {
		t.Fatal(err)
	}
	fx.d.signin, fx.d.sealer, fx.d.products = &signin.Fake{}, sealer, srv.Client()
	ctx := context.Background()
	u, _ := fx.d.ConsentURL(ctx, Ask{Person: "lead@example.com", Template: "brief-writer"})
	q, _ := url.Parse(u)
	if _, err := fx.d.Consented(ctx, q.Query().Get("state"), "code:lead@example.com"); err != nil {
		t.Fatal(err)
	}
	return func(inputs map[string]any) (*ToolResult, string) {
		t.Helper()
		res, why, err := fx.d.callProduct(ctx, "lead@example.com", tmpl, tmpl.Tool("files"), inputs, func(*http.Request) {})
		if err != nil {
			t.Fatal(err)
		}
		return res, why
	}
}

func file(data []byte) map[string]any {
	return map[string]any{"type": "application/vnd.openxmlformats-officedocument.wordprocessingml.document", "data": base64.StdEncoding.EncodeToString(data)}
}

func TestAFileCrossesTheGateAsBytesAndASaveCarriesTheStampItRead(t *testing.T) {
	d := &drive{files: map[string][]byte{"F1": docx(t, "The plan")}, stamps: map[string]string{"F1": `"v0"`}, open: map[string]bool{}}
	call := driveCall(t, d)

	// A read taken as a file: the agent reads its size, type, and stamp, never its bytes.
	got, _ := call(map[string]any{"path": "/v1.0/me/drive/items/F1/content", "save": true})
	data, _ := base64.StdEncoding.DecodeString(got.File.Data)
	if got.State != "succeeded" || !bytes.Equal(data, d.files["F1"]) || strings.Contains(got.Text, "The plan") || !strings.Contains(got.Text, `stamp: "v0"`) {
		t.Fatalf("a file read: %+v", got)
	}

	// A save over it sends the stamp it read, and the store takes it.
	res, why := call(map[string]any{"method": "PUT", "path": "/v1.0/me/drive/items/F1/content", "file": file(docx(t, "The new plan")), "stamp": `"v0"`})
	if res.State != "succeeded" || why != "" || d.saves[0].Get("If-Match") != `"v0"` || !strings.Contains(string(d.files["F1"]), "The new plan") {
		t.Fatalf("a save at the stamp it read: %+v %v", res, d.saves)
	}

	// A save at a stamp that is no longer the file's is refused by its status.
	res, why = call(map[string]any{"method": "PUT", "path": "/v1.0/me/drive/items/F1/content", "file": file(docx(t, "Stale")), "stamp": `"v0"`})
	if res.State != "refused" || !strings.HasPrefix(res.Text, "412 Precondition Failed: the file changed since it was read") || why == "" {
		t.Fatalf("a stale save: %+v", res)
	}

	// A save that names no stamp makes a new file, and never writes over one.
	res, _ = call(map[string]any{"method": "PUT", "path": "/v1.0/me/drive/items/F1/content", "file": file(docx(t, "Over"))})
	if res.State != "refused" || d.saves[2].Get("If-None-Match") != "*" || d.saves[2].Get("If-Match") != "" {
		t.Fatalf("a save with no stamp over a file: %+v %v", res, d.saves[2])
	}
	res, _ = call(map[string]any{"method": "PUT", "path": "/v1.0/me/drive/items/F9/content", "file": file(docx(t, "New"))})
	if res.State != "succeeded" || d.files["F9"] == nil {
		t.Fatalf("a new file: %+v", res)
	}

	// A stamp alone, or a file with a body, is no call.
	if res, why := call(map[string]any{"path": "/v1.0/me/drive/items/F1/content", "stamp": `"v1"`}); res.State != "refused" || !strings.Contains(why, "sent with the file") {
		t.Errorf("a stamp with no file: %+v", res)
	}
	if res, _ := call(map[string]any{"method": "PUT", "path": "/v1.0/me/drive/items/F1/content", "file": file(docx(t, "x")), "body": map[string]any{"a": 1}}); res.State != "refused" {
		t.Errorf("a file and a body: %+v", res)
	}
}

func TestAFileOpenSomewhereRefusesASaveByItsStatus(t *testing.T) {
	d := &drive{files: map[string][]byte{"F1": docx(t, "Open")}, stamps: map[string]string{"F1": `"v0"`}, open: map[string]bool{"F1": true}}
	res, why := driveCall(t, d)(map[string]any{"method": "PUT", "path": "/v1.0/me/drive/items/F1/content", "file": file(docx(t, "Changed")), "stamp": `"v0"`})
	if res.State != "refused" || !strings.HasPrefix(res.Text, "423 Locked: the file is open somewhere") || why == "" {
		t.Fatalf("a save over an open file: %+v", res)
	}
}

func TestASaveKeepsTheFilesLabelAndNeverSetsOrRemovesOne(t *testing.T) {
	d := &drive{files: map[string][]byte{"F1": docx(t, "Labeled", "aaaa-1111")}, stamps: map[string]string{"F1": `"v0"`}, open: map[string]bool{}}
	call := driveCall(t, d)
	save := func(data []byte) *ToolResult {
		res, _ := call(map[string]any{"method": "PUT", "path": "/v1.0/me/drive/items/F1/content", "file": file(data), "stamp": d.stamps["F1"]})
		return res
	}
	if res := save(docx(t, "No label")); res.State != "refused" || !strings.Contains(res.Text, "from aaaa-1111 to none") || len(d.saves) != 0 {
		t.Fatalf("a save that drops the label: %+v; the store took %d saves", res, len(d.saves))
	}
	if res := save(docx(t, "Another label", "bbbb-2222")); res.State != "refused" || !strings.Contains(res.Text, "from aaaa-1111 to bbbb-2222") {
		t.Fatalf("a save that changes the label: %+v", res)
	}
	if res := save(docx(t, "Kept", "aaaa-1111")); res.State != "succeeded" || len(d.saves) != 1 {
		t.Fatalf("a save that keeps the label: %+v", res)
	}
	// A file with no label gets none from a save.
	d.files["F2"], d.stamps["F2"] = docx(t, "Plain"), `"w0"`
	res, _ := call(map[string]any{"method": "PUT", "path": "/v1.0/me/drive/items/F2/content", "file": file(docx(t, "Labeled now", "cccc-3333")), "stamp": `"w0"`})
	if res.State != "refused" || !strings.Contains(res.Text, "from none to cccc-3333") {
		t.Fatalf("a save that sets a label: %+v", res)
	}
}

func labelsOf(data []byte) ([]string, bool) {
	return officeLabels(bytes.NewReader(data), int64(len(data)))
}

func TestOfficeLabelsAreReadFromTheFilesCustomProperties(t *testing.T) {
	if ids, office := labelsOf(docx(t, "x", "b-2", "a-1")); !office || strings.Join(ids, ",") != "a-1,b-2" {
		t.Errorf("labels: %v %v", ids, office)
	}
	if ids, office := labelsOf(docx(t, "x")); !office || len(ids) != 0 {
		t.Errorf("no labels: %v %v", ids, office)
	}
	if _, office := labelsOf([]byte("plain text")); office {
		t.Error("plain text is no Office file")
	}
}

// files is a personal live template whose preview is the hub's alone.
const filesLive = `
name: files
version: 1
owner: lead@example.com
runs: live
covers: personal
identity: agent-files
tools: { read: use, preview: use }
risks: { private: true }
`

// filesShelf holds the files template's tools.
const filesShelf = `
- { id: read, authority: person, product: PRODUCT, description: Reads your files., serve: { url: READ_URL }, levels: [{ name: use, scopes: [Files.Read.All], paths: [/v1.0/me/drive] }] }
- { id: preview, authority: person, product: PRODUCT, hub_only: true, description: A link that shows a file., levels: [{ name: use, scopes: [Files.Read.All], paths: [/v1.0/me/drive/items], calls: [POST /v1.0/me/drive/items/*/preview] }] }
`

func TestAToolWhoseAnswerIsTheHubsAloneIsOfferedToNoAgentAndTheHubCallsIt(t *testing.T) {
	fx, p := liveFixture(t)
	tmpl := programtest.Template(t, filesLive, strings.ReplaceAll(filesShelf, "PRODUCT", fx.d.prog.Agents[0].Tool("files").Product))
	fx.d.prog.Agents = append(fx.d.prog.Agents, tmpl)
	fx.vantage.PutSwitch(vantage.Switch{Template: "files", Version: 1, On: true})
	fx.consents("user@example.com")
	l := hubLive("live-1", "user@example.com")
	l.Grants = append(l.Grants, vantage.LiveGrant{Template: "files"})
	out := fx.opened(l)
	if ids := toolIDs(out); !strings.Contains(ids, "files.read") || strings.Contains(ids, "preview") {
		t.Fatalf("the session's tools: %s", ids)
	}
	if !slices.Contains(out.HubTools, "files.preview") {
		t.Fatalf("the hub is told the session holds its preview: %v", out.HubTools)
	}
	ls, _ := fx.d.LiveBySecret(context.Background(), out.Secret)
	if list := fx.d.LiveTools(context.Background(), ls); strings.Contains(fmt.Sprint(list.Tools), "preview") {
		t.Fatalf("listed: %+v", list.Tools)
	}
	res := fx.calls(out.Secret, "files.preview", map[string]any{"method": "POST", "path": "/v1.0/me/drive/items/F1/preview"})
	if res.State != "succeeded" || len(p.calls) != 1 || !strings.HasPrefix(p.calls[0], "POST /v1.0/me/drive/items/F1/preview") {
		t.Fatalf("the hub's call: %+v %v", res, p.calls)
	}
}
