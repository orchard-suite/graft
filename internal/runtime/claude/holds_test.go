package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAConversationLoadsOnlyThePluginsAndSkillsItsPersonHolds(t *testing.T) {
	own, conv := t.TempDir(), t.TempDir()
	for _, s := range []string{"mine", "theirs"} {
		if err := os.MkdirAll(filepath.Join(own, "skills", s), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.MkdirAll(filepath.Join(own, "plugins"), 0o700)
	rec := `{"version":2,"plugins":{"kept@market":[],"other@market":[]}}`
	if err := os.WriteFile(filepath.Join(own, "plugins", "installed_plugins.json"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := carryConfig(own, conv); err != nil {
		t.Fatal(err)
	}
	settings, err := holdTo(own, conv, Holds{Plugins: []string{"kept@market"}, Skills: []string{"mine"}})
	if err != nil {
		t.Fatal(err)
	}
	if settings != `{"enabledPlugins":{"kept@market":true,"other@market":false}}` {
		t.Fatalf("settings %s", settings)
	}
	entries, _ := os.ReadDir(filepath.Join(conv, "skills"))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "mine" {
		t.Fatalf("skills %v", names)
	}
}
