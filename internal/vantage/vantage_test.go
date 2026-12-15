package vantage

import (
	"context"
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
