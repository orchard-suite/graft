package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/orchard-suite/graft/internal/config"
	"github.com/orchard-suite/graft/internal/program"
)

// checkReport is what `graft check` found: whether this release starts on
// the estate's files, and each file it would set aside, with why. An
// estate's deploy reads it from the release it would take and from the
// release it runs, and holds the new one when it sets aside a file the
// running one loads (GRF-6009).
type checkReport struct {
	Version string `json:"version"`
	// Stops is why this release would not start at all, or empty.
	Stops string `json:"stops,omitempty"`
	// Aside is every file it would set aside: shelf tools first, then
	// templates.
	Aside []checkAside `json:"aside"`
}

type checkAside struct {
	// Kind is tool or template.
	Kind string `json:"kind"`
	Name string `json:"name"`
	// File is the file's name inside its folder, so two releases' reports
	// of one estate compare file by file.
	File string `json:"file,omitempty"`
	Why  string `json:"why"`
}

// errCheckFound is a check that found a file this release would not run.
var errCheckFound = errors.New("check found files this release would not run")

// checkCommand runs Graft's own loader on an estate's program file, its
// shelf, and its templates, and opens nothing else: no store, no hub
// sign-in, no sandbox. A member's shipped jobs are read only where
// GRAFT_VANTAGE_URL and GRAFT_VANTAGE_TOKEN name a hub.
//
//	graft check [-json] [-templates DIR] [-shelf DIR] <program file>
//
// It exits 0 when every file loads, 1 when a file is set aside or Graft
// would not start, and 2 when it is called wrong.
func checkCommand(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stdout)
	asJSON := fs.Bool("json", false, "write the report as JSON")
	templates := fs.String("templates", "", "read the templates from this folder, not the one the program file names")
	shelf := fs.String("shelf", "", "read the shelf from this folder, not the one the program file names")
	if err := fs.Parse(args); err != nil {
		return usageError{err}
	}
	if fs.NArg() != 1 {
		return usageError{fmt.Errorf("usage: graft check [-json] [-templates DIR] [-shelf DIR] <program file>")}
	}
	at := program.Folders{Templates: absolute(*templates), Shelf: absolute(*shelf)}
	var fetch program.Fetch
	hub := config.Config{VantageURL: os.Getenv("GRAFT_VANTAGE_URL"), VantageToken: os.Getenv("GRAFT_VANTAGE_TOKEN")}
	if hub.VantageURL != "" && hub.VantageToken != "" {
		fetch = hub.FetchShipped
	}
	report := runCheck(fs.Arg(0), fetch, at)
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return err
		}
	} else {
		writeCheck(stdout, report)
	}
	if report.Stops != "" || len(report.Aside) > 0 {
		return errCheckFound
	}
	return nil
}

func runCheck(file string, fetch program.Fetch, at program.Folders) checkReport {
	report := checkReport{Version: version, Aside: []checkAside{}}
	p, err := program.LoadFrom(file, fetch, at)
	if err != nil {
		report.Stops = err.Error()
		return report
	}
	for _, b := range p.ShelfAside {
		report.Aside = append(report.Aside, checkAside{Kind: "tool", Name: b.Name, File: base(b.File), Why: b.Why})
	}
	for _, b := range p.Broken {
		report.Aside = append(report.Aside, checkAside{Kind: "template", Name: b.Name, File: base(b.File), Why: b.Why})
	}
	return report
}

func writeCheck(w io.Writer, r checkReport) {
	switch {
	case r.Stops != "":
		fmt.Fprintf(w, "graft %s would not start: %s\n", r.Version, r.Stops)
	case len(r.Aside) == 0:
		fmt.Fprintf(w, "graft %s loads every file\n", r.Version)
	default:
		fmt.Fprintf(w, "graft %s would set aside %d file(s); move each as it says:\n", r.Version, len(r.Aside))
		for _, a := range r.Aside {
			fmt.Fprintf(w, "  %s %s (%s): %s\n", a.Kind, a.Name, a.File, a.Why)
		}
	}
}

func base(file string) string {
	if file == "" {
		return ""
	}
	return filepath.Base(file)
}

func absolute(dir string) string {
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return dir
}

// usageError is a command called wrong.
type usageError struct{ error }
