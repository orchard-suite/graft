package desk

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/program/programtest"
	"github.com/orchard-suite/graft/internal/vantage"
)

// bigDocx is a Word file of about 20 MB, most of it a picture, under a label.
func bigDocx(t *testing.T, label string) []byte {
	t.Helper()
	small := docx(t, "The plan", label)
	from, err := zip.NewReader(bytes.NewReader(small), int64(len(small)))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	picture := make([]byte, 20<<20)
	_, _ = rand.New(rand.NewSource(1)).Read(picture)
	w, _ := z.CreateHeader(&zip.FileHeader{Name: "word/media/photo.png", Method: zip.Store})
	_, _ = w.Write(picture)
	for _, f := range from.File {
		if err := z.Copy(f); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// bigDrive is a store that answers ranges and counts what it sent.
type bigDrive struct {
	mu    sync.Mutex
	data  []byte
	sent  int64
	saves []http.Header
}

type counted struct {
	http.ResponseWriter
	n *int64
}

func (c counted) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	*c.n += int64(n)
	return n, err
}

func (d *bigDrive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	w.Header().Set("ETag", `"v1"`)
	if r.Method == http.MethodPut {
		d.saves = append(d.saves, r.Header.Clone())
		d.data, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, `{"id":"F1"}`)
		return
	}
	http.ServeContent(counted{w, &d.sent}, r, "F1.docx", time.Time{}, bytes.NewReader(d.data))
}

func TestALargeFileCrossesTheGateAsAStreamUnderTheSameRules(t *testing.T) {
	d := &bigDrive{data: bigDocx(t, "aaaa-1111")}
	srv := httptest.NewTLSServer(d)
	t.Cleanup(srv.Close)
	fx, _ := liveFixture(t)
	fx.d.products = srv.Client()
	tmpl := programtest.Template(t, strings.NewReplacer("preview: use", "save: use", "private: true", "private: true, acts: true").Replace(filesLive), strings.ReplaceAll(`
- { id: read, authority: person, product: PRODUCT, description: Reads your files., serve: { url: READ_URL }, levels: [{ name: use, scopes: [Files.Read.All], paths: [/v1.0/me/drive] }] }
- { id: save, authority: person, product: PRODUCT, description: Saves a file., serve: { url: SAVE_URL }, undo: true, levels: [{ name: use, scopes: [Files.ReadWrite], paths: [/v1.0/me/drive/items], calls: [PUT /v1.0/me/drive/items/*/content], changes: true }] }
`, "PRODUCT", srv.URL))
	fx.d.prog.Agents = append(fx.d.prog.Agents, tmpl)
	fx.vantage.PutSwitch(vantage.Switch{Template: "files", Version: 1, On: true})
	l := hubLive("live-1", "user@example.com")
	l.Grants = append(l.Grants, vantage.LiveGrant{Template: "files"})
	open := fx.opened(l)
	ctx := context.Background()
	ls, err := fx.d.LiveBySecret(ctx, open.Secret)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(tool string, a FileAsk) (*FileAnswer, []byte) {
		t.Helper()
		a.Path = "/v1.0/me/drive/items/F1/content"
		out, err := fx.d.StreamLive(ctx, ls, tool, a)
		if err != nil {
			t.Fatal(err)
		}
		if out.Said != nil {
			return out, nil
		}
		defer out.Body.Close()
		got, _ := io.ReadAll(out.Body)
		return out, got
	}
	if out, _ := ask("files.read", FileAsk{Method: "GET"}); out.Said == nil || !out.Said.Consent {
		t.Fatalf("before the person's grant: %+v", out)
	}
	fx.consents("user@example.com")
	t.Setenv("TMPDIR", t.TempDir())

	// A part of the file, then all of it: the product's own status, length, and stamp.
	out, got := ask("files.read", FileAsk{Method: "GET", Range: "bytes=4-9"})
	if out.Status != http.StatusPartialContent || !bytes.Equal(got, d.data[4:10]) || out.Header.Get("ETag") != `"v1"` || !strings.HasPrefix(out.Header.Get("Content-Range"), "bytes 4-9/") {
		t.Fatalf("a part: %d %v", out.Status, out.Header)
	}
	if _, got := ask("files.read", FileAsk{Method: "GET"}); !bytes.Equal(got, d.data) {
		t.Fatal("the whole file did not cross as it is")
	}

	// A save that changes the label is refused before it is sent, and the
	// check reads a sliver of a 20 MB file.
	d.sent = 0
	if out, _ := ask("files.save", FileAsk{Method: "PUT", Stamp: `"v1"`, Body: bytes.NewReader(bigDocx(t, "bbbb-2222"))}); out.Said == nil || !strings.Contains(out.Said.Text, "from aaaa-1111 to bbbb-2222") || len(d.saves) != 0 {
		t.Fatalf("a changed label: %+v", out)
	}
	if d.sent > 2<<20 {
		t.Fatalf("the label check read %d bytes", d.sent)
	}
	next := bigDocx(t, "aaaa-1111")
	if out, _ := ask("files.save", FileAsk{Method: "PUT", Stamp: `"v1"`, Body: bytes.NewReader(next)}); out.Status != http.StatusOK || d.saves[0].Get("If-Match") != `"v1"` || !bytes.Equal(d.data, next) {
		t.Fatalf("a save: %+v", out)
	}
	if out, _ := ask("files.save", FileAsk{Method: "PUT", Body: bytes.NewReader(next)}); out.Status != http.StatusOK || d.saves[1].Get("If-None-Match") != "*" {
		t.Fatalf("a new file: %+v", out)
	}
	// A tool that only reads never saves, and a file past the limit is
	// refused before the product hears of it.
	if out, _ := ask("files.read", FileAsk{Method: "PUT", Body: bytes.NewReader(next)}); out.Said == nil || out.Said.State != "refused" {
		t.Fatalf("a save by the read tool: %+v", out)
	}
	if out, _ := ask("files.save", FileAsk{Method: "PUT", Body: io.LimitReader(endless{}, MaxFile+2)}); out.Said == nil || !strings.Contains(out.Said.Text, "larger than 250 MB") || len(d.saves) != 2 {
		t.Fatalf("a file past the limit: %+v", out)
	}
	if left, _ := os.ReadDir(os.TempDir()); len(left) != 0 {
		t.Fatalf("%d files are left on disk", len(left))
	}
}

type endless struct{}

func (endless) Read(p []byte) (int, error) { return len(p), nil }
