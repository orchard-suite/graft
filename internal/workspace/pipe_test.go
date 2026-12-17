package workspace

import (
	"bufio"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/shell"
)

// A piped command answers each line while its input is still open, as a
// conversation's process does.
func TestPipeCrossesWhileTheCommandRuns(t *testing.T) {
	c, root := newClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	var code int
	go func() {
		var err error
		code, err = c.Pipe(ctx, shell.Cmd{Dir: root, Args: []string{"sh", "-c", `while read l; do echo "got $l"; done; echo bye >&2; exit 4`}}, inR, outW)
		_ = outW.Close()
		done <- err
	}()
	lines := bufio.NewReader(outR)
	for _, word := range []string{"one", "two"} {
		if _, err := io.WriteString(inW, word+"\n"); err != nil {
			t.Fatal(err)
		}
		got, err := lines.ReadString('\n')
		if err != nil || got != "got "+word+"\n" {
			t.Fatalf("the answer to %q came before the input ended: %q, %v", word, got, err)
		}
	}
	_ = inW.Close()
	_, _ = io.Copy(io.Discard, lines)
	err := <-done
	if code != 4 || err == nil || !strings.Contains(err.Error(), "bye") {
		t.Fatalf("the exit code and the last of stderr: %d, %v", code, err)
	}
}

func TestPipeStaysUnderTheRoot(t *testing.T) {
	c, _ := newClient(t)
	if _, err := c.Pipe(context.Background(), shell.Cmd{Dir: "/", Args: []string{"true"}}, strings.NewReader(""), io.Discard); err == nil {
		t.Fatal("a pipe outside the root is refused")
	}
}

// A pipe ends when its context does, though its command has not answered
// yet and its input is still open: a stopping Graft must get its runner
// back.
func TestPipeEndsWithItsContextWhileItsInputWaits(t *testing.T) {
	c, root := newClient(t)
	ctx, cancel := context.WithCancel(context.Background())
	inR, inW := io.Pipe()
	defer inW.Close()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := c.Pipe(ctx, shell.Cmd{Dir: root, Args: []string{"sh", "-c", `cat >/dev/null`}}, inR, outW)
		_ = outW.Close()
		done <- err
	}()
	go func() { _, _ = io.Copy(io.Discard, outR) }()
	if _, err := io.WriteString(inW, "first\n"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a pipe its context ended answers an error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the pipe did not end with its context while its command was quiet")
	}
}
