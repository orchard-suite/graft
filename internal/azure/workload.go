// Package azure signs Graft in as its pod's Azure workload identity: it
// trades the token Kubernetes projects into the pod for an Entra token for
// one scope. No key is kept anywhere.
package azure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// PostgresScope is the scope Azure Database for PostgreSQL takes tokens for.
const PostgresScope = "https://ossrdbms-aad.database.windows.net/.default"

// Workload is the pod's workload identity, as the webhook that projects
// its token describes it in the environment.
type Workload struct {
	TenantID  string
	ClientID  string
	TokenFile string
	// Authority is the sign-in host, ending in a slash.
	Authority string
	HTTP      *http.Client

	mu    sync.Mutex
	cache map[string]token
}

type token struct {
	value string
	until time.Time
}

// FromEnv reads the identity the workload identity webhook set on the pod.
func FromEnv() (*Workload, error) {
	w := &Workload{
		TenantID:  os.Getenv("AZURE_TENANT_ID"),
		ClientID:  os.Getenv("AZURE_CLIENT_ID"),
		TokenFile: os.Getenv("AZURE_FEDERATED_TOKEN_FILE"),
		Authority: os.Getenv("AZURE_AUTHORITY_HOST"),
	}
	if w.Authority == "" {
		w.Authority = "https://login.microsoftonline.com/"
	}
	if !strings.HasSuffix(w.Authority, "/") {
		w.Authority += "/"
	}
	var missing []string
	for name, v := range map[string]string{"AZURE_TENANT_ID": w.TenantID, "AZURE_CLIENT_ID": w.ClientID, "AZURE_FEDERATED_TOKEN_FILE": w.TokenFile} {
		if v == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("no workload identity on this pod: %s unset", strings.Join(missing, ", "))
	}
	return w, nil
}

// Assertion is the token Kubernetes projected into the pod, read fresh: it
// is rotated on disk.
func (w *Workload) Assertion() (string, error) {
	raw, err := os.ReadFile(w.TokenFile)
	if err != nil {
		return "", fmt.Errorf("workload identity token: %w", err)
	}
	return strings.TrimSpace(string(raw)), nil
}

// Token is an Entra token for scope, kept until five minutes before it
// ends.
func (w *Workload) Token(ctx context.Context, scope string) (string, error) {
	w.mu.Lock()
	if t, ok := w.cache[scope]; ok && time.Now().Before(t.until) {
		w.mu.Unlock()
		return t.value, nil
	}
	w.mu.Unlock()
	assertion, err := w.Assertion()
	if err != nil {
		return "", err
	}
	form := url.Values{
		"grant_type":            {"client_credentials"},
		"client_id":             {w.ClientID},
		"scope":                 {scope},
		"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
		"client_assertion":      {assertion},
	}
	t, err := Exchange(ctx, w.client(), w.Authority+url.PathEscape(w.TenantID)+"/oauth2/v2.0/token", form)
	if err != nil {
		return "", err
	}
	w.mu.Lock()
	if w.cache == nil {
		w.cache = map[string]token{}
	}
	w.cache[scope] = token{value: t.AccessToken, until: time.Now().Add(t.ExpiresIn - 5*time.Minute)}
	w.mu.Unlock()
	return t.AccessToken, nil
}

func (w *Workload) client() *http.Client {
	if w.HTTP != nil {
		return w.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// Granted is what a token endpoint answered.
type Granted struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    time.Duration
}

// Exchange posts one form to a token endpoint and reads its answer. An
// error carries the endpoint's error code, never a token.
func Exchange(ctx context.Context, client *http.Client, endpoint string, form url.Values) (Granted, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return Granted{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return Granted{}, err
	}
	defer resp.Body.Close()
	var body struct {
		AccessToken  string          `json:"access_token"`
		RefreshToken string          `json:"refresh_token"`
		ExpiresIn    json.RawMessage `json:"expires_in"`
		Error        string          `json:"error"`
		Codes        []int           `json:"error_codes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return Granted{}, fmt.Errorf("token endpoint answered %d: %w", resp.StatusCode, err)
	}
	if resp.StatusCode != http.StatusOK || body.AccessToken == "" {
		if body.Error == "" {
			body.Error = "no token"
		}
		return Granted{}, &Refusal{Status: resp.StatusCode, Code: body.Error, Codes: body.Codes}
	}
	secs := strings.Trim(string(body.ExpiresIn), `"`)
	var n int
	_, _ = fmt.Sscan(secs, &n)
	if n <= 0 {
		n = 3600
	}
	return Granted{AccessToken: body.AccessToken, RefreshToken: body.RefreshToken, ExpiresIn: time.Duration(n) * time.Second}, nil
}

// Refusal is a token endpoint that refused: its status and error code.
type Refusal struct {
	Status int
	Code   string
	Codes  []int
}

func (r *Refusal) Error() string {
	return fmt.Sprintf("the sign-in provider refused (%d): %s %v", r.Status, r.Code, r.Codes)
}

// Refused says err is a refusal with the error code code.
func Refused(err error, code string) bool {
	var r *Refusal
	return errors.As(err, &r) && r.Code == code
}
