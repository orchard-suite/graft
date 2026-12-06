package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/orchard-suite/graft/internal/auth"
	"github.com/orchard-suite/graft/internal/desk"
)

// The events port is where the events Graft hears arrive (GRF-5010): the
// Vantage hub posts each fired job straight here, and an estate's broker may
// post the hub's other events. It trusts one thing: a sender's bearer token. An event
// is a CloudEvent in structured JSON. A job an install fired is read back
// from the hub that holds the install before it runs, so the event alone
// decides nothing; an event about the hub's items wakes the items' sweep,
// which reads the change feed as it always does (GRF-5007). The hub also
// asks here whether Graft holds a person's grant (GRF-5013), and opens and
// ends each live session (ORC-0063).

// eventRoutes are the events port's routes, for the hub and the estate's broker.
func (s *Server) eventRoutes() []route {
	return append([]route{
		{"POST /v1/events", s.event},
		{"GET /v1/people/{person}/pass", s.personPass},
	}, s.liveRoutes()...)
}

// Events builds the events port. protect must leave the sender's name on
// every request it lets through.
func (s *Server) Events(protect func(http.Handler) http.Handler) http.Handler {
	mux := http.NewServeMux()
	for _, rt := range s.eventRoutes() {
		mux.Handle(rt.pattern, protect(rt.handler))
	}
	mux.Handle("/", protect(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "no such API route")
	})))
	mux.HandleFunc("GET /healthz", healthz)
	return s.logged(mux)
}

// cloudEvent is the part of a CloudEvent Graft reads.
type cloudEvent struct {
	SpecVersion string          `json:"specversion"`
	ID          string          `json:"id"`
	Source      string          `json:"source"`
	Type        string          `json:"type"`
	Data        json.RawMessage `json:"data"`
}

// firedData is the data of a fired job's event (docs/design.md).
type firedData struct {
	Install   string          `json:"install"`
	Template  string          `json:"template"`
	Workspace string          `json:"workspace"`
	Mode      string          `json:"mode"`
	Person    string          `json:"person"`
	Run       string          `json:"run"`
	Trigger   json.RawMessage `json:"trigger"`
}

// event takes one event: a fired job starts its run, an
// event about the hub's items wakes the items' sweep, and any other is
// taken and left.
func (s *Server) event(w http.ResponseWriter, r *http.Request) {
	var ev cloudEvent
	if !readJSON(w, r, &ev) {
		return
	}
	if ev.SpecVersion != "1.0" || ev.ID == "" || ev.Source == "" || ev.Type == "" {
		writeError(w, http.StatusBadRequest, "an event is a CloudEvent 1.0 in structured JSON: specversion, id, source, type, and data")
		return
	}
	sender := auth.App(r.Context())
	switch {
	case ev.Type == desk.JobFired:
		s.fired(w, r, ev, sender)
	case ev.Type == "vantage.routine.fired" || strings.HasPrefix(ev.Type, "vantage.item."):
		s.desk.Hint()
		s.log.InfoContext(r.Context(), "event heard as a hint to read the items", "type", ev.Type, "sender", sender)
		writeJSON(w, http.StatusAccepted, map[string]string{"heard": "hint"})
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// fired starts the run a fired job's event names.
func (s *Server) fired(w http.ResponseWriter, r *http.Request, ev cloudEvent, sender string) {
	var d firedData
	if len(ev.Data) == 0 || json.Unmarshal(ev.Data, &d) != nil {
		writeError(w, http.StatusBadRequest, "a "+desk.JobFired+" event's data is { install, template, workspace, mode, person, run, trigger }")
		return
	}
	req, again, err := s.desk.Fire(r.Context(), desk.Fired{Event: ev.ID, Install: d.Install, Template: d.Template, Workspace: d.Workspace,
		Mode: d.Mode, Person: d.Person, Run: d.Run, Trigger: triggerText(d.Trigger)})
	var refused desk.ErrJobRefused
	switch {
	case errors.As(err, &refused):
		s.log.InfoContext(r.Context(), "fired job refused", "install", d.Install, "run", d.Run, "sender", sender, "why", string(refused))
		writeError(w, http.StatusForbidden, string(refused))
		return
	case err != nil:
		s.log.ErrorContext(r.Context(), "fired job not taken", "install", d.Install, "run", d.Run, "error", err)
		writeError(w, http.StatusServiceUnavailable, "the job was not taken; send it again")
		return
	}
	code := http.StatusAccepted
	if again {
		code = http.StatusOK
	}
	writeJSON(w, code, map[string]string{"request": req.ID, "run": d.Run, "state": req.State})
}

// triggerText is what fired a job, as one line: a string as it is, any
// other JSON compacted.
func triggerText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return ""
	}
	return b.String()
}
