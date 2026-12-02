// Package seal keeps what Graft must hold for a person sealed (GRF-2009):
// each grant is encrypted with a key of its own, and that key is wrapped
// by a key the estate's vault keeps. A copy of the database alone opens
// nothing. Graft reaches the vault through an adapter: a key in Azure Key
// Vault that never leaves it, or a key file for an estate with none.
package seal

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Wrapper wraps and unwraps a data key with the vault's key.
type Wrapper interface {
	// Name says which key wraps, so a grant sealed under another is known.
	Name() string
	Wrap(ctx context.Context, key []byte) ([]byte, error)
	Unwrap(ctx context.Context, wrapped []byte) ([]byte, error)
}

// Sealed is one sealed value as Graft keeps it.
type Sealed struct {
	Key  string `json:"key"`
	Data string `json:"data"`
	Wrap string `json:"wrap"`
}

// ErrOtherKey is a value sealed under a key this Graft no longer holds.
var ErrOtherKey = errors.New("sealed under another key")

// Seal encrypts plain with a fresh data key, and wraps the data key.
func Seal(ctx context.Context, w Wrapper, plain []byte) (Sealed, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return Sealed{}, err
	}
	gcm, err := aead(key)
	if err != nil {
		return Sealed{}, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return Sealed{}, err
	}
	wrapped, err := w.Wrap(ctx, key)
	if err != nil {
		return Sealed{}, fmt.Errorf("wrap the data key: %w", err)
	}
	data := gcm.Seal(nonce, nonce, plain, []byte(w.Name()))
	return Sealed{Key: w.Name(), Data: base64.StdEncoding.EncodeToString(data), Wrap: base64.StdEncoding.EncodeToString(wrapped)}, nil
}

// Open unwraps the data key and decrypts.
func Open(ctx context.Context, w Wrapper, s Sealed) ([]byte, error) {
	if s.Key != w.Name() {
		return nil, ErrOtherKey
	}
	wrapped, err := base64.StdEncoding.DecodeString(s.Wrap)
	if err != nil {
		return nil, err
	}
	data, err := base64.StdEncoding.DecodeString(s.Data)
	if err != nil {
		return nil, err
	}
	key, err := w.Unwrap(ctx, wrapped)
	if err != nil {
		return nil, fmt.Errorf("unwrap the data key: %w", err)
	}
	gcm, err := aead(key)
	if err != nil {
		return nil, err
	}
	if len(data) < gcm.NonceSize() {
		return nil, errors.New("sealed value too short")
	}
	return gcm.Open(nil, data[:gcm.NonceSize()], data[gcm.NonceSize():], []byte(s.Key))
}

func aead(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// File wraps with a 32-byte key read from a file, such as one an estate's
// vault mounts into Graft's container. It is named by the key's digest.
type File struct {
	key []byte
}

// FromFile reads the key: 32 bytes, raw, hex, or base64.
func FromFile(path string) (*File, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("seal key: %w", err)
	}
	text := strings.TrimSpace(string(raw))
	for _, decode := range []func(string) ([]byte, error){hex.DecodeString, base64.StdEncoding.DecodeString} {
		if k, err := decode(text); err == nil && len(k) == 32 {
			return &File{key: k}, nil
		}
	}
	if len(raw) == 32 {
		return &File{key: raw}, nil
	}
	return nil, fmt.Errorf("seal key %s: want 32 bytes, raw, hex, or base64", path)
}

func (f *File) Name() string {
	sum := sha256.Sum256(f.key)
	return "file:" + hex.EncodeToString(sum[:6])
}

func (f *File) Wrap(_ context.Context, key []byte) ([]byte, error) {
	gcm, err := aead(f.key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, key, nil), nil
}

func (f *File) Unwrap(_ context.Context, wrapped []byte) ([]byte, error) {
	gcm, err := aead(f.key)
	if err != nil {
		return nil, err
	}
	if len(wrapped) < gcm.NonceSize() {
		return nil, errors.New("wrapped key too short")
	}
	return gcm.Open(nil, wrapped[:gcm.NonceSize()], wrapped[gcm.NonceSize():], nil)
}

// TokenSource gives a bearer token for a scope.
type TokenSource func(ctx context.Context, scope string) (string, error)

// KeyVaultScope is the scope Azure Key Vault takes tokens for.
const KeyVaultScope = "https://vault.azure.net/.default"

// KeyVault wraps with a key in Azure Key Vault, which never leaves it: a
// data key goes in and comes back wrapped, with RSA-OAEP-256.
type KeyVault struct {
	// KeyURL is the key's address, with or without its version, such as
	// https://example.vault.azure.net/keys/graft-seal.
	KeyURL string
	Token  TokenSource
	HTTP   *http.Client
}

func (k *KeyVault) Name() string { return "keyvault:" + strings.TrimRight(k.KeyURL, "/") }

func (k *KeyVault) Wrap(ctx context.Context, key []byte) ([]byte, error) {
	var out struct {
		Kid   string `json:"kid"`
		Value string `json:"value"`
	}
	if err := k.call(ctx, "wrapkey", key, &out); err != nil {
		return nil, err
	}
	// The key's version that wrapped it goes with the value, so a key
	// rotated in the vault still unwraps what its older version wrapped.
	return json.Marshal(wrapped{Kid: out.Kid, Value: out.Value})
}

type wrapped struct {
	Kid   string `json:"kid"`
	Value string `json:"value"`
}

func (k *KeyVault) Unwrap(ctx context.Context, raw []byte) ([]byte, error) {
	var w wrapped
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, err
	}
	value, err := base64.RawURLEncoding.DecodeString(w.Value)
	if err != nil {
		return nil, err
	}
	var out struct {
		Value string `json:"value"`
	}
	if err := k.callAt(ctx, w.Kid, "unwrapkey", value, &out); err != nil {
		return nil, err
	}
	return base64.RawURLEncoding.DecodeString(out.Value)
}

func (k *KeyVault) call(ctx context.Context, op string, value []byte, out any) error {
	return k.callAt(ctx, k.KeyURL, op, value, out)
}

func (k *KeyVault) callAt(ctx context.Context, keyURL, op string, value []byte, out any) error {
	u, err := url.Parse(strings.TrimRight(keyURL, "/") + "/" + op)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(strings.TrimRight(keyURL, "/"), strings.TrimRight(vaultOf(k.KeyURL), "/")) {
		return fmt.Errorf("key %s is not in the vault Graft was given", keyURL)
	}
	u.RawQuery = "api-version=7.4"
	body, _ := json.Marshal(map[string]string{"alg": "RSA-OAEP-256", "value": base64.RawURLEncoding.EncodeToString(value)})
	tok, err := k.Token(ctx, KeyVaultScope)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	client := k.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return fmt.Errorf("key vault %s answered %d: %s", op, resp.StatusCode, e.Error.Code)
	}
	return json.Unmarshal(raw, out)
}

// vaultOf is the vault a key's address is in.
func vaultOf(keyURL string) string {
	u, err := url.Parse(keyURL)
	if err != nil {
		return keyURL
	}
	return u.Scheme + "://" + u.Host
}
