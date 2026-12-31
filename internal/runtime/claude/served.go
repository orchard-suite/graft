package claude

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
// its endpoints, each a served host's own address, by what the Azure
// command line calls it.
type AzureCloud struct {
	Name      string            `json:"name"`
	Endpoints map[string]string `json:"endpoints,omitempty"`
	// ResourceManager is the Resource Manager's address on the gate, for
	// a sandbox that opened on a release that reads no Endpoints.
	ResourceManager string `json:"resourceManager"`
}

// AzureCLI is what a sandbox's Azure command line runs with: its clouds,
// the first the current one, the gate's managed identity endpoint, the
// hosts whose calls are carried to the gate and the gate's address, and
// the gate's own certificates, which it trusts beside the system's roots.
type AzureCLI struct {
	Clouds   []AzureCloud `json:"clouds"`
	Identity string       `json:"identity"`
	Hosts    []string     `json:"hosts,omitempty"`
	Gate     string       `json:"gate,omitempty"`
	CA       string       `json:"ca"`
	// Tenants are the other tenants the Azure command line may sign in to
	// on the same clouds, by name. The gate's identity knows each by it.
	Tenants []string `json:"tenants,omitempty"`
}

// Cloud is the cloud of a name, or nil.
func (cli *AzureCLI) Cloud(name string) *AzureCloud {
	for i := range cli.Clouds {
		if cli.Clouds[i].Name == name {
			return &cli.Clouds[i]
		}
	}
	return nil
}

// Serve adds a host, as an endpoint of a cloud. Tools in two tenants serve
// the same one.
func (cli *AzureCLI) Serve(cloud, endpoint, host string) {
	if cli.Cloud(cloud) == nil {
		cli.Clouds = append(cli.Clouds, AzureCloud{Name: cloud, Endpoints: map[string]string{}})
	}
	cli.Cloud(cloud).Endpoints[endpoint] = "https://" + host + "/"
	if !slices.Contains(cli.Hosts, host) {
		cli.Hosts = append(cli.Hosts, host)
	}
}

// ManagementAudience is what the Azure command line asks a token for to
// call Resource Manager, as every cloud's configuration here says.
const ManagementAudience = "https://management.core.windows.net/"

// carriedAz is az as a conversation runs it: the sandbox's own, with the
// calls to each served host carried to the gate by the variable that names
// the host's proxy to Python's requests. No shell sets a variable of that
// name, and set here they reach az alone. The runner writes it, so a
// template that still runs on an older image has it too. It runs on the
// PATH the image has, so an az there that looks for the next one behind it
// never finds this one.
func carriedAz(az, path string, cli AzureCLI) string {
	var b strings.Builder
	fmt.Fprintf(&b, "#!/bin/sh\nexec env 'PATH=%s'", path)
	for _, host := range cli.Hosts {
		fmt.Fprintf(&b, " 'https://%s_proxy=%s'", host, cli.Gate)
	}
	fmt.Fprintf(&b, " '%s' \"$@\"\n", az)
	return b.String()
}

// systemRoots is the system's bundle of trusted roots, which a sandbox's
// bundle starts from.
var systemRoots = "/etc/ssl/certs/ca-certificates.crt"

// writeAzure writes a conversation's Azure configuration folder and the
// bundle of roots it trusts, outside its kept folder, and answers the
// variables the Azure command line runs and reads them by. The managed
// identity's header is the session's secret, which the gate knows it by:
// the sandbox holds nothing more.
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
		fmt.Fprintf(&clouds, "[%s]\n", c.Name)
		for _, name := range slices.Sorted(maps.Keys(c.Endpoints)) {
			fmt.Fprintf(&clouds, "endpoint_%s = %s\n", name, c.Endpoints[name])
		}
		fmt.Fprintf(&clouds, "endpoint_active_directory = https://login.microsoftonline.com\nendpoint_active_directory_resource_id = %[1]s\nendpoint_management = %[1]s\nprofile = latest\n\n", ManagementAudience)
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
	vars := []string{
		"AZURE_CONFIG_DIR=" + dir,
		"IDENTITY_ENDPOINT=" + cli.Identity,
		"IDENTITY_HEADER=" + secret,
		"REQUESTS_CA_BUNDLE=" + filepath.Join(dir, "roots.pem"),
	}
	az, err := exec.LookPath("az")
	if err != nil {
		return vars, nil // an image with no az has nothing to carry
	}
	bin, path := filepath.Join(dir, "bin"), os.Getenv("PATH")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(bin, "az"), []byte(carriedAz(az, path, cli)), 0o700); err != nil {
		return nil, err
	}
	return append(vars, "PATH="+bin+string(os.PathListSeparator)+path), nil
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
