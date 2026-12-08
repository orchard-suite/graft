package desk

import (
	"context"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strings"

	"github.com/orchard-suite/graft/internal/shell"
	"github.com/orchard-suite/graft/internal/store"
)

// A run carries the files its agent leaves (GRF-6008). They sit in the
// report folder beside the clone, never inside it, so no commit takes one.
// Graft opens none of them and makes none: whether a run leaves a file, and
// what it holds, is its template's own.

const (
	// OutDir is the folder, in the report folder, whose files the run
	// carries to its item.
	OutDir = "out"
	// PageFile names, in the report folder, the one file in OutDir that is
	// the run's summary page.
	PageFile = "page"
	// MaxOut bounds the files one run carries, so a run's end with its
	// screenshots stays within what the hub takes.
	MaxOut = 7
)

// outDir is the request's out folder in its box.
func (d *Desk) outDir(r *store.Request) string { return filepath.Join(d.reportDir(r), OutDir) }

// takeOut carries each file the run's agent left in out/ to the item, with
// the checks a work run's files get, and names the one that is its summary
// page. A file left off is named on the run with why, and a run with no
// item carries none. It runs once the agent has stopped and before the
// sandbox shuts.
func (d *Desk) takeOut(ctx context.Context, r *store.Request, log io.Writer) {
	lv := d.running(r.ID)
	if lv == nil {
		return
	}
	ws := d.box(r).WS
	res, err := ws.Run(ctx, io.Discard, shell.Cmd{Dir: d.reportDir(r), Args: []string{"find", OutDir, "-mindepth", "1", "-maxdepth", "1", "-type", "f"}})
	if err != nil {
		return
	}
	var names []string
	for _, l := range strings.Split(strings.TrimSpace(res.Output), "\n") {
		if n := path.Base(strings.TrimSpace(l)); l != "" && n != "." {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return
	}
	if d.fenced(r) {
		// A fenced job's files may hold what its person keeps restricted (GRF-5014).
		fmt.Fprintf(log, "carried none of %d files from out/: a fenced job's files stay in its sandbox\n", len(names))
		lv.change(func(run *store.Run) {
			run.Left = append(run.Left, "out/: a fenced job's files stay in its sandbox; its report goes in its person's own space")
		})
		return
	}
	if r.Ticket == nil || r.Ticket.Item == "" {
		fmt.Fprintf(log, "carried none of %d files from out/: a job's run has no item to put them on\n", len(names))
		lv.change(func(run *store.Run) {
			run.Left = append(run.Left, "out/: a job's run has no item, so its files stay in its sandbox; a job puts a file on an item through its hub tool")
		})
		return
	}
	page := ""
	w := &capWriter{max: 256}
	if err := ws.Get(ctx, filepath.Join(d.reportDir(r), PageFile), w); err == nil && !w.over {
		page = strings.TrimSpace(w.buf.String())
	}
	n := 0
	lv.mu.Lock()
	n = lv.run.N
	lv.mu.Unlock()
	var files []store.WorkFile
	var left []string
	for _, name := range names {
		if len(files) == MaxOut {
			left = append(left, fmt.Sprintf("out/%s: a run carries at most %d files", name, MaxOut))
			continue
		}
		data, url, why := d.carry(ctx, r, d.outDir(r), name, fmt.Sprintf("%s-run%d-%s", r.ID, n, name), log)
		if why != "" {
			left = append(left, "out/"+why)
			continue
		}
		files = append(files, store.WorkFile{Name: name, URL: url, Size: len(data)})
	}
	carried := false
	for _, f := range files {
		carried = carried || f.Name == page
	}
	if page != "" && !carried {
		left = append(left, fmt.Sprintf("the summary page %s was not carried, so the run names none", page))
		page = ""
	}
	fmt.Fprintf(log, "carried %d of %d files from out/\n", len(files), len(names))
	lv.change(func(run *store.Run) {
		run.Files, run.Page = files, page
		run.Left = append(run.Left, left...)
	})
}
