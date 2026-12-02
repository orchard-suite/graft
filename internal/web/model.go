package web

import (
	"context"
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
	"github.com/orchard-suite/graft/internal/store"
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
	// Models are the models the program names: a metric labels a call by
	// one of them, and any other as "other", so its labels stay a fixed set.
	Models map[string]bool
}

var (
	modelCalls, _ = otel.Meter("graft").Int64Counter("graft.gate.model_calls",
		metric.WithDescription("Model calls the gate passed from a sandbox to the model provider, by how each was taken."))
	gateTokens, _ = otel.Meter("graft").Int64Counter("graft.gate.tokens",
		metric.WithDescription("Tokens the gate read from the model's answers, by model and kind (input, output, cache_read, cache_write)."))
	gateMetered, _ = otel.Meter("graft").Int64Counter("graft.gate.metered",
		metric.WithDescription("Model answers the gate read, by model and whether their usage was read (known) or not (unknown)."))
)

// modelLabel is a model as a metric labels it: one the program names, or
// other.
func (m *Model) modelLabel(model string) string {
	if m.Models[model] {
		return model
	}
	return "other"
}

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
		session, ok := s.fromSession(r)
		if !ok {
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
			// A message's answer is counted against the session's request
			// as it passes; nothing else the gate passes costs tokens.
			ModifyResponse: func(resp *http.Response) error {
				if path == "/v1/messages" {
					meterAnswer(resp, func(model string, t store.Tokens, known bool) { s.counted(r.Context(), session, model, t, known) })
				}
				return nil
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

// counted keeps what the gate read of one model call: against the
// session's request where the call names one, and in the metrics always.
func (s *Server) counted(ctx context.Context, session, model string, t store.Tokens, known bool) {
	ctx = context.WithoutCancel(ctx)
	label := s.model.modelLabel(model)
	usage := "unknown"
	if known {
		usage = "known"
		for kind, n := range map[string]int64{"input": t.Input, "output": t.Output, "cache_read": t.CacheRead, "cache_write": t.CacheWrite} {
			gateTokens.Add(ctx, n, metric.WithAttributes(attribute.String("model", label), attribute.String("kind", kind)))
		}
	}
	gateMetered.Add(ctx, 1, metric.WithAttributes(attribute.String("model", label), attribute.String("usage", usage)))
	if session == "" {
		// The shared engine's calls name no session: they are counted here
		// alone, and each run's record says the runtime saw more.
		return
	}
	if model == "" {
		model = "unknown"
	}
	if err := s.desk.CountCall(ctx, session, desk.ModelCall{Model: model, Tokens: t, Known: known}); err != nil {
		s.log.ErrorContext(ctx, "a model call's usage was not kept", "error", err)
	}
}

// fromSession says the call comes from an agent session that runs now,
// and answers whom the session is for: it carries that session's secret,
// or it comes from the address of a sandbox a session runs in. In the
// shared kind, a call from the pod's own loopback is taken too, and names
// no session.
func (s *Server) fromSession(r *http.Request) (string, bool) {
	if s.model.Shared {
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
				return "", true
			}
		}
	}
	secret, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if secret == "" {
		secret = r.Header.Get("X-Api-Key")
	}
	var owner string
	var err error
	if secret != "" {
		owner, err = s.desk.Session(r.Context(), secret)
	} else {
		// A sandbox claimed warm from a pool holds no secret: its address
		// is bound to its session while the session runs.
		host, _, splitErr := net.SplitHostPort(r.RemoteAddr)
		if splitErr != nil {
			return "", false
		}
		owner, err = s.desk.SessionAt(r.Context(), host)
	}
	if err != nil && !errors.Is(err, desk.ErrNoHandle) {
		s.log.ErrorContext(r.Context(), "session not read", "error", err)
	}
	return owner, err == nil
}
