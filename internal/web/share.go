package web

import (
	"context"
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
	// The store commit does not wake listeners. Notify only wakes; the
	// stream rechecks the grant and closes itself.
	s.wakeSharedRuns(r.Context(), user.ID, r.PathValue("id"))
	http.Redirect(w, r, "/agents/"+url.PathEscape(r.PathValue("id"))+"?panel=agent", http.StatusSeeOther)
}

// wakeSharedRuns wakes open runs on the primary chat after a grant change.
// Routine and CLI runs are left alone. A missing thread is not an error.
func (s *Server) wakeSharedRuns(ctx context.Context, ownerID, agentID string) {
	if s.runs == nil {
		return
	}
	dm, err := s.store.DMThread(ctx, ownerID, agentID)
	if err != nil {
		return
	}
	rows, err := s.store.ListOpenRuns(ctx, ownerID)
	if err != nil {
		return
	}
	for _, row := range rows {
		if row.AgentID == agentID && row.ThreadID == dm.ID {
			s.runs.Hub.Notify(row.ID)
		}
	}
}
