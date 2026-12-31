package desk

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/orchard-suite/graft/internal/program"
)

// Every agent conversation is one kind of thing (ORC-0077 points 1 and 2):
// a person's conversation, a job, and a Sprout chat each start from a template,
// in a sandbox of their own, through startConversation. The agent runs
// inside it with a shell and files; no two conversations share a process
// or a disk.

var sandboxStart, _ = otel.Meter("graft").Float64Histogram("graft.sandbox.start",
	metric.WithDescription("Seconds from asking for a conversation's sandbox until it answered, by outcome and stage: the time a warm pool would save."),
	metric.WithUnit("s"))

// startConversation opens one conversation's sandbox, from its template
// where it runs on one, and times the start.
func (d *Desk) startConversation(ctx context.Context, f BoxFor, t *program.Template) (*Box, error) {
	asked := d.now()
	box, err := d.openBox(ctx, f, t)
	outcome := "started"
	if err != nil {
		outcome = "failed"
	}
	sandboxStart.Record(ctx, d.now().Sub(asked).Seconds(), metric.WithAttributes(attribute.String("outcome", outcome), attribute.String("stage", f.Stage)))
	return box, err
}
