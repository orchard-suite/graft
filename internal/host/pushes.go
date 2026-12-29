package host

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Pushes finds the pushes the agent's shell made in the folders it works
// in, so the hub hears of a commit from the conversation that made it and
// waits on no forge to say so. A person's machine reports its commits
// through its own hooks; in a sandbox nothing else does.
//
// Git keeps the word itself: a push that lands moves the clone's copy of
// the branch, and the log of that copy says "update by push". So a push
// counts however the shell made it: by hand, from a script, or by a tool
// that lands work.
type Pushes struct {
	// Roots are the folders looked in for clones.
	Roots []string
	// Since is when a push must have landed to be told; a clone the sandbox
	// was given with older ones in its log tells nothing of them.
	Since time.Time

	mu   sync.Mutex
	told map[string]bool
	// at are the hashes each clone's pushes told so far ended at.
	at map[string][]string
}

const (
	// pushDepth is how deep under a root a clone may lie.
	pushDepth = 5
	// pushCommits is the most commits one Pushed names, and pushFiles the
	// most files one commit does.
	pushCommits = 20
	pushFiles   = 500
	// pushWait is how long one git command may take.
	pushWait = 10 * time.Second
)

// skipped are folders that hold no clone of the agent's and many files.
var skipped = map[string]bool{"node_modules": true, "vendor": true, ".venv": true, "target": true}

// moved is one line of a branch's log: a push from here, or a fetch.
type moved struct {
	old, new string
	at       time.Time
	push     bool
}

// landed is one push, with the branch it moved.
type landed struct {
	ref string
	moved
}

// Look answers the pushes made since the last look, oldest first.
func (p *Pushes) Look() []Pushed {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.told == nil {
		p.told, p.at = map[string]bool{}, map[string][]string{}
	}
	type found struct {
		at   time.Time
		push Pushed
	}
	var all []found
	for _, dir := range p.clones() {
		logs := filepath.Join(dir, "logs", "refs", "remotes")
		moves, fresh := map[string][]moved{}, []landed{}
		_ = filepath.WalkDir(logs, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			name, err := filepath.Rel(logs, path)
			if err != nil {
				return nil
			}
			ref := filepath.ToSlash(name)
			moves[ref] = movesIn(path)
			for _, l := range moves[ref] {
				key := dir + "\x00" + ref + "\x00" + l.new + "\x00" + strconv.FormatInt(l.at.Unix(), 10)
				if l.push && !l.at.Before(p.Since) && !p.told[key] {
					p.told[key] = true
					fresh = append(fresh, landed{ref, l})
				}
			}
			return nil
		})
		sort.SliceStable(fresh, func(i, j int) bool { return fresh[i].at.Before(fresh[j].at) })
		for _, l := range fresh {
			remote, branch, ok := strings.Cut(l.ref, "/")
			repository := ""
			if ok {
				// The address as it was given, never as git rewrites it to pass a gate.
				repository = repositoryOf(strings.TrimSpace(gitSays(dir, nil, "config", "--get", "remote."+remote+".url")))
			}
			if repository == "" {
				continue
			}
			commits := published(dir, l, moves, p.at[dir])
			p.at[dir] = append(p.at[dir], l.new)
			if len(commits) > 0 {
				all = append(all, found{l.at, Pushed{Repository: repository, Branch: branch, Commits: commits}})
			}
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].at.Before(all[j].at) })
	out := make([]Pushed, 0, len(all))
	for _, f := range all {
		out = append(out, f.push)
	}
	return out
}

// clones are the git folders under the roots, each once: a worktree shares
// the folder of the clone it was made from, and so its log of pushes.
func (p *Pushes) clones() []string {
	seen := map[string]bool{}
	var out []string
	add := func(dir string) {
		if real, err := filepath.EvalSymlinks(dir); err == nil && !seen[real] {
			seen[real] = true
			out = append(out, real)
		}
	}
	for _, root := range p.Roots {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.Name() == ".git" {
				if d.IsDir() {
					add(path)
					return fs.SkipDir
				}
				if common := commonDir(path); common != "" {
					add(common)
				}
				return nil
			}
			if !d.IsDir() || path == root {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			if skipped[d.Name()] || strings.Count(rel, string(filepath.Separator)) >= pushDepth-1 {
				return fs.SkipDir
			}
			return nil
		})
	}
	return out
}

// commonDir reads the clone's git folder from a worktree's .git file.
func commonDir(file string) string {
	b, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: ")
	if !ok {
		return ""
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(filepath.Dir(file), dir)
	}
	common, err := os.ReadFile(filepath.Join(dir, "commondir"))
	if err != nil {
		return ""
	}
	at := strings.TrimSpace(string(common))
	if !filepath.IsAbs(at) {
		at = filepath.Join(dir, at)
	}
	return at
}

// movesIn reads one branch's log: each line is the old hash, the new one,
// who, when, and, past a tab, what moved it.
func movesIn(path string) []moved {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []moved
	for _, line := range strings.Split(string(b), "\n") {
		head, why, _ := strings.Cut(line, "\t")
		f := strings.Fields(head)
		if len(f) < 4 {
			continue
		}
		sec, err := strconv.ParseInt(f[len(f)-2], 10, 64)
		if err != nil {
			continue
		}
		out = append(out, moved{old: f[0], new: f[1], at: time.Unix(sec, 0), push: strings.HasPrefix(why, "update by push")})
	}
	return out
}

// heldAt is what a branch held as a push at t landed: "" when it had
// nothing. A log counts whole seconds, so a fetch in the push's own second
// came before it, as a landing fetches first.
func heldAt(moves []moved, t time.Time) string {
	held := moves[0].old
	for _, m := range moves {
		if m.at.Before(t) || !m.push && m.at.Equal(t) {
			held = m.new
		}
	}
	return held
}

// published lists the commits the push made new at the forge, oldest first
// and the newest pushCommits of them. What any branch held as it landed was
// there already: a colleague's work, or a push told before.
func published(dir string, l landed, moves map[string][]moved, told []string) []PushedCommit {
	revs := []string{l.new}
	but := func(sha string) {
		if strings.Trim(sha, "0") != "" {
			revs = append(revs, "^"+sha)
		}
	}
	but(l.old)
	for _, sha := range told {
		but(sha)
	}
	for _, line := range strings.Split(gitSays(dir, nil, "for-each-ref", "--format=%(objectname) %(refname)", "refs/remotes"), "\n") {
		sha, name, _ := strings.Cut(line, " refs/remotes/")
		switch log := moves[name]; {
		case name == l.ref || strings.HasSuffix(name, "/HEAD"):
		case len(log) > 0:
			but(heldAt(log, l.at))
		default:
			but(sha)
		}
	}
	said := gitSays(dir, []byte(strings.Join(revs, "\n")+"\n"), "log", "--stdin", "-z", "-n", strconv.Itoa(pushCommits), "--name-only", "--no-show-signature", "--format=%x01%H%x02%B%x03")
	var out []PushedCommit
	for _, one := range strings.Split(said, "\x01")[1:] {
		sha, rest, _ := strings.Cut(one, "\x02")
		message, names, ok := strings.Cut(rest, "\x03")
		if !ok {
			continue
		}
		c := PushedCommit{Sha: sha, Message: strings.TrimSpace(message), Files: []string{}}
		for _, name := range strings.Split(names, "\x00") {
			if name = strings.TrimPrefix(name, "\n"); name != "" && len(c.Files) < pushFiles {
				c.Files = append(c.Files, name)
			}
		}
		out = append([]PushedCommit{c}, out...)
	}
	return out
}

// gitSays runs one git command that only reads, and answers what it said,
// or nothing where it failed.
func gitSays(dir string, in []byte, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), pushWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"--git-dir", dir}, args...)...)
	cmd.Stdin = bytes.NewReader(in)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return string(out)
}
