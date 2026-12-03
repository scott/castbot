package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"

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

// pinShared toggles the viewer's pin. The owner has no grant as a member,
// so this is not found for them. It does not write the owner's agent row.
func (s *Server) pinShared(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	card, err := s.viewerShare(r, user.ID, id)
	if s.missing(w, err) {
		return
	}
	if s.missing(w, s.store.PlaceSharedAgent(r.Context(), user.ID, id, card.PlaceSection, !card.Pinned)) {
		return
	}
	http.Redirect(w, r, sharePanelPath(id), http.StatusSeeOther)
}

// sectionShared moves the viewer's card. The section must be one GetSection
// accepts for this person. An empty value puts the card back in Agents.
func (s *Server) sectionShared(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	card, err := s.viewerShare(r, user.ID, id)
	if s.missing(w, err) {
		return
	}
	sectionID := strings.TrimSpace(r.FormValue("section"))
	if sectionID != "" {
		if _, err := s.store.GetSection(r.Context(), user.ID, sectionID); s.missing(w, err) {
			return
		}
	}
	if s.missing(w, s.store.PlaceSharedAgent(r.Context(), user.ID, id, sectionID, card.Pinned)) {
		return
	}
	http.Redirect(w, r, sharePanelPath(id), http.StatusSeeOther)
}

// sharePanelPath returns the shared chat with its sidebar open.
func sharePanelPath(id string) string {
	return "/agents/" + url.PathEscape(id) + "?panel=share"
}

// viewerShare loads the grant this person can place. A card missing from
// the list is not found, including for the owner.
func (s *Server) viewerShare(r *http.Request, userID, agentID string) (store.SharedAgent, error) {
	cards, err := s.store.ListSharedAgents(r.Context(), userID)
	if err != nil {
		return store.SharedAgent{}, err
	}
	for _, card := range cards {
		if card.ID == agentID {
			return card, nil
		}
	}
	return store.SharedAgent{}, store.ErrNotFound
}
