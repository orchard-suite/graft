package claude

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

func TestADeniedToolJoinsThePermissionsTheSettingsHold(t *testing.T) {
	got, err := denied(`{"enabledPlugins":{"a@b":true},"permissions":{"allow":["Read"],"deny":["Bash(rm:*)"]}}`, []string{"WebFetch"})
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Plugins     map[string]bool `json:"enabledPlugins"`
		Permissions struct {
			Allow []string `json:"allow"`
			Deny  []string `json:"deny"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(got), &s); err != nil {
		t.Fatal(err)
	}
	if !s.Plugins["a@b"] || !slices.Equal(s.Permissions.Allow, []string{"Read"}) || !slices.Equal(s.Permissions.Deny, []string{"Bash(rm:*)", "WebFetch"}) {
		t.Fatalf("settings %s", got)
	}
	if same, _ := denied(`{"x":1}`, nil); same != `{"x":1}` {
		t.Fatalf("nothing denied changed the settings: %s", same)
	}
}

func TestAConversationsKubeconfigIsItsOwnAndOnlyItsReaderReadsIt(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	a, err := writeKubeconfig("secret-a", "a")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := writeKubeconfig("secret-b", "b")
	info, err := os.Stat(a)
	if err != nil || a == b || info.Mode().Perm() != 0o600 {
		t.Fatalf("a at %s, b at %s, mode %v %v", a, b, info.Mode(), err)
	}
}
