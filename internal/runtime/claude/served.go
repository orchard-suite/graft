package claude

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
)

// writeKubeconfig writes a conversation's kubeconfig where its kept
// folder does not carry it, since it holds the session's secret, and
// answers where. The folder is named for the secret, so two runners on
// one engine keep apart.
func writeKubeconfig(secret, config string) (string, error) {
	sum := sha256.Sum256([]byte(secret))
	dir := filepath.Join(os.TempDir(), "graft-kube", hex.EncodeToString(sum[:8]))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	at := filepath.Join(dir, "config")
	return at, os.WriteFile(at, []byte(config), 0o600)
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
