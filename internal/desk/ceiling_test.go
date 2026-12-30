package desk

import (
	"context"
	"strings"
	"testing"
)

// The cluster cannot see a kill inside a virtual machine, so what the
// runner says is all the next sandbox's agent has to go on.
func TestTheNextAgentHearsOfAKillOnlyTheRunnerSaw(t *testing.T) {
	fx, _ := conversationFixture(t)
	h := &hosted{id: "conv-a", box: &Box{Run: "box-1"}}
	fx.d.toldCeiling(context.Background(), h, `{"conversation":"conv-a","n":4,"event":{"kind":"session.ended","why":"exited","error":"it broke"}}`)
	if told := fx.d.toldKilled("conv-a"); told != "" {
		t.Fatalf("an agent that broke was told of a kill: %q", told)
	}
	fx.d.toldCeiling(context.Background(), h, `{"conversation":"conv-a","n":4,"event":{"kind":"session.ended","why":"exited","error":"x","ceiling":true}}`)
	if told := fx.d.toldKilled("conv-a"); !strings.Contains(told, "memory ceiling of 1Gi") {
		t.Fatalf("the next agent was told %q", told)
	}
}
