// Package web serves Graft's three ports. The page's port trusts the
// front door's headers. The handle port, on loopback, trusts only the
// secret of a session that runs now. The events port trusts its senders'
// tokens alone. No port reads another's credential.
package web

import (
	"context"
	"crypto/tls"
	"embed"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/orchard-suite/platformkit/v3/door"
	"github.com/orchard-suite/platformkit/v3/guard"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/program"
	"github.com/orchard-suite/graft/internal/store"
)

//go:embed static
var static embed.FS

// Desk is what the ports ask of the desk.
type Desk interface {
	Session(ctx context.Context, secret string) (string, error)
	SessionAt(ctx context.Context, address string) (string, error)
	// Admin says the person is one of the program's admins (GRF-2011).
	Admin(ctx context.Context, person string) (bool, error)
	// Lend gives a served call its tool's authority (GRF-2012).
	Lend(ctx context.Context, session, tool, method, at, query string) (*desk.Lent, error)
	Bridge(ctx context.Context, lent *desk.Lent, method string, rpc desk.RPC, body []byte) (desk.Bridged, error)
	// ServedTool and CallServed are a served tool as an MCP server the
	// gate runs, for a product that is not one.
	ServedTool(ctx context.Context, session, id string) (*program.TemplateTool, error)
	// CardFeed is the live card of a carded call, or nil (ORC-0085).
	CardFeed(ctx context.Context, session, id, call string, input map[string]any) *desk.Feed
	CallServed(ctx context.Context, session, id string, args map[string]any) (desk.ServedAnswer, error)
	// CallServedMachine calls a workspace job's served machine tool through
	// the hub's tool door as its template's agent (GRF-2018).
	CallServedMachine(ctx context.Context, session, id string, inputs map[string]any) (*desk.ToolResult, error)
	// SproutMCP hands a message of a session's Sprout tools to the hub.
	SproutMCP(ctx context.Context, session string, message []byte) ([]byte, error)
	// FetchPublic and Found are a tool that reads the public web, which
	// fetches only an address the conversation holds from outside its
	// agent (GRF-2015), and the addresses a model's web search found.
	FetchPublic(ctx context.Context, session, id, address string, offset int) (desk.ServedAnswer, error)
	Found(ctx context.Context, session string, urls []string)
	// Forge lends a git call the forge: a run's fetch (GRF-2013), or a
	// conversation's fetch and push (ORC-0077 point 7).
	Forge(ctx context.Context, session, repo, method, at, query string) (*desk.Lent, error)
	// ForgeAPI lends a call of the forge's own command line the forge's API,
	// as a conversation's person (GRF-2016).
	ForgeAPI(ctx context.Context, session, method, at, query string) (*desk.Lent, error)
	// Identity answers a session that serves a cloud the gate's stand-in
	// for a resource, as a managed identity's endpoint does (GRF-2009
	// point 3).
	Identity(ctx context.Context, secret, resource, client string) (desk.IdentityToken, error)
	// HostTLS is the certificate the gate answers a served cloud's host
	// with, and CloudTool the session's tool that serves it.
	HostTLS(host string) *tls.Certificate
	CloudTool(ctx context.Context, session, host, tenant string) (string, error)
	// Sign signs a conversation's landing proof (ORC-0077 point 7).
	Sign(ctx context.Context, session string, data []byte, flags uint32) ([]byte, error)
	CountCall(ctx context.Context, request string, c desk.ModelCall) error
	Admit(ctx context.Context, request string) error
	ConsentURL(ctx context.Context, a desk.Ask) (string, error)
	Consented(ctx context.Context, state, code string) (desk.Consent, error)
	Declined(ctx context.Context, state string) desk.Consent
	Holds(ctx context.Context, person string) (bool, error)
	// ForgeConnect, ForgeConnected, and ForgeDeclined are a person's sign-in
	// at the forge, for git in their conversations.
	ForgeConnect(ctx context.Context, person string) (string, error)
	ForgeConnected(ctx context.Context, person, state, code string) error
	ForgeDeclined(ctx context.Context, state string)
	LiveSender(sender string) bool
	OpenLive(ctx context.Context, session, person string) (*desk.LiveOpened, error)
	EndLive(ctx context.Context, session string) (bool, error)
	SendLiveAct(ctx context.Context, session, act string) error
	CancelLiveAct(ctx context.Context, session, act string) error
	// ActWaits, HoldServed, SendHeld, and CancelHeld hold a conversation's
	// served act for its person's Send on the hub's card (GRF-2014).
	ActWaits(ctx context.Context, session, tool, method string) (bool, error)
	HoldServed(ctx context.Context, session, tool string, inputs map[string]any) (string, error)
	SendHeld(ctx context.Context, conversation, act, person string, inputs map[string]any) (*desk.ToolResult, error)
	CancelHeld(ctx context.Context, conversation, act, person string) error
	LiveBySecret(ctx context.Context, secret string) (*store.LiveSession, error)
	LiveTools(ctx context.Context, ls *store.LiveSession) desk.ToolList
	CallLive(ctx context.Context, ls *store.LiveSession, id string, inputs map[string]any) (*desk.ToolResult, error)
	StreamLive(ctx context.Context, ls *store.LiveSession, id string, ask desk.FileAsk) (*desk.FileAnswer, error)
	AskTest(ctx context.Context, name, by string) error
}

type Server struct {
	// ready says whether this copy may take traffic; nil, it may.
	ready   Ready
	store   *store.Store
	desk    Desk
	prog    *program.Program
	log     *slog.Logger
	version string
	// origin is the page's own origin; a change on the page's port must
	// come from it. Empty checks nothing, as in local development.
	origin string
	// model is the model's door on the handle port; nil answers that none
	// is set.
	model *Model
	// sandbox names the sandbox service, as the floor shows it.
	sandbox string
	// relay takes the page's browser telemetry; nil drops it.
	relay http.Handler
}

func New(st *store.Store, d Desk, prog *program.Program, log *slog.Logger, version, publicURL string) *Server {
	return &Server{store: st, desk: d, prog: prog, log: log, version: version, origin: strings.TrimRight(publicURL, "/")}
}

// route is one API operation: a "METHOD /path" pattern and its handler.
// openapi.yaml at the repository root describes every one of them.
type route struct {
	pattern string
	handler http.HandlerFunc
}

// sessionRoutes are the page's routes, for a person the front door signed in.
func (s *Server) sessionRoutes() []route {
	return []route{
		{"GET /api/me", s.me},
		{"GET /api/floor", s.floor},
		{"POST /api/templates/{name}/tests", s.askTests},
		{"POST /api/telemetry", s.telemetry},
		{"GET " + desk.ForgeConnectPath, s.forgeConnect},
		{"GET /api/forge/callback", s.forgeCallback},
	}
}

// passRoutes are a person's one pass through the sign-in provider. They
// stand outside the session gate, since the person is not one of Graft's
// own (GRF-5013): they read no identity from it, and trust only the
// provider's answer. An estate's front door lets /api/consent through.
func (s *Server) passRoutes() []route {
	return []route{
		{"GET /api/consent", s.consent},
		{"GET /api/consent/callback", s.consentCallback},
		{"GET /api/consent/{template}", s.consent},
	}
}

// Session builds the page's port. protect must leave a door.Person on every
// request it lets through.
func (s *Server) Session(protect func(http.Handler) http.Handler) http.Handler {
	return s.logged(s.sessionPort(protect))
}

func (s *Server) sessionPort(protect func(http.Handler) http.Handler) *guard.Port {
	mux := guard.NewMux()
	for _, rt := range s.sessionRoutes() {
		var h http.Handler = rt.handler
		if s.origin != "" && !strings.HasPrefix(rt.pattern, "GET ") {
			h = door.SameOrigin(s.origin, s.log, h)
		}
		mux.Handle(rt.pattern, protect(h))
	}
	for _, rt := range s.passRoutes() {
		mux.Handle(rt.pattern, rt.handler)
	}
	// Any other API path still meets the gate before it is not found.
	mux.Handle("/api/", protect(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "no such API route")
	})))
	mux.HandleFunc("GET /healthz", healthz)
	mux.HandleFunc("GET /readyz", s.readyz)
	files, _ := fs.Sub(static, "static")
	mux.Handle("/", http.FileServerFS(files))
	return s.port(mux, guard.Config{Kind: guard.People, Public: []guard.Door{
		{Pattern: "GET /healthz", Why: "the cluster's probe has no sign-in"},
		{Pattern: "GET /readyz", Why: "the cluster's probe has no sign-in"},
		{Pattern: "GET /api/consent", Why: "a person passes at the sign-in provider, which names them"},
		{Pattern: "GET /api/consent/callback", Why: "the sign-in provider's answer, checked against the pass it answers"},
		{Pattern: "GET /api/consent/{template}", Why: "a person passes at the sign-in provider, which names them"},
		{Pattern: "/", Why: "the page's own files, the same for everybody"},
	}})
}

// port shuts a port by default: whoever does not say who they are reaches
// its public doors and nothing else. It panics on a list that names no
// route, since the list is written here.
func (s *Server) port(mux *guard.Mux, cfg guard.Config) *guard.Port {
	cfg.Service = "graft"
	cfg.Refuse = func(w http.ResponseWriter, _ *http.Request, status int, message string) {
		writeError(w, status, message)
	}
	log := s.log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	port, err := guard.New(mux, cfg, log)
	if err != nil {
		panic(err)
	}
	return port
}

func healthz(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }

// logged logs one line per API call: its route, its status, and its time.
func (s *Server) logged(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &recorder{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(rec, r)
		if r.URL.Path != "/healthz" && r.URL.Path != "/readyz" && (strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/v1/") || rec.code >= 400) {
			s.log.InfoContext(r.Context(), "request", "method", r.Method, "route", r.Pattern, "status", rec.code, "ms", time.Since(start).Milliseconds())
		}
	})
}

type recorder struct {
	http.ResponseWriter
	code int
}

func (r *recorder) WriteHeader(c int) { r.code = c; r.ResponseWriter.WriteHeader(c) }

// Unwrap lets a handler reach the connection (http.ResponseController).
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// me says who the page is signed in as, which Graft it is talking to, and
// whether they are one of its admins, who read every run (GRF-2011).
func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	person := door.From(r.Context()).Email
	admin, err := s.desk.Admin(r.Context(), person)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"email": person, "version": s.version, "program": s.prog.Name, "admin": admin})
}

// personPass answers whether Graft holds a person's grant, so the hub
// sends their next visit through the pass when it does not (GRF-5013).
func (s *Server) personPass(w http.ResponseWriter, r *http.Request) {
	held, err := s.desk.Holds(r.Context(), r.PathValue("person"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"held": held})
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	s.log.ErrorContext(r.Context(), "request failed", "route", r.Pattern, "error", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

// jsonMax is the most a request's JSON may hold.
const jsonMax = 256 << 10

// readJSON decodes a small JSON body, answering 400 itself when it cannot.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, jsonMax)).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "the body must be JSON")
		return false
	}
	return true
}

// writeError answers with the API's one error shape, openapi.yaml's Error.
func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
