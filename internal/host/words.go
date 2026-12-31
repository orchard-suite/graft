package host

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// A conversation whose instructions are not its person's own, as an item's
// builder's are not, is sent them whole with its start (the ability
// `stack`). Claude Code would add the person's own memory files to them, so
// a session that is handed its words leaves those out, and tells the hub's
// hooks in it that it holds them (handedVar).

const handedVar = "VANTAGE_STACK_HANDED"

// ownFiles are the instruction files Claude Code reads for this machine's
// person, in every folder: those under each of its own folders, and those in
// their home folder, which every folder under it reads. Claude Code matches
// the path it reads, so a link is named and not what it leads to.
func ownFiles(home string, folders ...string) []string {
	var paths []string
	add := func(p string) {
		if !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	if home != "" {
		folders = append([]string{filepath.Join(home, ".claude")}, folders...)
	}
	for _, dir := range folders {
		if dir == "" {
			continue
		}
		for _, name := range []string{"CLAUDE.md", "AGENTS.md", "rules/**"} {
			add(filepath.Join(dir, name))
		}
	}
	if home != "" {
		for _, name := range []string{"CLAUDE.md", "CLAUDE.local.md", "AGENTS.md"} {
			add(filepath.Join(home, name))
		}
	}
	return paths
}

// without answers Claude Code's settings with the person's own instruction
// files left out, beside all they said already.
func without(settings string, files []string) (string, error) {
	all := map[string]any{}
	if strings.TrimSpace(settings) != "" {
		if err := json.Unmarshal([]byte(settings), &all); err != nil {
			return "", err
		}
	}
	had, _ := all["claudeMdExcludes"].([]any)
	for _, f := range files {
		if !slices.Contains(had, any(f)) {
			had = append(had, f)
		}
	}
	all["claudeMdExcludes"] = had
	b, err := json.MarshalIndent(all, "", "  ")
	return string(b), err
}

// The two files a session under T3 Code reads its words from: T3 Code takes
// none with a thread, and Claude Code reads both in the thread's own folder.
const (
	wordsFile    = ".claude/rules/vantage-stack.md"
	settingsFile = ".claude/settings.local.json"
)

// handWords writes a session's words into the folder it works in, and keeps
// both files out of what git sees there.
func handWords(dir, words string, files []string) error {
	settings, err := os.ReadFile(filepath.Join(dir, settingsFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	kept, err := without(string(settings), files)
	if err != nil {
		return errors.New(settingsFile + " there is not JSON")
	}
	var all map[string]any
	_ = json.Unmarshal([]byte(kept), &all)
	env, _ := all["env"].(map[string]any)
	if env == nil {
		env = map[string]any{}
	}
	env[handedVar] = "1"
	all["env"] = env
	b, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	unseen(dir, wordsFile, settingsFile)
	for name, text := range map[string]string{wordsFile: words, settingsFile: string(b)} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(strings.TrimRight(text, "\n")+"\n"), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// unseen keeps files out of what git sees in a working copy, in the list
// each of its worktrees shares and no commit carries. A folder that is no
// copy has none.
func unseen(dir string, names ...string) {
	common := git(dir, "rev-parse", "--git-common-dir")
	if common == "" {
		return
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(dir, common)
	}
	path := filepath.Join(common, "info", "exclude")
	had, _ := os.ReadFile(path)
	lines := strings.Split(string(had), "\n")
	more := ""
	for _, n := range names {
		if !slices.Contains(lines, "/"+n) {
			more += "/" + n + "\n"
		}
	}
	if more == "" {
		return
	}
	if len(had) > 0 && !strings.HasSuffix(string(had), "\n") {
		more = "\n" + more
	}
	if os.MkdirAll(filepath.Dir(path), 0o755) == nil {
		_ = os.WriteFile(path, []byte(string(had)+more), 0o644)
	}
}

// t3Folder is how long a thread's folder is waited for: T3 Code fetches and
// checks out a worktree after the thread is made.
var t3Folder = 3 * time.Minute

// folder is where a thread works, once it is there. A worktree is there once
// git has it, since git makes one only in a folder that holds nothing.
func (a *T3Code) folder(thread string, last time.Duration) (string, error) {
	for until := time.Now().Add(last); ; time.Sleep(300 * time.Millisecond) {
		a.mu.Lock()
		l, err := a.dial()
		a.mu.Unlock()
		if err == nil {
			var got struct {
				Thread struct {
					Worktree string `json:"worktreePath"`
				} `json:"thread"`
			}
			err = l.call("orchestration.getThreadProjection", map[string]string{"threadId": thread}, &got)
			if at := got.Thread.Worktree; err == nil && at != "" {
				ready := at
				if a.cut(at) {
					ready = filepath.Join(at, ".git")
				}
				if _, gone := os.Stat(ready); gone == nil {
					return at, nil
				}
			}
		}
		if time.Now().After(until) {
			if err != nil {
				return "", err
			}
			return "", errors.New("T3 Code made no folder for the thread")
		}
	}
}

// cut says a folder is one T3 Code cuts for a thread from a repository,
// which has its .git before anything else is in it.
func (a *T3Code) cut(at string) bool {
	in, err := filepath.Rel(filepath.Join(a.Home, "worktrees"), at)
	return err == nil && in != "." && !strings.HasPrefix(in, "..")
}

// hands gives the session its words in the folder it works in, and answers
// once they are there. A thread with no folder of its own is refused: its
// words would reach every other session in that folder.
func (s *t3Session) hands(words string) error {
	at, err := s.a.folder(s.st.ID, t3Folder)
	if err != nil {
		return err
	}
	return handWords(at, words, s.a.ownFiles())
}

// ownFiles are the person's own instruction files, under every folder T3
// Code runs Claude Code on.
func (a *T3Code) ownFiles() []string {
	home, _ := os.UserHomeDir()
	folders := []string{os.Getenv("CLAUDE_CONFIG_DIR")}
	var settings struct {
		Instances map[string]struct {
			Driver string `json:"driver"`
			Config struct {
				Folder string `json:"homePath"`
			} `json:"config"`
		} `json:"providerInstances"`
	}
	if b, err := os.ReadFile(filepath.Join(a.Home, "userdata", "settings.json")); err == nil {
		_ = json.Unmarshal(b, &settings)
	}
	for _, i := range settings.Instances {
		if i.Driver == "claudeAgent" {
			folder := i.Config.Folder
			if rest, ok := strings.CutPrefix(folder, "~"); ok {
				folder = home + rest
			}
			folders = append(folders, folder)
		}
	}
	return ownFiles(home, folders...)
}
