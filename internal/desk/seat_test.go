package desk

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/orchard-suite/graft/internal/runtime/claude"
	"github.com/orchard-suite/graft/internal/vantage"
)

// fakeSeats is the seats' engine: it keeps what it was launched with,
// and checks, while the turn runs, that the gate takes its secret.
type fakeSeats struct {
	d        *Desk
	launched []claude.Launch
	owner    string
	budget   float64
	// during runs while the turn does, as its process would.
	during func(ctx context.Context, l claude.Launch)
}

func (f *fakeSeats) Seat(ctx context.Context, l claude.Launch, in io.Reader, out io.Writer) (int, error) {
	f.launched = append(f.launched, l)
	f.owner, _ = f.d.Session(ctx, l.Token)
	if b, _ := f.d.store.Budget(ctx, f.owner); b != nil {
		f.budget = b.USD
	}
	if f.during != nil {
		f.during(ctx, l)
	}
	words, _ := io.ReadAll(in)
	_, _ = io.WriteString(out, "got "+string(words))
	return 0, nil
}

func seatFixture(t *testing.T) (*fixture, *fakeSeats) {
	t.Helper()
	fx := newFixture(t)
	seats := &fakeSeats{d: fx.d}
	fx.d.seats, fx.d.cfg.SeatGate = seats, "http://graft-handle:8082/model"
	fx.vantage.PutSeat(vantage.Seat{ID: "seat-turn-1", Person: "user@example.com", Running: true, BudgetUSD: 0.5})
	fx.vantage.PutSeat(vantage.Seat{ID: "seat-idle-1", Person: "user@example.com"})
	fx.vantage.PutSeat(vantage.Seat{ID: "seat-broke-1", Person: "user@example.com", Running: true})
	return fx, seats
}

func TestASeatsTurnRunsUnderASecretOfItsOwnHeldToTheBudgetTheHubGives(t *testing.T) {
	fx, seats := seatFixture(t)
	ctx := context.Background()
	var out strings.Builder
	l := claude.Launch{Home: SeatHome("seat-turn-1"), Cwd: SeatHome("seat-turn-1"), Gate: "http://elsewhere", Token: "the-hubs-own"}
	code, err := fx.d.RunSeat(ctx, "seat-turn-1", l, strings.NewReader("hello"), &out)
	if err != nil || code != 0 || out.String() != "got hello" {
		t.Fatalf("turn: %d %v %q", code, err, out.String())
	}
	got := seats.launched[0]
	if got.Gate != "http://graft-handle:8082/model" || got.Token == "the-hubs-own" || len(got.Token) < 32 {
		t.Fatalf("the turn's gate and secret are Graft's: %+v", got)
	}
	if seats.owner != "seat:seat-turn-1" || seats.budget != 0.5 {
		t.Fatalf("while it ran, the gate knew it as %q held to $%v", seats.owner, seats.budget)
	}
	// Once it ends, its secret opens nothing, and nothing of it is kept.
	if _, err := fx.d.Session(ctx, got.Token); !errors.Is(err, ErrNoHandle) {
		t.Fatalf("the secret outlived the turn: %v", err)
	}
	if b, _ := fx.st.Budget(ctx, "seat:seat-turn-1"); b != nil {
		t.Fatalf("the budget outlived the turn: %+v", b)
	}
}

func TestABackgroundSeatIsHeldToItsStepsByGraftNotByItsLaunch(t *testing.T) {
	fx, seats := seatFixture(t)
	fx.vantage.PutSeat(vantage.Seat{ID: "seat-away-1", Person: "user@example.com", Running: true, BudgetUSD: 3, Steps: 53})
	ctx := context.Background()
	for seat, want := range map[string]int{"seat-away-1": 53, "seat-turn-1": 0} {
		l := claude.Launch{Home: SeatHome(seat), Cwd: SeatHome(seat), MaxTurns: 999}
		if code, err := fx.d.RunSeat(ctx, seat, l, strings.NewReader(""), &strings.Builder{}); err != nil || code != 0 {
			t.Fatalf("%s: %d %v", seat, code, err)
		}
		if got := seats.launched[len(seats.launched)-1].MaxTurns; got != want {
			t.Fatalf("%s ran held to %d steps, not %d", seat, got, want)
		}
	}
}

func TestASeatTheHubDoesNotStandBehindRunsNothing(t *testing.T) {
	fx, seats := seatFixture(t)
	for name, c := range map[string]struct{ seat, home string }{
		"unknown":     {"seat-none-1", SeatHome("seat-none-1")},
		"not running": {"seat-idle-1", SeatHome("seat-idle-1")},
		"no budget":   {"seat-broke-1", SeatHome("seat-broke-1")},
		"other home":  {"seat-turn-1", SeatHome("seat-idle-1")},
		"bad id":      {"../x", "/tmp/seat-../x"},
	} {
		_, err := fx.d.RunSeat(context.Background(), c.seat, claude.Launch{Home: c.home}, strings.NewReader(""), io.Discard)
		var refused ErrLiveRefused
		if !errors.As(err, &refused) {
			t.Errorf("%s: want a refusal, got %v", name, err)
		}
	}
	if len(seats.launched) != 0 {
		t.Fatalf("a refused turn reached the engine: %+v", seats.launched)
	}
}
