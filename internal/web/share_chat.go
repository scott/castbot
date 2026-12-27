package web

import (
	"context"
	"errors"
	"html"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/scott/castbot/internal/store"
)

// postSharedMessage is the grantee send path.
// It does not read held uploads, hold for a greet, or touch the creator's use stamp.
func (s *Server) postSharedMessage(w http.ResponseWriter, r *http.Request, user store.User) {
	owner, agent, err := s.store.TeamAccess(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	if s.refuseReplacing(w, r, owner.ID, agent.ID) {
		return
	}
	if sharedHasUpload(r) {
		s.bad(w, store.ErrInvalid)
		return
	}
	dm, err := s.store.TeamDM(r.Context(), user.ID, agent.ID)
	if s.missing(w, err) {
		return
	}
	if thread := strings.TrimSpace(r.FormValue("thread")); thread != "" && thread != dm.ID {
		s.missing(w, store.ErrNotFound)
		return
	}
	if thread := strings.TrimSpace(r.URL.Query().Get("thread")); thread != "" && thread != dm.ID {
		s.missing(w, store.ErrNotFound)
		return
	}
	body := strings.TrimSpace(r.FormValue("body"))
	msg, err := s.store.CreateSharedMessage(r.Context(), user.ID, agent.ID, body)
	if s.bad(w, err) {
		return
	}
	if err := s.store.TouchSharedUse(r.Context(), user.ID, agent.ID); err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	var run store.Run
	s.withAgent(agent.ID, func() {
		busy, _ := s.store.AgentBusy(r.Context(), owner.ID, agent.ID)
		created, cerr := s.store.CreateRun(r.Context(), owner.ID, dm.ID, agent.ID)
		if cerr != nil {
			return
		}
		if cerr = s.store.SetMessageRun(r.Context(), owner.ID, msg.ID, created.ID); cerr != nil {
			return
		}
		run = created
		if busy {
			return
		}
		s.runs.Start(runJob(owner.ID, dm.ID, agent.ID, run.ID, msg.ID, msg.Body, dm.CastSessionID, s.priorTurns(r.Context(), owner.ID, dm.ID, msg.ID)))
	})
	if run.ID == "" {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	if r.Header.Get("HX-Request") == "true" {
		av := presentAgent(agent, true, userLocation(user.Timezone))
		loc := userLocation(user.Timezone)
		live := stripLive(s.paintLive(r.Context(), owner, run, av, from(r).CSRF))
		live.Side = template.HTML(s.sideOOB(r.Context(), user, agent.ID))
		views := presentMessages([]store.Message{msg}, av, s.store.Now(), loc)
		for i := range views {
			views[i].ShowDay = false
		}
		if authors, err := s.store.DistinctThreadUserAuthors(r.Context(), owner.ID, dm.ID); err == nil && len(authors) > 1 {
			users, _ := s.store.GetUsersByIDs(r.Context(), authors)
			names := make(map[string]string, len(authors))
			for _, id := range authors {
				names[id] = "Former member"
				if u, ok := users[id]; ok && strings.TrimSpace(u.DisplayName) != "" {
					names[id] = strings.TrimSpace(u.DisplayName)
				}
			}
			for i, m := range []store.Message{msg} {
				if m.AuthorKind == "user" {
					views[i].Name = names[m.AuthorID]
				}
			}
		}
		s.render(w, http.StatusOK, "turn", page{
			CSRF:     from(r).CSRF,
			Messages: views,
			Lives:    []liveView{live},
		})
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(agent.ID), http.StatusSeeOther)
}

func sharedHasUpload(r *http.Request) bool {
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		_ = r.ParseMultipartForm(1 << 20)
		if r.MultipartForm != nil && len(r.MultipartForm.File) > 0 {
			return true
		}
	}
	for _, key := range []string{"file", "files", "upload"} {
		if strings.TrimSpace(r.FormValue(key)) != "" {
			return true
		}
	}
	return false
}

func feedPath(agentID, since, runID string) string {
	v := url.Values{}
	if since != "" {
		v.Set("since", since)
	}
	if runID != "" {
		v.Set("run", runID)
	}
	path := "/agents/" + url.PathEscape(agentID) + "/feed"
	if enc := v.Encode(); enc != "" {
		path += "?" + enc
	}
	return path
}

// chatFeed appends messages posted after the cursor.
// The cursor is the message rowid. The response never replaces #msgs.
func (s *Server) chatFeed(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	owner, agent, shared, err := s.feedParty(r, user)
	if err != nil {
		if isNotFound(err) && r.Header.Get("HX-Request") == "true" {
			w.Header().Set("HX-Redirect", "/?notice=unshared")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
			return
		}
		s.missing(w, err)
		return
	}
	dm, err := s.store.DMThread(r.Context(), owner.ID, agent.ID)
	if s.missing(w, err) {
		return
	}
	since := strings.TrimSpace(r.URL.Query().Get("since"))
	msgs, err := s.store.MessagesAfter(r.Context(), owner.ID, dm.ID, since)
	if s.missing(w, err) {
		return
	}
	anchor := s.openFeedRun(r, owner.ID, agent.ID, dm.ID)
	loc := userLocation(user.Timezone)
	av := presentAgent(agent, true, loc)
	var body string
	if len(msgs) > 0 {
		views := presentMessages(msgs, av, s.store.Now(), loc)
		for i := range views {
			views[i].ShowDay = false
		}
		if authors, err := s.store.DistinctThreadUserAuthors(r.Context(), owner.ID, dm.ID); err == nil && len(authors) > 1 {
			users, _ := s.store.GetUsersByIDs(r.Context(), authors)
			names := make(map[string]string, len(authors))
			for _, id := range authors {
				if u, ok := users[id]; ok {
					names[id] = strings.TrimSpace(u.DisplayName)
				}
			}
			for i, msg := range msgs {
				if msg.AuthorKind == "user" {
					views[i].Name = names[msg.AuthorID]
				}
			}
		}
		if shared {
			views = stripCreatorCards(views)
		}
		s.attachReactions(r.Context(), owner.ID, dm.ID, []store.Agent{agent}, views)
		if !s.replacing(r.Context(), owner.ID, agent.ID) {
			attachEmojiPickers(views, "/agents/"+url.PathEscape(agent.ID)+"/emoji-reply", "#msgs", "beforeend", from(r).CSRF, dm.ID)
		}
		body, err = execTemplate("messages", page{Messages: views})
		if err != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		if anchor != "" {
			body = markFeedOOB(body, anchor)
		}
		body += s.feedReactionOOB(r.Context(), owner.ID, agent, msgs)
	}
	lives := s.feedLives(r, owner, user, av, dm.ID, anchor, shared)
	if len(lives) > 0 {
		extra, err := execTemplate("lives", page{Lives: lives})
		if err != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		body += extra
	}
	if strings.TrimSpace(body) == "" {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeHTML(w, http.StatusOK, body)
}

func (s *Server) feedParty(r *http.Request, user store.User) (store.User, store.Agent, bool, error) {
	agent, err := s.store.GetAgent(r.Context(), user.ID, r.PathValue("id"))
	if err == nil {
		return user, agent, false, nil
	}
	if !isNotFound(err) {
		return store.User{}, store.Agent{}, false, err
	}
	owner, agent, err := s.store.TeamAccess(r.Context(), user.ID, r.PathValue("id"))
	if err != nil {
		return store.User{}, store.Agent{}, false, err
	}
	return owner, agent, true, nil
}

func isNotFound(err error) bool {
	return errors.Is(err, store.ErrNotFound)
}

func (s *Server) openFeedRun(r *http.Request, ownerID, agentID, threadID string) string {
	id := strings.TrimSpace(r.URL.Query().Get("run"))
	if id == "" {
		return ""
	}
	row, err := s.store.GetRun(r.Context(), ownerID, id)
	if err != nil || !openRunStatus(row.Status) || row.ThreadID != threadID || row.AgentID != agentID {
		return ""
	}
	return row.ID
}

func (s *Server) feedLives(r *http.Request, owner, viewer store.User, agent agentView, threadID, have string, shared bool) []liveView {
	runs, err := s.store.ListThreadRuns(r.Context(), owner.ID, threadID)
	if err != nil {
		return nil
	}
	csrf := from(r).CSRF
	var out []liveView
	for _, row := range runs {
		if row.ID == have || !openRunStatus(row.Status) || s.isGreetRun(row.ID) {
			continue
		}
		view := s.paintLive(r.Context(), owner, row, agent, csrf)
		if rows, err := s.store.ListRunApprovals(r.Context(), owner.ID, row.ID); err == nil {
			for _, item := range rows {
				view.Cards = append(view.Cards, s.presentApproval(r.Context(), item, viewer, csrf))
			}
		}
		view.Cards = append(view.Cards, s.connectCardViews(r.Context(), owner, row.AgentID, csrf)...)
		view.Cards = append(view.Cards, s.secretDeleteViews(r.Context(), owner, row.AgentID, csrf)...)
		view.SecretCards = s.secretCardViews(r.Context(), owner, row.AgentID, csrf)
		if shared {
			view = stripLive(view)
		}
		view.Cards = chatApprovals(view.Cards)
		out = append(out, view)
	}
	return out
}

func (s *Server) nameFeedLines(ctx context.Context, all, fresh []store.Message, views []msgView) {
	if len(fresh) != len(views) {
		return
	}
	seen := map[string]bool{}
	for _, row := range all {
		if row.AuthorKind == "user" && row.AuthorID != "" {
			seen[row.AuthorID] = true
		}
	}
	if len(seen) < 2 {
		return
	}
	names := map[string]string{}
	for id := range seen {
		names[id] = "Former member"
		if name := s.personName(ctx, id); name != "" {
			names[id] = name
		}
	}
	for i, row := range fresh {
		if row.AuthorKind == "user" {
			views[i].Name = names[row.AuthorID]
		}
	}
}

func markFeedOOB(body, runID string) string {
	if body == "" || runID == "" {
		return body
	}
	attr := ` hx-swap-oob="beforebegin:#run-` + html.EscapeString(runID) + `"`
	return strings.ReplaceAll(body, ` id="m-`, attr+` id="m-`)
}
