package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/scott/castbot/internal/castcfg"
	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/notify"
	"github.com/scott/castbot/internal/risk"
	"github.com/scott/castbot/internal/run"
	"github.com/scott/castbot/internal/store"
)

// SetNotifySender registers a channel sender on the server's notification dispatcher.
func (s *Server) SetNotifySender(kind string, sender notify.Sender) {
	if s.notify != nil {
		s.notify.RegisterSender(kind, sender)
	}
}

// SetSMTP configures instance-level SMTP delivery for email alerts.
func (s *Server) SetSMTP(cfg notify.SMTPConfig) {
	s.mu.Lock()
	s.smtp = cfg
	s.mu.Unlock()
	if s.notify != nil {
		s.notify.RegisterSender(notify.ChannelEmail, notify.NewEmailSender(s.store, notify.EmailOptions{
			SMTP: cfg,
		}))
	}
}

func (s *Server) smtpConfig() notify.SMTPConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.smtp
}

func (s *Server) notifyConnectionToken(ctx context.Context, userID, connID string) (string, string, error) {
	on, err := s.store.ConnectionSwitchedOn(ctx, userID, connID)
	if err != nil {
		return "", "", err
	}
	if !on {
		return "", "", connect.ErrNoGrant
	}
	raw, err := s.store.ConnectionValue(ctx, userID, connID)
	if err != nil {
		return "", "", err
	}
	return s.connectionAccess(ctx, userID, connID, raw)
}

// Notifier returns the server's notification dispatcher.
func (s *Server) Notifier() *notify.Dispatcher {
	return s.notify
}

func (s *Server) emitNotify(ctx context.Context, ev notify.Event) {
	if s.notify == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_ = s.notify.Emit(ctx, ev)
}

func (s *Server) cancelNotify(ctx context.Context, userID string, kind notify.EventKind, eventID string) {
	if s.notify == nil || userID == "" || eventID == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_ = s.notify.Cancel(ctx, userID, kind, eventID)
}

func (s *Server) notificationActionable(ctx context.Context, userID string, kind notify.EventKind, eventID string) (bool, error) {
	switch kind {
	case notify.KindApproval:
		row, err := s.store.GetApproval(ctx, userID, eventID)
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return pendingAndUnexpired(row.Status, row.ExpiresAt, s.store.Now()), nil
	case notify.KindConnectApproval:
		row, err := s.store.GetConnectApproval(ctx, userID, eventID)
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return pendingAndUnexpired(row.Status, row.ExpiresAt, s.store.Now()), nil
	case notify.KindSecretRequest:
		row, err := s.store.GetSecretRequest(ctx, userID, eventID)
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return pendingAndUnexpired(row.Status, row.ExpiresAt, s.store.Now()), nil
	case notify.KindSecretDelete:
		row, err := s.store.GetSecretDelete(ctx, userID, eventID)
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return pendingAndUnexpired(row.Status, row.ExpiresAt, s.store.Now()), nil
	default:
		return true, nil
	}
}

func pendingAndUnexpired(status, expiresAt string, now time.Time) bool {
	if status != "pending" {
		return false
	}
	if expiresAt != "" {
		if exp, err := time.Parse(time.RFC3339, expiresAt); err == nil && !now.Before(exp) {
			return false
		}
	}
	return true
}

func (s *Server) agentDisplayName(ctx context.Context, userID, agentID string) string {
	if agent, err := s.store.GetAgent(ctx, userID, agentID); err == nil {
		if name := strings.TrimSpace(agent.Name); name != "" {
			return name
		}
	}
	return "Agent"
}

// notifyPermission is registered after denyRoutinePermission, autoPermission,
// and grantPermission. It re-reads the approval row and notifies only when the
// card is still pending a human decision.
func (s *Server) notifyPermission(job run.Job, appr store.Approval) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	fresh, err := s.store.GetApproval(ctx, job.UserID, appr.ID)
	if err != nil || fresh.Status != "pending" || fresh.Origin != "web" {
		return
	}
	agentName := s.agentDisplayName(ctx, job.UserID, fresh.AgentID)
	summary := approvalNotifySummary(fresh.Tool, fresh.Arguments)
	spoof := risk.DetectSpoofing(fresh.Tool, fresh.Arguments)
	if spoof.Detected {
		summary = risk.RevealSpoofing(summary)
	}
	var approveTok, denyTok string
	exp, _ := time.Parse(time.RFC3339, fresh.ExpiresAt)
	callHash := store.RuntimeApprovalCallHash(fresh.Tool, fresh.Arguments)
	if aTok, dTok, merr := s.store.MintApprovalActionTokens(ctx, job.UserID, string(notify.KindApproval), fresh.ID, callHash, exp); merr == nil {
		approveTok, denyTok = aTok, dTok
	}
	deepLink := "/approvals/" + url.PathEscape(fresh.ID)
	s.emitNotify(ctx, notify.Event{
		UserID:       job.UserID,
		Kind:         notify.KindApproval,
		EventID:      fresh.ID,
		AgentID:      fresh.AgentID,
		AgentName:    agentName,
		Title:        agentName + " needs approval",
		Body:         summary,
		DeepLink:     deepLink,
		CreatedAt:    fresh.CreatedAt,
		SpoofWarning: spoof.Summary,
		ApproveToken: approveTok,
		DenyToken:    denyTok,
	})
	chatSummary := summary
	if spoof.Detected {
		chatSummary = "[WARNING: Suspicious characters detected] " + chatSummary
	}
	s.notifyInboundChatApprovalWait(ctx, job.UserID, job.RunID, chatSummary, deepLink)
}

func (s *Server) notifyConnectApproval(ctx context.Context, userID string, row store.ConnectApproval) {
	if row.ID == "" || row.Status != "pending" {
		return
	}
	agentName := s.agentDisplayName(ctx, userID, row.AgentID)
	connLabel := row.Connection
	if entry, ok := connect.Lookup(row.Connection); ok && entry.Title != "" {
		connLabel = entry.Title
	}
	action := strings.TrimSpace(row.Action)
	if action == "" {
		action = strings.TrimSpace(row.Method + " " + row.Path)
	}
	spoof := risk.DetectSpoofing(row.Action, row.Method, row.Path)
	body := connect.ScrubReason(action)
	if spoof.Detected {
		body = risk.RevealSpoofing(body)
	}
	if connLabel != "" {
		if body != "" {
			body = connLabel + ": " + body
		} else {
			body = connLabel
		}
	}
	var approveTok, denyTok string
	exp, _ := time.Parse(time.RFC3339, row.ExpiresAt)
	if aTok, dTok, merr := s.store.MintApprovalActionTokens(ctx, userID, string(notify.KindConnectApproval), row.ID, row.RequestHash, exp); merr == nil {
		approveTok, denyTok = aTok, dTok
	}
	deepLink := "/connect-approvals/" + url.PathEscape(row.ID)
	s.emitNotify(ctx, notify.Event{
		UserID:       userID,
		Kind:         notify.KindConnectApproval,
		EventID:      row.ID,
		AgentID:      row.AgentID,
		AgentName:    agentName,
		Title:        agentName + " needs connection approval",
		Body:         body,
		DeepLink:     deepLink,
		CreatedAt:    row.CreatedAt,
		SpoofWarning: spoof.Summary,
		ApproveToken: approveTok,
		DenyToken:    denyTok,
	})
	if row.RunID != "" {
		chatBody := body
		if spoof.Detected {
			chatBody = "[WARNING: Suspicious characters detected] " + chatBody
		}
		s.notifyInboundChatApprovalWait(ctx, userID, row.RunID, chatBody, deepLink)
	}
}

func (s *Server) notifySecretRequest(ctx context.Context, userID string, row store.SecretRequest) {
	if row.ID == "" || row.Status != "pending" {
		return
	}
	agentName := s.agentDisplayName(ctx, userID, row.AgentID)
	label := strings.TrimSpace(row.Label)
	if entry, ok := connect.Lookup(row.Connection); ok && entry.Title != "" {
		label = "Connect " + entry.Title
	} else if label == "" {
		label = row.Connection
	}
	body := label
	if reason := connect.ScrubReason(row.Reason); reason != "" {
		if body != "" {
			body += ": " + reason
		} else {
			body = reason
		}
	}
	s.emitNotify(ctx, notify.Event{
		UserID:    userID,
		Kind:      notify.KindSecretRequest,
		EventID:   row.ID,
		AgentID:   row.AgentID,
		AgentName: agentName,
		Title:     agentName + " requested a secret",
		Body:      body,
		DeepLink:  "/secret-requests/" + url.PathEscape(row.ID),
		CreatedAt: row.CreatedAt,
	})
}

func (s *Server) notifySecretDelete(ctx context.Context, userID string, row store.SecretDelete) {
	if row.ID == "" || row.Status != "pending" {
		return
	}
	agentName := s.agentDisplayName(ctx, userID, row.AgentID)
	body := "Delete " + row.Name
	if reason := connect.ScrubReason(row.Reason); reason != "" {
		body += ": " + reason
	}
	s.emitNotify(ctx, notify.Event{
		UserID:    userID,
		Kind:      notify.KindSecretDelete,
		EventID:   row.ID,
		AgentID:   row.AgentID,
		AgentName: agentName,
		Title:     agentName + " wants to delete a secret",
		Body:      body,
		DeepLink:  "/agents/" + url.PathEscape(row.AgentID) + "?panel=approvals#appr-" + url.PathEscape(row.ID),
		CreatedAt: row.CreatedAt,
	})
}

func (s *Server) notifyRoutineOutcome(ctx context.Context, job run.Job, rr store.RoutineRun, finalStatus, detail string) {
	var kind notify.EventKind
	var verb string
	switch finalStatus {
	case store.RoutineFailed:
		kind = notify.KindRoutineFailed
		verb = "failed"
	case store.RoutineExpired:
		kind = notify.KindRoutineExpired
		verb = "expired"
	case store.RoutineDone, store.RoutineLate:
		kind = notify.KindRoutineDone
		verb = "finished"
	default:
		return
	}
	agentName := s.agentDisplayName(ctx, job.UserID, job.AgentID)
	routineName := "Routine"
	if routine, err := s.store.GetRoutine(ctx, job.UserID, rr.RoutineID); err == nil {
		if name := strings.TrimSpace(routine.Name); name != "" {
			routineName = name
		}
	}
	threadID := rr.ThreadID
	if threadID == "" {
		threadID = job.ThreadID
	}
	deepLink := "/agents/" + url.PathEscape(job.AgentID)
	if threadID != "" {
		deepLink += "?thread=" + url.QueryEscape(threadID)
	}
	body := strings.TrimSpace(detail)
	if body == "" {
		body = routineName + " " + verb
	} else {
		body = routineName + ": " + body
	}
	s.emitNotify(ctx, notify.Event{
		UserID:    job.UserID,
		Kind:      kind,
		EventID:   rr.ID,
		AgentID:   job.AgentID,
		AgentName: agentName,
		Title:     agentName + ": " + routineName + " " + verb,
		Body:      body,
		DeepLink:  deepLink,
		CreatedAt: s.store.Now().UTC().Format(time.RFC3339),
	})
}

func approvalNotifySummary(tool, rawArgs string) string {
	tool = strings.TrimSpace(tool)
	if tool == "" {
		tool = "Tool"
	}
	rawArgs = strings.TrimSpace(rawArgs)
	if rawArgs == "" || rawArgs == "{}" {
		return tool
	}
	clean, _, err := castcfg.ScrubJSON(json.RawMessage(rawArgs))
	if err != nil || len(clean) == 0 {
		return tool
	}
	var obj map[string]any
	if err := json.Unmarshal(clean, &obj); err != nil {
		return tool
	}
	for _, key := range []string{"command", "cmd", "path", "file_path", "target", "url", "query"} {
		v, ok := obj[key].(string)
		if !ok {
			continue
		}
		v = connect.ScrubReason(v)
		if v == "" || v == "[redacted]" {
			continue
		}
		summary := tool + ": " + v
		if len(summary) > 140 {
			summary = strings.TrimSpace(summary[:140])
		}
		return summary
	}
	return tool
}

func (s *Server) getConnectApproval(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	row, err := s.store.GetConnectApproval(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(row.AgentID)+"?panel=approvals#appr-"+url.PathEscape(row.ID), http.StatusFound)
}

func (s *Server) getSecretRequest(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	row, err := s.store.GetSecretRequest(r.Context(), user.ID, r.PathValue("id"))
	if s.missing(w, err) {
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(row.AgentID)+"?panel=approvals#secret-"+url.PathEscape(row.ID), http.StatusFound)
}
