package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const checkProgram = `program: acme
forge: {kind: github, url: https://github.example.com}
committer: {name: Graft, email: graft@example.com}
repositories:
  - path: acme/shop
templates: /etc/graft/agents
shelf: /etc/graft/shelf
`

const checkTool = `id: catalog
description: The catalog, as the person.
authority: person
product: https://catalog.example.com
mcp: true
serve: {url: CATALOG_URL}
levels:
  - name: read
    scopes: [api://catalog/.default]
    paths: [/mcp]
    tools: [search]
`

// checkEstate writes an estate's files where it keeps them, not where
// Graft mounts them, as a deploy reads them from its repository.
func checkEstate(t *testing.T, shelf, agents map[string]string) (program, shelfDir, agentsDir string) {
	t.Helper()
	root := t.TempDir()
	program = filepath.Join(root, "program.yaml")
	shelfDir, agentsDir = filepath.Join(root, "shelf"), filepath.Join(root, "agents")
	write := func(dir string, files map[string]string) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, src := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	write(root, map[string]string{"program.yaml": checkProgram})
	write(shelfDir, shelf)
	write(agentsDir, agents)
	return program, shelfDir, agentsDir
}

func TestCheckPassesAnEstateWhoseFilesAllLoad(t *testing.T) {
	program, shelf, agents := checkEstate(t, map[string]string{"catalog.yaml": checkTool}, nil)
	var out bytes.Buffer
	if err := checkCommand([]string{"-templates", agents, "-shelf", shelf, program}, &out); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	if !strings.Contains(out.String(), "loads every file") {
		t.Fatal(out.String())
	}
}

// A release that no longer reads a file names the file and how to move
// it, so a deploy can hold the release and say what to change.
func TestCheckNamesEachFileThisReleaseWouldSetAside(t *testing.T) {
	old := strings.Replace(checkTool, "levels:\n  - name: read\n    scopes: [api://catalog/.default]\n    paths: [/mcp]\n    tools: [search]\n", "scopes: [api://catalog/.default]\npaths: [/mcp]\nlevels:\n  - name: read\n", 1)
	program, shelf, agents := checkEstate(t, map[string]string{"catalog.yaml": old}, nil)
	var out bytes.Buffer
	err := checkCommand([]string{"-json", "-templates", agents, "-shelf", shelf, program}, &out)
	if !errors.Is(err, errCheckFound) {
		t.Fatalf("want errCheckFound, got %v", err)
	}
	var got checkReport
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Stops != "" || len(got.Aside) != 1 {
		t.Fatalf("%+v", got)
	}
	a := got.Aside[0]
	if a.Kind != "tool" || a.Name != "catalog" || a.File != "catalog.yaml" || !strings.Contains(a.Why, "move it under levels") {
		t.Fatalf("%+v", a)
	}
}

func TestCheckSaysWhenGraftWouldNotStart(t *testing.T) {
	program, shelf, _ := checkEstate(t, nil, nil)
	var out bytes.Buffer
	err := checkCommand([]string{"-json", "-templates", filepath.Join(filepath.Dir(program), "missing"), "-shelf", shelf, program}, &out)
	if !errors.Is(err, errCheckFound) {
		t.Fatalf("want errCheckFound, got %v", err)
	}
	var got checkReport
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Stops, "templates") {
		t.Fatalf("%+v", got)
	}
}

func TestCheckRefusesACallWithNoProgramFile(t *testing.T) {
	var usage usageError
	if err := checkCommand(nil, &bytes.Buffer{}); !errors.As(err, &usage) {
		t.Fatalf("want a usage error, got %v", err)
	}
}
