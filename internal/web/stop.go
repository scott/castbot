package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/run"
	"github.com/scott/castbot/internal/store"
)

// stillRunning is the page line when Cancel cannot end the prompt.
const stillRunning = "The prompt is still running."

func openRunStatus(status string) bool {
	switch status {
	case "queued", "streaming", "waiting_approval":
		return true
	default:
		return false
	}
}

// stopTarget is the run id for the Stop control.
// A Cast CLI thread has no Stop. A finished run has none either.
func (s *Server) stopTarget(ctx context.Context, userID string, row store.Run) string {
	if !openRunStatus(row.Status) {
		return ""
	}
	th, err := s.store.GetThread(ctx, userID, row.ThreadID)
	if err != nil || th.Kind == "cli" {
		return ""
	}
	return row.ID
}

func (s *Server) stopRun(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	party, err := s.loadRunParty(r, user)
	if mapStoreErr(w, r, err) {
		return
	}
	account := party.owner
	row := party.run
	if !openRunStatus(row.Status) || s.stopTarget(r.Context(), account.ID, row) == "" {
		s.answerStop(w, r, account, user, party.shared, row, "", false, false)
		return
	}
	if row.Status == "queued" {
		stopped, text, changed, err := s.store.StopRun(r.Context(), account.ID, row.ID, false)
		if mapStoreErr(w, r, err) {
			return
		}
		if changed {
			s.finishStop(r.Context(), account, row)
			s.answerStop(w, r, account, user, party.shared, stopped, text, true, false)
			return
		}
		fresh, err := s.store.GetRun(r.Context(), account.ID, row.ID)
		if mapStoreErr(w, r, err) {
			return
		}
		if fresh.Status != "streaming" && fresh.Status != "waiting_approval" {
			s.answerStop(w, r, account, user, party.shared, fresh, "", false, false)
			return
		}
		row = fresh
	}
	if s.runs != nil {
		s.runs.MarkStop(row.ID)
	}
	if err := s.cancelGuest(r.Context(), account.ID, row); err != nil {
		if s.runs != nil {
			s.runs.ClearStop(row.ID)
		}
		s.answerStop(w, r, account, user, party.shared, row, "", false, true)
		return
	}
	if s.runs != nil {
		s.runs.CommitStop(row.ID)
	}
	stopped, text, changed, err := s.store.StopRun(r.Context(), account.ID, row.ID, true)
	if mapStoreErr(w, r, err) {
		return
	}
	if changed {
		// Status stopped reaches the after-run hook, which ends an
		// always-approve grant once no covered run is still open.
		s.finishStop(r.Context(), account, row)
		s.answerStop(w, r, account, user, party.shared, stopped, text, true, false)
		return
	}
	fresh, err := s.store.GetRun(r.Context(), account.ID, row.ID)
	if mapStoreErr(w, r, err) {
		return
	}
	s.answerStop(w, r, account, user, party.shared, fresh, "", false, false)
}

func (s *Server) finishStop(ctx context.Context, user store.User, row store.Run) {
	s.runs.Hub.Notify(row.ID)
	s.runs.Release(s.stopJob(ctx, user, row), "stopped")
}

func (s *Server) stopJob(ctx context.Context, user store.User, row store.Run) run.Job {
	job := run.Job{UserID: user.ID, ThreadID: row.ThreadID, AgentID: row.AgentID, RunID: row.ID}
	if msg, err := s.store.UserMessageForRun(ctx, user.ID, row.ID); err == nil {
		job.MessageID = msg.ID
		job.Text = msg.Body
	}
	if th, err := s.store.GetThread(ctx, user.ID, row.ThreadID); err == nil {
		job.SessionID = th.CastSessionID
	}
	return job
}

func (s *Server) cancelGuest(ctx context.Context, userID string, row store.Run) error {
	h, _, _ := s.hostConfigForAgentID(ctx, userID, row.AgentID)
	if h == nil {
		return host.ErrCancel
	}
	endpoint, token, err := s.store.VMCredentials(ctx, userID, row.AgentID)
	if err != nil || endpoint == "" || token == "" {
		return host.ErrCancel
	}
	return h.Cancel(ctx, endpoint, token, row.ID)
}

func (s *Server) answerStop(w http.ResponseWriter, r *http.Request, account, viewer store.User, shared bool, row store.Run, text string, changed, still bool) {
	hx := r.Header.Get("HX-Request") == "true"
	if still {
		if hx {
			body, err := s.pendingStopHTML(r.Context(), account, viewer, shared, row, from(r).CSRF, stillRunning)
			if err != nil {
				http.Error(w, "Error", http.StatusInternalServerError)
				return
			}
			writeHTML(w, http.StatusOK, body)
			return
		}
		http.Redirect(w, r, agentThreadPath(row.AgentID, row.ThreadID)+"&notice=running", http.StatusSeeOther)
		return
	}
	if changed || row.Status == "stopped" {
		if hx {
			if text == "" {
				if got, err := s.store.RunText(r.Context(), account.ID, row.ID); err == nil {
					text = got
				}
			}
			writeHTML(w, http.StatusOK, s.stoppedTurnHTML(r.Context(), account, viewer, shared, row, text, from(r).CSRF))
			return
		}
		http.Redirect(w, r, agentThreadPath(row.AgentID, row.ThreadID), http.StatusSeeOther)
		return
	}
	if !openRunStatus(row.Status) {
		if hx {
			w.Header().Set("HX-Redirect", agentThreadPath(row.AgentID, row.ThreadID))
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.Redirect(w, r, agentThreadPath(row.AgentID, row.ThreadID), http.StatusSeeOther)
		return
	}
	if hx {
		body, err := s.pendingStopHTML(r.Context(), account, viewer, shared, row, from(r).CSRF, "")
		if err != nil {
			http.Error(w, "Error", http.StatusInternalServerError)
			return
		}
		writeHTML(w, http.StatusOK, body)
		return
	}
	http.Redirect(w, r, agentThreadPath(row.AgentID, row.ThreadID), http.StatusSeeOther)
}

func agentThreadPath(agentID, threadID string) string {
	return "/agents/" + url.PathEscape(agentID) + "?thread=" + url.QueryEscape(threadID)
}

func writeHTML(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func (s *Server) pendingStopHTML(ctx context.Context, account, viewer store.User, shared bool, row store.Run, csrf, note string) (string, error) {
	agent := agentView{ID: row.AgentID, Color: "c0", Letter: "?"}
	if got, err := s.store.GetAgent(ctx, account.ID, row.AgentID); err == nil {
		agent = presentAgent(got, true, userLocation(viewer.Timezone))
	}
	view := s.paintLive(ctx, account, row, agent, csrf)
	view.Note = note
	rows, err := s.store.ListRunApprovals(ctx, account.ID, row.ID)
	if err != nil {
		return "", err
	}
	for _, item := range rows {
		view.Cards = append(view.Cards, s.presentApproval(ctx, item, viewer, csrf))
	}
	view.Cards = append(view.Cards, s.connectCardViews(ctx, account, row.AgentID, csrf)...)
	view.Cards = append(view.Cards, s.secretDeleteViews(ctx, account, row.AgentID, csrf)...)
	view.Cards = chatApprovals(view.Cards)
	view.SecretCards = s.secretCardViews(ctx, account, row.AgentID, csrf)
	if shared {
		view = stripLive(view)
	}
	return execTemplate("pending", view)
}

func (s *Server) stoppedTurnHTML(ctx context.Context, account, viewer store.User, shared bool, row store.Run, text, csrf string) string {
	agent := agentView{ID: row.AgentID, Color: "c0", Letter: "?"}
	if got, err := s.store.GetAgent(ctx, account.ID, row.AgentID); err == nil {
		agent = presentAgent(got, false, userLocation(viewer.Timezone))
	}
	stamp := s.store.Now().UTC().Format(time.RFC3339)
	var msgs []store.Message
	if strings.TrimSpace(text) != "" {
		saved, err := s.store.LatestAgentReply(ctx, account.ID, row.ID)
		if err != nil || strings.TrimSpace(saved.Body) == "" {
			saved = store.Message{ID: "stop-reply", AuthorKind: "agent", AuthorID: row.AgentID, Body: text, CreatedAt: stamp}
		}
		msgs = append(msgs, saved)
	}
	msgs = append(msgs, store.Message{
		ID: "stop-note", AuthorKind: "system", AuthorID: row.AgentID, Body: store.StoppedLine, Origin: "notice", CreatedAt: stamp,
	})
	views := presentMessages(msgs, agent, s.store.Now(), userLocation(viewer.Timezone))
	if !shared {
		s.fillPageCards(ctx, viewer.ID, account.WorkspaceID, views)
	}
	for i := range views {
		views[i].ShowDay = false
	}
	if rows, err := s.store.ListRunApprovals(ctx, account.ID, row.ID); err == nil {
		var cards []cardView
		for _, item := range rows {
			cards = append(cards, s.presentApproval(ctx, item, viewer, csrf))
		}
		if shared {
			cards = stripCardViews(cards)
		}
		views = groupFoldedApprovals(weaveCards(views, cards, nil))
	}
	if rows, err := s.store.ListConnectApprovals(ctx, account.ID, row.AgentID, s.store.Now().Add(-2*time.Hour)); err == nil {
		var cards []cardView
		for _, item := range rows {
			if item.RunID != row.ID || item.Status == "consumed" {
				continue
			}
			card := s.presentConnect(account, item, csrf)
			if shared {
				card = stripCreatorCard(card)
			}
			cards = append(cards, card)
		}
		views = groupFoldedApprovals(weaveCards(views, cards, nil))
	}
	if shared {
		views = stripCreatorCards(views)
	}
	body, err := execTemplate("messages", page{Messages: views})
	if err != nil {
		return ""
	}
	if chrome, cerr := s.badgeChrome(ctx, viewer, row.AgentID, row.ID); cerr == nil {
		body += chrome
	}
	body += s.sideOOB(ctx, viewer, row.AgentID)
	return body
}
