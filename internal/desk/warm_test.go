package desk

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/config"
	"github.com/orchard-suite/graft/internal/store"
)

// warmMakefile builds out/a.built from a.txt, as make judges it: by time.
const warmMakefile = "check:\n\t@true\nwarm: out/a.built\nout/a.built: a.txt\n\tmkdir -p out && cp a.txt out/a.built\n"

// warmed is a desk whose repository names a warm build, released as tag.
func warmed(t *testing.T) (*fixture, context.Context) {
	t.Helper()
	fx := newFixtureOf(t, testProgram)
	fx.d.cfg.WarmDir, fx.d.cfg.WarmKeep, fx.d.cfg.WarmLimit = t.TempDir(), 1, time.Minute
	write(t, fx.seed, "Makefile", warmMakefile)
	write(t, fx.seed, "graft.yaml", "warm: {run: [make, warm], keep: [out, missing]}\n")
	fx.release("v1.3.0", "feat: warm build")
	ctx := context.Background()
	if err := fx.d.SyncTools(ctx, &fx.d.prog.Repositories[0]); err != nil {
		t.Fatal(err)
	}
	return fx, ctx
}

// release commits the seed's changes to main and tags them, or only
// commits them where tag is empty.
func (fx *fixture) release(tag, subject string) {
	fx.t.Helper()
	run(fx.t, fx.seed, "git", "add", "-A")
	run(fx.t, fx.seed, "git", "commit", "-q", "-m", subject)
	run(fx.t, fx.seed, "git", "push", "-q", "origin", "HEAD:main")
	if tag != "" {
		run(fx.t, fx.seed, "git", "tag", tag)
		run(fx.t, fx.seed, "git", "push", "-q", "origin", tag)
	}
}

// seeded opens a box for a run of the request and seeds its clone from
// main, as a stage does, and answers the clone and what the seed said.
func (fx *fixture) seeded(ctx context.Context, id string) (string, string) {
	fx.t.Helper()
	r := &store.Request{ID: id, Repo: "acme/api"}
	box, err := fx.d.boxes.Open(ctx, BoxFor{Request: r.ID, Stage: "build", Key: id, Home: fx.d.home(r)})
	if err != nil {
		fx.t.Fatal(err)
	}
	fx.d.open[r.ID] = box
	if _, err := fx.d.fresh(ctx, r, io.Discard); err != nil {
		fx.t.Fatal(err)
	}
	var log strings.Builder
	if err := fx.d.seed(ctx, r, &log); err != nil {
		fx.t.Fatal(err)
	}
	return fx.d.dir(r), log.String()
}

// upToDate says whether make finds out/a.built up to date in the clone.
func upToDate(t *testing.T, dir string) bool {
	t.Helper()
	cmd := exec.Command("make", "-q", "out/a.built")
	cmd.Dir = dir
	return cmd.Run() == nil
}

func TestARunStartsFromTheWarmBuildOfItsBaseAndRebuildsOnlyWhatChanged(t *testing.T) {
	fx, ctx := warmed(t)
	repo := &fx.d.prog.Repositories[0]
	if dir, said := fx.seeded(ctx, "cold"); !strings.Contains(said, "No warm build") || upToDate(t, dir) {
		t.Fatalf("a run before any warm build: %q", said)
	}
	fx.d.workers.Wait()
	if err := fx.d.Warm(ctx, repo); err != nil {
		t.Fatal(err)
	}
	kept, err := fx.st.WarmBuilds(ctx, "acme/api", "")
	if err != nil || len(kept) != 1 || kept[0].Commit != strings.TrimSpace(run(t, fx.seed, "git", "rev-parse", "v1.3.0")) || kept[0].Bytes == 0 {
		t.Fatalf("kept %+v %v", kept, err)
	}
	if !strings.HasPrefix(kept[0].Archive, fx.d.cfg.WarmDir+"/acme-api/") {
		t.Errorf("archive %s", kept[0].Archive)
	}

	dir, said := fx.seeded(ctx, "warm")
	if !strings.Contains(said, "Started from the warm build of main at "+shortSHA(kept[0].Commit)) {
		t.Fatalf("the seed said %q", said)
	}
	if !upToDate(t, dir) {
		t.Error("the run's clone rebuilds what the warm build built")
	}
	if fi, err := os.Stat(filepath.Join(dir, "a.txt")); err != nil || fi.ModTime().Year() != 2000 {
		t.Errorf("a.txt dated %v %v", fi.ModTime(), err)
	}

	// A commit after the release: the run starts from the release's build,
	// and only the file that changed is newer than it.
	write(t, fx.seed, "a.txt", "two\n")
	fx.release("", "fix: a second line")
	dir, said = fx.seeded(ctx, "after")
	if !strings.Contains(said, "Started from the warm build") || upToDate(t, dir) {
		t.Errorf("a run after a change does not rebuild it: %q", said)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "Makefile")); fi.ModTime().Year() != 2000 {
		t.Errorf("an unchanged file dated %v", fi.ModTime())
	}

	// In a sandbox of its own, a run sits where the warm build sat: build
	// tools keep the checkout's path, and a new one rebuilds from nothing.
	fx.d.cfg.Sandbox = config.SandboxAgent
	if w, run := fx.d.dir(fx.d.warmRequest(repo)), fx.d.dir(&store.Request{ID: "own"}); w != run {
		t.Errorf("the warm build sat at %s and a run at %s", w, run)
	}
	// Runs now sit where no warm build was made: none starts from one made
	// elsewhere, whose built files name that other path, and the release is
	// built warm again where they sit.
	fx.d.cfg.Sandbox = config.SandboxShared
	if _, said := fx.seeded(ctx, "moved"); !strings.Contains(said, "No warm build") {
		t.Fatalf("a run started from a warm build made at another path: %q", said)
	}
	fx.d.workers.Wait()
	if err := fx.d.Warm(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if _, said := fx.seeded(ctx, "moved-again"); !strings.Contains(said, "Started from the warm build") {
		t.Fatalf("the release was not built warm again where runs sit: %q", said)
	}
}

func TestANewReleaseIsBuiltWarmFromTheLastAndTheOldestArchiveGoes(t *testing.T) {
	fx, ctx := warmed(t)
	repo := &fx.d.prog.Repositories[0]
	if err := fx.d.Warm(ctx, repo); err != nil {
		t.Fatal(err)
	}
	first, _ := fx.st.WarmBuilds(ctx, "acme/api", "")
	// The same release again builds nothing.
	if err := fx.d.Warm(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if again, _ := fx.st.WarmBuilds(ctx, "acme/api", ""); len(again) != 1 || !again[0].MadeAt.Equal(first[0].MadeAt) {
		t.Fatalf("the same release built again: %+v", again)
	}
	write(t, fx.seed, "b.txt", "unrelated\n")
	fx.release("v1.4.0", "feat: another file")
	if err := fx.d.Warm(ctx, repo); err != nil {
		t.Fatal(err)
	}
	kept, _ := fx.st.WarmBuilds(ctx, "acme/api", "")
	if len(kept) != 1 || kept[0].Commit == first[0].Commit {
		t.Fatalf("kept %+v", kept)
	}
	if _, err := os.Stat(first[0].Archive); !os.IsNotExist(err) {
		t.Errorf("the oldest archive stays: %v", err)
	}
	if _, err := os.Stat(kept[0].Archive); err != nil {
		t.Errorf("the newest archive: %v", err)
	}
}
