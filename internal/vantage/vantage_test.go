package vantage

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestATokenThatSignsInNoAgentIsRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/workspaces") {
			fmt.Fprint(w, `{"workspaces":[{"slug":"acme"}]}`)
			return
		}
		fmt.Fprint(w, `{"userId":"u1","agent":null}`)
	}))
	defer srv.Close()
	if err := New(srv.URL, "vat_test").Open(context.Background()); err == nil || !strings.Contains(err.Error(), "signs in no agent") {
		t.Fatalf("opened with a token that signs in no agent: %v", err)
	}
}

func TestAHubFromBeforeTheListOfTemplatesIsToldFromARefusal(t *testing.T) {
	status := http.StatusNotFound
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/api/v1/runtime/templates" {
			t.Errorf("the list went to %s %s", r.Method, r.URL.Path)
		}
		http.Error(w, "{}", status)
	}))
	defer srv.Close()
	c := New(srv.URL, "vat_test")
	if err := c.Announce(context.Background(), Templates{}); !errors.Is(err, ErrNoList) {
		t.Fatalf("an older hub: %v", err)
	}
	status = http.StatusForbidden
	if err := c.Announce(context.Background(), Templates{}); err == nil || errors.Is(err, ErrNoList) {
		t.Fatalf("a refusal: %v", err)
	}
}
