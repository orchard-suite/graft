package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"github.com/orchard-suite/graft/internal/runtime"
	"github.com/orchard-suite/graft/internal/shell"
)

// Name is the runtime's name, as Annals records it.
const Name = "claude-code"

// New is the runtime that reaches the engine at socket, the engine
// container's (`graft engine serve`). With no socket, as on a laptop, the
// engine runs here, in this process.
func New(socket string, dir string) runtime.Runtime {
	if socket == "" {
		return &Local{Engine: NewEngine(dir)}
	}
	return &Client{Socket: socket}
}

// Local runs the engine in this process.
type Local struct{ Engine *Engine }

func (l *Local) Name() string { return Name }

func (l *Local) Run(ctx context.Context, s runtime.Session, out io.Writer) (runtime.Usage, error) {
	if s.Attach {
		// The engine in Graft's own process ends with it: no run outlives it.
		return runtime.Usage{}, ErrNoRun
	}
	t := &tail{}
	start := time.Now()
	l.Engine.Run(ctx, requestOf(s), io.MultiWriter(out, t))
	return outcome(t.String(), time.Since(start))
}

func (l *Local) Ask(ctx context.Context, s runtime.Session) (string, runtime.Usage, error) {
	s.Key = ""
	t := &tail{}
	start := time.Now()
	rep := l.Engine.Run(ctx, requestOf(s), t)
	use, err := outcome(t.String(), time.Since(start))
	return rep.Answer, use, err
}

func (l *Local) Tell(_ context.Context, key, words string) error { return l.Engine.Tell(key, words) }

func (l *Local) Extend(_ context.Context, key string, more time.Duration) (time.Time, error) {
	return l.Engine.Extend(key, more)
}

func (l *Local) Load(context.Context) (runtime.Load, error) { return readLoad() }

func (l *Local) Stop(_ context.Context, key string) error {
	l.Engine.Stop(key)
	return nil
}

// Serve answers the engine's socket: a prompt's run, streamed, ending
// with its report; words for a running session; a stop; and its health.
func Serve(ctx context.Context, l net.Listener, e *Engine) error {
	return ServeWith(ctx, l, e, "")
}

// ServeWith is Serve, and a seat's turn; with a token, every call but the
// health's carries it, as an engine reached over the network needs.
func ServeWith(ctx context.Context, l net.Listener, e *Engine, token string) error {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /seat", func(w http.ResponseWriter, r *http.Request) { serveSeat(w, r, e) })
	mux.HandleFunc("POST /runner", func(w http.ResponseWriter, r *http.Request) { serveRunner(w, r, e) })
	mux.HandleFunc("POST /run", func(w http.ResponseWriter, r *http.Request) {
		var req Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if req.Key == "" {
			e.Run(r.Context(), req, flusher{w})
			return
		}
		// A keyed run goes on when its caller goes (GRF-1005).
		_ = e.startAndFollow(r.Context(), req, flusher{w})
	})
	mux.HandleFunc("POST /attach", func(w http.ResponseWriter, r *http.Request) {
		var a Attach
		if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_ = e.attach(r.Context(), a.Key, a.From, flusher{w})
	})
	mux.HandleFunc("POST /tell", func(w http.ResponseWriter, r *http.Request) {
		var t struct{ Key, Words string }
		if err := json.NewDecoder(r.Body).Decode(&t); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := e.Tell(t.Key, t.Words); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
	mux.HandleFunc("POST /stop", func(w http.ResponseWriter, r *http.Request) {
		var t struct{ Key string }
		if err := json.NewDecoder(r.Body).Decode(&t); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		e.Stop(t.Key)
	})
	mux.HandleFunc("POST /extend", func(w http.ResponseWriter, r *http.Request) {
		var t Extend
		if err := json.NewDecoder(r.Body).Decode(&t); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		until, err := e.Extend(t.Key, time.Duration(t.Seconds)*time.Second)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Extended{Until: until.UTC()})
	})
	mux.HandleFunc("GET /load", func(w http.ResponseWriter, _ *http.Request) {
		l, err := readLoad()
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotImplemented)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(l)
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	var h http.Handler = mux
	if token != "" {
		h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/health" && !sameSecret(r.Header.Get("Authorization"), "Bearer "+token) {
				http.Error(w, "this engine takes calls from its runner alone", http.StatusUnauthorized)
				return
			}
			mux.ServeHTTP(w, r)
		})
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// flusher sends each write as it is made.
type flusher struct{ w http.ResponseWriter }

func (f flusher) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if fl, ok := f.w.(http.Flusher); ok {
		fl.Flush()
	}
	return n, err
}

// Client reaches the engine at its socket, or at an address with a token.
type Client struct {
	Socket string
	// Address and Token reach an engine over the network, as a seat's
	// engine is: its own pod, behind a network policy of its own.
	Address string
	Token   string
}

func (c *Client) Name() string { return Name }

func (c *Client) http() *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		if c.Socket == "" {
			return d.DialContext(ctx, "tcp", c.Address)
		}
		return d.DialContext(ctx, "unix", c.Socket)
	}}}
}

// authorize names the runner to an engine reached with a token.
func (c *Client) authorize(req *http.Request) {
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
}

func (c *Client) post(ctx context.Context, route string, body any) (*http.Response, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://engine"+route, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	c.authorize(req)
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, fmt.Errorf("claude code: no engine at %s: %w", c.Socket, err)
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		resp.Body.Close()
		return nil, fmt.Errorf("claude code engine %s: %s: %s", route, resp.Status, strings.TrimSpace(string(msg)))
	}
	return resp, nil
}

// Stream sends a prompt to the engine and copies its run to out, ending
// with the run's report.
func (c *Client) Stream(ctx context.Context, r Request, out io.Writer) error {
	return c.stream(ctx, "/run", r, out)
}

// Attach copies the key's run to out from byte from, ending with the
// run's report.
func (c *Client) Attach(ctx context.Context, a Attach, out io.Writer) error {
	return c.stream(ctx, "/attach", a, out)
}

func (c *Client) stream(ctx context.Context, route string, body any, out io.Writer) error {
	resp, err := c.post(ctx, route, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.Copy(out, resp.Body)
	return err
}

func (c *Client) Run(ctx context.Context, s runtime.Session, out io.Writer) (runtime.Usage, error) {
	t := &tail{}
	start := time.Now()
	send := func() error { return c.Stream(ctx, requestOf(s), io.MultiWriter(out, t)) }
	if s.Attach {
		send = func() error { return c.Attach(ctx, Attach{Key: s.Key, From: s.From}, io.MultiWriter(out, t)) }
	}
	if err := send(); err != nil {
		if use, done := outcome(t.String(), time.Since(start)); use.Reported() {
			return use, done
		}
		return runtime.Usage{Duration: time.Since(start)}, err
	}
	return outcome(t.String(), time.Since(start))
}

func (c *Client) Ask(ctx context.Context, s runtime.Session) (string, runtime.Usage, error) {
	s.Key = ""
	t := &tail{}
	start := time.Now()
	if err := c.Stream(ctx, requestOf(s), t); err != nil {
		return "", runtime.Usage{Duration: time.Since(start)}, err
	}
	rep, _ := ReportOf(t.String())
	use, err := outcome(t.String(), time.Since(start))
	return rep.Answer, use, err
}

func (c *Client) Tell(ctx context.Context, key, words string) error {
	resp, err := c.post(ctx, "/tell", map[string]string{"Key": key, "Words": words})
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func (c *Client) Stop(ctx context.Context, key string) error {
	resp, err := c.post(ctx, "/stop", map[string]string{"Key": key})
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// Extend moves the time limit of the key's running prompt by more.
func (c *Client) Extend(ctx context.Context, key string, more time.Duration) (time.Time, error) {
	resp, err := c.post(ctx, "/extend", Extend{Key: key, Seconds: int64(more / time.Second)})
	if err != nil {
		return time.Time{}, err
	}
	defer resp.Body.Close()
	var x Extended
	if err := json.NewDecoder(resp.Body).Decode(&x); err != nil {
		return time.Time{}, fmt.Errorf("engine extend: %w", err)
	}
	return x.Until, nil
}

// Load reads the engine's container's CPU and memory.
func (c *Client) Load(ctx context.Context) (runtime.Load, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://engine/load", nil)
	if err != nil {
		return runtime.Load{}, err
	}
	c.authorize(req)
	resp, err := c.http().Do(req)
	if err != nil {
		return runtime.Load{}, fmt.Errorf("claude code: no engine at %s: %w", c.Socket, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return runtime.Load{}, ErrNoLoad
	}
	var l runtime.Load
	if err := json.NewDecoder(resp.Body).Decode(&l); err != nil {
		return runtime.Load{}, fmt.Errorf("engine load: %w", err)
	}
	return l, nil
}

// Health says whether the engine answers at its socket.
func (c *Client) Health(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://engine/health", nil)
	if err != nil {
		return err
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("engine health: %s", resp.Status)
	}
	return nil
}

// Commands is somewhere else that runs commands and holds files: a
// sandbox's workspace.
type Commands interface {
	Run(ctx context.Context, log io.Writer, cmd shell.Cmd) (shell.Result, error)
	Put(ctx context.Context, path string, r io.Reader) error
	Remove(ctx context.Context, path string) error
}

// Remote reaches the engine through a sandbox's workspace, which runs
// `graft engine` beside it. A prompt crosses as a file.
type Remote struct {
	In Commands
	// Scratch is a directory in the sandbox where prompt files go.
	Scratch string
	n       atomic.Int64
}

func (c *Remote) Name() string { return Name }

// engine runs `graft engine <args>` in the sandbox, fed a file of body.
func (c *Remote) engine(ctx context.Context, out io.Writer, dir string, body any, args ...string) (shell.Result, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return shell.Result{}, err
	}
	file := path.Join(c.Scratch, fmt.Sprintf(".engine-%d", c.n.Add(1)))
	if err := c.In.Put(ctx, file, bytes.NewReader(b)); err != nil {
		return shell.Result{}, err
	}
	defer c.In.Remove(context.WithoutCancel(ctx), file)
	// $0 is the file; the rest is the command, fed the file.
	argv := append([]string{"sh", "-c", `exec "$@" < "$0"`, file, "graft", "engine"}, args...)
	return c.In.Run(ctx, out, shell.Cmd{Dir: dir, Args: argv})
}

func (c *Remote) Run(ctx context.Context, s runtime.Session, out io.Writer) (runtime.Usage, error) {
	start := time.Now()
	var body any = requestOf(s)
	verb := "run"
	if s.Attach {
		body, verb = Attach{Key: s.Key, From: s.From}, "attach"
	}
	res, err := c.engine(ctx, out, s.Dir, body, verb)
	use, ended := outcome(shell.Tail(res.Output, tailMax), time.Since(start))
	if _, ok := ReportOf(res.Output); !ok && err != nil {
		return use, err
	}
	return use, ended
}

func (c *Remote) Ask(ctx context.Context, s runtime.Session) (string, runtime.Usage, error) {
	s.Key = ""
	var b strings.Builder
	start := time.Now()
	res, err := c.engine(ctx, &b, s.Dir, requestOf(s), "run")
	rep, ok := ReportOf(res.Output)
	use, ended := outcome(shell.Tail(res.Output, tailMax), time.Since(start))
	if !ok && err != nil {
		return "", use, err
	}
	return rep.Answer, use, ended
}

func (c *Remote) Tell(ctx context.Context, key, words string) error {
	if _, err := c.engine(ctx, io.Discard, c.Scratch, map[string]string{"Key": key, "Words": words}, "tell"); err != nil {
		return fmt.Errorf("claude code tell: %w", err)
	}
	return nil
}

func (c *Remote) Extend(ctx context.Context, key string, more time.Duration) (time.Time, error) {
	var out strings.Builder
	if _, err := c.engine(ctx, &out, c.Scratch, Extend{Key: key, Seconds: int64(more / time.Second)}, "extend"); err != nil {
		return time.Time{}, fmt.Errorf("claude code extend: %w", err)
	}
	var x Extended
	if err := json.Unmarshal([]byte(lastLine(strings.TrimSpace(out.String()))), &x); err != nil {
		return time.Time{}, fmt.Errorf("claude code extend: %w", err)
	}
	return x.Until, nil
}

func (c *Remote) Load(ctx context.Context) (runtime.Load, error) {
	var out strings.Builder
	if _, err := c.engine(ctx, &out, c.Scratch, struct{}{}, "load"); err != nil {
		return runtime.Load{}, fmt.Errorf("claude code load: %w", err)
	}
	var l runtime.Load
	if err := json.Unmarshal([]byte(lastLine(strings.TrimSpace(out.String()))), &l); err != nil {
		return runtime.Load{}, fmt.Errorf("claude code load: %w", err)
	}
	return l, nil
}

func (c *Remote) Stop(ctx context.Context, key string) error {
	if _, err := c.engine(ctx, io.Discard, c.Scratch, map[string]string{"Key": key}, "stop"); err != nil {
		return fmt.Errorf("claude code stop: %w", err)
	}
	return nil
}

// Pipes is a sandbox's workspace that runs a command with its input and
// output crossing while it runs.
type Pipes interface {
	Pipe(ctx context.Context, cmd shell.Cmd, in io.Reader, out io.Writer) (int, error)
}

// RefusedExit is the exit `graft engine seat` ends with when the engine
// refused the launch: the last line of its stderr says why.
const RefusedExit = 3

// Seat runs a seat's turn on the sandbox's own engine, through `graft
// engine seat` (ORC-0077): the launch is the first line of its input, the
// rest the process's stdin, and its stdout comes back as it goes.
func (c *Remote) Seat(ctx context.Context, l Launch, in io.Reader, out io.Writer) (int, error) {
	p, ok := c.In.(Pipes)
	if !ok {
		return -1, errors.New("claude code: this sandbox's workspace cannot pipe a seat's turn")
	}
	head, err := json.Marshal(l)
	if err != nil {
		return -1, err
	}
	code, err := p.Pipe(ctx, shell.Cmd{Dir: c.Scratch, Args: []string{"graft", "engine", "seat"}}, io.MultiReader(bytes.NewReader(append(head, '\n')), in), out)
	if code == RefusedExit && err != nil {
		return -1, ErrLaunch(err.Error())
	}
	return code, err
}
