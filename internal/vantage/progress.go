package vantage

import (
	"context"
	"net/http"
	"net/url"
)

// A served tool's call that shows on a live card in its conversation
// (ORC-0085): the gate tells the hub the call began, with how its card
// reads, and then each step the product tells as it works.

// Card is how a call reads on its live card: the tool, its label, the
// input it leads with and the input it shows as code, in what language,
// the product's own limit on one call, and the most the agent waits on
// it, both in milliseconds.
type Card struct {
	Tool  string `json:"tool"`
	Label string `json:"label"`
	Title string `json:"title,omitempty"`
	Shows string `json:"shows,omitempty"`
	As    string `json:"as,omitempty"`
	Limit int64  `json:"limit,omitempty"`
	Cap   int64  `json:"cap,omitempty"`
	// Product names the product as a person says it.
	Product string `json:"product,omitempty"`
}

// Step is one step a product told while a call ran: a line of words, how
// far along it is, how it went, the rows so far, the columns it masked,
// and a preview of the first rows.
type Step struct {
	Message  string   `json:"message"`
	Progress *float64 `json:"progress,omitempty"`
	Total    *float64 `json:"total,omitempty"`
	Tone     string   `json:"tone,omitempty"`
	Rows     *int64   `json:"rows,omitempty"`
	Masked   []string `json:"masked,omitempty"`
	Preview  *Preview `json:"preview,omitempty"`
}

// Preview is the first rows of what a call reads: its columns, and each
// row's cells in their order.
type Preview struct {
	Columns []string `json:"columns"`
	Rows    [][]any  `json:"rows"`
}

// Result is every row a call's answer held, as its tool's shelf entry
// names them: its columns, each row's cells in their order, and whether
// the product holds more than it answered.
type Result struct {
	Columns []string `json:"columns"`
	Rows    [][]any  `json:"rows"`
	More    bool     `json:"more"`
}

// Progress is one fact of a carded call: that it began, with its card,
// one step, or the rows its answer held.
type Progress struct {
	Card   *Card   `json:"card,omitempty"`
	Step   *Step   `json:"step,omitempty"`
	Result *Result `json:"result,omitempty"`
}

// ToolProgress tells the hub one fact of a conversation's carded call:
// `POST /sprout/shared/{id}/tools/{call}/progress`.
func (c *Client) ToolProgress(ctx context.Context, id, call string, p Progress) error {
	return c.do(ctx, http.MethodPost, "/sprout/shared/"+url.PathEscape(id)+"/tools/"+url.PathEscape(call)+"/progress", p, "", nil)
}

// ToolProgress keeps a carded call's fact on the fake.
func (f *Fake) ToolProgress(_ context.Context, id, call string, p Progress) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		return errDown
	}
	if f.progress == nil {
		f.progress = map[string][]Progress{}
	}
	f.progress[id+"/"+call] = append(f.progress[id+"/"+call], p)
	return nil
}

// Progressed is what the fake was told of a conversation's call, in order.
func (f *Fake) Progressed(id, call string) []Progress {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Progress(nil), f.progress[id+"/"+call]...)
}
