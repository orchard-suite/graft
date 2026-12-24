package web

import "net/http"

// servedMachine answers a plain client's call of a workspace job's served
// machine tool (GRF-2018): one POST to the tool's address with
// `{"inputs": {...}}`, made through the hub's tool door as the template's
// own agent. It answers the tool's run as `{state, text, truncated}`, or
// 403 with why the gate or the hub refused it.
func (s *Server) servedMachine(w http.ResponseWriter, r *http.Request, session, id, at string) {
	if r.Method != http.MethodPost || at != "/" {
		writeError(w, http.StatusMethodNotAllowed, id+" is a hub action: POST its address with {\"inputs\": {...}}")
		return
	}
	var in struct {
		Inputs map[string]any `json:"inputs"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	res, err := s.desk.CallServedMachine(r.Context(), session, id, in.Inputs)
	if !s.lent(w, r, err) {
		return
	}
	if res.State == "refused" {
		s.log.WarnContext(r.Context(), "gate call refused", "route", r.URL.Path, "reason", res.Text)
		writeError(w, http.StatusForbidden, res.Text)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
