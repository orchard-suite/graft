package claude

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The image installs every plugin and skill a pack may hand out. A
// conversation whose person's packs were read loads only what they hold
// (ORC-0080): its skills and commands folders hold only theirs, and
// Claude Code's settings enable only their plugins.

// Holds is what a conversation's person holds: each plugin as
// name@marketplace, and each skill by name.
type Holds struct {
	Plugins []string `json:"plugins"`
	Skills  []string `json:"skills"`
}

// holdTo keeps the conversation's Claude Code folder conv, carried from
// own, to what h holds, and answers the settings that enable only h's
// plugins among those the image installed.
func holdTo(own, conv string, h Holds) (string, error) {
	// Claude Code loads a command as a skill by its file's name, so one no
	// pack names is held back as a skill is.
	for _, folder := range []string{"skills", "commands"} {
		if err := holdSkills(filepath.Join(own, folder), filepath.Join(conv, folder), h.Skills); err != nil {
			return "", err
		}
	}
	installed, err := installedPlugins(filepath.Join(own, "plugins", "installed_plugins.json"))
	if err != nil {
		return "", err
	}
	enabled := map[string]bool{}
	for _, p := range installed {
		enabled[p] = slices.Contains(h.Plugins, p)
	}
	b, err := json.Marshal(map[string]any{"enabledPlugins": enabled})
	return string(b), err
}

// holdSkills makes conv a folder that links only the skills of own that
// names holds, each a folder or a command's file.
func holdSkills(own, conv string, names []string) error {
	if err := os.RemoveAll(conv); err != nil {
		return err
	}
	entries, err := os.ReadDir(own)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(conv, 0o700); err != nil {
		return err
	}
	for _, e := range entries {
		if slices.Contains(names, strings.TrimSuffix(e.Name(), ".md")) {
			if err := os.Symlink(filepath.Join(own, e.Name()), filepath.Join(conv, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// installedPlugins are the plugins Claude Code's record in the image
// lists, as name@marketplace. No record, none.
func installedPlugins(file string) ([]string, error) {
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rec struct {
		Plugins map[string]json.RawMessage `json:"plugins"`
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rec.Plugins))
	for p := range rec.Plugins {
		out = append(out, p)
	}
	slices.Sort(out)
	return out, nil
}
