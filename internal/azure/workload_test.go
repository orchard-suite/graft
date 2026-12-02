package azure

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestTheWorkloadTradesItsProjectedTokenOnceAScope(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = r.ParseForm()
		if r.URL.Path != "/tenant-1/oauth2/v2.0/token" || r.Form.Get("client_id") != "client-1" || r.Form.Get("client_assertion") != "projected" ||
			r.Form.Get("scope") != PostgresScope || r.Form.Get("grant_type") != "client_credentials" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_request"}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"db-token","expires_in":3599}`))
	}))
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("projected\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AZURE_TENANT_ID", "tenant-1")
	t.Setenv("AZURE_CLIENT_ID", "client-1")
	t.Setenv("AZURE_FEDERATED_TOKEN_FILE", file)
	t.Setenv("AZURE_AUTHORITY_HOST", srv.URL)
	w, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		tok, err := w.Token(context.Background(), PostgresScope)
		if err != nil || tok != "db-token" {
			t.Fatalf("%q %v", tok, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("asked %d times", calls.Load())
	}
	if _, err := w.Token(context.Background(), "https://other/.default"); !Refused(err, "invalid_request") {
		t.Fatalf("want the refusal, got %v", err)
	}
}

func TestAPodWithNoWorkloadIdentityIsNamed(t *testing.T) {
	t.Setenv("AZURE_TENANT_ID", "")
	t.Setenv("AZURE_CLIENT_ID", "")
	t.Setenv("AZURE_FEDERATED_TOKEN_FILE", "")
	if _, err := FromEnv(); err == nil {
		t.Fatal("signed in with no identity")
	}
}
