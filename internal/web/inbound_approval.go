package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/notify"
	"github.com/scott/castbot/internal/run"
	"github.com/scott/castbot/internal/store"
)

type externalApprovalRequest struct {
	Provider        string
	ExternalScopeID string
	SenderID        string
	IsBot           bool
	Token           string
}

type externalApprovalResult struct {
	HTTPStatus    int
	Outcome       string // "approved", "denied", "already_settled", "expired", "inactive", "replacing", "forbidden", "not_found", "error"
	StatusText    string // short human-readable status for toast / message update
	UpdateMessage bool
}

func providerLabel(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case store.ChatProviderSlack:
		return "Slack"
	case store.ChatProviderTelegram:
		return "Telegram"
	default:
		return "external chat"
	}
}

// handleExternalApprovalAction validates and resolves a pending runtime or
// connection approval triggered by an authenticated Slack or Telegram button
// callback. Every lookup is strictly scoped to route.UserID.
func (s *Server) handleExternalApprovalAction(ctx context.Context, route store.ChatRoute, req externalApprovalRequest) externalApprovalResult {
	if !route.Enabled || !route.AllowApprovals {
		s.logger().Info("external approval rejected", "route_id", route.ID, "provider", route.Provider, "reason", "route_disabled")
		return externalApprovalResult{HTTPStatus: http.StatusForbidden, Outcome: "forbidden", StatusText: "Approvals are disabled on this route."}
	}
	if req.IsBot {
		s.logger().Info("external approval rejected", "route_id", route.ID, "provider", route.Provider, "reason", "bot_sender")
		return externalApprovalResult{HTTPStatus: http.StatusForbidden, Outcome: "forbidden", StatusText: "Bots cannot decide approvals."}
	}
	senderID := strings.TrimSpace(req.SenderID)
	if len(route.AllowedSenders) == 0 || senderID == "" || !chatSenderAllowed(route.AllowedSenders, senderID) {
		s.logger().Info("external approval rejected", "route_id", route.ID, "provider", route.Provider, "reason", "sender_not_allowed")
		return externalApprovalResult{HTTPStatus: http.StatusForbidden, Outcome: "forbidden", StatusText: "You are not authorized to decide approvals."}
	}
	if route.ExternalScopeID != "" && strings.TrimSpace(req.ExternalScopeID) != route.ExternalScopeID {
		s.logger().Info("external approval rejected", "route_id", route.ID, "provider", route.Provider, "reason", "scope_mismatch")
		return externalApprovalResult{HTTPStatus: http.StatusForbidden, Outcome: "forbidden", StatusText: "Channel scope does not match this route."}
	}

	tok, err := s.store.LookupApprovalActionToken(ctx, route.UserID, req.Token)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return externalApprovalResult{HTTPStatus: http.StatusNotFound, Outcome: "not_found", StatusText: "Approval not found."}
		}
		return externalApprovalResult{HTTPStatus: http.StatusInternalServerError, Outcome: "error", StatusText: "Could not load approval."}
	}
	if tok.UserID != route.UserID {
		return externalApprovalResult{HTTPStatus: http.StatusNotFound, Outcome: "not_found", StatusText: "Approval not found."}
	}

	now := s.store.Now()
	if exp, perr := time.Parse(time.RFC3339, tok.ExpiresAt); perr == nil && !now.Before(exp) {
		return externalApprovalResult{
			HTTPStatus:    http.StatusConflict,
			Outcome:       "expired",
			StatusText:    "Expired",
			UpdateMessage: true,
		}
	}

	switch tok.Kind {
	case string(notify.KindApproval):
		return s.resolveExternalRuntimeApproval(ctx, route, tok, senderID)
	case string(notify.KindConnectApproval):
		return s.resolveExternalConnectApproval(ctx, route, tok, senderID)
	default:
		return externalApprovalResult{HTTPStatus: http.StatusNotFound, Outcome: "not_found", StatusText: "Approval not found."}
	}
}

func (s *Server) resolveExternalRuntimeApproval(ctx context.Context, route store.ChatRoute, tok store.ApprovalActionToken, senderID string) externalApprovalResult {
	owner, err := s.store.GetUser(ctx, route.UserID)
	if err != nil {
		return externalApprovalResult{HTTPStatus: http.StatusNotFound, Outcome: "not_found", StatusText: "Approval not found."}
	}
	current, err := s.store.GetApproval(ctx, owner.ID, tok.ApprovalID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return externalApprovalResult{HTTPStatus: http.StatusNotFound, Outcome: "not_found", StatusText: "Approval not found."}
		}
		return externalApprovalResult{HTTPStatus: http.StatusInternalServerError, Outcome: "error", StatusText: "Could not load approval."}
	}
	if current.Origin != "web" {
		return externalApprovalResult{HTTPStatus: http.StatusConflict, Outcome: "inactive", StatusText: "Not actionable here."}
	}
	// Exact-call hash binding: refuse if tool or arguments differ from minted token.
	if tok.CallHash != "" && store.RuntimeApprovalCallHash(current.Tool, current.Arguments) != tok.CallHash {
		return externalApprovalResult{HTTPStatus: http.StatusConflict, Outcome: "inactive", StatusText: "Approval payload mismatch."}
	}
	if s.replacing(ctx, owner.ID, current.AgentID) {
		return externalApprovalResult{HTTPStatus: http.StatusConflict, Outcome: "replacing", StatusText: "Machine is being replaced. Try again when ready."}
	}
	if current.Status != "pending" {
		return externalApprovalResult{
			HTTPStatus:    http.StatusOK,
			Outcome:       "already_settled",
			StatusText:    settledApprovalLabel(current.Status),
			UpdateMessage: true,
		}
	}
	if !pendingAndUnexpired(current.Status, current.ExpiresAt, s.store.Now()) {
		return externalApprovalResult{
			HTTPStatus:    http.StatusConflict,
			Outcome:       "expired",
			StatusText:    "Expired",
			UpdateMessage: true,
		}
	}
	runRow, err := s.store.GetRun(ctx, owner.ID, current.RunID)
	if err != nil {
		return externalApprovalResult{HTTPStatus: http.StatusNotFound, Outcome: "not_found", StatusText: "Run not found."}
	}
	if runTerminal(runRow.Status) {
		_, changed, _ := s.store.MarkPendingInactive(ctx, owner.ID, current.ID, "user", owner.ID)
		if changed {
			s.cancelNotify(ctx, owner.ID, notify.KindApproval, current.ID)
			s.bumpApprovals()
			s.runs.Hub.Notify(runRow.ID)
		}
		return externalApprovalResult{
			HTTPStatus:    http.StatusConflict,
			Outcome:       "inactive",
			StatusText:    "No longer active",
			UpdateMessage: true,
		}
	}

	allow := tok.Decision == "approved"
	status := "denied"
	action := "approval.denied"
	if allow {
		status = "approved"
		action = "approval.approved"
	}

	row, claimed, err := s.store.ClaimDecision(ctx, owner.ID, current.ID, runRow.ID, status, owner.ID)
	if err != nil {
		return externalApprovalResult{HTTPStatus: http.StatusInternalServerError, Outcome: "error", StatusText: "Could not claim approval."}
	}
	if !claimed {
		return externalApprovalResult{
			HTTPStatus:    http.StatusOK,
			Outcome:       "already_settled",
			StatusText:    settledApprovalLabel(row.Status),
			UpdateMessage: true,
		}
	}
	if !s.markBusy(row.ID) {
		return externalApprovalResult{HTTPStatus: http.StatusOK, Outcome: "already_settled", StatusText: "Already processing."}
	}
	defer s.clearBusy(row.ID)

	postCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), decisionTimeout)
	defer cancel()
	if err := s.postPermission(postCtx, owner, runRow, row.RequestID, allow, true); err != nil {
		if errors.Is(err, errNoMachine) {
			_, _ = s.store.MarkNoMachine(postCtx, owner.ID, row.ID)
			s.bumpApprovals()
			s.runs.Hub.Notify(runRow.ID)
			return externalApprovalResult{HTTPStatus: http.StatusConflict, Outcome: "inactive", StatusText: "No live machine", UpdateMessage: true}
		}
		if lostPermission(err) {
			_, _ = s.store.MarkInactive(postCtx, owner.ID, row.ID, "user", owner.ID)
			s.bumpApprovals()
			s.runs.Hub.Notify(runRow.ID)
			return externalApprovalResult{HTTPStatus: http.StatusConflict, Outcome: "inactive", StatusText: "No longer active", UpdateMessage: true}
		}
		_ = s.store.ReleaseDecision(postCtx, owner.ID, row.ID, status, owner.ID)
		return externalApprovalResult{HTTPStatus: http.StatusBadGateway, Outcome: "error", StatusText: "The agent did not accept that decision."}
	}

	_ = s.store.WriteDecisionAudit(postCtx, owner.ID, row.ID, action, "user", owner.ID)
	_ = s.store.RecordConnectAudit(postCtx, owner.ID, "approval.external_"+status, runRow.AgentID, map[string]any{
		"provider":    route.Provider,
		"route_id":    route.ID,
		"sender_id":   senderID,
		"approval_id": row.ID,
		"kind":        "approval",
		"outcome":     status,
	})
	_ = s.store.MarkSent(postCtx, owner.ID, row.ID)
	_ = s.store.MarkApprovalActionTokenUsed(postCtx, owner.ID, tok.Kind, row.ID)
	s.cancelNotify(postCtx, owner.ID, notify.KindApproval, row.ID)
	_ = s.store.ResumeAfterApproval(postCtx, owner.ID, runRow.ID)
	s.bumpApprovals()
	if s.base.Err() == nil {
		s.loopWG.Add(1)
		go func() {
			defer s.loopWG.Done()
			s.afterSecretRun(run.Job{UserID: owner.ID, AgentID: runRow.AgentID, RunID: runRow.ID})
		}()
	}
	s.runs.Hub.Notify(runRow.ID)

	label := "Denied via " + providerLabel(route.Provider)
	if allow {
		label = "Approved via " + providerLabel(route.Provider)
	}
	return externalApprovalResult{
		HTTPStatus:    http.StatusOK,
		Outcome:       status,
		StatusText:    label,
		UpdateMessage: true,
	}
}

func (s *Server) resolveExternalConnectApproval(ctx context.Context, route store.ChatRoute, tok store.ApprovalActionToken, senderID string) externalApprovalResult {
	owner, err := s.store.GetUser(ctx, route.UserID)
	if err != nil {
		return externalApprovalResult{HTTPStatus: http.StatusNotFound, Outcome: "not_found", StatusText: "Approval not found."}
	}
	current, err := s.store.GetConnectApproval(ctx, owner.ID, tok.ApprovalID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return externalApprovalResult{HTTPStatus: http.StatusNotFound, Outcome: "not_found", StatusText: "Approval not found."}
		}
		return externalApprovalResult{HTTPStatus: http.StatusInternalServerError, Outcome: "error", StatusText: "Could not load approval."}
	}
	// Exact-call hash binding.
	if tok.CallHash != "" && current.RequestHash != tok.CallHash {
		return externalApprovalResult{HTTPStatus: http.StatusConflict, Outcome: "inactive", StatusText: "Approval payload mismatch."}
	}
	if s.replacing(ctx, owner.ID, current.AgentID) {
		return externalApprovalResult{HTTPStatus: http.StatusConflict, Outcome: "replacing", StatusText: "Machine is being replaced. Try again when ready."}
	}
	current, _ = s.store.ExpireConnectApproval(ctx, owner.ID, current.ID)
	if current.Status != "pending" {
		outcome := "already_settled"
		code := http.StatusOK
		if current.Status == "expired" {
			outcome = "expired"
			code = http.StatusConflict
		}
		return externalApprovalResult{
			HTTPStatus:    code,
			Outcome:       outcome,
			StatusText:    settledApprovalLabel(current.Status),
			UpdateMessage: true,
		}
	}
	if current.RunID != "" {
		if runRow, rerr := s.store.GetRun(ctx, owner.ID, current.RunID); rerr == nil && runTerminal(runRow.Status) {
			return externalApprovalResult{
				HTTPStatus:    http.StatusConflict,
				Outcome:       "inactive",
				StatusText:    "No longer active",
				UpdateMessage: true,
			}
		}
	}

	row, changed, err := s.store.DecideConnectApproval(ctx, owner.ID, current.ID, tok.Decision)
	if err != nil {
		return externalApprovalResult{HTTPStatus: http.StatusInternalServerError, Outcome: "error", StatusText: "Could not decide approval."}
	}
	if !changed {
		return externalApprovalResult{
			HTTPStatus:    http.StatusOK,
			Outcome:       "already_settled",
			StatusText:    settledApprovalLabel(row.Status),
			UpdateMessage: true,
		}
	}
	_ = s.store.RecordConnectAudit(ctx, owner.ID, "connection.external_"+tok.Decision, row.AgentID, map[string]any{
		"provider":    route.Provider,
		"route_id":    route.ID,
		"sender_id":   senderID,
		"approval_id": row.ID,
		"connection":  row.Connection,
		"kind":        "connect_approval",
		"outcome":     tok.Decision,
	})
	_ = s.store.MarkApprovalActionTokenUsed(ctx, owner.ID, tok.Kind, row.ID)
	s.cancelNotify(ctx, owner.ID, notify.KindConnectApproval, row.ID)
	s.notifyAgent(ctx, owner.ID, row.AgentID)

	label := "Denied via " + providerLabel(route.Provider)
	if tok.Decision == "approved" {
		label = "Approved via " + providerLabel(route.Provider)
	}
	return externalApprovalResult{
		HTTPStatus:    http.StatusOK,
		Outcome:       tok.Decision,
		StatusText:    label,
		UpdateMessage: true,
	}
}

func settledApprovalLabel(status string) string {
	switch status {
	case "approved", "consumed":
		return "Already approved"
	case "denied":
		return "Already denied"
	case "expired":
		return "Expired"
	default:
		return "No longer active"
	}
}

func settledMessageText(origText, statusText string) string {
	origText = strings.TrimSpace(origText)
	if origText == "" {
		return "Status: " + statusText
	}
	return origText + "\n\nStatus: " + statusText
}

// updateSlackApprovalMessage removes the interactive buttons from the Slack
// alert message and displays the settled status using chat.update (or a
// validated response_url fallback).
func (s *Server) updateSlackApprovalMessage(ctx context.Context, userID, channelID, messageTS, origText, statusText, responseURL string) {
	updatedText := settledMessageText(origText, statusText)
	blocks := []any{
		map[string]any{
			"type": "section",
			"text": map[string]any{
				"type": "mrkdwn",
				"text": updatedText,
			},
		},
	}

	if channelID != "" && validSlackTS(messageTS) {
		if chID, ok := validSlackReplyChannel(channelID); ok {
			if raw, err := s.store.ConnectionValue(ctx, userID, connect.Slack); err == nil {
				if token, _, aerr := s.connectionAccess(ctx, userID, connect.Slack, raw); aerr == nil && strings.TrimSpace(token) != "" {
					token = strings.TrimSpace(token)
					body, err := json.Marshal(map[string]any{
						"channel": chID,
						"ts":      messageTS,
						"text":    updatedText,
						"blocks":  blocks,
					})
					if err == nil {
						baseURL, customBase := s.slackAPIBaseURL()
						req, rerr := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat.update", bytes.NewReader(body))
						if rerr == nil {
							req.Header.Set("Authorization", "Bearer "+token)
							req.Header.Set("Content-Type", "application/json")
							req.Header.Set("Accept", "application/json")
							client, cleanup := s.chatOutboundClient(slackAPIHost, customBase)
							if cleanup != nil {
								defer cleanup()
							}
							if resp, derr := client.Do(req); derr == nil {
								_ = resp.Body.Close()
								if resp.StatusCode >= 200 && resp.StatusCode < 300 {
									return
								}
							}
						}
					}
				}
			}
		}
	}

	// Fallback to Slack response_url only if it strictly targets hooks.slack.com (or custom test host).
	responseURL = strings.TrimSpace(responseURL)
	if responseURL == "" || strings.ContainsAny(responseURL, "\x00\r\n") {
		return
	}
	u, err := url.Parse(responseURL)
	if err != nil || u == nil || u.User != nil {
		return
	}
	_, customBase := s.slackAPIBaseURL()
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if !customBase {
		if !strings.EqualFold(u.Scheme, "https") || host != "hooks.slack.com" || (u.Port() != "" && u.Port() != "443") {
			return
		}
	} else if u.Scheme != "http" && u.Scheme != "https" {
		return
	}
	body, err := json.Marshal(map[string]any{
		"replace_original": true,
		"text":             updatedText,
		"blocks":           blocks,
	})
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	client, cleanup := s.chatOutboundClient("hooks.slack.com", customBase)
	if cleanup != nil {
		defer cleanup()
	}
	if resp, derr := client.Do(req); derr == nil {
		_ = resp.Body.Close()
	}
}

func (s *Server) answerTelegramCallback(ctx context.Context, userID, callbackID, text string) {
	callbackID = strings.TrimSpace(callbackID)
	if callbackID == "" {
		return
	}
	botToken := s.telegramBotToken(ctx, userID)
	if botToken == "" {
		return
	}
	body, err := json.Marshal(map[string]any{
		"callback_query_id": callbackID,
		"text":              text,
	})
	if err != nil {
		return
	}
	s.postTelegramBotMethod(ctx, botToken, "answerCallbackQuery", body)
}

func (s *Server) editTelegramApprovalMessage(ctx context.Context, userID, chatID string, messageID int64, origText, statusText string) {
	if messageID <= 0 {
		return
	}
	validChat, err := notify.ValidateTelegramChatID(chatID)
	if err != nil {
		return
	}
	botToken := s.telegramBotToken(ctx, userID)
	if botToken == "" {
		return
	}
	body, err := json.Marshal(map[string]any{
		"chat_id":                  validChat,
		"message_id":               messageID,
		"text":                     settledMessageText(origText, statusText),
		"disable_web_page_preview": true,
		"reply_markup": map[string]any{
			"inline_keyboard": [][]any{},
		},
	})
	if err != nil {
		return
	}
	s.postTelegramBotMethod(ctx, botToken, "editMessageText", body)
}

func (s *Server) telegramBotToken(ctx context.Context, userID string) string {
	raw, err := s.store.ConnectionValue(ctx, userID, connect.Telegram)
	if err != nil {
		return ""
	}
	botToken, _, ok := connect.SplitVault(raw)
	botToken = strings.TrimSpace(botToken)
	if !ok || !validTelegramBotTokenShape(botToken) {
		return ""
	}
	return botToken
}

func (s *Server) postTelegramBotMethod(ctx context.Context, botToken, method string, body []byte) {
	baseURL, customBase := s.telegramAPIBaseURL()
	endpoint := baseURL + "/bot" + botToken + "/" + method
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	client, cleanup := s.chatOutboundClient(telegramAPIHost, customBase)
	if cleanup != nil {
		defer cleanup()
	}
	if resp, derr := client.Do(req); derr == nil {
		_ = resp.Body.Close()
	}
}

func parseTelegramInt64(raw string) int64 {
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return 0
	}
	return v
}
