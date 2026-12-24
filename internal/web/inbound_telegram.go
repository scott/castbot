package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/notify"
	"github.com/scott/castbot/internal/store"
)

const (
	defaultTelegramAPIBase = "https://api.telegram.org"
	telegramAPIHost        = "api.telegram.org"
)

type telegramWebhookUpdate struct {
	UpdateID      int64                  `json:"update_id"`
	Message       *telegramWebhookMsg    `json:"message"`
	CallbackQuery *telegramCallbackQuery `json:"callback_query"`
}

type telegramCallbackQuery struct {
	ID   string `json:"id"`
	From *struct {
		ID        int64  `json:"id"`
		IsBot     bool   `json:"is_bot"`
		Username  string `json:"username"`
		FirstName string `json:"first_name"`
	} `json:"from"`
	Message *telegramWebhookMsg `json:"message"`
	Data    string              `json:"data"`
}

type telegramWebhookMsg struct {
	MessageID       int64  `json:"message_id"`
	MessageThreadID int64  `json:"message_thread_id"`
	Text            string `json:"text"`
	Caption         string `json:"caption"`
	From            *struct {
		ID        int64  `json:"id"`
		IsBot     bool   `json:"is_bot"`
		Username  string `json:"username"`
		FirstName string `json:"first_name"`
	} `json:"from"`
	Chat struct {
		ID int64 `json:"id"`
	} `json:"chat"`
}

// SetTelegramAPIBase overrides https://api.telegram.org for outbound Telegram chat replies
// and webhook management in tests.
func (s *Server) SetTelegramAPIBase(base string) {
	s.chatMu.Lock()
	s.telegramAPIBase = strings.TrimRight(strings.TrimSpace(base), "/")
	s.chatMu.Unlock()
}

func (s *Server) telegramAPIBaseURL() (string, bool) {
	s.chatMu.RLock()
	base := s.telegramAPIBase
	s.chatMu.RUnlock()
	if base != "" {
		return base, true
	}
	return defaultTelegramAPIBase, false
}

func (s *Server) postTelegramWebhook(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	if ok, retry := s.allowWebhookRate(false, ip, s.webhookIPRateLimit()); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate_limited"})
		return
	}

	routeKey := r.PathValue("routeKey")
	route, _, webhookSecretHash, err := s.store.LookupChatRouteByKey(r.Context(), routeKey)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if route.Provider != store.ChatProviderTelegram {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}

	if ok, retry := s.allowWebhookRate(true, "chat:"+route.ID, inboundChatRouteRate); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate_limited"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, inboundChatMaxBody)
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "payload_too_large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request"})
		return
	}

	if !verifyTelegramSecretHeader(r, webhookSecretHash) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_signature"})
		return
	}

	var upd telegramWebhookUpdate
	if err := json.Unmarshal(rawBody, &upd); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request"})
		return
	}
	if upd.CallbackQuery != nil {
		s.handleTelegramCallbackQuery(w, r, route, upd.CallbackQuery)
		return
	}
	if upd.Message == nil {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	msg := upd.Message
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		text = strings.TrimSpace(msg.Caption)
	}
	if text == "" || msg.From == nil || msg.From.IsBot {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}

	chatID := strconv.FormatInt(msg.Chat.ID, 10)
	threadKey := chatID
	if msg.MessageThreadID > 0 {
		threadKey = fmt.Sprintf("%d:%d", msg.Chat.ID, msg.MessageThreadID)
	}
	senderName := strings.TrimSpace(msg.From.Username)
	if senderName == "" {
		senderName = strings.TrimSpace(msg.From.FirstName)
	}

	s.dispatchInboundChatAsync(InboundChatMessage{
		RouteKey:          route.RouteKey,
		RouteID:           route.ID,
		Provider:          store.ChatProviderTelegram,
		ExternalEventID:   "tg:" + strconv.FormatInt(upd.UpdateID, 10),
		ExternalScopeID:   chatID,
		ExternalChannelID: chatID,
		ExternalThreadKey: threadKey,
		ExternalMessageID: strconv.FormatInt(msg.MessageID, 10),
		SenderID:          strconv.FormatInt(msg.From.ID, 10),
		SenderName:        senderName,
		IsBot:             msg.From.IsBot,
		Text:              text,
	})

	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleTelegramCallbackQuery(w http.ResponseWriter, r *http.Request, route store.ChatRoute, cb *telegramCallbackQuery) {
	if cb == nil {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	senderID := ""
	isBot := false
	if cb.From != nil {
		senderID = strconv.FormatInt(cb.From.ID, 10)
		isBot = cb.From.IsBot
	}
	chatID := ""
	var msgID int64
	origText := ""
	if cb.Message != nil {
		chatID = strconv.FormatInt(cb.Message.Chat.ID, 10)
		msgID = cb.Message.MessageID
		origText = cb.Message.Text
	}
	res := s.handleExternalApprovalAction(r.Context(), route, externalApprovalRequest{
		Provider:        store.ChatProviderTelegram,
		ExternalScopeID: chatID,
		SenderID:        senderID,
		IsBot:           isBot,
		Token:           strings.TrimSpace(cb.Data),
	})
	apiCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), chatOutboundTimeout)
	defer cancel()
	s.answerTelegramCallback(apiCtx, route.UserID, cb.ID, res.StatusText)
	if res.UpdateMessage && chatID != "" && msgID > 0 {
		s.editTelegramApprovalMessage(apiCtx, route.UserID, chatID, msgID, origText, res.StatusText)
	}
	writeJSON(w, res.HTTPStatus, map[string]any{
		"ok":     res.HTTPStatus == http.StatusOK,
		"status": res.Outcome,
		"text":   res.StatusText,
	})
}

func verifyTelegramSecretHeader(r *http.Request, expectedHash string) bool {
	if expectedHash == "" {
		return false
	}
	got := r.Header.Get("X-Telegram-Bot-Api-Secret-Token")
	if got == "" {
		return false
	}
	sum := sha256.Sum256([]byte(got))
	gotHex := hex.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(gotHex), []byte(expectedHash)) == 1
}

type telegramChatReplySender struct {
	srv *Server
}

func (rs *telegramChatReplySender) SendReply(ctx context.Context, userID string, reply ChatReply) error {
	if rs == nil || rs.srv == nil {
		return errors.New("telegram reply sender not configured")
	}
	on, err := rs.srv.store.ConnectionSwitchedOn(ctx, userID, connect.Telegram)
	if err != nil {
		return errors.New("telegram connection lookup failed")
	}
	if !on {
		return errors.New("telegram connection is not enabled")
	}
	raw, err := rs.srv.store.ConnectionValue(ctx, userID, connect.Telegram)
	if err != nil {
		return errors.New("telegram connection token is not configured")
	}
	botToken, _, okVault := connect.SplitVault(raw)
	botToken = strings.TrimSpace(botToken)
	if !okVault || !validTelegramBotTokenShape(botToken) {
		return errors.New("telegram connection token is invalid")
	}

	chatID, err := notify.ValidateTelegramChatID(reply.ExternalChannelID)
	if err != nil {
		return errors.New("invalid telegram chat id")
	}
	payload := map[string]any{
		"chat_id": chatID,
		"text":    reply.Text,
	}
	if reply.ReplyMode == store.ChatReplyModeThread {
		if msgID, perr := strconv.ParseInt(strings.TrimSpace(reply.ReplyToMessageID), 10, 64); perr == nil && msgID > 0 {
			payload["reply_to_message_id"] = msgID
		}
	}
	if topicID := parseTelegramTopicID(reply.ExternalThreadKey); topicID > 0 {
		payload["message_thread_id"] = topicID
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return errors.New("invalid telegram reply payload")
	}

	baseURL, customBase := rs.srv.telegramAPIBaseURL()
	endpoint := baseURL + "/bot" + botToken + "/sendMessage"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		// Never expose err directly because it may include the bot token URL.
		return errors.New("invalid telegram api url")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	client, cleanup := rs.srv.chatOutboundClient(telegramAPIHost, customBase)
	if cleanup != nil {
		defer cleanup()
	}
	resp, err := client.Do(req)
	if err != nil {
		// Never expose err directly because *url.Error embeds /bot<token>/sendMessage.
		return errors.New("telegram reply delivery failed: " + connect.Redact(botToken, safeOutboundErr(err)))
	}
	defer resp.Body.Close()
	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, chatOutboundMaxResp))
	if err != nil {
		return errors.New("telegram reply read failed")
	}
	redacted := connect.Redact(botToken, string(rawResp))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New("telegram api returned HTTP " + strconv.Itoa(resp.StatusCode))
	}
	var parsed struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal([]byte(redacted), &parsed); err != nil {
		return errors.New("telegram api returned invalid json")
	}
	if !parsed.OK {
		desc := strings.TrimSpace(connect.Redact(botToken, parsed.Description))
		if len(desc) > 120 {
			desc = desc[:120]
		}
		if desc == "" {
			return errors.New("telegram sendMessage failed")
		}
		return errors.New("telegram sendMessage failed: " + desc)
	}
	return nil
}

func validTelegramBotTokenShape(token string) bool {
	if token == "" || len(token) > 128 || strings.ContainsAny(token, " \t/?#\\@\x00\r\n") {
		return false
	}
	return strings.Contains(token, ":")
}

func parseTelegramTopicID(threadKey string) int64 {
	_, topicPart, ok := strings.Cut(strings.TrimSpace(threadKey), ":")
	if !ok || topicPart == "" {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(topicPart), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func (s *Server) hasActiveTelegramWebhookRoute(ctx context.Context, userID string) bool {
	routes, err := s.store.ListChatRoutes(ctx, userID)
	if err != nil {
		return false
	}
	for _, rt := range routes {
		if rt.Provider == store.ChatProviderTelegram && rt.Enabled && rt.Transport == store.ChatTransportWebhook {
			return true
		}
	}
	return false
}
