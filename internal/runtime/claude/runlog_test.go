package claude

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/runtime"
)

// lockedBuilder is a strings.Builder two goroutines may share.
type lockedBuilder struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuilder) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuilder) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// A keyed run goes on when its caller goes, and a caller that attaches
// from the byte it had reached reads only what came after, to the run's
// report (GRF-1005).
func TestAKeyedRunOutlivesItsCallerAndAttachReadsOnlyWhatIsNew(t *testing.T) {
	e, file := engine(t)
	socket := filepath.Join(os.TempDir(), fmt.Sprintf("graft-engine-runlog-%d.sock", os.Getpid()))
	t.Cleanup(func() { os.Remove(socket) })
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	serve, stopServe := context.WithCancel(context.Background())
	defer stopServe()
	go func() { _ = Serve(serve, l, e) }()
	c := &Client{Socket: socket}

	caller, leave := context.WithCancel(context.Background())
	first := &lockedBuilder{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = c.Run(caller, runtime.Session{Dir: t.TempDir(), Key: "graft-r1-build", Model: "claude-sonnet-5-5", Timeout: time.Minute, Prompt: "SLOW"}, first)
	}()
	// The caller goes while the agent works on its slow turn.
	for !strings.Contains(readSoft(file), "read: SLOW") {
		time.Sleep(10 * time.Millisecond)
	}
	leave()
	<-done
	read := int64(len(first.String()))
	if strings.Contains(first.String(), "Reading: SLOW") {
		t.Fatalf("the caller read the slow turn's words before it went: %s", first.String())
	}

	var rest strings.Builder
	use, err := c.Run(context.Background(), runtime.Session{Key: "graft-r1-build", Attach: true, From: read}, &rest)
	if err != nil || use.Turns != 2 || use.CostUSD != 0.25 {
		t.Fatalf("attached: %+v %v\n%s", use, err, rest.String())
	}
	whole := first.String() + rest.String()
	if strings.Count(whole, "Reading: SLOW") != 1 || strings.Count(whole, "\nRun: {") != 1 {
		t.Fatalf("the run read whole, each line once:\n%s", whole)
	}
	if strings.Contains(rest.String(), first.String()) && read > 0 {
		t.Fatalf("attach read again what the caller had: %s", rest.String())
	}

	// A key that never ran here says so.
	var none strings.Builder
	if _, err := c.Run(context.Background(), runtime.Session{Key: "graft-r9-build", Attach: true}, &none); err == nil || !strings.Contains(none.String(), "no run under this key") {
		t.Fatalf("attach to nothing: %v %s", err, none.String())
	}
}
