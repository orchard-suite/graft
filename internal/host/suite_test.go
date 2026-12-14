package host

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The contract's own suite holds the runner (ORC-0077 point 3): the suite
// is the one file in testdata, built from the contract's source (make
// host-suite), and node runs it against the runner as a command, with the
// scripted agent.
func TestTheRunnerPassesTheContractSuite(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("the contract's suite runs on node, and this machine has none on its path")
	}
	dir := t.TempDir()
	runner := filepath.Join(dir, "graft-runner")
	if out, err := exec.Command("go", "build", "-o", runner, "../../cmd/graft-runner").CombinedOutput(); err != nil {
		t.Fatalf("the runner did not build: %v\n%s", err, out)
	}
	cmd := exec.Command(node, "testdata/host-suite.mjs", "--person", ada, "--wait", "30", "--",
		runner, "--person", ada, "--agent", "scripted", "--state", filepath.Join(dir, "state"))
	cmd.Env = append(os.Environ(), "GRAFT_SCRIPTED_LATER=50ms")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the runner fails the contract's suite: %v\n%s", err, out)
	}
	t.Logf("%s", out)
}
