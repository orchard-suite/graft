package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/orchard-suite/platformkit/v3/door"

	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/store"
)

// A run's whole conversation, live and after (GRF-6011): every reader of
// the request reads it, and a fenced job's only its person (GRF-5014).

// conversationPage is the most events one read answers.
const conversationPage = 500

// Conversation is a page of a request's kept events, and the run working
// now, if one is.
type Conversation struct {
	Events []store.RunEvent `json:"events"`
	// More says events after these wait: read again after the last id.
	More bool `json:"more"`
	// Working is the agent run working the request now; absent when none
	// does on this copy of Graft.
	Working *desk.Signs `json:"working,omitempty"`
}

func (s *Server) requestConversation(w http.ResponseWriter, r *http.Request) {
	req, as, ok := s.readable(w, r)
	if !ok {
		return
	}
	var after int64
	if v := r.URL.Query().Get("after"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "after is the id of the last event read")
			return
		}
		after = n
	}
	ev, err := s.store.RunEvents(r.Context(), req.ID, after, conversationPage+1, as == readerRequester)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := Conversation{Events: ev}
	if len(ev) > conversationPage {
		out.Events, out.More = ev[:conversationPage], true
	}
	if out.Events == nil {
		out.Events = []store.RunEvent{}
	}
	if sg, ok := s.desk.RunSigns(req.ID); ok {
		out.Working = &sg
	}
	writeJSON(w, http.StatusOK, out)
}

// A person steers one run (GRF-6011 point 5): a reader of the request stops
// the agent run working it now, or gives it more time.

func (s *Server) stopRun(w http.ResponseWriter, r *http.Request) {
	req, _, ok := s.readable(w, r)
	if !ok {
		return
	}
	var in struct {
		Reason string `json:"reason"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Reason) == "" {
		writeError(w, http.StatusBadRequest, "say why the run stops")
		return
	}
	if err := s.desk.StopRun(r.Context(), req.ID, door.From(r.Context()).Email, in.Reason); err != nil {
		s.steerFailed(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) extendRun(w http.ResponseWriter, r *http.Request) {
	req, _, ok := s.readable(w, r)
	if !ok {
		return
	}
	var in struct {
		Minutes int `json:"minutes"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Minutes <= 0 {
		writeError(w, http.StatusBadRequest, "minutes is how much more time the run gets")
		return
	}
	until, err := s.desk.ExtendRun(r.Context(), req.ID, door.From(r.Context()).Email, time.Duration(in.Minutes)*time.Minute)
	if err != nil {
		s.steerFailed(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]time.Time{"until": until})
}

func (s *Server) steerFailed(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, desk.ErrNoRun):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, desk.ErrPastCeiling):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		s.fail(w, r, err)
	}
}
