package desk

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"time"
)

// Call outcomes, as a gate call's log line names them.
const (
	CallAnswered = "answered"
	CallTimeout  = "timeout"
	CallCanceled = "canceled"
	CallFailed   = "failed"
)

// CallOutcome names how a call the gate made for a tool ended: answered
// when the product answered, timeout when a wait on the way ran out,
// canceled when its caller stopped waiting, and failed for any other error.
func CallOutcome(ctx context.Context, err error) string {
	var timeout interface{ Timeout() bool }
	switch {
	case err == nil:
		return CallAnswered
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout():
		return CallTimeout
	case errors.Is(err, context.Canceled) || ctx.Err() != nil:
		return CallCanceled
	}
	return CallFailed
}

// LogCall logs how one call the gate made for a tool ended: the tool, the
// method, the product's status (0 where it gave none), how long it took,
// and its outcome. It never logs the call's address, query, body, or
// answer, which may hold what a person wrote.
func LogCall(ctx context.Context, log *slog.Logger, tool, method string, status int, took time.Duration, err error) {
	outcome := CallOutcome(ctx, err)
	attrs := []any{"tool", tool, "method", method, "status", status, "ms", took.Milliseconds(), "outcome", outcome}
	if outcome == CallAnswered {
		log.InfoContext(ctx, "gate call", attrs...)
		return
	}
	// A failed request's error names its address; only its cause is logged.
	var at *url.Error
	if errors.As(err, &at) {
		err = at.Err
	}
	log.WarnContext(ctx, "gate call", append(attrs, "error", firstLine(err.Error()))...)
}
