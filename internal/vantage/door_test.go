package vantage

import "testing"

func TestAServedCallIsLentTheAgentsTokenForItsInstallsRun(t *testing.T) {
	l := NewAgent("https://hub.example.com/", "agent-token").Lend("ins_1", "run_9")
	if l.Base != "https://hub.example.com" || l.Header.Get("Authorization") != "Bearer agent-token" || l.Header.Get(InstallHeader) != "ins_1" ||
		l.Header.Get(RunHeader) != "run_9" || l.Header.Get(RunKindHeader) != "routine:ins_1" {
		t.Fatalf("lent %+v", l)
	}
}
