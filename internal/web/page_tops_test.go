package web

import (
	"context"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/orchard-suite/platformkit/v3/pagetops"

	"github.com/orchard-suite/graft/internal/store"
)

// What each page is for starts at its top, and stays there (ORC-4030).
// PAGE_TOPS=write saves page-tops.json, and PAGE_TOPS_SHOTS=<folder> keeps a
// picture of each page.
func TestPageTops(t *testing.T) {
	s := newSite(t)
	for name, usd := range map[string]float64{"briefing": 12.5, "writer": 4, "triage": 0.5} {
		if err := s.st.AddAgentRun(context.Background(), &store.AgentRun{Request: store.TemplateRequest(name), Stage: store.SpendWork, Model: "claude-haiku", Cost: store.CostReported, CostUSD: usd}); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(s.session)
	defer srv.Close()
	pagetops.Check(t, pagetops.Config{
		Base:    srv.URL,
		File:    "page-tops.json",
		Headers: map[string]string{"X-Forwarded-Email": "lead@example.com"},
		Views:   pagetops.MustNames(t, "static/index.html", `<section id="(\w+)"`),
		Write:   os.Getenv("PAGE_TOPS") == "write",
		Shots:   os.Getenv("PAGE_TOPS_SHOTS"),
		Chrome:  os.Getenv("CHROME_PATH"),
	})
}
