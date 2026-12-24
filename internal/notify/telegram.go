package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/store"
)

const defaultTelegramAPIBase = "https://api.telegram.org"

var errTelegramChatID = errors.New("invalid telegram chat id")

// TelegramConfig is persisted in notification_channels.config_json for Telegram alerts.
type TelegramConfig struct {
	ChatID string `json:"chat_id,omitempty"`
}

// TelegramOptions configures a TelegramSender.
type TelegramOptions struct {
	// ConnectionToken resolves the user's TELEGRAM_CONNECTION vault value into
	// (botToken, defaultChatID).
	ConnectionToken ConnectionTokenFunc
	// HTTPClient overrides the outbound HTTP client. Intended for unit tests only.
	HTTPClient *http.Client
	// APIBaseURL overrides https://api.telegram.org. Intended for unit tests only.
	APIBaseURL string
}

// TelegramSender delivers alert notifications via the Telegram Bot API using
// the user's TELEGRAM_CONNECTION credentials.
type TelegramSender struct {
	store      *store.Store
	connToken  ConnectionTokenFunc
	client     *http.Client
	apiBaseURL string
}

// NewTelegramSender constructs a TelegramSender backed by st.
func NewTelegramSender(st *store.Store, opt TelegramOptions) *TelegramSender {
	client := opt.HTTPClient
	if client == nil {
		client = newSafeWebPushClient()
	}
	base := strings.TrimRight(strings.TrimSpace(opt.APIBaseURL), "/")
	if base == "" {
		base = defaultTelegramAPIBase
	}
	return &TelegramSender{
		store:      st,
		connToken:  opt.ConnectionToken,
		client:     client,
		apiBaseURL: base,
	}
}

// ValidateTelegramChatID checks that id is a valid positive or negative numeric Telegram chat ID.
func ValidateTelegramChatID(id string) (string, error) {
	if hasControlChar(id) {
		return "", errTelegramChatID
	}
	id = strings.TrimSpace(id)
	if len(id) < 1 || len(id) > 20 {
		return "", errTelegramChatID
	}
	i := 0
	if id[0] == '-' {
		if len(id) == 1 {
			return "", errTelegramChatID
		}
		i = 1
	}
	if id[i] == '0' {
		return "", errTelegramChatID
	}
	for _, r := range id[i:] {
		if r < '0' || r > '9' {
			return "", errTelegramChatID
		}
	}
	return id, nil
}

func validTelegramToken(token string) bool {
	if token == "" || len(token) > 128 || hasControlChar(token) {
		return false
	}
	if strings.ContainsAny(token, " \t/?#\\@") {
		return false
	}
	return strings.Contains(token, ":")
}

// Send delivers payload to the user's Telegram notification channel targetID.
func (t *TelegramSender) Send(ctx context.Context, userID, targetID string, payload Payload) error {
	if t == nil || t.store == nil {
		return &DeliveryError{Code: "telegram_unconfigured", Permanent: true}
	}
	ch, err := t.store.GetNotificationChannel(ctx, userID, targetID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return &DeliveryError{Code: "channel_not_found", Permanent: true}
		}
		return &DeliveryError{Code: "channel_load_failed", Permanent: false}
	}
	if ch.Kind != store.NotifyKindTelegram {
		return &DeliveryError{Code: "invalid_channel_kind", Permanent: true}
	}
	var cfg TelegramConfig
	if strings.TrimSpace(ch.ConfigJSON) != "" {
		if err := json.Unmarshal([]byte(ch.ConfigJSON), &cfg); err != nil {
			return &DeliveryError{Code: "invalid_channel_config", Permanent: true}
		}
	}
	if t.connToken == nil {
		return &DeliveryError{Code: "telegram_not_connected", Permanent: true}
	}
	botToken, defaultChatID, err := t.connToken(ctx, userID, connect.Telegram)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, connect.ErrNoGrant) || errors.Is(err, connect.ErrReconnect) {
			return &DeliveryError{Code: "telegram_not_connected", Permanent: true}
		}
		return &DeliveryError{Code: "connection_load_failed", Permanent: false}
	}
	botToken = strings.TrimSpace(botToken)
	if !validTelegramToken(botToken) {
		return &DeliveryError{Code: "invalid_telegram_token", Permanent: true}
	}
	rawChatID := strings.TrimSpace(cfg.ChatID)
	if rawChatID == "" {
		rawChatID = strings.TrimSpace(defaultChatID)
	}
	chatID, err := ValidateTelegramChatID(rawChatID)
	if err != nil {
		return &DeliveryError{Code: "invalid_chat_id", Permanent: true}
	}
	reqBody := map[string]any{
		"chat_id":                  chatID,
		"text":                     formatAlertText(payload),
		"disable_web_page_preview": true,
	}
	if (payload.Kind == KindApproval || payload.Kind == KindConnectApproval) &&
		payload.ApproveToken != "" && payload.DenyToken != "" &&
		len(payload.ApproveToken) <= 64 && len(payload.DenyToken) <= 64 {
		reqBody["reply_markup"] = map[string]any{
			"inline_keyboard": [][]map[string]string{
				{
					{"text": "Approve", "callback_data": payload.ApproveToken},
					{"text": "Deny", "callback_data": payload.DenyToken},
				},
			},
		}
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return &DeliveryError{Code: "invalid_payload", Permanent: true}
	}

	endpoint := t.apiBaseURL + "/bot" + botToken + "/sendMessage"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		// Never include err because it may embed the bot token URL.
		return &DeliveryError{Code: "invalid_endpoint", Permanent: true}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := t.client.Do(req)
	if err != nil {
		// Never expose err directly because *url.Error embeds /bot<token>/sendMessage.
		return classifyOutboundNetError(err)
	}
	defer resp.Body.Close()
	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, maxAlertRespBytes))
	if err != nil {
		return &DeliveryError{Code: "network_error", Permanent: false}
	}
	if statusErr := classifyHTTPStatus(resp.StatusCode); statusErr != nil {
		return statusErr
	}
	var parsed struct {
		OK        bool `json:"ok"`
		ErrorCode int  `json:"error_code"`
		Result    struct {
			MessageID int64 `json:"message_id"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rawBody, &parsed); err != nil {
		return &DeliveryError{Code: "telegram_bad_response", Permanent: false}
	}
	if parsed.OK {
		if (payload.Kind == KindApproval || payload.Kind == KindConnectApproval) && payload.EventID != "" && parsed.Result.MessageID > 0 {
			_ = t.store.RecordApprovalAlertMessage(ctx, userID, store.ChatProviderTelegram, string(payload.Kind), payload.EventID, chatID, strconv.FormatInt(parsed.Result.MessageID, 10))
		}
		return nil
	}
	if parsed.ErrorCode >= 400 && parsed.ErrorCode < 600 {
		return classifyHTTPStatus(parsed.ErrorCode)
	}
	return &DeliveryError{Code: "telegram_rejected", Permanent: true}
}
