package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
)

// T3Code runs each session as a thread of T3 Code, the agent app its
// person uses on this machine (ORC-0077 point 5). The thread has the
// conversation's title on the hub, behind the mark of its kind, so its
// person finds it among their own, reads it there, and may type into it and
// rename it there. The runner keeps no process
// of its own for a session: T3 Code runs the agent, and the runner holds
// one line to T3 Code's server, signed in with a session it asks the t3
// command for. A session's id is its thread's id.
//
// A thread the runner started closes once it is through (Tidy): it leaves
// its person's list, and T3 Code brings it back with the next message
// sent to it. A run that stopped or failed stays in sight.
//
// Like Claude Code under the runner, a thread asks no permission: on a
// person's own machine the person is the fence.
type T3Code struct {
	// Home is T3 Code's own folder on this machine.
	Home string
	// Binary is the t3 command.
	Binary string
	// Model is the model to ask for when the hub names none; empty takes
	// the one T3 Code starts a new thread with.
	Model string
	// Env is the t3 command's environment; nil is the runner's own.
	Env []string

	mu   sync.Mutex
	line *t3Line
	open map[string]*t3Session
	// following says a loop puts sessions back on a line already.
	following bool
	// project is where a new thread of no repository starts.
	project string
	// list is what T3 Code's list says, as Tidy reads it.
	list t3Watched
}

var errT3Away = errors.New("T3 Code is not running on this machine. Open it, and send again")

type t3Model struct {
	InstanceID string     `json:"instanceId"`
	Model      string     `json:"model"`
	Options    []t3Option `json:"options,omitempty"`
}

// t3Option is one setting of a model, such as its effort. Its value is
// text or a yes or no, kept as T3 Code wrote it.
type t3Option struct {
	ID    string          `json:"id"`
	Value json.RawMessage `json:"value"`
}

// t3SessionLife is how long the session the runner signs in with lasts.
// T3 Code closes a line when its session ends, and the runner opens it
// again with a new one.
const t3SessionLife = "12h"

func (a *T3Code) Name() string { return "t3-code" }

// Can names what a thread of T3 Code can do beyond the contract's verbs:
// a session starts on the model and the effort the hub names and moves to
// others between two turns, one that
// builds in a repository starts in a worktree of its own, a thread and its
// conversation share one title, and a thread reads the words the hub sends
// it in place of its person's own.
func (a *T3Code) Can() []string {
	return []string{"model", "effort", "switch", "worktree", "names", "stack"}
}

// Entitle puts a title on a thread, whether or not a session follows it.
func (a *T3Code) Entitle(thread, title string) error {
	a.mu.Lock()
	l, err := a.dial()
	a.mu.Unlock()
	if err != nil {
		return err
	}
	return l.call("orchestration.dispatchCommand", t3Command("thread.metadata.update", thread, map[string]any{"title": title}), nil)
}

// findT3 is the t3 command on this machine, and T3 Code's folder.
func findT3() (binary, home string, err error) {
	home = os.Getenv("T3CODE_HOME")
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return "", "", err
		}
		home = filepath.Join(user, ".t3")
	}
	if p := os.Getenv("GRAFT_T3"); p != "" {
		return p, home, nil
	}
	if p, err := exec.LookPath("t3"); err == nil {
		return p, home, nil
	}
	p := filepath.Join(home, "bin", "t3")
	if info, err := os.Stat(p); err == nil && !info.IsDir() {
		return p, home, nil
	}
	return "", "", errors.New("no t3 command on this machine; GRAFT_T3 names one")
}

// dial answers the line to T3 Code's server, opening it when there is
// none. The caller holds mu.
func (a *T3Code) dial() (*t3Line, error) {
	if a.line != nil {
		select {
		case <-a.line.gone:
		default:
			return a.line, nil
		}
	}
	b, err := os.ReadFile(filepath.Join(a.Home, "userdata", "server-runtime.json"))
	var at struct {
		Origin string `json:"origin"`
	}
	if err != nil || json.Unmarshal(b, &at) != nil || at.Origin == "" {
		return nil, errT3Away
	}
	// Whether it answers is asked before a session is, which starts a program.
	if u, err := url.Parse(at.Origin); err == nil {
		c, err := net.DialTimeout("tcp", u.Host, 3*time.Second)
		if err != nil {
			return nil, errT3Away
		}
		_ = c.Close()
	}
	cmd := exec.Command(a.Binary, "auth", "session", "issue", "--scope", "orchestration:read", "--scope", "orchestration:operate",
		"--ttl", t3SessionLife, "--label", "Graft runner", "--token-only")
	cmd.Env = a.Env
	errs := &lastLines{}
	cmd.Stderr = errs
	token, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("T3 Code gave the runner no session: %s", firstOf(errs.last(), err.Error()))
	}
	l, err := dialT3(at.Origin, strings.TrimSpace(string(token)))
	if err != nil {
		return nil, fmt.Errorf("T3 Code is not answering on this machine. Open it, and send again (%w)", err)
	}
	a.line = l
	go a.watch(l)
	return l, nil
}

func firstOf(texts ...string) string {
	for _, t := range texts {
		if t != "" {
			return t
		}
	}
	return ""
}

// scratch is T3 Code's own place for a thread that belongs to no project.
// The caller holds mu.
func (a *T3Code) scratch(l *t3Line) (string, error) {
	if a.project == "" {
		var scratch struct {
			ProjectID string `json:"projectId"`
		}
		if err := l.call("projects.ensureScratch", struct{}{}, &scratch); err != nil {
			return "", err
		}
		a.project = scratch.ProjectID
	}
	return a.project, nil
}

// t3Config is what T3 Code says of the models it has.
type t3Config struct {
	Settings struct {
		Default *t3Model `json:"defaultModelSelection"`
	} `json:"settings"`
	Providers []struct {
		InstanceID string `json:"instanceId"`
		Enabled    bool   `json:"enabled"`
		Models     []struct {
			Slug string `json:"slug"`
			// Aliases are its other names: a family's own name, such as
			// opus, is its newest model's.
			Aliases []string `json:"aliases"`
		} `json:"models"`
	} `json:"providers"`
}

// claudeMeans answers the model a family's name (opus) stands for on this
// machine, where Claude Code's own setting says: ANTHROPIC_DEFAULT_OPUS_MODEL,
// in the environment or in its settings file. An estate whose gateway does
// not serve the newest model names there the one it does. T3 Code lists every
// model it knows of, served or not, so its own reading of the name comes
// after. Any other name is answered as it is.
func claudeMeans(model string) string {
	if model == "" || strings.ContainsAny(model, "-.") {
		return model
	}
	key := "ANTHROPIC_DEFAULT_" + strings.ToUpper(model) + "_MODEL"
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".claude")
	}
	var settings struct {
		Env map[string]string `json:"env"`
	}
	if b, err := os.ReadFile(filepath.Join(dir, "settings.json")); err == nil {
		_ = json.Unmarshal(b, &settings)
	}
	// The settings file wins over the environment, as in Claude Code.
	return firstOf(settings.Env[key], os.Getenv(key), model)
}

// starts answers the model a thread runs on: the one asked for, by its id
// or another of its names, else the one it is on, else T3 Code's own
// default. A model T3 Code does not offer is refused, never swapped for
// another. Where two accounts offer it, the account the thread is on runs
// it, or the default's for a new thread. on is nil for a new thread.
func (c t3Config) starts(on *t3Model, model, effort string) (t3Model, error) {
	own := on
	if own == nil {
		own = c.Settings.Default
	}
	var pick t3Model
	// Claude Code's own word for no pick.
	if model == "" || model == "default" {
		if own == nil {
			return t3Model{}, errors.New("T3 Code has no model to start a thread with. Pick one in its settings")
		}
		pick = *own
	} else {
		for _, p := range c.Providers {
			if !p.Enabled || (pick.Model != "" && (own == nil || p.InstanceID != own.InstanceID)) {
				continue
			}
			for _, m := range p.Models {
				if m.Slug == model || slices.Contains(m.Aliases, model) {
					pick = t3Model{InstanceID: p.InstanceID, Model: m.Slug}
					break
				}
			}
		}
		if pick.Model == "" {
			return t3Model{}, fmt.Errorf("T3 Code offers no model named %s", model)
		}
		// A model's settings, the thread's or the default's, go with it
		// and with no other model.
		for _, had := range []*t3Model{on, c.Settings.Default} {
			if had != nil && pick.InstanceID == had.InstanceID && pick.Model == had.Model {
				pick = *had
				break
			}
		}
	}
	if effort != "" {
		value, _ := json.Marshal(effort)
		options := []t3Option{{ID: "effort", Value: value}}
		for _, o := range pick.Options {
			if o.ID != "effort" {
				options = append(options, o)
			}
		}
		pick.Options = options
	}
	return pick, nil
}

func t3Command(kind, thread string, more map[string]any) map[string]any {
	id, _ := newID()
	cmd := map[string]any{"type": kind, "commandId": id, "threadId": thread}
	for k, v := range more {
		cmd[k] = v
	}
	return cmd
}

func (a *T3Code) Open(st Start) (Session, error) {
	if st.Stands != nil {
		return a.goesOn(st)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	l, err := a.dial()
	if err != nil {
		return nil, err
	}
	s := &t3Session{a: a, st: st, words: st.Stack, told: &Runs{Model: st.Model, Effort: st.Effort}}
	s.reader = &t3Reader{now: time.Now, output: s.output}
	var made error
	if !st.Resume {
		made = a.launch(l, st)
	}
	// A thread that is there already is taken as it stands: a start that
	// comes again finds the thread the first one made.
	if err := s.subscribe(l); err != nil {
		if made != nil {
			return nil, made
		}
		return nil, err
	}
	if st.Resume {
		if err := s.moves(l); err != nil {
			l.drop(s.sub)
			return nil, err
		}
	}
	if a.open == nil {
		a.open = map[string]*t3Session{}
	}
	a.open[st.ID] = s
	a.list.follow(s, true)
	if s.away() {
		// The line closed since: the session goes on from here on the next.
		go a.follow()
	}
	return s, nil
}

// moves puts a thread that goes on onto the model and the effort the hub
// names now, which may have moved since it started: a family's name is its
// newest model. With neither named, the thread stays on what it is on.
func (s *t3Session) moves(l *t3Line) error {
	if s.st.Model == "" && s.st.Effort == "" {
		return nil
	}
	var config t3Config
	if err := l.call("server.getConfig", struct{}{}, &config); err != nil {
		return err
	}
	s.mu.Lock()
	on := s.on
	s.mu.Unlock()
	model, err := config.starts(on, claudeMeans(s.st.Model), s.st.Effort)
	if err != nil {
		return err
	}
	if on != nil && reflect.DeepEqual(*on, model) {
		return nil
	}
	return s.dispatch("thread.model-selection.set", map[string]any{"modelSelection": model})
}

// picks is the model a turn runs on, as T3 Code takes it with the turn's
// message. The level the last turn was given goes where this one has none
// of its own, and the thread's other settings stay.
func (s *t3Session) picks(runs Runs) (t3Model, error) {
	var config t3Config
	if err := s.a.surely("server.getConfig", struct{}{}, &config, t3Restart); err != nil {
		return t3Model{}, err
	}
	s.mu.Lock()
	on := s.on
	s.mu.Unlock()
	if on != nil && runs.Effort == "" {
		bare := *on
		bare.Options = slices.DeleteFunc(slices.Clone(on.Options), func(o t3Option) bool { return o.ID == "effort" })
		on = &bare
	}
	return config.starts(on, claudeMeans(runs.Model), runs.Effort)
}

func (a *T3Code) launch(l *t3Line, st Start) error {
	project, err := a.scratch(l)
	if err != nil {
		return err
	}
	// Read at every start: its person may have changed it since the last.
	var config t3Config
	if err := l.call("server.getConfig", struct{}{}, &config); err != nil {
		return err
	}
	model, err := config.starts(nil, claudeMeans(firstOf(st.Model, a.Model)), st.Effort)
	if err != nil {
		return err
	}
	title := marked(st.Mark, st.Name)
	id, err := newID()
	if err != nil {
		return err
	}
	// With no repository, or none T3 Code holds as a project, the thread
	// starts in T3 Code's own place for a thread of no project.
	strategy := map[string]any{"type": "root"}
	if at, base := a.builds(l, st.Repository); at != "" {
		project, strategy = at, map[string]any{"type": "worktree", "baseRef": base, "startFromOrigin": true}
	}
	return l.call("orchestration.launchThread", map[string]any{
		"commandId": id, "threadId": st.ID, "projectId": project, "title": title, "modelSelection": model, "creationSource": "server",
		"runtimeMode": "full-access", "interactionMode": "default", "workspaceStrategy": strategy,
	}, nil)
}

func (a *T3Code) forget(s *t3Session) {
	a.list.follow(s, false)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.open[s.st.ID] == s {
		delete(a.open, s.st.ID)
	}
}

func (s *t3Session) dispatch(kind string, more map[string]any) error {
	s.mu.Lock()
	l := s.line
	s.mu.Unlock()
	if l == nil {
		return errT3Away
	}
	return l.call("orchestration.dispatchCommand", t3Command(kind, s.st.ID, more), nil)
}

// Steer hands the message to the run under way, as T3 Code steers a run
// when its person types while it works. T3 Code holds it from there: one
// its agent lets go unread, it sends as a run of its own.
func (s *t3Session) Steer(turn, message, words string) error {
	id, err := newID()
	if err != nil {
		return err
	}
	s.mu.Lock()
	run := s.reader.runOf(turn)
	s.mu.Unlock()
	if run == "" {
		return errors.New("that turn is not running")
	}
	if err := s.dispatch("message.dispatch", map[string]any{
		"messageId": id, "text": words, "attachments": []string{}, "dispatchMode": map[string]string{"type": "steer_active", "targetRunId": run},
		"createdBy": "user", "creationSource": "server",
	}); err != nil {
		return err
	}
	s.st.Emit(Steered{Message: message, Taken: true})
	return nil
}

func (s *t3Session) Interrupt() error {
	s.mu.Lock()
	runs := s.reader.under()
	if len(runs) == 0 && s.reader.Sent != nil {
		s.stopping = true
	}
	s.mu.Unlock()
	var first error
	for _, run := range runs {
		err := s.dispatch("run.interrupt", map[string]any{"runId": run})
		if err != nil && !refused(err) {
			// T3 Code never heard it: it is said once it is back.
			s.mu.Lock()
			s.stopping = true
			s.mu.Unlock()
		}
		if err != nil && first == nil {
			first = err
		}
	}
	return first
}
