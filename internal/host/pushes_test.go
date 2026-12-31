package host

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A shellAgent runs each message as a shell command and tells it as a
// Bash call, as Claude Code tells one.
type shellAgent struct{ dir string }

func (a *shellAgent) Name() string                   { return "shell" }
func (a *shellAgent) Open(st Start) (Session, error) { return &shellSession{a.dir, st}, nil }

type shellSession struct {
	dir string
	st  Start
}

func (s *shellSession) Interrupt() error { return nil }
func (s *shellSession) Close()           {}
func (s *shellSession) Send(turn, message, words string, _ *Runs) error {
	go func() {
		s.st.Emit(TurnStarted{Turn: turn, Message: message})
		s.st.Emit(ToolStarted{Turn: turn, Call: "call_" + turn, Name: "Bash"})
		cmd := exec.Command("bash", "-ec", words)
		cmd.Dir = s.dir
		out, err := cmd.CombinedOutput()
		s.st.Emit(ToolEnded{Call: "call_" + turn, Output: string(out), Error: err != nil})
		s.st.Emit(TurnEnded{Turn: turn, Outcome: Done})
	}()
	return nil
}

// In a sandbox git reaches the forge at another address than its own, a
// build works in a worktree, and a colleague's commits come in by a fetch.
// The hub hears of the agent's own commits, once, before the turn ends,
// under the forge's own name.
func TestAPushFromTheShellIsToldWithTheCommitsItPublished(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	forge := filepath.Join(root, "prices.git")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	// clone is a clone whose remote has the forge's name and whose git goes elsewhere for it.
	clone := func(to string) string {
		return `git clone -q ` + forge + ` ` + to + ` 2>/dev/null; cd ` + to + `; git config user.name "A builder"; git config user.email user@example.com; ` +
			`git config url.` + forge + `.insteadOf https://git.example.com/shop/prices.git; git remote set-url origin https://git.example.com/shop/prices.git; `
	}
	sh := func(dir, script string) {
		t.Helper()
		cmd := exec.Command("bash", "-ec", script)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", script, err, out)
		}
	}
	sh(root, `git init -q --bare -b main `+forge+`; `+clone("theirs")+`echo a > a.txt; git add .; git commit -qm "chore: begin"; git push -q origin HEAD:main`)

	h := &Host{Person: ada, Kept: &Kept{Dir: t.TempDir()}, Agent: &shellAgent{work}, Pushes: &Pushes{Roots: []string{work}, Since: time.Now().Add(-time.Minute)}}
	b := serve(t, h)
	b.start("cnv_push")
	ended := func(turn, words string) {
		t.Helper()
		b.send("cnv_push", turn, words)
		b.event("cnv_push", "tool.ended", func(e map[string]any) bool {
			if e["call"] == "call_"+turn && e["error"] == true {
				t.Fatalf("%s: %v", words, e["output"])
			}
			return e["call"] == "call_"+turn
		})
		b.event("cnv_push", "turn.ended", func(e map[string]any) bool { return e["turn"] == turn })
	}
	// pushes are what was told so far, each with the turn it came in, its branch, and its commits.
	pushes := func() []string {
		b.mu.Lock()
		defer b.mu.Unlock()
		var out []string
		running := ""
		for _, f := range b.frames {
			e, _ := f["event"].(map[string]any)
			switch e["kind"] {
			case "turn.started":
				running = e["turn"].(string)
			case "turn.ended":
				running = ""
			case "pushed":
				said := []string{running, e["repository"].(string), e["branch"].(string)}
				for _, c := range e["commits"].([]any) {
					c := c.(map[string]any)
					if len(c["sha"].(string)) != 40 {
						t.Errorf("a commit is told by its whole hash, got %v", c["sha"])
					}
					files := []string{}
					for _, name := range c["files"].([]any) {
						files = append(files, name.(string))
					}
					said = append(said, strings.ReplaceAll(strings.TrimSpace(c["message"].(string)), "\n\n", " / ")+" ["+strings.Join(files, ",")+"]")
				}
				out = append(out, strings.Join(said, " | "))
			}
		}
		return out
	}
	same := func(want ...string) {
		t.Helper()
		if got := pushes(); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("told\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}

	// A clone, and a commit that is not pushed, tell nothing.
	ended("t1", clone("prices")+`git worktree add -q -b fix ../fix; cd ../fix; echo b > "a price.txt"; git add .; git commit -qm "fix(shop): cache the prices" -m "Work: SHOP-1"`)
	same()
	sh(filepath.Join(root, "theirs"), `echo c > c.txt; git add .; git commit -qm "feat: theirs"; git push -q origin HEAD:main`)
	// The landing takes a colleague's commit in with it, and its worktree is gone when the call ends.
	ended("t2", `cd fix; git fetch -q; git merge -q -m "chore: take main in" origin/main; git push -q origin HEAD:main; cd ../prices; git worktree remove ../fix`)
	landed := "t2 | git.example.com/shop/prices | main | fix(shop): cache the prices / Work: SHOP-1 [a price.txt] | chore: take main in []"
	same(landed)
	// It is told no second time, and a branch the forge had not seen is told with what is new on it.
	ended("t3", `cd prices; git checkout -q -b more origin/main; echo d > d.txt; git add .; git commit -qm "feat: more"; git push -q origin more`)
	same(landed, "t3 | git.example.com/shop/prices | more | feat: more [d.txt]")
}
