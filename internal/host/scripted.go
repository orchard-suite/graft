package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"
)

// Scripted is the agent the contract's suite runs against with no model.
// It follows the scripted agent's rule, which the contract states: it
// answers the suite's asks as a model that did as it was asked would.
type Scripted struct {
	// Dir keeps what each session was told, so a resumed one recalls it.
	Dir string
	// Tick is the pause between two pieces of a long answer.
	Tick time.Duration
	// Later is how long the work a `later` ask leaves running takes.
	Later time.Duration
	// Names are the abilities its hello names, which the suite holds it
	// to: it takes what each asks for and goes on.
	Names []string
}

// The suite's asks, as the rule reads them.
var (
	askReply = regexp.MustCompile(`^Reply with exactly this one word and nothing else: (\S+)$`)
	askLong  = regexp.MustCompile(`^Write the whole numbers from 1 to (\d+) in order, one on each line, and nothing else\.$`)
	askLater = regexp.MustCompile(`: (sleep \d+ && echo (\S+))\n`)
	askShell = regexp.MustCompile(`: (echo (\S+))$`)
	askPick  = regexp.MustCompile(`^Use your question tool to ask me which I pick, (\S+) or (\S+), then reply`)
	// hubHead is what the hub puts on a message for the shared host: the
	// day, then the page its person is on, each in brackets, and a blank
	// line. The rule reads the words after it.
	hubHead = regexp.MustCompile(`^\[[^\n]*\]\n(?:\[[^\n]*\]\n)*\n`)
)

// ownWords are a message's words with the hub's head taken off.
func ownWords(words string) string { return hubHead.ReplaceAllString(words, "") }

// pickQuestion is the question the scripted agent asks for a pick.
const pickQuestion = "Which do you pick?"

const askRecall = "What was the one word I first asked you to reply with in this conversation? Reply with exactly that word and nothing else."

func (a *Scripted) Name() string { return "scripted" }

func (a *Scripted) Can() []string { return a.Names }

// Questions says its sessions put a question to their person.
func (a *Scripted) Questions() {}

func (a *Scripted) Open(st Start) (Session, error) {
	s := &scriptedSession{a: a, st: st, file: filepath.Join(a.Dir, "scripted", st.ID+".json"), quit: make(chan struct{})}
	if st.Resume {
		b, err := os.ReadFile(s.file)
		if err != nil {
			return nil, fmt.Errorf("no session %s to resume", st.ID)
		}
		if err := json.Unmarshal(b, &s.said); err != nil {
			return nil, err
		}
	}
	return s, nil
}

type scriptedSession struct {
	a    *Scripted
	st   Start
	file string

	mu   sync.Mutex
	said []string
	// turn is the turn under way, and stop ends it part way; away runs it
	// with its person away, so it asks them nothing.
	turn string
	stop chan struct{}
	away bool
	own  int
	// steers wait for the turn's next step, as a real agent reads one
	// between its steps.
	steers []scriptedSteer
	// asking is the call a question of the turn waits in, and where its
	// answer goes.
	asking  string
	answers chan Answer
	quit    chan struct{}
	wg      sync.WaitGroup
}

type scriptedSteer struct{ message, words string }

// remember keeps what the session was told, so a resumed one recalls it.
// The caller holds mu.
func (s *scriptedSession) remember(words string) error {
	s.said = append(s.said, words)
	b, _ := json.Marshal(s.said)
	if err := os.MkdirAll(filepath.Dir(s.file), 0o700); err != nil {
		return err
	}
	return os.WriteFile(s.file, b, 0o600)
}

func (s *scriptedSession) Send(turn, message, words string) error {
	return s.send(turn, message, words, false)
}

// SendAway runs the turn with its person away: the question it would ask
// is refused, as a step that failed, and it picks nothing.
func (s *scriptedSession) SendAway(turn, message, words string) error {
	return s.send(turn, message, words, true)
}

func (s *scriptedSession) send(turn, message, words string, away bool) error {
	s.mu.Lock()
	earlier := append([]string{}, s.said...)
	stop := make(chan struct{})
	s.turn, s.stop, s.steers, s.away = turn, stop, nil, away
	err := s.remember(words)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.st.Emit(TurnStarted{Turn: turn, Message: message, Model: "scripted"})
		s.finish(turn, s.answer(turn, words, earlier, stop))
	}()
	return nil
}

// Steer keeps a message for the turn's next step.
func (s *scriptedSession) Steer(turn, message, words string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.turn != turn {
		return errors.New("that turn is not running")
	}
	s.steers = append(s.steers, scriptedSteer{message, words})
	return nil
}

// steered takes the oldest steer that waits in the turn, as the agent
// reads it now.
func (s *scriptedSession) steered(turn string) (scriptedSteer, []string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.turn != turn || len(s.steers) == 0 {
		return scriptedSteer{}, nil, false
	}
	st := s.steers[0]
	s.steers = s.steers[1:]
	earlier := append([]string{}, s.said...)
	_ = s.remember(st.words)
	return st, earlier, true
}

// Answer hands the person's answer to the question that waits in call.
func (s *scriptedSession) Answer(call string, a Answer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.asking == "" || s.asking != call {
		return errors.New("no question waits on that call")
	}
	s.asking = ""
	s.answers <- a
	return nil
}

// ask puts the question to the person and waits for the answer: the
// word it picks, or NONE.
func (s *scriptedSession) ask(turn string, picks []string, stop chan struct{}) (string, bool) {
	call := "ask_" + turn
	answers := make(chan Answer, 1)
	s.mu.Lock()
	s.asking, s.answers = call, answers
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.asking == call {
			s.asking = ""
		}
		s.mu.Unlock()
	}()
	options := []Option{}
	for _, p := range picks {
		options = append(options, Option{Label: p})
	}
	s.st.Emit(Asked{Turn: turn, Call: call, Ask: Ask{Kind: "question", Questions: []Question{{Question: pickQuestion, Header: "Pick", Options: options}}}})
	select {
	case a := <-answers:
		if pick, ok := a.Answers[pickQuestion]; ok {
			return pick, true
		}
		return "NONE", true
	case <-stop:
		return "", false
	case <-s.quit:
		return "", false
	}
}

// finish ends a turn, and leaves none under way.
func (s *scriptedSession) finish(turn, outcome string) {
	s.mu.Lock()
	if s.turn == turn {
		s.turn, s.stop, s.steers = "", nil, nil
	}
	s.mu.Unlock()
	s.st.Emit(TurnEnded{Turn: turn, Outcome: outcome, Model: "scripted"})
}

// pause waits, and says whether the turn may go on.
func (s *scriptedSession) pause(d time.Duration, stop chan struct{}) bool {
	select {
	case <-time.After(d):
		return true
	case <-stop:
		return false
	case <-s.quit:
		return false
	}
}

// answer does what the rule says for one message, and answers how the
// turn ended.
func (s *scriptedSession) answer(turn, words string, earlier []string, stop chan struct{}) string {
	words = ownWords(words)
	say := func(text string) { s.st.Emit(Text{Turn: turn, Delta: text}) }
	call := func(command, output string, background bool) {
		input := map[string]any{"command": command}
		if background {
			input["run_in_background"] = true
		}
		b, _ := json.Marshal(input)
		s.st.Emit(ToolStarted{Turn: turn, Call: "call_" + turn, Name: "Bash", Input: b})
		s.st.Emit(ToolEnded{Call: "call_" + turn, Output: output})
	}
	// A steer read between two steps: the turn goes on as its ask.
	next := func() (string, bool) {
		st, said, ok := s.steered(turn)
		if !ok {
			return "", false
		}
		s.st.Emit(Steered{Message: st.message, Taken: true})
		return s.answer(turn, st.words, said, stop), true
	}
	if !s.pause(s.a.Tick, stop) {
		return Stopped
	}
	if outcome, ok := next(); ok {
		return outcome
	}
	if m := askReply.FindStringSubmatch(words); m != nil {
		say(m[1])
		return Done
	}
	if m := askLong.FindStringSubmatch(words); m != nil {
		to, _ := strconv.Atoi(m[1])
		for i := 1; i <= to; i++ {
			say(strconv.Itoa(i) + "\n")
			if !s.pause(s.a.Tick, stop) {
				return Stopped
			}
			if outcome, ok := next(); ok {
				return outcome
			}
		}
		return Done
	}
	if m := askLater.FindStringSubmatch(words); m != nil {
		call(m[1], "Command running in background.", true)
		s.st.Emit(TaskStarted{Task: "task_" + turn, Description: m[1], Call: "call_" + turn, Background: true})
		say("STARTED")
		s.wg.Add(1)
		go s.wake("task_"+turn, m[2])
		return Done
	}
	if m := askPick.FindStringSubmatch(words); m != nil {
		s.mu.Lock()
		away := s.away
		s.mu.Unlock()
		if away {
			s.st.Emit(ToolStarted{Turn: turn, Call: "ask_" + turn, Name: questionTool, Input: json.RawMessage(`{}`)})
			s.st.Emit(ToolEnded{Call: "ask_" + turn, Output: awayAsk, Error: true})
			say("NONE")
			return Done
		}
		pick, ok := s.ask(turn, m[1:], stop)
		if !ok {
			return Stopped
		}
		say(pick)
		return Done
	}
	if m := askShell.FindStringSubmatch(words); m != nil {
		call(m[1], m[2]+"\n", false)
		say(m[2])
		return Done
	}
	if words == askRecall {
		for _, e := range earlier {
			if m := askReply.FindStringSubmatch(ownWords(e)); m != nil {
				say(m[1])
				return Done
			}
		}
		say("NOTHING")
		return Done
	}
	say("OK")
	return Done
}

// wake begins a turn of the agent's own once the work it left running
// ended and no turn runs.
func (s *scriptedSession) wake(task, word string) {
	defer s.wg.Done()
	never := make(chan struct{})
	if !s.pause(s.a.Later, never) {
		return
	}
	s.st.Emit(TaskEnded{Task: task, Status: "completed"})
	for {
		s.mu.Lock()
		free := s.turn == ""
		var turn string
		if free {
			s.own++
			turn = OwnTurn + strconv.Itoa(s.own)
			s.turn = turn
		}
		s.mu.Unlock()
		if free {
			s.st.Emit(TurnStarted{Turn: turn, Model: "scripted"})
			s.st.Emit(Text{Turn: turn, Delta: word})
			s.finish(turn, Done)
			return
		}
		if !s.pause(s.a.Tick, never) {
			return
		}
	}
}

func (s *scriptedSession) Interrupt() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stop != nil {
		close(s.stop)
		s.stop = nil
	}
	return nil
}

func (s *scriptedSession) Close() {
	close(s.quit)
	s.wg.Wait()
}
