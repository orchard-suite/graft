package desk

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/shell"
	"github.com/orchard-suite/graft/internal/store"
	"github.com/orchard-suite/graft/internal/vantage"
)

// A fenced job's words reach only its person (GRF-5014, VAN-2026). When
// its run ends, Graft hands the run's summary, left, review, and the text
// files it left in out/ to the hub that fired it, as the run's person with
// the run's headers, the way the run's own tool calls reach the hub. The
// hub keeps them as the run's page in the person's restricted area and
// answers its link; Graft keeps only that link and the counts.

const (
	// handFiles is how many out/ files a report carries, and handFileMax
	// the most of each it reads; the hub holds the same caps.
	handFiles   = 10
	handFileMax = 200_000
)

type handIn struct {
	Summary string     `json:"summary"`
	Left    []string   `json:"left"`
	Review  []string   `json:"review"`
	Files   []handFile `json:"files"`
}

type handFile struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// handReport hands a fenced run's report to the hub. It answers the page's
// link, or why it was not handed in, in Graft's own words, never the
// agent's.
func (d *Desk) handReport(ctx context.Context, r *store.Request, w *store.Work, log io.Writer) (string, string) {
	t := d.prog.Template(r.Template.Name)
	if t == nil || d.cfg.VantageURL == "" {
		return "", "the run's report was not handed to the hub: Graft does not know the hub"
	}
	tool := hubTool(t, d.cfg.VantageURL)
	if tool == nil {
		return "", fmt.Sprintf("the run's report was not handed to the hub: %s names no tool that calls the hub as its person", t.Name)
	}
	pass, err := d.personPass(ctx, r.Person, t, tool)
	if err != nil {
		return "", "the run's report was not handed to the hub: its person's pass was not given (" + firstLine(err.Error()) + ")"
	}
	in := handIn{Summary: w.Summary, Left: nonNil(w.Left), Review: nonNil(w.Review), Files: d.outFiles(ctx, r, log)}
	body, err := json.Marshal(in)
	if err != nil {
		return "", "the run's report was not handed to the hub: " + err.Error()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.cfg.VantageURL+"/api/v1/jobs/runs/"+url.PathEscape(r.Job.Run)+"/report", bytes.NewReader(body))
	if err != nil {
		return "", "the run's report was not handed to the hub: " + err.Error()
	}
	req.Header.Set("Authorization", "Bearer "+pass.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(vantage.RunHeader, r.Job.Run)
	req.Header.Set(vantage.RunKindHeader, "routine:"+r.Job.Install)
	resp, err := d.products.Do(req)
	if err != nil {
		return "", "the run's report was not handed to the hub: it did not answer"
	}
	defer resp.Body.Close()
	var ans struct {
		URL   string `json:"url"`
		Error string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&ans)
	if resp.StatusCode != http.StatusOK || ans.URL == "" {
		return "", fmt.Sprintf("the run's report was not handed to the hub: %d %s", resp.StatusCode, clip(ans.Error, 300))
	}
	fmt.Fprintf(log, "handed the run's report to the hub, with %d files\n", len(in.Files))
	return ans.URL, ""
}

// hubTool is the template's tool that calls the hub as its person.
func hubTool(t *program.Template, hub string) *program.TemplateTool {
	for i := range t.Tools {
		if tool := &t.Tools[i]; tool.Authority == program.AsPerson && strings.HasPrefix(strings.TrimRight(tool.Product, "/")+"/", strings.TrimRight(hub, "/")+"/") {
			return tool
		}
	}
	return nil
}

// outFiles reads the text files the run left in out/, up to the caps. A
// file that is not text, or is past its cap, stays in the sandbox.
func (d *Desk) outFiles(ctx context.Context, r *store.Request, log io.Writer) []handFile {
	ws := d.box(r).WS
	out := filepath.Join(d.dir(r), "out")
	res, err := ws.Run(ctx, io.Discard, shell.Cmd{Dir: d.dir(r), Args: []string{"find", "out", "-mindepth", "1", "-maxdepth", "1", "-type", "f"}})
	if err != nil {
		return []handFile{}
	}
	files := []handFile{}
	skipped := 0
	for _, l := range strings.Split(strings.TrimSpace(res.Output), "\n") {
		name := path.Base(strings.TrimSpace(l))
		if l == "" || name == "." {
			continue
		}
		w := &capWriter{max: handFileMax}
		if len(files) == handFiles || ws.Get(ctx, filepath.Join(out, name), w) != nil || w.over || !utf8.Valid(w.buf.Bytes()) {
			skipped++
			continue
		}
		files = append(files, handFile{Name: name, Text: w.buf.String()})
	}
	if skipped > 0 {
		fmt.Fprintf(log, "%d files from out/ stay in the sandbox: past the caps or not text\n", skipped)
	}
	return files
}

func nonNil(lines []string) []string {
	if lines == nil {
		return []string{}
	}
	return lines
}
