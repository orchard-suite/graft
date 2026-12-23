package desk

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/orchard-suite/graft/internal/config"
)

// slowProduct answers every call after it waits, or gives up when its
// caller does.
type slowProduct struct{ wait time.Duration }

func (p slowProduct) RoundTrip(r *http.Request) (*http.Response, error) {
	select {
	case <-time.After(p.wait):
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"answer":"42"}`)), Request: r}, nil
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
}

// slowDesk is a desk whose products all answer after wait, with what it
// logs.
func slowDesk(wait time.Duration) (*Desk, *bytes.Buffer) {
	logs := &bytes.Buffer{}
	d := New(config.Config{}, Deps{Log: slog.New(slog.NewTextHandler(logs, nil))})
	d.products.Transport = slowProduct{wait}
	return d, logs
}

var slowLent = &Lent{Tool: "answers", Target: &url.URL{Scheme: "https", Host: "answers.example.com", Path: "/ask"}}

// A product that takes longer than a minute to answer is answered: the
// gate waits as long as its caller does, and logs how the call ended.
func TestAServedCallWaitsForAProductThatAnswersAfterNinetySeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, logs := slowDesk(90 * time.Second)
		start := time.Now()
		got, err := d.callLent(context.Background(), slowLent, http.MethodPost, []byte(`{"question":"why"}`), nil)
		if err != nil || got.Error || !strings.Contains(got.Text, `{"answer":"42"}`) {
			t.Fatalf("after %s the call answered %+v %v", time.Since(start), got, err)
		}
		if took := time.Since(start); took != 90*time.Second {
			t.Fatalf("the call took %s", took)
		}
		for _, want := range []string{`msg="gate call"`, "tool=answers", "method=POST", "status=200", "ms=90000", "outcome=answered"} {
			if !strings.Contains(logs.String(), want) {
				t.Fatalf("the log lacks %s: %s", want, logs)
			}
		}
		if strings.Contains(logs.String(), "answers.example.com") || strings.Contains(logs.String(), "why") {
			t.Fatalf("the log names the call's address or body: %s", logs)
		}
	})
}

// A caller that stops waiting ends the call, and the log says it went.
func TestAServedCallWhoseCallerStopsWaitingIsLoggedAsCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, logs := slowDesk(2 * time.Minute)
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(70*time.Second, cancel)
		got, err := d.callLent(ctx, slowLent, http.MethodPost, []byte(`{"question":"why"}`), nil)
		if err != nil || !got.Error {
			t.Fatalf("a call its caller left answered %+v %v", got, err)
		}
		for _, want := range []string{"level=WARN", "tool=answers", "status=0", "ms=70000", "outcome=canceled"} {
			if !strings.Contains(logs.String(), want) {
				t.Fatalf("the log lacks %s: %s", want, logs)
			}
		}
		if strings.Contains(logs.String(), "answers.example.com") {
			t.Fatalf("the log names the call's address: %s", logs)
		}
	})
}

func TestACallsOutcomeIsNamedByHowItEnded(t *testing.T) {
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range []struct {
		ctx  context.Context
		err  error
		want string
	}{
		{context.Background(), nil, CallAnswered},
		{context.Background(), &url.Error{Op: "Post", URL: "https://x", Err: context.DeadlineExceeded}, CallTimeout},
		{gone, &url.Error{Op: "Post", URL: "https://x", Err: context.Canceled}, CallCanceled},
		{context.Background(), io.ErrUnexpectedEOF, CallFailed},
	} {
		if got := CallOutcome(c.ctx, c.err); got != c.want {
			t.Errorf("%v: %s, want %s", c.err, got, c.want)
		}
	}
}
