package web

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/orchard-suite/platformkit/v3/guard"

	"github.com/orchard-suite/graft/internal/desk"
)

// Handle builds the handle port: what the agent's own `graft` CLI and its
// engine call from inside the sandbox, and what the hub's own agent calls
// for a live session. It trusts one thing, a secret: of an agent session
// that runs now, which names that request and nothing else, or of a live
// session open now, which names its person's tools and nothing else
// (ORC-0063). It is the gate: every tool call and model call leaves a
// sandbox through it, and it adds each one's authority after (GRF-2009).
// A live session has its tools here, and no evidence and no model.
func (s *Server) Handle() http.Handler { return s.logged(s.carried(s.handlePort())) }

func (s *Server) handlePort() *guard.Port {
	mux := guard.NewMux()
	mux.HandleFunc("GET /tools", s.liveGated(s.liveTools))
	mux.HandleFunc("POST /tools/{id}/call", s.liveGated(s.liveCall))
	// A file of the person's, as its own bytes (VAN-5028).
	mux.HandleFunc("GET /tools/{id}/file", s.liveGated(s.liveFile))
	mux.HandleFunc("PUT /tools/{id}/file", s.liveGated(s.liveFile))
	// The model's door: an agent session's engine calls the model here,
	// and the gate adds the credential (GRF-2009).
	mux.Handle("/model/", s.modelDoor())
	// A template's served tools, for a plain client in the sandbox
	// (GRF-2012).
	mux.Handle("/serve/", s.served())
	// A served tool whose product is not an MCP server, as one the gate
	// runs, for the session's Claude Code.
	mux.HandleFunc("POST /mcp/{tool}", s.servedMCP)
	mux.HandleFunc("GET /mcp/{tool}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusMethodNotAllowed) })
	// Sprout's own tools, for a conversation the hub's chat draws: the gate
	// hands each message to the hub under Graft's token (ORC-0063 point 11).
	mux.HandleFunc("POST /sprout/mcp", s.sproutMCP)
	mux.HandleFunc("GET /sprout/mcp", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusMethodNotAllowed) })
	// The forge, for the program's repositories: a run's fetch (GRF-2013),
	// a conversation's fetch and push (ORC-0077 point 7).
	mux.Handle("/forge/", s.forgeDoor())
	// The forge's API, where glab calls it (GRF-2016).
	mux.HandleFunc(desk.ForgeAPIPath, s.forgeAPI)
	// A managed identity's token, for the Azure command line: the gate's
	// stand-in, worth nothing past it (GRF-2009 point 3).
	mux.HandleFunc("GET /identity", s.identity)
	// A conversation's landing proof, signed with a key no sandbox holds.
	mux.HandleFunc("POST /sign", s.signDoor)
	mux.HandleFunc("GET /healthz", healthz)
	mux.HandleFunc("GET /readyz", s.readyz)
	return s.port(mux, guard.Config{Kind: guard.Machines, Key: handleKey, Public: []guard.Door{
		{Pattern: "GET /healthz", Why: "the cluster's probe has no key"},
		{Pattern: "GET /readyz", Why: "the cluster's probe has no key"},
		{Pattern: "GET /mcp/{tool}", Why: "says only that the method is not taken, as MCP asks"},
		{Pattern: "GET /sprout/mcp", Why: "says only that the method is not taken, as MCP asks"},
	}})
}

// handleKey is what a call on the handle port says it is: the secret, in
// whichever header its client sends one, or else the address it comes from,
// which a sandbox with no secret is known by. Each route judges it.
func handleKey(r *http.Request) string {
	for _, h := range []string{"Authorization", "X-Api-Key", "Private-Token", "X-Identity-Header"} {
		if v := r.Header.Get(h); v != "" {
			return v
		}
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return "address " + host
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
