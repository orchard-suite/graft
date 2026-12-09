package storetest

import (
	"bufio"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// holder is the test binary run again as a process that starts a server,
// says which process serves it, and then waits to be killed.
const holder = "STORETEST_HOLDER"

func TestMain(m *testing.M) {
	if os.Getenv(holder) == "" {
		os.Exit(m.Run())
	}
	u, _, err := start()
	if err != nil {
		os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
	os.Stdout.WriteString(u + "\n")
	// It sleeps rather than blocks: a process with every goroutine blocked
	// is ended by the runtime as a deadlock, before the test can kill it.
	time.Sleep(time.Hour)
}

// serving says whether a postgres still serves the socket folder.
func serving(dir string) bool {
	out, _ := exec.Command("pgrep", "-f", "postgres -D "+dir+"/data").Output()
	return strings.TrimSpace(string(out)) != ""
}

// A test process that dies without stopping its server leaves none behind.
func TestAServerEndsWhenTheProcessThatStartedItIsKilled(t *testing.T) {
	if _, err := bindir(); err != nil {
		t.Skip("no Postgres binaries on this machine")
	}
	child := exec.Command(os.Args[0])
	child.Env = append(os.Environ(), holder+"=1")
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		_ = child.Process.Kill()
		t.Fatalf("the holder started no server: %v", err)
	}
	at := strings.Index(line, "host=")
	end := strings.Index(line, "&sslmode")
	if at < 0 || end < at {
		t.Fatalf("the holder said %q", line)
	}
	dir := strings.ReplaceAll(strings.ReplaceAll(line[at+len("host="):end], "%2F", "/"), "%2f", "/")
	t.Cleanup(func() {
		// Whatever this test proves, it leaves no server of its own behind.
		if pids, _ := exec.Command("pgrep", "-f", "postgres -D "+dir+"/data").Output(); len(pids) > 0 {
			for _, f := range strings.Fields(string(pids)) {
				if pid, err := strconv.Atoi(f); err == nil {
					_ = syscall.Kill(pid, syscall.SIGINT)
				}
			}
		}
		os.RemoveAll(dir)
	})
	if !serving(dir) {
		t.Fatalf("no postgres serves %s", dir)
	}
	_ = child.Process.Kill()
	_ = child.Wait()
	for deadline := time.Now().Add(15 * time.Second); serving(dir); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the server outlived the process that started it")
		}
	}
}
