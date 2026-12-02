package seal

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAValueSealedWithAKeyFileOpensOnlyWithThatKey(t *testing.T) {
	dir := t.TempDir()
	write := func(name, key string) *File {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(key), 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := FromFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	a := write("a", strings.Repeat("ab", 32))
	b := write("b", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))))
	ctx := context.Background()
	s, err := Seal(ctx, a, []byte("refresh-token"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s.Data, "refresh") {
		t.Fatal("the value is kept as itself")
	}
	if got, err := Open(ctx, a, s); err != nil || string(got) != "refresh-token" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := Open(ctx, b, s); err != ErrOtherKey {
		t.Fatalf("another key opened it: %v", err)
	}
	s.Data = base64.StdEncoding.EncodeToString(append([]byte("x"), []byte(s.Data)...))
	if _, err := Open(ctx, a, s); err == nil {
		t.Fatal("a changed value opened")
	}
	if _, err := FromFile(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("no key file, and it sealed")
	}
}

func TestAKeyVaultKeyWrapsAndUnwrapsAndNeverLeavesTheVault(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	vault := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		var in struct{ Alg, Value string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		value, _ := base64.RawURLEncoding.DecodeString(in.Value)
		if in.Alg != "RSA-OAEP-256" || r.URL.Query().Get("api-version") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var out []byte
		switch {
		case strings.HasSuffix(r.URL.Path, "/wrapkey"):
			out, _ = rsa.EncryptOAEP(sha256.New(), rand.Reader, &priv.PublicKey, value, nil)
		case strings.HasSuffix(r.URL.Path, "/unwrapkey"):
			out, _ = rsa.DecryptOAEP(sha256.New(), rand.Reader, priv, value, nil)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"kid": "http://" + r.Host + "/keys/graft-seal/v2", "value": base64.RawURLEncoding.EncodeToString(out)})
	}))
	defer vault.Close()
	kv := &KeyVault{KeyURL: vault.URL + "/keys/graft-seal", Token: func(_ context.Context, scope string) (string, error) {
		if scope != KeyVaultScope {
			t.Errorf("scope %s", scope)
		}
		return "vault-token", nil
	}}
	ctx := context.Background()
	s, err := Seal(ctx, kv, []byte("refresh-token"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Open(ctx, kv, s)
	if err != nil || string(got) != "refresh-token" {
		t.Fatalf("%q %v", got, err)
	}
	if len(calls) != 2 || !strings.HasPrefix(calls[0], "POST /keys/graft-seal/wrapkey Bearer vault-token") || !strings.HasPrefix(calls[1], "POST /keys/graft-seal/v2/unwrapkey") {
		t.Fatalf("calls %q", calls)
	}
}
