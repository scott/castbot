package web

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/scott/castbot/internal/store"
)

func (s *Server) personShow(w http.ResponseWriter, r *http.Request) {
	user, sess, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	p, err := s.personView(r, user, sess, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if r.URL.Query().Get("remove") == "1" {
		p.Person.Confirm = true
	}
	s.writePage(w, r, http.StatusOK, "personMainHX", p)
}

func (s *Server) personRole(w http.ResponseWriter, r *http.Request) {
	user, sess, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	err := s.store.SetMemberRole(r.Context(), user.ID, r.PathValue("id"), r.FormValue("role"))
	if errors.Is(err, store.ErrInvalid) {
		s.renderPerson(w, r, user, sess, http.StatusBadRequest, "Choose member or owner.")
		return
	}
	if s.missing(w, err) {
		return
	}
	if wantsFragment(r) {
		p, perr := s.personView(r, user, sess, r.PathValue("id"))
		if perr != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		p.Notice = notices["role"]
		s.writePage(w, r, http.StatusOK, "personMainHX", p)
		return
	}
	http.Redirect(w, r, personPath(r.PathValue("id")), http.StatusSeeOther)
}

func (s *Server) personAccess(w http.ResponseWriter, r *http.Request) {
	user, sess, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if r.FormValue("access") != "1" {
		s.bad(w, store.ErrInvalid)
		return
	}
	ids := r.Form["agent"]
	if ids == nil {
		ids = []string{}
	}
	err := s.store.SetMemberAccess(r.Context(), user.ID, r.PathValue("id"), ids)
	if errors.Is(err, store.ErrInvalid) {
		s.renderPerson(w, r, user, sess, http.StatusBadRequest, "Choose bots this person does not already own.")
		return
	}
	if s.missing(w, err) {
		return
	}
	if wantsFragment(r) {
		p, perr := s.personView(r, user, sess, r.PathValue("id"))
		if perr != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		p.Notice = notices["access"]
		s.writePage(w, r, http.StatusOK, "personMainHX", p)
		return
	}
	http.Redirect(w, r, personPath(r.PathValue("id")), http.StatusSeeOther)
}

func (s *Server) personReinvite(w http.ResponseWriter, r *http.Request) {
	user, sess, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	_, token, err := s.store.CreateResetInvite(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	p, perr := s.personView(r, user, sess, r.PathValue("id"))
	if perr != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	p.InviteLink = inviteURL(r, token)
	p.Notice = "Copy this sign-in link now. It is shown once."
	s.writePage(w, r, http.StatusOK, "personMainHX", p)
}

func (s *Server) personRemove(w http.ResponseWriter, r *http.Request) {
	user, sess, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if r.FormValue("confirm") != "yes" {
		if wantsFragment(r) {
			p, perr := s.personView(r, user, sess, r.PathValue("id"))
			if perr != nil {
				http.Error(w, "Error", http.StatusInternalServerError)
				return
			}
			p.Person.Confirm = true
			s.writePage(w, r, http.StatusOK, "personMainHX", p)
			return
		}
		http.Redirect(w, r, personPath(r.PathValue("id"))+"?remove=1", http.StatusSeeOther)
		return
	}
	movedBots, err := s.store.RemoveMemberReturningBots(r.Context(), user.ID, r.PathValue("id"))
	if errors.Is(err, store.ErrConflict) {
		s.renderPerson(w, r, user, sess, http.StatusConflict, "Make this person a member before removing them.")
		return
	}
	if s.missing(w, err) {
		return
	}
	for _, agentID := range movedBots {
		s.pushCLITokens(r.Context(), user.ID, agentID)
	}
	if wantsFragment(r) {
		p, perr := s.settingsView(r, user, sess)
		if perr != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		p.Notice = notices["removed"]
		w.Header().Set("HX-Push-Url", "/settings#people")
		s.writePage(w, r, http.StatusOK, "settingsMainHX", p)
		return
	}
	http.Redirect(w, r, "/settings#people", http.StatusSeeOther)
}

func (s *Server) renderPerson(w http.ResponseWriter, r *http.Request, user store.User, sess store.Session, status int, msg string) {
	p, err := s.personView(r, user, sess, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	p.FormError = msg
	s.writePage(w, r, status, "personMainHX", p)
}

func personPath(id string) string {
	return "/settings/people/" + url.PathEscape(id)
}

func (s *Server) personView(r *http.Request, user store.User, _ store.Session, id string) (page, error) {
	if user.Role != "owner" || user.Disabled {
		return page{}, store.ErrNotFound
	}
	people, err := s.store.ListMembers(r.Context(), user.ID)
	if err != nil {
		return page{}, err
	}
	var person store.User
	found := false
	names := map[string]string{}
	for _, row := range people {
		names[row.ID] = row.DisplayName
		if row.ID == id {
			person = row
			found = true
		}
	}
	if !found || person.ID == user.ID {
		return page{}, store.ErrNotFound
	}
	p, err := s.shellOrLite(r, user)
	if err != nil {
		return page{}, err
	}
	p.Page = "person"
	p.Title = person.DisplayName
	view := personPage{
		ID: person.ID, Name: person.DisplayName, Email: person.Email,
		Role: memberRole(person.Role), RoleValue: person.Role,
		Section: store.BotsSectionName(person.DisplayName),
	}
	agents, err := s.store.WorkspaceAgents(r.Context(), user.ID)
	if err != nil {
		return page{}, err
	}
	access, err := s.store.MemberAccess(r.Context(), user.ID, person.ID)
	if err != nil {
		return page{}, err
	}
	on := map[string]bool{}
	for _, id := range access {
		on[id] = true
	}
	for _, agent := range agents {
		row := agentView{ID: agent.ID, Name: agent.Name, Title: agent.Title, Checked: on[agent.ID]}
		if agent.UserID == person.ID {
			view.Own = append(view.Own, row)
			continue
		}
		if agent.UserID != user.ID {
			if name := strings.TrimSpace(names[agent.UserID]); name != "" {
				row.Title = name
			}
		} else if row.Title == "" {
			row.Title = ""
		}
		view.Access = append(view.Access, row)
	}
	if pending, err := s.store.PendingReset(r.Context(), user.ID, person.Email); err == nil {
		view.PendingID = pending.ID
	} else if !errors.Is(err, store.ErrNotFound) {
		return page{}, err
	}
	p.Person = view
	return p, nil
}
