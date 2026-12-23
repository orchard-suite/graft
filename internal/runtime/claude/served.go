package claude

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// writeKubeconfig writes a conversation's kubeconfig where its kept
// folder does not carry it, since it holds the session's secret, and
// answers where. The folder is named for the secret, so two runners on
// one engine keep apart.
func writeKubeconfig(secret, config string) (string, error) {
	dir, err := ownDir("graft-kube", secret)
	if err != nil {
		return "", err
	}
	at := filepath.Join(dir, "config")
	return at, os.WriteFile(at, []byte(config), 0o600)
}

// ownDir is a folder of kind for the conversation the secret names,
// outside its kept folder, that only its reader reads.
func ownDir(kind, secret string) (string, error) {
	sum := sha256.Sum256([]byte(secret))
	dir := filepath.Join(os.TempDir(), kind, hex.EncodeToString(sum[:8]))
	return dir, os.MkdirAll(dir, 0o700)
}

// AzureCloud is one cloud in a sandbox's Azure configuration: its name and
// its Resource Manager's address on the gate.
type AzureCloud struct {
	Name            string `json:"name"`
	ResourceManager string `json:"resourceManager"`
}

// AzureCLI is what a sandbox's Azure command line runs with: its clouds,
// the first the current one, the gate's managed identity endpoint, and the
// gate's own certificate, which it trusts beside the system's roots.
type AzureCLI struct {
	Clouds   []AzureCloud `json:"clouds"`
	Identity string       `json:"identity"`
	CA       string       `json:"ca"`
}

// systemRoots is the system's bundle of trusted roots, which a sandbox's
// bundle starts from.
var systemRoots = "/etc/ssl/certs/ca-certificates.crt"

// writeAzure writes a conversation's Azure configuration folder and the
// bundle of roots it trusts, outside its kept folder, and answers the
// variables the Azure command line reads them by. The managed identity's
// header is the session's secret, which the gate knows it by: the sandbox
// holds nothing more.
func writeAzure(secret string, cli AzureCLI) ([]string, error) {
	if len(cli.Clouds) == 0 {
		return nil, nil
	}
	dir, err := ownDir("graft-azure", secret)
	if err != nil {
		return nil, err
	}
	var clouds strings.Builder
	for _, c := range cli.Clouds {
		fmt.Fprintf(&clouds, "[%s]\nendpoint_resource_manager = %s/\nendpoint_active_directory = https://login.microsoftonline.com\nendpoint_active_directory_resource_id = https://management.core.windows.net/\nendpoint_management = https://management.core.windows.net/\nprofile = latest\n\n", c.Name, strings.TrimRight(c.ResourceManager, "/"))
	}
	config := "[cloud]\nname = " + cli.Clouds[0].Name + "\n\n[core]\ncollect_telemetry = false\n"
	roots, err := os.ReadFile(systemRoots)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	bundle := strings.TrimRight(string(roots), "\n") + "\n" + cli.CA
	for name, text := range map[string]string{"clouds.config": clouds.String(), "config": config, "roots.pem": bundle} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			return nil, err
		}
	}
	at := filepath.Join(dir, "roots.pem")
	return []string{
		"AZURE_CONFIG_DIR=" + dir,
		"IDENTITY_ENDPOINT=" + cli.Identity,
		"IDENTITY_HEADER=" + secret,
		"REQUESTS_CA_BUNDLE=" + at,
	}, nil
}

// denied is settings with Claude Code's own tools in deny refused, beside
// every permission settings already holds.
func denied(settings string, deny []string) (string, error) {
	if len(deny) == 0 {
		return settings, nil
	}
	out := map[string]any{}
	if settings != "" {
		if err := json.Unmarshal([]byte(settings), &out); err != nil {
			return "", err
		}
	}
	perms, _ := out["permissions"].(map[string]any)
	if perms == nil {
		perms = map[string]any{}
	}
	had, _ := perms["deny"].([]any)
	for _, d := range deny {
		had = append(had, d)
	}
	perms["deny"] = had
	out["permissions"] = perms
	b, err := json.Marshal(out)
	return string(b), err
}
