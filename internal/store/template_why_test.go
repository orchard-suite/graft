package store

import (
	"strings"
	"testing"
)

func TestAFailedTestSaysEachTasksAnswerAndTheToolsItLentNoneOf(t *testing.T) {
	res := &TemplateTest{Tasks: []TaskTest{
		{Passed: true},
		{Missing: []string{`"measure"`, "5"}, Answer: "I cannot read the guide."},
		{Error: "no answer was written"},
	}, Unlent: []string{"vantage"}}
	want := strings.Join([]string{
		`Task 2 lacked "measure", 5; it answered: "I cannot read the guide."`,
		"Task 3: no answer was written",
		"A test lends no tool, so it had none of vantage: its tasks must ask what the agent would do, never what a tool answers",
	}, "\n")
	if got := strings.Join(res.Why(), "\n"); got != want {
		t.Fatalf("why:\n%s", got)
	}
	res.Passed = true
	if res.Why() != nil {
		t.Fatalf("a passed run says why it failed: %v", res.Why())
	}
	if (&TemplateTest{Unstarted: "no sandbox"}).Why() != nil {
		t.Fatal("a run that never started says why it failed")
	}
}
