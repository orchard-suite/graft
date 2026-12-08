package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/desk"
)

func TestFindHandleWalksUpFromTheClone(t *testing.T) {
	home := t.TempDir()
	deep := filepath.Join(home, "repo", "src", "pkg")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := findHandle(deep); err == nil {
		t.Fatal("found a handle where there is none")
	}
	if err := os.WriteFile(filepath.Join(home, desk.HandleFile), []byte(`{"url":"http://127.0.0.1:8082","secret":"s3cret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := findHandle(deep)
	if err != nil || h.Secret != "s3cret" || h.URL != "http://127.0.0.1:8082" {
		t.Fatalf("handle: %+v %v", h, err)
	}
}

func TestParseCall(t *testing.T) {
	id, env, inputs, err := parseCall([]string{"queue-depth", "--env", "production", "queue=orders", "filter=a=b"})
	if err != nil || id != "queue-depth" || env != "production" || !reflect.DeepEqual(inputs, map[string]any{"queue": "orders", "filter": "a=b"}) {
		t.Fatalf("%q %q %v %v", id, env, inputs, err)
	}
	if id, env, _, err := parseCall([]string{"--env=nonproduction", "restart"}); err != nil || id != "restart" || env != "nonproduction" {
		t.Fatalf("%q %q %v", id, env, err)
	}
	for _, bad := range [][]string{{}, {"--env"}, {"queue=orders"}} {
		if _, _, _, err := parseCall(bad); err == nil {
			t.Errorf("%v parsed", bad)
		}
	}
}

func TestAHelpFlagIsAnsweredInTheSandboxAndNeverSentAsATool(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, args := range [][]string{{"--help"}, {"call", "--help"}, {"call", "-h"}, {"help"}} {
		var out strings.Builder
		if err := toolCommand(args, &out); err != nil || !strings.Contains(out.String(), "graft tool call <id>") {
			t.Errorf("graft tool %v: %q %v", args, out.String(), err)
		}
	}
	var out strings.Builder
	if err := evidenceCommand([]string{"--help"}, &out); err != nil || !strings.Contains(out.String(), "graft evidence add") {
		t.Errorf("graft evidence --help: %q %v", out.String(), err)
	}
	if _, _, _, err := parseCall([]string{"lookup", "--verbose"}); err == nil || !strings.Contains(err.Error(), "--verbose is not a flag") {
		t.Errorf("an unknown flag: %v", err)
	}
}

func TestAToolCallSendsAFileFromTheDiskAndSavesTheAnswerToIt(t *testing.T) {
	home := t.TempDir()
	picture := []byte{0x89, 'P', 'N', 'G', 0x00, 0xff}
	var heard struct {
		Inputs map[string]any `json:"inputs"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&heard)
		res := desk.ToolResult{Evidence: 3, State: "succeeded", Text: "200 OK\n6 bytes of image/png"}
		if heard.Inputs["save"] == true {
			res.File = &desk.ToolFile{Type: "image/png", Data: base64.StdEncoding.EncodeToString(picture)}
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	defer srv.Close()
	if err := os.WriteFile(filepath.Join(home, desk.HandleFile), []byte(`{"url":"`+srv.URL+`","secret":"s3cret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(home)
	page := filepath.Join(home, "page.html")
	if err := os.WriteFile(page, []byte("<p>Prices answer from a cache.</p>"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	if err := toolCommand([]string{"call", "hub", "method=POST", "path=/items/REQ-1/files", "query=name=page.html", "file=" + page}, &out); err != nil {
		t.Fatal(err)
	}
	sent, _ := heard.Inputs["file"].(map[string]any)
	data, _ := base64.StdEncoding.DecodeString(sent["data"].(string))
	if sent["name"] != "page.html" || !strings.HasPrefix(sent["type"].(string), "text/html") || string(data) != "<p>Prices answer from a cache.</p>" {
		t.Errorf("the file sent: %v", sent)
	}

	out.Reset()
	to := filepath.Join(home, "board.png")
	if err := toolCommand([]string{"call", "hub", "path=/items/REQ-1/files/f1", "save=" + to}, &out); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(to)
	if string(got) != string(picture) || !strings.Contains(out.String(), "saved to "+to) || strings.Contains(out.String(), "PNG") {
		t.Errorf("saved %q, said %q", got, out.String())
	}

	if err := toolCommand([]string{"call", "hub", "path=/items/REQ-1/files", "file=" + filepath.Join(home, "none.html")}, &out); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Errorf("a file that is not there: %v", err)
	}
}
