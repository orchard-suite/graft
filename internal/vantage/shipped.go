package vantage

import (
	"context"
	"net/http"

	"github.com/orchard-suite/graft/internal/program"
)

// Shipped reads the jobs and shelf tools the hub's release ships
// (ORC-0060 point 5), which the estate's files wire.
func (c *Client) Shipped(ctx context.Context) (*program.Shipped, error) {
	var out program.Shipped
	if err := c.do(ctx, http.MethodGet, "/jobs/shipped", nil, "", &out); err != nil {
		return nil, err
	}
	return &out, nil
}
