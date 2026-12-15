package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/store"
)

// Handle builds the handle port: what the agent's own `graft` CLI and its
// engine call from inside the sandbox, and what the hub's own agent calls
// for a live session. It trusts one thing, a secret: of an agent session
// that runs now, which names that request and nothing else, or of a live
// session open now, which names its person's tools and nothing else
// (ORC-0063). It is the gate: every tool call and model call leaves a
// sandbox through it, and it adds each one's authority after (GRF-2009).
// A live session has its tools here, and no evidence and no model; a
// Sprout seat has its model and its computer (GRF-1004).
func (s *Server) Handle() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tools", s.gated(s.handleTools, s.liveTools))
	mux.HandleFunc("POST /tools/{id}/call", s.gated(s.handleCall, s.liveCall))
	mux.HandleFunc("POST /evidence", s.handled(s.handleEvidence))
	// The model's door: an agent session's engine calls the model here,
	// and the gate adds the credential (GRF-2009).
	mux.Handle("/model/", s.modelDoor())
	// A template's served tools, for a plain client in the sandbox
	// (GRF-2012).
	mux.Handle("/serve/", s.served())
	// The forge, for the program's repositories: a run's fetch (GRF-2013),
	// a conversation's fetch and push (ORC-0077 point 7).
	mux.Handle("/forge/", s.forgeDoor())
	// A conversation's landing proof, signed with a key no sandbox holds.
	mux.HandleFunc("POST /sign", s.signDoor)
	// A Sprout seat's computer, under the seat's secret (GRF-1004). It
	// answers each message and opens no stream.
	mux.HandleFunc("POST /computer", s.computer)
	mux.HandleFunc("GET /computer", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusMethodNotAllowed) })
	mux.HandleFunc("GET /healthz", healthz)
	return s.logged(mux)
}

// handled finds the request a handle secret serves before the handler runs.
func (s *Server) handled(next func(http.ResponseWriter, *http.Request, *store.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		secret, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		req, err := s.desk.ByHandle(r.Context(), secret)
		if errors.Is(err, desk.ErrNoHandle) {
			s.log.WarnContext(r.Context(), "handle refused", "route", r.Pattern)
			writeError(w, http.StatusUnauthorized, "no request is being worked under this handle")
			return
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		next(w, r, req)
	}
}

func (s *Server) handleTools(w http.ResponseWriter, r *http.Request, req *store.Request) {
	list, err := s.desk.Tools(r.Context(), req)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleCall(w http.ResponseWriter, r *http.Request, req *store.Request) {
	var in struct {
		Env    string         `json:"env"`
		Inputs map[string]any `json:"inputs"`
	}
	// A hub tool's call may carry a file in base64, which runs a third longer than the file.
	if err := json.NewDecoder(io.LimitReader(r.Body, int64(desk.MaxToolFile)/3*4+jsonMax)).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "the body must be JSON")
		return
	}
	res, err := s.desk.CallTool(r.Context(), req, r.PathValue("id"), in.Env, in.Inputs)
	if errors.Is(err, desk.ErrNoTool) {
		s.log.WarnContext(r.Context(), "tool call refused", "request", req.ID, "tool", r.PathValue("id"), "reason", err.Error())
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		s.log.ErrorContext(r.Context(), "tool call failed", "request", req.ID, "tool", r.PathValue("id"), "error", err)
		writeError(w, http.StatusBadGateway, "the tool could not be called")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleEvidence(w http.ResponseWriter, r *http.Request, req *store.Request) {
	var in struct {
		Ref  string `json:"ref"`
		Note string `json:"note"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	n, err := s.desk.AddEvidence(r.Context(), req, in.Ref, in.Note)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]int{"evidence": n})
}

// consent sends a person through the sign-in provider for their one pass
// (GRF-5013). The hub sends a person's page here on their first visit
// while Graft holds no grant for them, with `silent=1`, the `person` it
// is for, and where to send them back in `return`. It reads no identity
// from Graft's front door.
func (s *Server) consent(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	u, err := s.desk.ConsentURL(r.Context(), desk.Ask{Person: q.Get("person"), Template: r.PathValue("template"), Back: q.Get("return"), Silent: q.Get("silent") == "1"})
	switch {
	case errors.Is(err, desk.ErrNoTool):
		writeError(w, http.StatusNotFound, "no such template acts for a person")
		return
	case errors.Is(err, desk.ErrNoReturn):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case errors.Is(err, desk.ErrNoSignIn):
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	case err != nil:
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, u, http.StatusFound)
}

// consentCallback takes the sign-in provider's answer: it keeps the grant,
// and sends the person back where they came from, with `graft=granted`,
// `graft=declined`, or `graft=refused` and a `reason`, or answers on this
// page when they came from none. An admin's consent for the whole
// organization comes back here too, since the provider returns every
// answer to Graft's one address; the provider already holds that grant,
// so Graft only says so.
func (s *Server) consentCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if strings.EqualFold(q.Get("admin_consent"), "true") && q.Get("error") == "" {
		s.log.InfoContext(r.Context(), "an admin consented for the organization", "tenant", q.Get("tenant"))
		writeText(w, http.StatusOK, "Done. Your organization's consent is recorded. Each person passes by themselves, with no prompt, on their next visit to the hub.")
		return
	}
	if e := q.Get("error"); e != "" {
		why, declined := providerAnswer(q)
		c := s.desk.Declined(r.Context(), q.Get("state"))
		if declined {
			s.log.InfoContext(r.Context(), "consent declined", "error", e, "why", why)
			if c.Back != "" {
				http.Redirect(w, r, backTo(c.Back, "declined", "you did not pass the sign-in"), http.StatusFound)
				return
			}
			writeText(w, http.StatusOK, "You did not pass the sign-in, so nothing acts for you.")
			return
		}
		s.log.WarnContext(r.Context(), "consent refused by the sign-in provider", "error", e, "why", why)
		if c.Back != "" {
			http.Redirect(w, r, backTo(c.Back, "refused", "the sign-in provider refused: "+why), http.StatusFound)
			return
		}
		writeText(w, http.StatusForbidden, "The sign-in provider did not let you pass, so nothing acts for you yet. It said: "+why)
		return
	}
	c, err := s.desk.Consented(r.Context(), q.Get("state"), q.Get("code"))
	switch {
	case err != nil && c.Back != "":
		s.log.InfoContext(r.Context(), "consent refused; the person is sent back", "error", err)
		http.Redirect(w, r, backTo(c.Back, "refused", err.Error()), http.StatusFound)
		return
	case errors.Is(err, desk.ErrConsentRefused):
		s.log.InfoContext(r.Context(), "consent refused", "error", err, "state", q.Get("state") != "", "code", q.Get("code") != "")
		writeText(w, http.StatusForbidden, err.Error())
		return
	case err != nil:
		s.fail(w, r, err)
		return
	case c.Back != "":
		http.Redirect(w, r, backTo(c.Back, "granted", ""), http.StatusFound)
		return
	}
	writeText(w, http.StatusOK, "Done. Agents may now act for you on what their jobs and items ask, and nothing more. Runs that waited for you go on by themselves. You can close this page; you take it back at your sign-in provider.")
}

// providerAnswer reads an error the sign-in provider sent back: its reason,
// the first line of its description or else its code, and whether the
// person declined. Only access_denied that the person chose is a decline:
// no description, the subcode cancel, or Entra's AADSTS65004. Any other
// error, such as a consent only an admin may give, is the provider's refusal.
func providerAnswer(q url.Values) (why string, declined bool) {
	e, desc := q.Get("error"), strings.TrimSpace(q.Get("error_description"))
	why = e
	if line, _, _ := strings.Cut(desc, "\n"); strings.TrimSpace(line) != "" {
		why = strings.TrimSpace(line)
	}
	declined = e == "access_denied" && (desc == "" || q.Get("error_subcode") == "cancel" || strings.Contains(desc, "AADSTS65004"))
	return why, declined
}

// backTo is where a person goes back to after their pass, saying how it
// went.
func backTo(back, how, reason string) string {
	u, err := url.Parse(back)
	if err != nil {
		return back
	}
	q := u.Query()
	q.Set("graft", how)
	if reason != "" {
		q.Set("reason", reason)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func writeText(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(text + "\n"))
}
