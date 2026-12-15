package web

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// liveCalls counts the tool calls live sessions made on the gate.
var liveCalls, _ = otel.Meter("graft").Int64Counter("graft.live.tool_calls",
	metric.WithDescription("Tool calls live sessions made on the gate, by how each ended: succeeded, failed, refused, or waiting."))

// countLiveCall counts one tool call of a live session by how it ended.
func countLiveCall(ctx context.Context, state string) {
	switch state {
	case "succeeded", "refused", "waiting":
	default:
		state = "failed"
	}
	liveCalls.Add(ctx, 1, metric.WithAttributes(attribute.String("state", state)))
}
