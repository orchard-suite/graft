package host

import (
	"encoding/json"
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
}

// The suite's asks, as the rule reads them.
var (
	askReply = regexp.MustCompile(`^Reply with exactly this one word and nothing else: (\S+)$`)
	askLong  = regexp.MustCompile(`^Write the whole numbers from 1 to (\d+) in order, one on each line, and nothing else\.$`)
	askLater = regexp.MustCompile(`: (sleep \d+ && echo (\S+))\n`)
	askShell = regexp.MustCompile(`: (echo (\S+))$`)
)

const askRecall = "What was the one word I first asked you to reply with in this conversation? Reply with exactly that word and nothing else."

func (a *Scripted) Name() string { return "scripted" }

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
	// turn is the turn under way, and stop ends it part way.
	turn string
	stop chan struct{}
	own  int
	quit chan struct{}
	wg   sync.WaitGroup
}

func (s *scriptedSession) Send(turn, message, words string) error {
	s.mu.Lock()
	earlier := append([]string{}, s.said...)
	s.said = append(s.said, words)
	b, _ := json.Marshal(s.said)
	stop := make(chan struct{})
	s.turn, s.stop = turn, stop
	s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(s.file), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(s.file, b, 0o600); err != nil {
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

// finish ends a turn, and leaves none under way.
func (s *scriptedSession) finish(turn, outcome string) {
	s.mu.Lock()
	if s.turn == turn {
		s.turn, s.stop = "", nil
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
	if !s.pause(s.a.Tick, stop) {
		return Stopped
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
		}
		return Done
	}
	if m := askLater.FindStringSubmatch(words); m != nil {
		call(m[1], "Command running in background.", true)
		say("STARTED")
		s.wg.Add(1)
		go s.wake(m[2])
		return Done
	}
	if m := askShell.FindStringSubmatch(words); m != nil {
		call(m[1], m[2]+"\n", false)
		say(m[2])
		return Done
	}
	if words == askRecall {
		for _, e := range earlier {
			if m := askReply.FindStringSubmatch(e); m != nil {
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
func (s *scriptedSession) wake(word string) {
	defer s.wg.Done()
	never := make(chan struct{})
	if !s.pause(s.a.Later, never) {
		return
	}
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
