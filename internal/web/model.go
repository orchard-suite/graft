package web

import (
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/orchard-suite/graft/internal/desk"
)

// Model is the model's door on the handle port (GRF-2009). No model
// credential is in a sandbox: its engine calls this port, under the secret
// of the session it runs, and Graft adds the credential after the call has
// left the sandbox. Only the model's messages and models are reached.
type Model struct {
	// Upstream is the model provider's API.
	Upstream *url.URL
	// KeyFile holds the credential, read on every call so it may rotate.
	KeyFile string
	// Header carries it: x-api-key, or authorization as a bearer token.
	Header string
	// Shared says every session runs in the one engine beside Graft, on
	// its loopback, which presents no session's secret: a call from the
	// loopback is taken.
	Shared bool
}

var modelCalls, _ = otel.Meter("graft").Int64Counter("graft.gate.model_calls",
	metric.WithDescription("Model calls the gate passed from a sandbox to the model provider, by how each was taken."))

// modelPaths are the model's paths a sandbox may reach.
func modelPath(method, path string) bool {
	switch {
	case method == http.MethodPost && (path == "/v1/messages" || path == "/v1/messages/count_tokens"):
		return true
	case method == http.MethodGet && (path == "/v1/models" || strings.HasPrefix(path, "/v1/models/")):
		return true
	}
	return false
}

// WithModel opens the model's door on the handle port.
func (s *Server) WithModel(m *Model) { s.model = m }

func (s *Server) modelDoor() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count := func(how string) {
			modelCalls.Add(r.Context(), 1, metric.WithAttributes(attribute.String("outcome", how)))
		}
		if s.model == nil {
			count("off")
			writeError(w, http.StatusServiceUnavailable, "this Graft has no model set")
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/model")
		if !modelPath(r.Method, path) {
			count("refused")
			writeError(w, http.StatusNotFound, "the gate passes the model's messages alone")
			return
		}
		if !s.fromSession(r) {
			count("refused")
			s.log.WarnContext(r.Context(), "model call refused: no session's secret")
			writeError(w, http.StatusUnauthorized, "no agent session is running under this secret")
			return
		}
		key, err := os.ReadFile(s.model.KeyFile)
		credential := strings.TrimSpace(string(key))
		if err != nil || credential == "" {
			count("failed")
			s.log.ErrorContext(r.Context(), "the model's credential could not be read", "error", err)
			writeError(w, http.StatusServiceUnavailable, "the gate holds no model credential")
			return
		}
		up := s.model.Upstream
		proxy := &httputil.ReverseProxy{
			FlushInterval: -1,
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(up)
				pr.Out.URL.Path = strings.TrimRight(up.Path, "/") + path
				pr.Out.URL.RawPath = ""
				pr.Out.Host = up.Host
				for _, h := range []string{"Authorization", "X-Api-Key", "Cookie", "Proxy-Authorization"} {
					pr.Out.Header.Del(h)
				}
				if strings.EqualFold(s.model.Header, "authorization") {
					pr.Out.Header.Set("Authorization", "Bearer "+credential)
				} else {
					pr.Out.Header.Set(s.model.Header, credential)
				}
			},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				s.log.WarnContext(r.Context(), "model call failed at the gate", "error", err)
				writeError(w, http.StatusBadGateway, "the model did not answer")
			},
		}
		count("passed")
		proxy.ServeHTTP(w, r)
	})
}

// fromSession says the call comes from an agent session that runs now:
// it carries that session's secret, it comes from the address of a
// sandbox a session runs in, or, in the shared kind, it comes from the
// pod's own loopback.
func (s *Server) fromSession(r *http.Request) bool {
	if s.model.Shared {
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
				return true
			}
		}
	}
	secret, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if secret == "" {
		secret = r.Header.Get("X-Api-Key")
	}
	var err error
	if secret != "" {
		_, err = s.desk.Session(r.Context(), secret)
	} else {
		// A sandbox claimed warm from a pool holds no secret: its address
		// is bound to its session while the session runs.
		host, _, splitErr := net.SplitHostPort(r.RemoteAddr)
		if splitErr != nil {
			return false
		}
		_, err = s.desk.SessionAt(r.Context(), host)
	}
	if err != nil && !errors.Is(err, desk.ErrNoHandle) {
		s.log.ErrorContext(r.Context(), "session not read", "error", err)
	}
	return err == nil
}
