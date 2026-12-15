package desk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/shell"
	"github.com/orchard-suite/graft/internal/store"
)

// A run starts from a warm build of its repository's main (GRF-1006). A
// repository names its warm command and the paths it leaves in its
// repository file. After each release, the leader builds main in a sandbox
// of its own, the only one that may write the warm volume, and keeps those
// paths as one archive per commit and toolchain. Each run's clone unpacks
// the newest archive at or before its base, so its build tools rebuild only
// what changed since.
//
// Build tools judge a file by its time. Every tracked file is set to one
// old time before a warm build and again after a run unpacks one, so what
// the build left is always newer than its sources; the files that changed
// since the archive's commit are then touched, so they alone are rebuilt.

// warmTime is the time every tracked file is given, in touch's POSIX
// form: older than any build.
const warmTime = "200001010000"

// toolchainScript names the toolchain a sandbox builds with: the compilers
// and runtimes a warm build's outputs depend on.
const toolchainScript = `{ uname -m; rustc -V; cargo -V; go version; node -v; bun -v; dotnet --version; } 2>/dev/null | cksum | cut -d' ' -f1`

// datesScript gives every tracked file of the clone the warm time, then
// touches the files that changed since the warm build's commit.
const datesScript = `set -e
cd "$1"
git ls-files -z | xargs -0 -r touch -c -h -t ` + warmTime + `
git diff --name-only -z "$2" HEAD -- | xargs -0 -r touch -c -h
git update-index -q --refresh >/dev/null 2>&1 || true`

// unpackScript unpacks an archive into the clone.
const unpackScript = `set -e
test -f "$2"
tar -C "$1" --zstd -xf "$2"`

// packScript keeps the paths named, those that exist, as one archive, and
// prints its size.
const packScript = `set -e
dir=$1; dest=$2; shift 2
cd "$dir"
n=$#
while [ "$n" -gt 0 ]; do
  if [ -e "$1" ]; then set -- "$@" "$1"; fi
  shift; n=$((n-1))
done
if [ $# -eq 0 ]; then echo "the warm build left none of the paths it keeps" >&2; exit 1; fi
mkdir -p "$(dirname "$dest")"
tar --zstd -cf "$dest.part" -- "$@"
mv -f "$dest.part" "$dest"
wc -c < "$dest"`

// Warm builds and starts, by how they went, with no repository or run in
// any label.
var (
	warmStarts, _ = meter.Int64Counter("graft.warm.starts",
		metric.WithDescription("Run clones seeded, by whether they started from a warm build: warm, cold, or failed."))
	warmBuilds, _ = meter.Int64Counter("graft.warm.builds",
		metric.WithDescription("Warm builds of a repository's main, by outcome: kept or failed."))
	warmSeconds, _ = meter.Float64Histogram("graft.warm.unpack",
		metric.WithDescription("Seconds a run's clone took to unpack its warm build and date its files."),
		metric.WithUnit("s"))
)

// notSlug is what a sandbox's request name may not hold.
var notSlug = regexp.MustCompile(`[^a-z0-9-]+`)

// warmRequest is the stand-in request a repository's warm build runs as:
// its own sandbox, clone, and runner's clone, held by no person.
func (d *Desk) warmRequest(repo *program.Repository) *store.Request {
	return &store.Request{ID: "warm-" + strings.Trim(notSlug.ReplaceAllString(strings.ToLower(repo.Path), "-"), "-"), Repo: repo.Path, Person: d.prog.Committer.Email}
}

func isWarm(r *store.Request) bool { return strings.HasPrefix(r.ID, "warm-") }

// warmArchive is where a warm build's archive sits on the warm volume.
func (d *Desk) warmArchive(r *store.Request, commit, toolchain string) string {
	return path.Join(d.cfg.WarmDir, strings.TrimPrefix(r.ID, "warm-"), commit+"-"+toolchain+".tar.zst")
}

// warmFile is the repository's warm build, or nil where it names none or
// this Graft makes none.
func (d *Desk) warmFile(ctx context.Context, repo *program.Repository) *program.Warm {
	if d.cfg.WarmDir == "" || repo == nil {
		return nil
	}
	return d.repoFile(ctx, repo).Warm
}

// toolchain names what a warm build's outputs depend on in the request's
// open sandbox: its compilers and runtimes, and the path its clone sits
// at, which build tools write into what they build. A build made at
// another path is never started from.
func (d *Desk) toolchain(ctx context.Context, r *store.Request) (string, error) {
	res, err := d.box(r).WS.Run(ctx, io.Discard, shell.Cmd{Dir: d.cfg.WorkDir, Args: []string{"sh", "-c", toolchainScript}})
	tc := strings.TrimSpace(res.Output)
	if err == nil && tc == "" {
		err = fmt.Errorf("the sandbox named no toolchain: %q", tc)
	}
	return d.atPlace(tc), err
}

// atPlace names a toolchain's compilers at the path every run's clone
// sits at: one path where a sandbox holds one request, and the pattern of
// them in the shared sandbox, which gives each request its own.
func (d *Desk) atPlace(compilers string) string {
	sum := sha256.Sum256([]byte(d.dir(&store.Request{ID: "*"})))
	return compilers + "-" + hex.EncodeToString(sum[:4])
}

// compilersOf is a kept build's toolchain without the path it was made at.
func compilersOf(toolchain string) string {
	compilers, _, _ := strings.Cut(toolchain, "-")
	return compilers
}

// startWarm unpacks into the request's fresh clone the newest warm build at
// or before its base, built with the sandbox's toolchain. It never fails
// the seed: a run with no warm build builds from nothing, as it would have,
// and asks for one.
func (d *Desk) startWarm(ctx context.Context, r *store.Request, log io.Writer) {
	repo := d.prog.Repository(r.Repo)
	if d.warmFile(ctx, repo) == nil {
		return
	}
	began := d.now()
	outcome := "failed"
	defer func() { warmStarts.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome))) }()
	w, err := d.newestWarm(ctx, r)
	switch {
	case err != nil:
		d.log.Warn("warm build not read", "request", r.ID, "repo", r.Repo, "error", err)
		return
	case w == nil:
		outcome = "cold"
		fmt.Fprintf(log, "No warm build of %s's main yet: this run builds from nothing.\n", r.Repo)
		if !isWarm(r) {
			d.warmAside(ctx, repo)
		}
		return
	}
	dir := d.dir(r)
	if _, err := d.box(r).WS.Run(ctx, io.Discard, shell.Cmd{Dir: d.cfg.WorkDir, Args: []string{"sh", "-c", unpackScript, "unpack", dir, w.Archive}}); err != nil {
		// A sandbox with no warm volume, or an archive gone, builds cold;
		// only the warm sandbox, which sees the volume, deletes a record.
		d.log.Warn("warm build not unpacked", "request", r.ID, "archive", w.Archive, "error", err)
		fmt.Fprintf(log, "The warm build of main at %s could not be unpacked: this run builds from nothing.\n", shortSHA(w.Commit))
		return
	}
	if _, err := d.box(r).WS.Run(ctx, io.Discard, shell.Cmd{Dir: d.cfg.WorkDir, Args: []string{"sh", "-c", datesScript, "dates", dir, w.Commit}}); err != nil {
		d.log.Warn("warm build's files not dated", "request", r.ID, "error", err)
		fmt.Fprintf(log, "The warm build of main at %s was unpacked, but its files could not be dated: make may rebuild more than it needs.\n", shortSHA(w.Commit))
		return
	}
	outcome = "warm"
	took := d.now().Sub(began)
	warmSeconds.Record(ctx, took.Seconds())
	fmt.Fprintf(log, "Started from the warm build of main at %s (%d MB) in %s.\n", shortSHA(w.Commit), w.Bytes>>20, took.Round(time.Second))
	d.log.Info("run started warm", "request", r.ID, "commit", shortSHA(w.Commit), "seconds", took.Seconds())
}

// newestWarm is the newest warm build at or before the base of the
// request's clone, built with its sandbox's toolchain, or nil.
func (d *Desk) newestWarm(ctx context.Context, r *store.Request) (*store.WarmBuild, error) {
	tc, err := d.toolchain(ctx, r)
	if err != nil {
		return nil, err
	}
	builds, err := d.store.WarmBuilds(ctx, r.Repo, tc)
	if err != nil || len(builds) == 0 {
		return nil, err
	}
	by := make(map[string]*store.WarmBuild, len(builds))
	for i := range builds {
		by[builds[i].Commit] = &builds[i]
	}
	res, err := d.git(ctx, d.repoDir(r), io.Discard, "rev-list", "--first-parent", "--max-count=2000", "main")
	if err != nil {
		return nil, err
	}
	for _, sha := range strings.Fields(res.Output) {
		if w := by[sha]; w != nil {
			return w, nil
		}
	}
	return nil, nil
}

// WarmAll gives every repository that names a warm build one of its main's
// newest release, beside the main loop.
func (d *Desk) WarmAll(ctx context.Context) {
	for i := range d.prog.Repositories {
		repo := &d.prog.Repositories[i]
		if d.warmFile(ctx, repo) != nil {
			d.warmAside(ctx, repo)
		}
	}
}

// warmAside builds the repository warm beside the main loop. One warm
// build per repository runs at a time; one asked while it runs is
// dropped, and the next pass asks again.
func (d *Desk) warmAside(ctx context.Context, repo *program.Repository) {
	d.mu.Lock()
	if d.warming[repo.Path] {
		d.mu.Unlock()
		return
	}
	d.warming[repo.Path] = true
	d.mu.Unlock()
	d.workers.Add(1)
	go func() {
		defer d.workers.Done()
		defer func() {
			d.mu.Lock()
			delete(d.warming, repo.Path)
			d.mu.Unlock()
		}()
		if err := d.Warm(ctx, repo); err != nil && ctx.Err() == nil {
			d.log.Warn("warm build failed", "repo", repo.Path, "error", err)
		}
	}()
}

// warmTarget is the commit a repository's warm build is of: its main's
// newest release, or main where it has none.
func (d *Desk) warmTarget(ctx context.Context, r *store.Request) (string, error) {
	dir := d.repoDir(r)
	target := "refs/remotes/origin/main"
	if res, err := d.git(ctx, dir, io.Discard, "describe", "--tags", "--abbrev=0", target); err == nil {
		target = "refs/tags/" + strings.TrimSpace(res.Output)
	}
	res, err := d.git(ctx, dir, io.Discard, "rev-parse", target+"^{commit}")
	return strings.TrimSpace(res.Output), err
}

// Warm builds the repository's main at its newest release, where no warm
// build of that commit and toolchain is kept, and keeps the newest few.
func (d *Desk) Warm(ctx context.Context, repo *program.Repository) error {
	warm := d.warmFile(ctx, repo)
	if warm == nil {
		return nil
	}
	r := d.warmRequest(repo)
	log := &tailWriter{max: 32 << 10}
	if err := d.ensureRepo(ctx, r, log); err != nil {
		return err
	}
	commit, err := d.warmTarget(ctx, r)
	if err != nil {
		return err
	}
	kept, err := d.store.WarmBuilds(ctx, repo.Path, "")
	if err != nil {
		return err
	}
	// The compilers are the sandbox's: before one is open, the newest kept
	// build's, at the path runs sit at now, say whether this commit is
	// built already.
	if len(kept) > 0 && hasWarm(kept, commit, d.atPlace(compilersOf(kept[0].Toolchain))) {
		return nil
	}
	if _, err := d.git(ctx, d.repoDir(r), log, "checkout", "--quiet", "-B", "main", commit); err != nil {
		return err
	}
	box, err := d.newBox(ctx, BoxFor{Request: r.ID, Stage: "warm", Key: r.ID, Home: d.home(r), For: r.Person, Entity: repo.Entity, Warm: true})
	if errors.Is(err, ErrNoWarm) {
		return err
	}
	if err != nil {
		warmBuilds.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", "failed")))
		return fmt.Errorf("the warm build's sandbox: %w", err)
	}
	d.mu.Lock()
	d.open[r.ID] = box
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		delete(d.open, r.ID)
		d.mu.Unlock()
		box.Close(context.WithoutCancel(ctx))
	}()
	err = d.warmIn(ctx, r, warm, commit, kept, log)
	outcome := "kept"
	if err != nil {
		outcome = "failed"
	}
	warmBuilds.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome)))
	if err != nil {
		return fmt.Errorf("%w\n%s", err, log.String())
	}
	return nil
}

// warmIn builds main warm in the open sandbox and keeps the archive: from
// the newest warm build before it, so only what changed since is built.
func (d *Desk) warmIn(ctx context.Context, r *store.Request, warm *program.Warm, commit string, kept []store.WarmBuild, log io.Writer) error {
	began := d.now()
	tc, err := d.toolchain(ctx, r)
	if err != nil {
		return err
	}
	if hasWarm(kept, commit, tc) {
		return nil
	}
	// The clone starts from the newest warm build before it, as a run's
	// does; with none, its files are dated as cloned, older than all the
	// build makes.
	if err := d.seed(ctx, r, log); err != nil {
		return err
	}
	build, cancel := context.WithTimeout(ctx, d.cfg.WarmLimit)
	defer cancel()
	if _, err := d.box(r).WS.Run(build, log, shell.Cmd{Dir: d.dir(r), Args: warm.Run}); err != nil {
		return fmt.Errorf("the warm command: %w", err)
	}
	archive := d.warmArchive(r, commit, tc)
	res, err := d.box(r).WS.Run(ctx, log, shell.Cmd{Dir: d.cfg.WorkDir, Args: append([]string{"sh", "-c", packScript, "pack", d.dir(r), archive}, warm.Keep...)})
	if err != nil {
		return fmt.Errorf("the warm archive: %w", err)
	}
	lines := strings.Fields(res.Output)
	size, _ := strconv.ParseInt(lines[len(lines)-1], 10, 64)
	w := store.WarmBuild{Repo: r.Repo, Commit: commit, Toolchain: tc, Archive: archive, Bytes: size, Seconds: d.now().Sub(began).Seconds(), MadeAt: d.now().UTC()}
	if err := d.store.KeepWarm(ctx, w); err != nil {
		return err
	}
	d.log.Info("warm build kept", "repo", r.Repo, "commit", shortSHA(commit), "bytes", size, "seconds", w.Seconds)
	d.pruneWarm(ctx, r)
	return nil
}

// pruneWarm deletes the repository's warm builds past the newest few, from
// the warm sandbox, the one that may.
func (d *Desk) pruneWarm(ctx context.Context, r *store.Request) {
	all, err := d.store.WarmBuilds(ctx, r.Repo, "")
	if err != nil {
		d.log.Warn("warm builds not read to prune", "repo", r.Repo, "error", err)
		return
	}
	for _, w := range all[min(len(all), d.cfg.WarmKeep):] {
		if _, err := d.box(r).WS.Run(ctx, io.Discard, shell.Cmd{Dir: d.cfg.WorkDir, Args: []string{"rm", "-f", w.Archive}}); err != nil {
			d.log.Warn("old warm build not deleted", "archive", w.Archive, "error", err)
			continue
		}
		if err := d.store.DropWarm(ctx, w); err != nil {
			d.log.Warn("old warm build not forgotten", "archive", w.Archive, "error", err)
		}
	}
}

func hasWarm(kept []store.WarmBuild, commit, toolchain string) bool {
	for _, w := range kept {
		if w.Commit == commit && w.Toolchain == toolchain {
			return true
		}
	}
	return false
}

// tailWriter keeps the last max bytes written to it.
type tailWriter struct {
	max int
	b   []byte
}

func (t *tailWriter) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if over := len(t.b) - t.max; over > 0 {
		t.b = append(t.b[:0], t.b[over:]...)
	}
	return len(p), nil
}

func (t *tailWriter) String() string { return string(t.b) }
