package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/store"
)

const (
	defaultSlackAPIBase = "https://slack.com/api"
	slackWebhookHost    = "hooks.slack.com"
	maxSlackWebhookLen  = 512
	maxAlertTextLen     = 3500
	maxAlertRespBytes   = 64 << 10
)

var (
	errSlackChannel = errors.New("invalid slack channel id")
	errSlackWebhook = errors.New("invalid slack webhook url")
)

// ConnectionTokenFunc resolves a user's stored connection secret and extra field
// (for example Slack bot token or Telegram bot token + default chat ID).
type ConnectionTokenFunc func(ctx context.Context, userID, connection string) (secret, extra string, err error)

// SlackConfig is persisted in notification_channels.config_json for Slack alerts.
type SlackConfig struct {
	Mode      string `json:"mode,omitempty"`
	ChannelID string `json:"channel_id,omitempty"`
}

// SlackOptions configures a SlackSender.
type SlackOptions struct {
	// ConnectionToken resolves the user's SLACK_CONNECTION bot token.
	ConnectionToken ConnectionTokenFunc
	// HTTPClient overrides the outbound HTTP client. Intended for unit tests only.
	HTTPClient *http.Client
	// APIBaseURL overrides https://slack.com/api. Intended for unit tests only.
	APIBaseURL string
	// AllowPrivateWebhooks relaxes webhook host/IP validation for unit tests against
	// httptest.NewTLSServer. Never enable in production.
	AllowPrivateWebhooks bool
}

// SlackSender delivers alert notifications via either a user's existing Slack
// connection (chat.postMessage) or an encrypted incoming webhook URL.
type SlackSender struct {
	store                *store.Store
	connToken            ConnectionTokenFunc
	client               *http.Client
	apiBaseURL           string
	allowPrivateWebhooks bool
}

// NewSlackSender constructs a SlackSender backed by st.
func NewSlackSender(st *store.Store, opt SlackOptions) *SlackSender {
	client := opt.HTTPClient
	if client == nil {
		client = newSafeWebPushClient()
	}
	base := strings.TrimRight(strings.TrimSpace(opt.APIBaseURL), "/")
	if base == "" {
		base = defaultSlackAPIBase
	}
	return &SlackSender{
		store:                st,
		connToken:            opt.ConnectionToken,
		client:               client,
		apiBaseURL:           base,
		allowPrivateWebhooks: opt.AllowPrivateWebhooks,
	}
}

// ValidateSlackChannelID checks that id is a Slack channel ID starting with C or G.
func ValidateSlackChannelID(id string) (string, error) {
	if hasControlChar(id) {
		return "", errSlackChannel
	}
	id = strings.TrimSpace(id)
	if len(id) < 2 || len(id) > 32 || (id[0] != 'C' && id[0] != 'G') {
		return "", errSlackChannel
	}
	for _, r := range id[1:] {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return "", errSlackChannel
		}
	}
	return id, nil
}

// ValidateSlackWebhookURL validates a Slack incoming webhook URL strictly
// against https://hooks.slack.com/services/... with no userinfo or control chars.
func ValidateSlackWebhookURL(raw string) (*url.URL, error) {
	if hasControlChar(raw) {
		return nil, errSlackWebhook
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxSlackWebhookLen {
		return nil, errSlackWebhook
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil {
		return nil, errSlackWebhook
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host != slackWebhookHost {
		return nil, errSlackWebhook
	}
	if port := u.Port(); port != "" && port != "443" {
		return nil, errSlackWebhook
	}
	if !validSlackWebhookPath(u.Path) || u.RawQuery != "" || u.Fragment != "" {
		return nil, errSlackWebhook
	}
	return u, nil
}

func validateSlackWebhookAllowPrivate(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxSlackWebhookLen || hasControlChar(raw) {
		return nil, errSlackWebhook
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil || u.Hostname() == "" {
		return nil, errSlackWebhook
	}
	if !validSlackWebhookPath(u.Path) {
		return nil, errSlackWebhook
	}
	return u, nil
}

func validSlackWebhookPath(p string) bool {
	if !strings.HasPrefix(p, "/services/") || strings.Contains(p, "..") {
		return false
	}
	rest := strings.TrimPrefix(p, "/services/")
	parts := strings.Split(rest, "/")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if len(part) < 2 || len(part) > 128 {
			return false
		}
		for _, r := range part {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
				continue
			}
			return false
		}
	}
	return true
}

// Send posts payload to the user's Slack notification channel targetID.
func (s *SlackSender) Send(ctx context.Context, userID, targetID string, payload Payload) error {
	if s == nil || s.store == nil {
		return &DeliveryError{Code: "slack_unconfigured", Permanent: true}
	}
	ch, err := s.store.GetNotificationChannel(ctx, userID, targetID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return &DeliveryError{Code: "channel_not_found", Permanent: true}
		}
		return &DeliveryError{Code: "channel_load_failed", Permanent: false}
	}
	if ch.Kind != store.NotifyKindSlack {
		return &DeliveryError{Code: "invalid_channel_kind", Permanent: true}
	}
	var cfg SlackConfig
	if strings.TrimSpace(ch.ConfigJSON) != "" {
		if err := json.Unmarshal([]byte(ch.ConfigJSON), &cfg); err != nil {
			return &DeliveryError{Code: "invalid_channel_config", Permanent: true}
		}
	}
	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	if mode == "webhook" || (mode == "" && ch.HasSecret) {
		return s.sendWebhook(ctx, userID, targetID, payload)
	}
	return s.sendConnection(ctx, userID, cfg.ChannelID, payload)
}

func (s *SlackSender) sendWebhook(ctx context.Context, userID, targetID string, payload Payload) error {
	rawURL, err := s.store.GetNotificationChannelSecret(ctx, userID, targetID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return &DeliveryError{Code: "channel_not_found", Permanent: true}
		}
		return &DeliveryError{Code: "secret_load_failed", Permanent: false}
	}
	var webhookURL *url.URL
	if s.allowPrivateWebhooks {
		webhookURL, err = validateSlackWebhookAllowPrivate(rawURL)
	} else {
		webhookURL, err = ValidateSlackWebhookURL(rawURL)
	}
	if err != nil {
		return &DeliveryError{Code: "invalid_webhook_url", Permanent: true}
	}
	body, err := json.Marshal(struct {
		Text string `json:"text"`
	}{
		Text: formatAlertText(payload),
	})
	if err != nil {
		return &DeliveryError{Code: "invalid_payload", Permanent: true}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhookURL.String(), bytes.NewReader(body))
	if err != nil {
		return &DeliveryError{Code: "invalid_webhook_url", Permanent: true}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		// Never expose err directly because *url.Error embeds the webhook URL.
		return classifyOutboundNetError(err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	return classifyHTTPStatus(resp.StatusCode)
}

func (s *SlackSender) sendConnection(ctx context.Context, userID, rawChannelID string, payload Payload) error {
	channelID, err := ValidateSlackChannelID(rawChannelID)
	if err != nil {
		return &DeliveryError{Code: "invalid_channel", Permanent: true}
	}
	if s.connToken == nil {
		return &DeliveryError{Code: "slack_not_connected", Permanent: true}
	}
	token, _, err := s.connToken(ctx, userID, connect.Slack)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, connect.ErrNoGrant) || errors.Is(err, connect.ErrReconnect) {
			return &DeliveryError{Code: "slack_not_connected", Permanent: true}
		}
		return &DeliveryError{Code: "connection_load_failed", Permanent: false}
	}
	token = strings.TrimSpace(token)
	if token == "" || hasControlChar(token) {
		return &DeliveryError{Code: "slack_not_connected", Permanent: true}
	}
	reqBody := map[string]any{
		"channel": channelID,
		"text":    formatAlertText(payload),
	}
	if blocks := buildSlackApprovalBlocks(payload); len(blocks) > 0 {
		reqBody["blocks"] = blocks
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return &DeliveryError{Code: "invalid_payload", Permanent: true}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.apiBaseURL+"/chat.postMessage", bytes.NewReader(body))
	if err != nil {
		return &DeliveryError{Code: "invalid_endpoint", Permanent: true}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := s.client.Do(req)
	if err != nil {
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
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
		Channel string `json:"channel"`
		TS      string `json:"ts"`
	}
	if err := json.Unmarshal(rawBody, &parsed); err != nil {
		return &DeliveryError{Code: "slack_bad_response", Permanent: false}
	}
	if parsed.OK {
		if (payload.Kind == KindApproval || payload.Kind == KindConnectApproval) && payload.EventID != "" && parsed.TS != "" {
			chID := strings.TrimSpace(parsed.Channel)
			if chID == "" {
				chID = channelID
			}
			_ = s.store.RecordApprovalAlertMessage(ctx, userID, store.ChatProviderSlack, string(payload.Kind), payload.EventID, chID, parsed.TS)
		}
		return nil
	}
	return classifySlackAPIError(parsed.Error)
}

func classifySlackAPIError(raw string) *DeliveryError {
	code := sanitizeErrorToken(raw)
	switch code {
	case "ratelimited", "rate_limited", "fatal_error", "internal_error", "service_unavailable", "request_timeout":
		return &DeliveryError{Code: "slack_" + code, Permanent: false}
	case "invalid_auth", "not_authed", "token_revoked", "token_expired", "account_inactive",
		"missing_scope", "channel_not_found", "not_in_channel", "is_archived",
		"restricted_action", "no_permission", "invalid_arguments", "msg_too_long":
		return &DeliveryError{Code: "slack_" + code, Permanent: true}
	case "":
		return &DeliveryError{Code: "slack_error", Permanent: true}
	default:
		return &DeliveryError{Code: "slack_" + code, Permanent: true}
	}
}

func classifyOutboundNetError(err error) *DeliveryError {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return &DeliveryError{Code: "timeout", Permanent: false}
	case errors.Is(err, context.Canceled):
		return &DeliveryError{Code: "cancelled", Permanent: false}
	case errors.Is(err, errPushPrivate):
		return &DeliveryError{Code: "private_endpoint", Permanent: true}
	case errors.Is(err, errPushRedirect):
		return &DeliveryError{Code: "redirect_refused", Permanent: true}
	default:
		return &DeliveryError{Code: "network_error", Permanent: false}
	}
}

func classifyHTTPStatus(status int) error {
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == http.StatusTooManyRequests:
		return &DeliveryError{Code: "http_429", Permanent: false}
	case status >= 500:
		return &DeliveryError{Code: fmt.Sprintf("http_%d", status), Permanent: false}
	case status >= 400 && status < 500:
		return &DeliveryError{Code: fmt.Sprintf("http_%d", status), Permanent: true}
	default:
		return &DeliveryError{Code: fmt.Sprintf("http_%d", status), Permanent: false}
	}
}

func sanitizeErrorToken(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
			if b.Len() >= 32 {
				break
			}
		}
	}
	return b.String()
}

func buildSlackApprovalBlocks(p Payload) []any {
	if p.Kind != KindApproval && p.Kind != KindConnectApproval {
		return nil
	}
	approveTok := strings.TrimSpace(p.ApproveToken)
	denyTok := strings.TrimSpace(p.DenyToken)
	if approveTok == "" || denyTok == "" {
		return nil
	}
	var blocks []any
	if warn := scrubText(p.SpoofWarning, 240); warn != "" {
		blocks = append(blocks, map[string]any{
			"type": "section",
			"text": map[string]any{
				"type": "mrkdwn",
				"text": "*WARNING: Suspicious hidden or spoofed characters detected.*\n" + warn,
			},
		})
	}
	blocks = append(blocks, map[string]any{
		"type": "section",
		"text": map[string]any{
			"type": "mrkdwn",
			"text": formatAlertText(p),
		},
	})
	blocks = append(blocks, map[string]any{
		"type":     "actions",
		"block_id": "castbot_approval",
		"elements": []any{
			map[string]any{
				"type":      "button",
				"action_id": "castbot_approve",
				"style":     "primary",
				"text": map[string]any{
					"type": "plain_text",
					"text": "Approve",
				},
				"value": approveTok,
			},
			map[string]any{
				"type":      "button",
				"action_id": "castbot_deny",
				"style":     "danger",
				"text": map[string]any{
					"type": "plain_text",
					"text": "Deny",
				},
				"value": denyTok,
			},
		},
	})
	return blocks
}

func formatAlertText(p Payload) string {
	title := scrubText(p.Title, 160)
	if title == "" {
		title = "castbot notification"
	}
	body := scrubText(p.Body, 1000)
	link := strings.TrimSpace(p.URL)
	if hasControlChar(link) {
		link = ""
	}
	var parts []string
	if warn := scrubText(p.SpoofWarning, 240); warn != "" {
		parts = append(parts, "[WARNING: Suspicious characters detected] "+warn)
	}
	parts = append(parts, title)
	if body != "" {
		parts = append(parts, body)
	}
	if link != "" {
		parts = append(parts, link)
	}
	out := strings.Join(parts, "\n")
	out = strings.ReplaceAll(out, "\r", "")
	out = strings.ReplaceAll(out, "\x00", "")
	if len(out) > maxAlertTextLen {
		out = strings.TrimSpace(out[:maxAlertTextLen])
	}
	return out
}
