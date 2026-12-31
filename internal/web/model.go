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
	"time"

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
		session, ok := s.fromSession(r)
		if !ok {
			count("refused")
			s.log.WarnContext(r.Context(), "model call refused: no session's secret")
			writeError(w, http.StatusUnauthorized, "no agent session is running under this secret")
			return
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
		if r.Method == http.MethodPost {
			if why := modelAsk(r); why != "" {
				count("refused")
				s.log.WarnContext(r.Context(), "model call refused: "+why, "request", session)
				writeModelError(w, http.StatusBadRequest, "The gate does not pass this call: "+why+".")
				return
			}
		}
		if path == "/v1/messages" && session != "" {
			// The gate holds the run to its budget: once it is spent, the
			// next call is refused in the model's own words, and the run
			// ends at it (GRF-4001).
			if err := s.desk.Admit(r.Context(), session); desk.IsSpent(err) {
				count("budget")
				writeModelError(w, http.StatusBadRequest, err.Error())
				return
			} else if err != nil {
				count("failed")
				s.log.ErrorContext(r.Context(), "the run's budget could not be read", "error", err)
				writeModelError(w, http.StatusServiceUnavailable, "Graft could not read this run's budget.")
				return
			}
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
		// Each call says how long the model took to begin and to end, so a
		// conversation that waits can be told from one the model holds.
		start, status, first := time.Now(), 0, time.Duration(0)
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
				// The gate reads each answer's usage as it passes, so it must
				// pass plain: the gate's own transport asks for it compressed
				// and opens it, where the engine's ask would pass it sealed.
				pr.Out.Header.Del("Accept-Encoding")
				if strings.EqualFold(s.model.Header, "authorization") {
					pr.Out.Header.Set("Authorization", "Bearer "+credential)
					if strings.HasPrefix(credential, oauthPrefix) {
						pr.Out.Header.Set("Anthropic-Beta", withBeta(pr.Out.Header.Get("Anthropic-Beta"), oauthBeta))
					}
				} else {
					pr.Out.Header.Set(s.model.Header, credential)
				}
			},
			// A message's answer is counted against the session's request
			// as it passes; nothing else the gate passes costs tokens.
			ModifyResponse: func(resp *http.Response) error {
				status, first = resp.StatusCode, time.Since(start)
				if path == "/v1/messages" {
					var found func([]string)
					if session != "" {
						found = func(urls []string) { s.desk.Found(r.Context(), session, urls) }
					}
					meterAnswer(resp, func(model string, t store.Tokens, known bool) { s.counted(r.Context(), session, model, t, known) }, found)
				}
				return nil
			},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				status = http.StatusBadGateway
				s.log.WarnContext(r.Context(), "model call failed at the gate", "error", err)
				writeError(w, http.StatusBadGateway, "the model did not answer")
			},
		}
		count("passed")
		proxy.ServeHTTP(w, r)
		s.log.InfoContext(r.Context(), "model call", "path", path, "request", session, "status", status, "first_ms", first.Milliseconds(), "ms", time.Since(start).Milliseconds())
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

// A Claude subscription's token (claude setup-token) is a bearer token the
// provider takes only with its OAuth beta, which an engine that holds no
// key never sends: the gate adds it with the token.
const (
	oauthPrefix = "sk-ant-oat"
	oauthBeta   = "oauth-2025-04-20"
)

// withBeta is a beta header's list with beta in it.
func withBeta(list, beta string) string {
	for _, b := range strings.Split(list, ",") {
		if strings.TrimSpace(b) == beta {
			return list
		}
	}
	if strings.TrimSpace(list) == "" {
		return beta
	}
	return list + "," + beta
}

// fromSession says the call comes from an agent session that runs now,
// and answers whom the session is for: it carries that session's secret,
// or it comes from the address of a sandbox a session runs in. A sandbox
// claimed warm from a pool holds no secret, and its engine presents a key
// that is none; its address is bound to its session while the session
// runs. In the shared kind, a call from the pod's own loopback that names
// no session is taken too.
func (s *Server) fromSession(r *http.Request) (string, bool) {
	secret := bearerOf(r)
	if secret == "" {
		secret = r.Header.Get("X-Api-Key")
	}
	owner, err := s.desk.Session(r.Context(), secret)
	host, _, splitErr := net.SplitHostPort(r.RemoteAddr)
	if errors.Is(err, desk.ErrNoHandle) && splitErr == nil {
		owner, err = s.desk.SessionAt(r.Context(), host)
	}
	if errors.Is(err, desk.ErrNoHandle) && s.model != nil && s.model.Shared && splitErr == nil {
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return "", true
		}
	}
	if err != nil && !errors.Is(err, desk.ErrNoHandle) {
		s.log.ErrorContext(r.Context(), "session not read", "error", err)
	}
	return owner, err == nil
}

// writeModelError answers in the model provider's own error shape, so the
// engine shows the words and ends the turn.
func writeModelError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"type": "error", "error": map[string]string{"type": "invalid_request_error", "message": msg}})
}
