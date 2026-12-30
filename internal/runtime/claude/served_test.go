package claude

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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

// A conversation's Azure configuration is its own: its clouds, the first
// current, its identity's header the session's secret alone, and roots
// that trust the gate's certificate beside the system's.
func TestAConversationsAzureConfigurationIsItsOwnAndTrustsTheGate(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	roots := filepath.Join(t.TempDir(), "roots.pem")
	if err := os.WriteFile(roots, []byte("SYSTEM ROOTS\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	systemRoots = roots
	image := t.TempDir()
	if err := os.WriteFile(filepath.Join(image, "az"), []byte("#!/usr/bin/env bash\nenv\necho \"asked $*\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", image+string(os.PathListSeparator)+os.Getenv("PATH"))
	cli := AzureCLI{Identity: "http://gate:8082/identity", Gate: "http://gate:8082", CA: "GATE CERT\n"}
	cli.Serve("acme", "resource_manager", "management.example.com")
	cli.Serve("acme", "microsoft_graph_resource_id", "graph.example.com")
	cli.Serve("lab", "resource_manager", "management.example.org")
	vars, err := writeAzure("secret-a", cli)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, v := range vars {
		k, val, _ := strings.Cut(v, "=")
		env[k] = val
	}
	if env["IDENTITY_ENDPOINT"] != cli.Identity || env["IDENTITY_HEADER"] != "secret-a" {
		t.Fatalf("variables %v", env)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(env["AZURE_CONFIG_DIR"], name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	clouds, config := read("clouds.config"), read("config")
	if !strings.Contains(clouds, "[acme]\nendpoint_microsoft_graph_resource_id = https://graph.example.com/\nendpoint_resource_manager = https://management.example.com/\n") || !strings.Contains(clouds, "[lab]\nendpoint_resource_manager = https://management.example.org/\n") || !strings.Contains(config, "name = acme\n") {
		t.Fatalf("clouds %s, config %s", clouds, config)
	}
	// The az a conversation finds is the image's, whichever release made
	// the image, with the calls to the served hosts carried to the gate.
	cmd := exec.Command("sh", "-c", `az group list --query "[0].name"`)
	cmd.Env = vars
	said, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("az: %v %s", err, said)
	}
	for _, want := range []string{"https://management.example.com_proxy=http://gate:8082\n", "https://graph.example.com_proxy=http://gate:8082\n", "https://management.example.org_proxy=http://gate:8082\n", "PATH=" + os.Getenv("PATH") + "\n", "asked group list --query [0].name\n"} {
		if !strings.Contains(string(said), want) {
			t.Fatalf("az ran without %q: %s", want, said)
		}
	}
	if bundle, _ := os.ReadFile(env["REQUESTS_CA_BUNDLE"]); string(bundle) != "SYSTEM ROOTS\nGATE CERT\n" {
		t.Fatalf("the roots are %q", bundle)
	}
	other, _ := writeAzure("secret-b", cli)
	if strings.Join(other, " ") == strings.Join(vars, " ") {
		t.Fatal("two conversations share an Azure folder")
	}
	if none, err := writeAzure("secret-c", AzureCLI{}); none != nil || err != nil {
		t.Fatalf("no cloud: %v %v", none, err)
	}
}
