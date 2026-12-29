package web

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/orchard-suite/graft/internal/auth"
	"github.com/orchard-suite/graft/internal/desk"
	"github.com/orchard-suite/graft/internal/store"
)

// A live session crosses two ports (ORC-0063). On the events port the hub
// opens it, ends it, and says its person answered an act's card; only the
// one sender the estate names for it may, because an open answers a
// secret. On the handle port the hub's agent lists and calls the session's
// tools with that secret, the way a sandbox's agent does with its handle.

// liveRoutes are the events port's routes for live sessions.
func (s *Server) liveRoutes() []route {
	return []route{
		{"POST /v1/live", s.liveSender(s.liveOpen)},
		{"DELETE /v1/live/{session}", s.liveSender(s.liveEnd)},
		{"POST /v1/live/{session}/acts/{act}/send", s.liveSender(s.liveActSend)},
		{"DELETE /v1/live/{session}/acts/{act}", s.liveSender(s.liveActCancel)},
		{"POST /v1/conversations/{conversation}/acts/{act}/send", s.liveSender(s.heldSend)},
		{"DELETE /v1/conversations/{conversation}/acts/{act}", s.liveSender(s.heldCancel)},
	}
}

// liveSender lets through only the sender that may speak for live sessions.
func (s *Server) liveSender(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if sender := auth.App(r.Context()); !s.desk.LiveSender(sender) {
			s.log.WarnContext(r.Context(), "live session refused: not the sender that opens them", "sender", sender, "route", r.Pattern)
			writeError(w, http.StatusForbidden, "this sender opens no live sessions")
			return
		}
		next(w, r)
	}
}

// liveFailed answers a live session's call that did not go through: a
// refusal says why, and anything else asks the hub to send it again.
func (s *Server) liveFailed(w http.ResponseWriter, r *http.Request, what string, err error) {
	var refused desk.ErrLiveRefused
	if errors.As(err, &refused) {
		s.log.InfoContext(r.Context(), what+" refused", "session", r.PathValue("session"), "why", string(refused))
		writeError(w, http.StatusForbidden, string(refused))
		return
	}
	s.log.ErrorContext(r.Context(), what+" failed", "session", r.PathValue("session"), "error", err)
	writeError(w, http.StatusServiceUnavailable, "Graft could not do it now; send it again")
}

// liveOpen opens the live session the hub names, and answers its secret.
func (s *Server) liveOpen(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Session string `json:"session"`
		Person  string `json:"person"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	out, err := s.desk.OpenLive(r.Context(), in.Session, in.Person)
	if err != nil {
		s.liveFailed(w, r, "live session open", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, out)
}

// liveEnd ends a live session: its person left, or its turn ended.
func (s *Server) liveEnd(w http.ResponseWriter, r *http.Request) {
	was, err := s.desk.EndLive(r.Context(), r.PathValue("session"))
	if err != nil {
		s.liveFailed(w, r, "live session end", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ended": was})
}

// liveActSend takes the hub's word that the person clicked Send.
func (s *Server) liveActSend(w http.ResponseWriter, r *http.Request) {
	if err := s.desk.SendLiveAct(r.Context(), r.PathValue("session"), r.PathValue("act")); err != nil {
		s.liveFailed(w, r, "live act send", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"act": r.PathValue("act"), "state": "sent"})
}

// liveActCancel takes the hub's word that the person clicked Cancel.
func (s *Server) liveActCancel(w http.ResponseWriter, r *http.Request) {
	if err := s.desk.CancelLiveAct(r.Context(), r.PathValue("session"), r.PathValue("act")); err != nil {
		s.liveFailed(w, r, "live act cancel", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"act": r.PathValue("act"), "state": "cancelled"})
}

// heldSend makes a conversation's act its person sent from its card
// (GRF-2014): the hub hands back the person and the act's inputs, and
// Graft answers what the call came to.
func (s *Server) heldSend(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Person string         `json:"person"`
		Inputs map[string]any `json:"inputs"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	res, err := s.desk.SendHeld(r.Context(), r.PathValue("conversation"), r.PathValue("act"), in.Person, in.Inputs)
	if err != nil {
		s.liveFailed(w, r, "conversation act send", err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// heldCancel forgets a conversation's act its person cancelled.
func (s *Server) heldCancel(w http.ResponseWriter, r *http.Request) {
	err := s.desk.CancelHeld(r.Context(), r.PathValue("conversation"), r.PathValue("act"), r.URL.Query().Get("person"))
	if err != nil {
		s.liveFailed(w, r, "conversation act cancel", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"act": r.PathValue("act"), "state": "cancelled"})
}

// liveGated finds the live session a secret names before the handler
// runs (ORC-0063).
func (s *Server) liveGated(live func(http.ResponseWriter, *http.Request, *store.LiveSession)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		secret, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		ls, err := s.desk.LiveBySecret(r.Context(), secret)
		if errors.Is(err, desk.ErrNoLive) {
			s.log.WarnContext(r.Context(), "handle refused", "route", r.Pattern)
			writeError(w, http.StatusUnauthorized, "no live session is open under this secret")
			return
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		live(w, r, ls)
	}
}

func (s *Server) liveTools(w http.ResponseWriter, r *http.Request, ls *store.LiveSession) {
	writeJSON(w, http.StatusOK, s.desk.LiveTools(r.Context(), ls))
}

func (s *Server) liveCall(w http.ResponseWriter, r *http.Request, ls *store.LiveSession) {
	var in struct {
		Inputs map[string]any `json:"inputs"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	res, err := s.desk.CallLive(r.Context(), ls, r.PathValue("id"), in.Inputs)
	if errors.Is(err, desk.ErrNoTool) {
		s.log.WarnContext(r.Context(), "tool call refused", "session", ls.ID, "tool", r.PathValue("id"), "reason", err.Error())
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		s.log.ErrorContext(r.Context(), "tool call failed", "session", ls.ID, "tool", r.PathValue("id"), "error", err)
		writeError(w, http.StatusBadGateway, "the tool could not be called")
		return
	}
	countLiveCall(r.Context(), res.State)
	writeJSON(w, http.StatusOK, res)
}

// The headers a file's stream names its call with. They are headers and
// not the address, so no log or trace of an address holds a file's name.
const (
	filePath  = "Graft-Path"
	fileQuery = "Graft-Query"
	// fileSaid says who answered: the product, or the gate, whose answer is
	// a call's result as JSON.
	fileSaid = "Graft-Answer"
)

// liveFile streams one file of the person's through a session's tool: a
// GET takes it, whole or by Range, and a PUT saves it, over the version
// If-Match names or as a new file. The product's status and headers come
// back as they are.
func (s *Server) liveFile(w http.ResponseWriter, r *http.Request, ls *store.LiveSession) {
	id := r.PathValue("id")
	out, err := s.desk.StreamLive(r.Context(), ls, id, desk.FileAsk{Method: r.Method, Path: r.Header.Get(filePath), Query: r.Header.Get(fileQuery),
		Range: r.Header.Get("Range"), Stamp: r.Header.Get("If-Match"), Type: r.Header.Get("Content-Type"), Body: r.Body})
	if errors.Is(err, desk.ErrNoTool) {
		s.log.WarnContext(r.Context(), "tool file refused", "session", ls.ID, "tool", id, "reason", err.Error())
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		s.log.ErrorContext(r.Context(), "tool file failed", "session", ls.ID, "tool", id, "error", err)
		writeError(w, http.StatusBadGateway, "the tool could not be called")
		return
	}
	if out.Said != nil {
		countLiveCall(r.Context(), out.Said.State)
		w.Header().Set(fileSaid, "gate")
		writeJSON(w, http.StatusOK, out.Said)
		return
	}
	defer out.Body.Close()
	state := "succeeded"
	if out.Status >= 300 {
		state = "failed"
	}
	countLiveCall(r.Context(), state)
	for name, values := range out.Header {
		w.Header()[name] = values
	}
	w.Header().Set(fileSaid, "product")
	w.WriteHeader(out.Status)
	if _, err := io.Copy(w, out.Body); err != nil {
		// The length named is not met, so the hub reads a cut stream as one.
		s.log.WarnContext(r.Context(), "tool file cut short", "session", ls.ID, "tool", id, "error", err)
	}
}
