package claude

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A person who may not read a plugin's repository gets their conversation
// without it, never a conversation that does not start; and one who lost
// the right does not keep the copy an earlier start fetched.
func TestAConversationLoadsOnlyThePluginsItsPersonMayRead(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	repo := func(files ...string) string {
		dir := t.TempDir()
		for _, f := range files {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, f), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-qm", "x"}, {"branch", "released"}} {
			cmd := exec.Command("git", args...)
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
		}
		return dir
	}
	handbook, plain := repo(".claude-plugin/plugin.json"), repo("README.md")
	from := []PluginRepository{{URL: "file://" + handbook + "-gone"}, {URL: "file://" + plain}, {URL: "file://" + handbook, Ref: "released"}}
	got := fetchPlugins("secret", from, os.Environ())
	if len(got) != 1 {
		t.Fatalf("loaded %v, want the handbook alone", got)
	}
	if _, err := os.Stat(filepath.Join(got[0], ".claude-plugin", "plugin.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(handbook); err != nil {
		t.Fatal(err)
	}
	if again := fetchPlugins("secret", from, os.Environ()); again != nil {
		t.Fatalf("still loads %v", again)
	}
	if _, err := os.Stat(got[0]); !os.IsNotExist(err) {
		t.Fatalf("the copy of an earlier start is still there: %v", err)
	}
}
