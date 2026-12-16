package claude

import (
	"os"
	"path/filepath"
	"testing"
)

// A conversation's Claude Code reads the image's toolkit: each thing the
// image installed is linked into the conversation's folder, in place of
// what Claude Code made there, and the conversation's sessions stay its own.
func TestAConversationReadsTheImagesToolkitAndKeepsItsOwnSessions(t *testing.T) {
	own, conv := t.TempDir(), filepath.Join(t.TempDir(), "claude")
	for _, d := range []string{"plugins", "skills"} {
		if err := os.MkdirAll(filepath.Join(own, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(own, "settings.json"), []byte(`{"enabledPlugins":{"vantage@kit":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// What Claude Code made in an earlier turn: its own empty plugins, and a session.
	for _, d := range []string{"plugins", "projects"} {
		if err := os.MkdirAll(filepath.Join(conv, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	for range 2 {
		if err := carryConfig(own, conv); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"plugins", "skills", "settings.json"} {
		if link, err := os.Readlink(filepath.Join(conv, name)); err != nil || link != filepath.Join(own, name) {
			t.Fatalf("%s is not the image's: %q %v", name, link, err)
		}
	}
	if fi, err := os.Lstat(filepath.Join(conv, "projects")); err != nil || !fi.IsDir() {
		t.Fatalf("the conversation's sessions were not kept: %v", err)
	}
}

// An image with no toolkit carries nothing.
func TestAnImageWithNoToolkitCarriesNothing(t *testing.T) {
	conv := filepath.Join(t.TempDir(), "claude")
	if err := carryConfig(filepath.Join(t.TempDir(), "none"), conv); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(conv); !os.IsNotExist(err) {
		t.Fatalf("a folder was made for nothing: %v", err)
	}
}
