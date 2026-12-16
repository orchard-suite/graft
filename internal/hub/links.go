package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/orchard-suite/platformkit/v3/orrery"

	"github.com/orchard-suite/graft/internal/program"
)

// What a template names that the catalog knows, its entry links (GRF-5009):
// its model, whose entry carries the prices a run's tokens cost
// (GRF-6007), and its image. Graft keeps no copy of either.

// entryTTL is how long an entry the catalog holds, or its absence, is kept
// as read.
const entryTTL = 5 * time.Minute

// The price fields of a model's entry, per million tokens of each kind.
const (
	priceInput      = "input_usd_per_million_tokens"
	priceOutput     = "output_usd_per_million_tokens"
	priceCacheRead  = "cache_read_usd_per_million_tokens"
	priceCacheWrite = "cache_write_usd_per_million_tokens"
)

var (
	// ErrNoEntry says the catalog has no entry for the thing, or the
	// program names no blueprint to look in.
	ErrNoEntry = errors.New("no entry in the catalog")
	// ErrNoPrice says a model's entry lacks a price for a kind of token.
	ErrNoPrice = errors.New("no price in the catalog")
)

// Tokens are a count of each kind of token a model is priced by.
type Tokens struct {
	Input, Output, CacheRead, CacheWrite int64
}

// ModelPrice is a model's price per million tokens of each kind, in US
// dollars, as its catalog entry gives it.
type ModelPrice struct {
	Input, Output, CacheRead, CacheWrite float64
}

// Cost is what t costs at p, in US dollars.
func (p ModelPrice) Cost(t Tokens) float64 {
	return (float64(t.Input)*p.Input + float64(t.Output)*p.Output + float64(t.CacheRead)*p.CacheRead + float64(t.CacheWrite)*p.CacheWrite) / 1e6
}

type entryRead struct {
	at  time.Time
	rec orrery.Record
	err error
}

// entry reads an entity the catalog holds, kept for entryTTL. It answers
// ErrNoEntry when the catalog has none, and any other error when the read
// failed; a failed read is never kept. Each read that finds no entry, or
// fails, is logged.
func (h *Hub) entry(ctx context.Context, entity string) (orrery.Record, error) {
	if entity == "" {
		return orrery.Record{}, ErrNoEntry
	}
	ref, err := orrery.ParseRef(entity)
	if err != nil {
		return orrery.Record{}, err
	}
	now := time.Now()
	h.mu.Lock()
	kept, ok := h.entries[entity]
	h.mu.Unlock()
	if ok && now.Sub(kept.at) < entryTTL {
		return kept.rec, kept.err
	}
	var rec orrery.Record
	err = h.machine.Call(ctx, http.MethodGet, "/v1/entities/"+url.PathEscape(ref.Blueprint)+"/"+url.PathEscape(ref.Key), nil, &rec)
	switch {
	case status(err) == http.StatusNotFound:
		err = ErrNoEntry
		h.log.Warn("no entry in the catalog", "entity", entity)
	case err != nil:
		h.log.Warn("catalog entry not read", "entity", entity, "error", err)
		return orrery.Record{}, fmt.Errorf("%s: %w", entity, err)
	}
	h.mu.Lock()
	h.entries[entity] = entryRead{at: now, rec: rec, err: err}
	h.mu.Unlock()
	return rec, err
}

// ModelPrice reads a model's price from its catalog entry. It answers
// ErrNoEntry when there is no entry, ErrNoPrice when the entry lacks a
// kind's price, and any other error when the read failed.
func (h *Hub) ModelPrice(ctx context.Context, model string) (ModelPrice, error) {
	rec, err := h.entry(ctx, h.prog.ModelEntity(model))
	if err != nil {
		return ModelPrice{}, err
	}
	var p ModelPrice
	for name, to := range map[string]*float64{priceInput: &p.Input, priceOutput: &p.Output, priceCacheRead: &p.CacheRead, priceCacheWrite: &p.CacheWrite} {
		v, ok := rec.Number(name)
		if !ok || v < 0 {
			h.log.Warn("model cost unknown: its catalog entry lacks a price", "model", model, "field", name)
			return ModelPrice{}, fmt.Errorf("%w: %s lacks %s", ErrNoPrice, model, name)
		}
		*to = v
	}
	return p, nil
}

// missingLinks says, for a template's test, which of its links the catalog
// has no entry for: a template runs without them, and a model with no
// entry or price leaves its runs' model cost unknown. A read that failed
// says nothing: it is no word on the link.
func (h *Hub) missingLinks(ctx context.Context, t *program.Template) string {
	var out string
	// The word strongest is priced from the model each run's install answers.
	if h.prog.Models.Blueprint != "" && t.Model != program.Strongest {
		switch _, err := h.ModelPrice(ctx, t.Model); {
		case errors.Is(err, ErrNoEntry):
			out += fmt.Sprintf("; its model %s has no entry in the catalog, so its runs' model cost is unknown", t.Model)
		case errors.Is(err, ErrNoPrice):
			out += fmt.Sprintf("; its model %s has no price in the catalog, so its runs' model cost is unknown", t.Model)
		}
	}
	if h.prog.Images.Blueprint != "" && t.Image != "" {
		if _, err := h.entry(ctx, h.prog.ImageEntity(t.Image)); errors.Is(err, ErrNoEntry) {
			out += fmt.Sprintf("; its image %s has no entry in the catalog", program.ImageKey(t.Image))
		}
	}
	return out
}
