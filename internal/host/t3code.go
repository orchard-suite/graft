package host

import (
	"encoding/json"
	"errors"
	"fmt"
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
// person uses on this machine (ORC-0077 point 5). The thread is named as
// the hub named the conversation, so its person finds it among their own,
// reads it there, and may type into it there. The runner keeps no process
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
	// project is where a new thread of no repository starts.
	project string
	// list is what T3 Code's list says, as Tidy reads it.
	list t3Watched
}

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
// a session starts on the model and the effort the hub names, and one that
// builds in a repository starts in a worktree of its own.
func (a *T3Code) Can() []string { return []string{"model", "effort", "worktree"} }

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
		return nil, errors.New("T3 Code is not running on this machine. Open it, and send again")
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

// watch opens a line that closed again, and puts every open session back
// on it from the place it had read to. A session it cannot put back is
// told as gone.
func (a *T3Code) watch(l *t3Line) {
	<-l.gone
	a.mu.Lock()
	if a.line != l {
		a.mu.Unlock()
		return
	}
	a.line = nil
	sessions := make([]*t3Session, 0, len(a.open))
	for _, s := range a.open {
		sessions = append(sessions, s)
	}
	var again *t3Line
	err := l.err
	for _, wait := range []time.Duration{0, time.Second, 3 * time.Second} {
		if len(sessions) == 0 {
			break
		}
		time.Sleep(wait)
		if again, err = a.dial(); err == nil {
			break
		}
	}
	a.mu.Unlock()
	for _, s := range sessions {
		if again == nil {
			s.exit(err.Error())
		} else if err := s.subscribe(again, true); err != nil {
			s.exit(err.Error())
		}
	}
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
	a.mu.Lock()
	defer a.mu.Unlock()
	l, err := a.dial()
	if err != nil {
		return nil, err
	}
	s := &t3Session{a: a, st: st}
	s.reader = &t3Reader{now: time.Now, output: s.output}
	var made error
	if !st.Resume {
		made = a.launch(l, st)
	}
	// A thread that is there already is taken as it stands: a start that
	// comes again finds the thread the first one made.
	if err := s.subscribe(l, false); err != nil {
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
	title := t3Title(st.Name)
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

// t3Mark leads the title of every thread the runner starts, so its person
// tells a conversation the hub started from one they started themselves.
const t3Mark = "🤖 "

// t3Title is the title a new thread takes: the hub's name for the
// conversation, marked once as the runner's.
func t3Title(name string) string {
	title := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), strings.TrimSpace(t3Mark)))
	if title == "" {
		title = "A conversation"
	}
	return t3Mark + title
}

func (a *T3Code) forget(s *t3Session) {
	a.list.follow(s, false)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.open[s.st.ID] == s {
		delete(a.open, s.st.ID)
	}
}

type t3Session struct {
	a  *T3Code
	st Start

	mu     sync.Mutex
	reader *t3Reader
	line   *t3Line
	// sub is the subscription to the thread, and seq the place read to.
	sub string
	seq int
	// on is what the thread ran on when it was read.
	on *t3Model
	// stopping says an interrupt came before the sent message's run did.
	stopping bool
	closing  bool

	// telling keeps what the thread left running told in order; tasks is
	// what of it was told and has not ended.
	telling sync.Mutex
	tasks   map[string]bool
}

// t3Lag is how long the runner waits for T3 Code's list to say what a run
// that ended left running.
const t3Lag = 5 * time.Second

// left tells what the thread set running, and what of it has ended.
func (s *t3Session) left(t t3Listed) {
	s.telling.Lock()
	defer s.telling.Unlock()
	now := map[string]bool{}
	for _, task := range t.Background {
		if task.ID == "" {
			continue
		}
		now[task.ID] = true
		if !s.tasks[task.ID] {
			s.st.Emit(TaskStarted{Task: task.ID, Description: task.Description, Background: true})
		}
	}
	for task := range s.tasks {
		if !now[task] {
			s.st.Emit(TaskEnded{Task: task, Status: "completed"})
		}
	}
	s.tasks = now
}

// Left tells what the thread left running before the session followed it.
func (s *t3Session) Left() {
	s.a.list.mu.Lock()
	t, ok := s.a.list.threads[s.st.ID]
	s.a.list.mu.Unlock()
	if ok {
		s.left(t)
	}
}

// subscribe follows the thread on a line: from its newest place, or, going
// on after a line that closed, from the place read to.
func (s *t3Session) subscribe(l *t3Line, on bool) error {
	payload := map[string]any{"threadId": s.st.ID}
	s.mu.Lock()
	if on {
		payload["afterSequence"] = s.seq
	}
	s.mu.Unlock()
	opened := make(chan error, 1)
	first := !on
	id, err := l.subscribe("orchestration.subscribeThread", payload, func(item json.RawMessage, ended error) {
		switch {
		case first:
			first = false
			if ended == nil {
				s.take(item)
			}
			opened <- ended
			return
		case ended != nil:
			// A line that closed is opened again by the agent's watch.
			select {
			case <-l.gone:
			default:
				s.exit(ended.Error())
			}
			return
		}
		s.take(item)
	})
	if err != nil {
		return err
	}
	if !on {
		// The thread as it stands comes first, or why it cannot be read.
		select {
		case err := <-opened:
			if err != nil {
				return err
			}
		case <-time.After(30 * time.Second):
			l.drop(id)
			return errors.New("T3 Code did not open the thread")
		}
	}
	s.mu.Lock()
	s.line, s.sub = l, id
	s.mu.Unlock()
	return nil
}

// take reads one item of the thread's stream.
func (s *t3Session) take(raw json.RawMessage) {
	var item struct {
		Kind       string `json:"kind"`
		Snapshot   int    `json:"snapshotSequence"`
		Projection struct {
			Thread struct {
				Model *t3Model `json:"modelSelection"`
			} `json:"thread"`
		} `json:"projection"`
		Sequence int     `json:"sequence"`
		Event    t3Event `json:"event"`
	}
	if json.Unmarshal(raw, &item) != nil {
		return
	}
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}
	var events []Event
	switch item.Kind {
	case "snapshot":
		s.seq, s.on = item.Snapshot, item.Projection.Thread.Model
	case "event":
		s.seq = item.Sequence
		events = s.reader.take(item.Event)
	}
	ended := s.reader.ended
	stop := s.stopping && len(s.reader.under()) > 0
	if stop {
		s.stopping = false
	}
	s.mu.Unlock()
	for _, e := range events {
		if _, end := e.(TurnEnded); end {
			// What the run left running is said before its end, so its end says it.
			if t, ok := s.a.list.at(s.st.ID, ended, t3Lag); ok {
				s.left(t)
			}
		}
		s.st.Emit(e)
	}
	if item.Kind == "event" && item.Event.Type == "thread.removed" {
		s.exit("its thread was deleted in T3 Code")
		return
	}
	if stop {
		_ = s.Interrupt()
	}
}

// output reads a finished call's answer from T3 Code. The reader calls it
// while the session's lock is held.
func (s *t3Session) output(item string) string {
	var got struct {
		Item *t3Item `json:"item"`
	}
	if s.line.call("orchestration.getTurnItem", map[string]string{"threadId": s.st.ID, "itemId": item}, &got) != nil || got.Item == nil {
		return ""
	}
	if got.Item.Result != nil {
		return *got.Item.Result
	}
	return t3Text(got.Item.Output)
}

func (s *t3Session) dispatch(kind string, more map[string]any) error {
	s.mu.Lock()
	l := s.line
	s.mu.Unlock()
	return l.call("orchestration.dispatchCommand", t3Command(kind, s.st.ID, more), nil)
}

func (s *t3Session) Send(turn, message, words string) error {
	id, err := newID()
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.reader.begin(turn, message, id)
	s.stopping = false
	s.mu.Unlock()
	return s.dispatch("message.dispatch", map[string]any{
		"messageId": id, "text": words, "attachments": []string{}, "dispatchMode": map[string]string{"type": "start_immediately"},
		"createdBy": "user", "creationSource": "server",
	})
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
	if len(runs) == 0 && s.reader.sent != nil {
		s.stopping = true
	}
	s.mu.Unlock()
	var first error
	for _, run := range runs {
		if err := s.dispatch("run.interrupt", map[string]any{"runId": run}); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// Close stops following the thread, and stops what runs in it. The thread
// stays in T3 Code, for its person and for a resume.
func (s *t3Session) Close() {
	s.mu.Lock()
	was := s.closing
	s.closing = true
	l, sub := s.line, s.sub
	s.mu.Unlock()
	if was {
		return
	}
	s.a.forget(s)
	l.drop(sub)
	_ = l.call("orchestration.dispatchCommand", t3Command("thread.stop", s.st.ID, nil), nil)
}

// exit says the session is gone by itself: its thread, or T3 Code.
func (s *t3Session) exit(why string) {
	s.mu.Lock()
	was := s.closing
	s.closing = true
	l, sub := s.line, s.sub
	s.mu.Unlock()
	if was {
		return
	}
	s.a.forget(s)
	if l != nil {
		l.drop(sub)
	}
	s.st.Exited(why, false)
}
