package web

import (
	"errors"
	"net/http"

	"github.com/orchard-suite/platformkit/v3/door"

	"github.com/orchard-suite/graft/internal/desk"
)

// A person signs in to the forge on Graft's page, behind the front door,
// so git in their conversations reaches the program's repositories as
// them. The forge's answer comes back behind the same door, and is kept
// only for the person who asked it.

// forgeConnect sends the person to sign in at the forge.
func (s *Server) forgeConnect(w http.ResponseWriter, r *http.Request) {
	u, err := s.desk.ForgeConnect(r.Context(), door.From(r.Context()).Email)
	switch {
	case errors.Is(err, desk.ErrNoForgeSignIn):
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	case err != nil:
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, u, http.StatusFound)
}

// forgeCallback takes the forge's answer to a person's sign-in.
func (s *Server) forgeCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		s.desk.ForgeDeclined(r.Context(), q.Get("state"))
		why, _ := providerAnswer(q)
		s.log.InfoContext(r.Context(), "forge sign-in not finished", "error", e)
		writeText(w, http.StatusForbidden, "You did not sign in at the forge, so git in your conversations reaches it as nobody. The forge said: "+why)
		return
	}
	err := s.desk.ForgeConnected(r.Context(), door.From(r.Context()).Email, q.Get("state"), q.Get("code"))
	switch {
	case errors.Is(err, desk.ErrConsentRefused):
		writeText(w, http.StatusForbidden, "This sign-in was not asked by you, or it is too old. Start it again from your conversation's link.")
		return
	case errors.Is(err, desk.ErrNoForgeSignIn):
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	case err != nil:
		s.fail(w, r, err)
		return
	}
	writeText(w, http.StatusOK, "Done. Git in your conversations now reaches the program's repositories as you, with what you may do there. You can close this page and ask your conversation to fetch or push again. You take it back in your forge's settings.")
}
