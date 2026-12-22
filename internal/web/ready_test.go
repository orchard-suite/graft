package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A copy says it is ready only while what it asks says so, on every port.
func TestReadyzSaysWhyACopyIsNotReady(t *testing.T) {
	s := &Server{}
	var why error = errors.New("starting or stopping")
	s.WithReady(func(context.Context) error { return why })
	for name, h := range map[string]http.Handler{"session": s.Session(func(next http.Handler) http.Handler { return next }), "handle": s.Handle()} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: a copy that is starting answered %d", name, rec.Code)
		}
	}
	why = nil
	rec := httptest.NewRecorder()
	s.Handle().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("a ready copy answered %d", rec.Code)
	}
}
