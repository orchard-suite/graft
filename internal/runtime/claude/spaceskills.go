package claude

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
)

// SpaceSkill is a skill one of the person's spaces wrote in the hub: the
// plugin Claude Code calls it under, its own name, and its SKILL.md.
type SpaceSkill struct {
	Plugin string `json:"plugin"`
	Name   string `json:"name"`
	Text   string `json:"text"`
}

// skillPart is a plugin's or a skill's name, which is also its folder's.
var skillPart = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// writeSpaceSkills writes the skills a person's spaces wrote as plugins,
// one for each space, and answers their folders. They are written again
// at each start, outside the conversation's kept folder, so one the hub
// hands no longer is gone. One that cannot be written is left out with a
// line in the log.
func writeSpaceSkills(secret string, skills []SpaceSkill) []string {
	dir, err := ownDir("graft-space-skills", secret)
	if err == nil {
		err = os.RemoveAll(dir)
	}
	if err != nil {
		slog.Warn("a conversation starts without its spaces' skills", "error", err)
		return nil
	}
	var out []string
	begun := map[string]bool{}
	for _, s := range skills {
		at := filepath.Join(dir, s.Plugin)
		if err := writeSpaceSkill(at, s); err != nil {
			slog.Warn("a conversation starts without a space's skill", "plugin", s.Plugin, "skill", s.Name, "error", err)
			continue
		}
		if !begun[s.Plugin] {
			begun[s.Plugin] = true
			out = append(out, at)
		}
	}
	if len(out) > 0 {
		slog.Info("a conversation loads its spaces' skills", "plugins", len(out), "handed", len(skills))
	}
	return out
}

// writeSpaceSkill writes one skill into its plugin's folder.
func writeSpaceSkill(plugin string, s SpaceSkill) error {
	if !skillPart.MatchString(s.Plugin) || !skillPart.MatchString(s.Name) {
		return errors.New("its name is not lower case letters, digits, and hyphens")
	}
	manifest, err := json.Marshal(map[string]string{"name": s.Plugin})
	if err != nil {
		return err
	}
	for path, text := range map[string][]byte{
		filepath.Join(plugin, ".claude-plugin", "plugin.json"): manifest,
		filepath.Join(plugin, "skills", s.Name, "SKILL.md"):    []byte(s.Text),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(path, text, 0o600); err != nil {
			return err
		}
	}
	return nil
}
