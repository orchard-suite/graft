package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/orchard-suite/graft/internal/seal"
	. "github.com/orchard-suite/graft/internal/store"
)

func TestAPersonHasOneGrantAndAConsentKeepsWhereToSendThemBack(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	if err := s.PutGrant(ctx, "User@example.com", "", seal.Sealed{Data: "one"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutGrant(ctx, "user@example.com", "", seal.Sealed{Data: "two"}); err != nil {
		t.Fatal(err)
	}
	if g, err := s.Grant(ctx, "user@example.com", ""); err != nil || g == nil || g.Data != "two" {
		t.Fatalf("grant %+v %v", g, err)
	}
	if err := s.AskConsent(ctx, "st", Consent{Person: "user@example.com", Template: "goals", Back: "https://vantage.example.com/w/sales"}); err != nil {
		t.Fatal(err)
	}
	if c, err := s.TakeConsent(ctx, "st", time.Minute); err != nil || c.Back != "https://vantage.example.com/w/sales" || c.Template != "goals" {
		t.Fatalf("consent %+v %v", c, err)
	}
	if _, err := s.TakeConsent(ctx, "st", time.Minute); !errors.Is(err, ErrNotFound) {
		t.Fatal("a consent was answered twice")
	}
}

func TestAPersonHoldsAGrantAtEachProvider(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	if err := s.PutGrant(ctx, "user@example.com", "", seal.Sealed{Data: "estate"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutGrant(ctx, "user@example.com", "forge", seal.Sealed{Data: "forge"}); err != nil {
		t.Fatal(err)
	}
	if g, err := s.Grant(ctx, "user@example.com", "forge"); err != nil || g == nil || g.Data != "forge" {
		t.Fatalf("forge grant %+v %v", g, err)
	}
	if err := s.DropGrant(ctx, "user@example.com", "forge"); err != nil {
		t.Fatal(err)
	}
	if g, err := s.Grant(ctx, "user@example.com", ""); err != nil || g == nil || g.Data != "estate" {
		t.Fatalf("dropping the forge's grant took the estate's: %+v %v", g, err)
	}
	if err := s.AskConsent(ctx, "fs", Consent{Person: "user@example.com", Provider: "forge"}); err != nil {
		t.Fatal(err)
	}
	if c, err := s.TakeConsent(ctx, "fs", time.Minute); err != nil || c.Provider != "forge" {
		t.Fatalf("consent %+v %v", c, err)
	}
}
