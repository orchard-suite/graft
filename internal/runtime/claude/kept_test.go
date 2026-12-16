package claude

import (
	"bufio"
	"context"
	"io"
	"strings"
	"testing"
)

// A keyed runner outlives its caller: the next caller with its key finds
// the same runner, with no second hello, and its commands reach it.
func TestAKeyedRunnerGoesOnWhenItsCallerGoes(t *testing.T) {
	e := NewEngine(t.TempDir())
	s := RunnerStart{Person: "ana@example.com", Dir: t.TempDir(), Token: "secret", Key: "conv-1"}
	attach := func() (*io.PipeWriter, *bufio.Scanner, chan error) {
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		ended := make(chan error, 1)
		go func() {
			err := e.Runner(context.Background(), s, inR, outW)
			_ = outW.Close()
			ended <- err
		}()
		return inW, bufio.NewScanner(outR), ended
	}
	in, out, ended := attach()
	if !out.Scan() || !strings.Contains(out.Text(), `"hello"`) {
		t.Fatalf("the runner did not start: %q", out.Text())
	}
	_ = in.Close()
	if err := <-ended; err != nil {
		t.Fatalf("a caller that went: %v", err)
	}
	in, out, ended = attach()
	if _, err := io.WriteString(in, "not a frame\n"); err != nil {
		t.Fatal(err)
	}
	if !out.Scan() || strings.Contains(out.Text(), `"hello"`) || !strings.Contains(out.Text(), `"ok":false`) {
		t.Fatalf("the second caller did not reach the same runner: %q", out.Text())
	}
	_ = in.Close()
	<-ended
	e.kept.mu.Lock()
	defer e.kept.mu.Unlock()
	if e.kept.kept["conv-1"] == nil {
		t.Fatal("the runner ended with its callers")
	}
}

// A start that only attaches starts nothing: the runner it would join is
// gone, and the caller is told.
func TestAnAttachToNoRunnerStartsNone(t *testing.T) {
	e := NewEngine(t.TempDir())
	s := RunnerStart{Person: "ana@example.com", Dir: t.TempDir(), Key: "conv-2", Attach: true}
	if err := e.Runner(context.Background(), s, strings.NewReader(""), io.Discard); err != ErrNoKept {
		t.Fatalf("an attach to no runner: %v", err)
	}
	if e.kept.kept["conv-2"] != nil {
		t.Fatal("an attach started a runner")
	}
}

// What a kept runner says with no caller is held, and the next caller
// takes it first, in order.
func TestAKeptRunnerHoldsWhatItSaysForTheNextCaller(t *testing.T) {
	k := &kept{done: make(chan struct{})}
	var first strings.Builder
	c := k.attach(&first)
	_, _ = k.Write([]byte("one\n"))
	k.detach(c)
	_, _ = k.Write([]byte("two\n"))
	_, _ = k.Write([]byte("three\n"))
	var next strings.Builder
	k.attach(&next)
	_, _ = k.Write([]byte("four\n"))
	if first.String() != "one\n" || next.String() != "two\nthree\nfour\n" {
		t.Fatalf("first %q, next %q", first.String(), next.String())
	}
	// A caller that went before a newer one came lets go of nothing.
	k.detach(c)
	_, _ = k.Write([]byte("five\n"))
	if !strings.HasSuffix(next.String(), "five\n") {
		t.Fatalf("an old caller's going let go of the new one: %q", next.String())
	}
}
