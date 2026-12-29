package claude

import (
	"os"
	"path/filepath"
	"testing"
)

// A space's skills load as a plugin, a name that would leave its folder is
// refused, and one the hub hands no longer is gone at the next start.
func TestASpacesSkillsLoadAsAPluginAndGoWhenTheHubHandsThemNoLonger(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	got := writeSpaceSkills("secret", []SpaceSkill{
		{Plugin: "space-shop", Name: "greet", Text: "Say hello."},
		{Plugin: "space-shop", Name: "close", Text: "Say goodbye."},
		{Plugin: "space-shop", Name: "../../out", Text: "no"},
		{Plugin: "../out", Name: "greet", Text: "no"},
	})
	if len(got) != 1 {
		t.Fatalf("got %v, want the one space's plugin", got)
	}
	for path, want := range map[string]string{
		".claude-plugin/plugin.json": `{"name":"space-shop"}`,
		"skills/greet/SKILL.md":      "Say hello.",
		"skills/close/SKILL.md":      "Say goodbye.",
	} {
		if b, err := os.ReadFile(filepath.Join(got[0], path)); err != nil || string(b) != want {
			t.Errorf("%s holds %q, %v, want %q", path, b, err, want)
		}
	}
	if again := writeSpaceSkills("secret", nil); again != nil {
		t.Errorf("a start handed none loads %v", again)
	}
	if _, err := os.Stat(got[0]); !os.IsNotExist(err) {
		t.Errorf("the old copy is still there: %v", err)
	}
}
