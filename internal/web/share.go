package web

import (
	"net/http"
	"net/url"

	"github.com/scott/castbot/internal/store"
)

// shareAgent replaces who can use one bot the caller owns.
// share=1 marks the People form. Without it, a post with no member
// fields would revoke everyone, so that post is rejected.
func (s *Server) shareAgent(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if r.FormValue("share") != "1" {
		s.bad(w, store.ErrInvalid)
		return
	}
	ids := r.Form["member"]
	if ids == nil {
		ids = []string{}
	}
	if s.bad(w, s.store.SetAgentShares(r.Context(), user.ID, r.PathValue("id"), ids)) {
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(r.PathValue("id"))+"?panel=agent", http.StatusSeeOther)
}
