package host

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const builderWords = "Name every resource."

func TestClaudeCodeReadsTheHubsWordsInPlaceOfThePersonsOwn(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "AGENTS.md"), []byte("Talk plainly.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &ClaudeCode{Env: []string{"HOME=" + home}, System: "Write briefs.", Settings: `{"model":"opus"}`}
	for _, st := range []Start{{ID: "s1", Stack: builderWords}, {ID: "s1", Resume: true, Stack: builderWords}} {
		args := a.args(st)
		system := args[slices.Index(args, "--append-system-prompt")+1]
		if system != "Write briefs.\n\n"+builderWords {
			t.Errorf("the session reads %q", system)
		}
		var settings struct {
			Model string   `json:"model"`
			Left  []string `json:"claudeMdExcludes"`
		}
		_ = json.Unmarshal([]byte(args[slices.Index(args, "--settings")+1]), &settings)
		if settings.Model != "opus" || !slices.Contains(settings.Left, filepath.Join(home, ".claude", "CLAUDE.md")) || !slices.Contains(settings.Left, filepath.Join(home, ".claude", "AGENTS.md")) {
			t.Errorf("the session runs on %+v", settings)
		}
		if env := a.environ(st); !slices.Contains(env, handedVar+"=1") {
			t.Errorf("the session's hooks are not told it holds its words: %q", env)
		}
	}
	if env := a.environ(Start{ID: "s2"}); slices.Contains(env, handedVar+"=1") {
		t.Errorf("a session of the person's own says it was handed its words")
	}
}

// T3 Code makes a thread's worktree after the thread, so a builder's first
// message waits for the folder and for the words in it.
func TestT3CodeHandsABuilderItsWordsBeforeItsFirstMessage(t *testing.T) {
	f := newT3Stand(t)
	b := serve(t, f.runner(t.TempDir()))
	hello := b.wait("hello", func(f map[string]any) bool { return f["hello"] != nil })
	if can, _ := hello["can"].([]any); !slices.Contains(can, any("stack")) {
		t.Fatalf("the hello names %v", hello["can"])
	}
	if r := b.ask(map[string]any{"do": "start", "conversation": "c1", "person": ada, "name": "Cache the prices", "stack": builderWords}); r["ok"] != true {
		t.Fatalf("the start was answered %v", r)
	}
	b.send("c1", "trn_1", "Build it")
	at := filepath.Join(f.home, "worktrees", "shop", "one")
	f.mu.Lock()
	f.works = at
	f.mu.Unlock()
	time.Sleep(400 * time.Millisecond)
	if n := f.had("message.dispatch"); n != 0 {
		t.Fatalf("the message went before the worktree was there")
	}
	if err := os.MkdirAll(filepath.Join(at, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(at, settingsFile), []byte(`{"env":{"A":"1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", at).CombinedOutput(); err != nil {
		t.Fatalf("git init: %s", out)
	}
	f.until("message", func() bool { return f.had("message.dispatch") == 1 })
	words, _ := os.ReadFile(filepath.Join(at, wordsFile))
	if strings.TrimSpace(string(words)) != builderWords {
		t.Errorf("the thread's folder holds %q", words)
	}
	raw, _ := os.ReadFile(filepath.Join(at, settingsFile))
	var settings struct {
		Env  map[string]string `json:"env"`
		Left []string          `json:"claudeMdExcludes"`
	}
	_ = json.Unmarshal(raw, &settings)
	home, _ := os.UserHomeDir()
	if settings.Env["A"] != "1" || settings.Env[handedVar] != "1" || !slices.Contains(settings.Left, filepath.Join(home, ".claude", "CLAUDE.md")) {
		t.Errorf("the thread's settings are %s", raw)
	}
	if seen := git(at, "status", "--porcelain", "--untracked-files=all"); seen != "" {
		t.Errorf("git sees %q", seen)
	}
}

func TestT3CodeSendsNoMessageToABuilderWithNoFolder(t *testing.T) {
	was := t3Folder
	t3Folder = 50 * time.Millisecond
	t.Cleanup(func() { t3Folder = was })
	f := newT3Stand(t)
	b := serve(t, f.runner(t.TempDir()))
	b.ask(map[string]any{"do": "start", "conversation": "c1", "person": ada, "name": "Cache the prices", "stack": builderWords})
	b.send("c1", "trn_1", "Build it")
	if end := b.event("c1", "turn.ended", nil); end["outcome"] != "failed" || f.had("message.dispatch") != 0 {
		t.Errorf("a builder with no words of its own went on: %v", end)
	}
}
