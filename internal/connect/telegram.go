package connect

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	Telegram           = "telegram"
	SecretNameTelegram = "TELEGRAM_CONNECTION"
	telegramHost       = "api.telegram.org"

	// TelegramWebhookActiveError explains why getUpdates cannot run when an inbound webhook is active.
	TelegramWebhookActiveError = "Telegram inbound webhook routing is active, so getUpdates is unavailable. New Telegram messages arrive automatically in routed threads."
)

// telegramDial replaces the public dial in tests. Production leaves it nil.
// telegramRoots is the test certificate pool.
// telegramBaseURL overrides https://api.telegram.org in tests. Production leaves it empty.
var (
	telegramDial    func(ctx context.Context, host, port string) (net.Conn, error)
	telegramRoots   *x509.CertPool
	telegramBaseURL string
)

func init() {
	register(telegramEntry())
}

func telegramEntry() Entry {
	return Entry{
		ID: Telegram, Title: "Telegram", SecretName: SecretNameTelegram,
		Detail:     "Bot token and one chat id. That chat is the only destination. Stored in your vault.",
		TokenLabel: "Bot token",
		ExtraLabel: "Chat id",
		Hosts:      []string{telegramHost},
		APIHost:    telegramHost,
		Auth:       AuthBearer,
		Aliases:    []string{"TELEGRAM_BOT_TOKEN", "TELEGRAM_TOKEN", "TELEGRAM_API_TOKEN"},
		Tools:      telegramTools,
	}
}

var telegramTools = []Tool{
	{
		Name: "telegram_read", Title: "Telegram: read", Method: "GET",
		Args: []Arg{{Name: "limit", Description: "How many messages, at most 20."}},
		Run:  telegramRead,
	},
	{
		Name: "telegram_send", Title: "Telegram: send", Write: true, Method: "POST",
		Args: []Arg{{Name: "text", Description: "Message text.", Required: true}},
		Run:  telegramSend,
	},
}

func telegramRead(ctx context.Context, args map[string]any) ([]byte, error) {
	token, chat, err := telegramCreds(ctx)
	if err != nil {
		return nil, err
	}
	limit, err := telegramLimit(args)
	if err != nil {
		return nil, err
	}
	// No offset. Passing one would acknowledge updates and drop them.
	raw, err := telegramCall(ctx, token, "getUpdates", map[string]any{
		"limit":           limit,
		"timeout":         0,
		"allowed_updates": []string{"message", "channel_post"},
	})
	if err != nil {
		return nil, err
	}
	return telegramReadBody(raw, chat), nil
}

func telegramSend(ctx context.Context, args map[string]any) ([]byte, error) {
	token, chat, err := telegramCreds(ctx)
	if err != nil {
		return nil, err
	}
	text, err := telegramText(args)
	if err != nil {
		return nil, err
	}
	raw, err := telegramCall(ctx, token, "sendMessage", map[string]any{
		"chat_id": chat,
		"text":    text,
	})
	if err != nil {
		return nil, err
	}
	return telegramSendBody(raw), nil
}

func telegramCreds(ctx context.Context) (token, chat string, err error) {
	token, chat = VaultFrom(ctx)
	token = strings.TrimSpace(token)
	chat = strings.TrimSpace(chat)
	if !telegramToken(token) || !telegramChat(chat) {
		return "", "", ErrBad
	}
	return token, chat, nil
}

func telegramToken(s string) bool {
	id, secret, ok := strings.Cut(s, ":")
	if !ok || strings.Contains(secret, ":") {
		return false
	}
	if len(id) < 6 || len(id) > 16 || len(secret) < 20 || len(secret) > 64 {
		return false
	}
	for _, r := range id {
		if r < '0' || r > '9' {
			return false
		}
	}
	for _, r := range secret {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func telegramChat(s string) bool {
	if len(s) < 1 || len(s) > 20 {
		return false
	}
	i := 0
	if s[0] == '-' {
		if len(s) == 1 {
			return false
		}
		i = 1
	}
	if s[i] == '0' {
		return false
	}
	for _, r := range s[i:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func telegramText(args map[string]any) (string, error) {
	val, ok := argString(args, "text")
	if !ok || val == "" || len(val) > 4000 || strings.ContainsAny(val, "\r\x00") {
		return "", ErrBad
	}
	return val, nil
}

func telegramLimit(args map[string]any) (int, error) {
	const max = 20
	if args != nil {
		if v, exists := args["limit"]; exists && v != nil {
			raw, ok := argString(args, "limit")
			if !ok || raw == "" {
				return 0, ErrBad
			}
			n := 0
			for _, r := range raw {
				if r < '0' || r > '9' || n > 1000 {
					return 0, ErrBad
				}
				n = n*10 + int(r-'0')
			}
			if n < 1 {
				return 0, ErrBad
			}
			if n > max {
				n = max
			}
			return n, nil
		}
	}
	return max, nil
}

// telegramCall posts one fixed method. The Bot API takes the token in the
// path. The shared proxy refuses a token in a URL, so this dials the host
// itself and the caller returns a projected body, never this URL.
func telegramCall(ctx context.Context, token, method string, payload any) ([]byte, error) {
	if method != "getUpdates" && method != "sendMessage" {
		return nil, ErrBad
	}
	if _, err := CheckURL(Telegram, "https://"+telegramHost+"/"+method); err != nil {
		return nil, ErrAllow
	}
	body, err := json.Marshal(payload)
	if err != nil || tokenIn(token, string(body)) {
		return nil, ErrBad
	}
	page := &url.URL{Scheme: "https", Host: telegramHost, Path: "/bot" + token + "/" + method}
	if page.User != nil || page.Hostname() != telegramHost || strings.Contains(page.Hostname(), token) {
		return nil, ErrAllow
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+telegramHost+"/", strings.NewReader(string(body)))
	if err != nil {
		return nil, ErrBad
	}
	req.URL = page
	req.Host = telegramHost
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	var tr *http.Transport
	if telegramRoots == nil {
		tr = sharedTelegramTransport
	} else {
		tr = &http.Transport{
			Proxy:               nil,
			DisableKeepAlives:   true,
			IdleConnTimeout:     10 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
			ForceAttemptHTTP2:   false,
			TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: telegramRoots, ServerName: telegramHost},
			DialContext:         dialTelegramAPI,
		}
		defer tr.CloseIdleConnections()
	}
	client := &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return ErrRedirect
		},
		Transport: tr,
	}
	res, err := client.Do(req)
	if err != nil {
		if errors.Is(err, ErrRedirect) {
			return nil, ErrRedirect
		}
		return nil, ErrUpstream
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return nil, ErrUpstream
	}
	raw = []byte(Redact(token, string(raw)))
	if res.StatusCode == http.StatusConflict && method == "getUpdates" {
		return telegramErr(TelegramWebhookActiveError), nil
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		if msg := telegramDescription(raw); msg != "" {
			if method == "getUpdates" && strings.Contains(strings.ToLower(msg), "webhook") {
				return telegramErr(TelegramWebhookActiveError), nil
			}
			return telegramErr(msg), nil
		}
		return nil, ErrUpstream
	}
	return raw, nil
}

func telegramTCP(ctx context.Context, host, port string) (net.Conn, error) {
	if host != telegramHost || port != "443" {
		return nil, ErrAllow
	}
	if telegramDial != nil {
		return telegramDial(ctx, host, port)
	}
	return dialPublic(ctx, host, port)
}

func telegramReadBody(body []byte, chat string) []byte {
	var raw struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
		Error       string `json:"error"`
		Result      []struct {
			Message     *telegramMessage `json:"message"`
			ChannelPost *telegramMessage `json:"channel_post"`
		} `json:"result"`
	}
	if json.Unmarshal(body, &raw) != nil {
		return []byte(`{"error":"bad response"}`)
	}
	if !raw.OK {
		if raw.Error != "" {
			return telegramErr(raw.Error)
		}
		return telegramErr(raw.Description)
	}
	type item struct {
		ID   int64  `json:"id"`
		Text string `json:"text"`
		Date int64  `json:"date"`
	}
	out := []item{}
	for _, update := range raw.Result {
		msg := update.Message
		if msg == nil {
			msg = update.ChannelPost
		}
		if msg == nil || msg.Chat.ID.String() != chat {
			continue
		}
		if len(out) >= 20 {
			break
		}
		out = append(out, item{ID: msg.MessageID, Text: clipText(msg.Text, 2000), Date: msg.Date})
	}
	buf, err := json.Marshal(map[string]any{"messages": out})
	if err != nil {
		return []byte(`{"error":"bad response"}`)
	}
	return buf
}

func telegramSendBody(body []byte) []byte {
	var raw struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
		Error       string `json:"error"`
		Result      struct {
			MessageID int64 `json:"message_id"`
		} `json:"result"`
	}
	if json.Unmarshal(body, &raw) != nil {
		return []byte(`{"error":"bad response"}`)
	}
	if !raw.OK {
		if raw.Error != "" {
			return telegramErr(raw.Error)
		}
		return telegramErr(raw.Description)
	}
	buf, err := json.Marshal(map[string]any{"sent": true, "message_id": raw.Result.MessageID})
	if err != nil {
		return []byte(`{"error":"bad response"}`)
	}
	return buf
}

type telegramMessage struct {
	MessageID int64  `json:"message_id"`
	Date      int64  `json:"date"`
	Text      string `json:"text"`
	Chat      struct {
		ID json.Number `json:"id"`
	} `json:"chat"`
}

func telegramDescription(body []byte) string {
	var raw struct {
		Description string `json:"description"`
	}
	if json.Unmarshal(body, &raw) != nil {
		return ""
	}
	return raw.Description
}

func telegramErr(message string) []byte {
	if strings.TrimSpace(message) == "" {
		message = "request failed"
	}
	buf, err := json.Marshal(map[string]string{"error": clipText(message, 200)})
	if err != nil {
		return []byte(`{"error":"bad response"}`)
	}
	return buf
}

// TelegramSetWebhook registers an HTTPS webhook URL and secret token with the Telegram Bot API.
// Production uses a public-IP-only dialer; dial may be provided by tests.
func TelegramSetWebhook(ctx context.Context, token, webhookURL, secretToken string, dial *Dial) error {
	return telegramSetWebhook(ctx, telegramBaseURL, token, webhookURL, secretToken, dial)
}

// TelegramSetWebhookAt is like TelegramSetWebhook with an explicit API base URL for tests.
func TelegramSetWebhookAt(ctx context.Context, baseURL, token, webhookURL, secretToken string, dial *Dial) error {
	return telegramSetWebhook(ctx, baseURL, token, webhookURL, secretToken, dial)
}

// TelegramDeleteWebhook removes the active webhook from the Telegram Bot API.
// Production uses a public-IP-only dialer; dial may be provided by tests.
func TelegramDeleteWebhook(ctx context.Context, token string, dial *Dial) error {
	return telegramDeleteWebhook(ctx, telegramBaseURL, token, dial)
}

// TelegramDeleteWebhookAt is like TelegramDeleteWebhook with an explicit API base URL for tests.
func TelegramDeleteWebhookAt(ctx context.Context, baseURL, token string, dial *Dial) error {
	return telegramDeleteWebhook(ctx, baseURL, token, dial)
}

func telegramSetWebhook(ctx context.Context, baseURL, token, webhookURL, secretToken string, dial *Dial) error {
	token = strings.TrimSpace(token)
	if !telegramToken(token) {
		return ErrBad
	}
	webhookURL = strings.TrimSpace(webhookURL)
	if !validTelegramWebhookURL(webhookURL) {
		return ErrBad
	}
	secretToken = strings.TrimSpace(secretToken)
	if !validTelegramSecretToken(secretToken) {
		return ErrBad
	}
	payload := map[string]any{
		"url":             webhookURL,
		"secret_token":    secretToken,
		"allowed_updates": []string{"message", "callback_query"},
	}
	return telegramManageWebhook(ctx, baseURL, token, "setWebhook", payload, secretToken, dial)
}

func telegramDeleteWebhook(ctx context.Context, baseURL, token string, dial *Dial) error {
	token = strings.TrimSpace(token)
	if !telegramToken(token) {
		return ErrBad
	}
	payload := map[string]any{
		"drop_pending_updates": false,
	}
	return telegramManageWebhook(ctx, baseURL, token, "deleteWebhook", payload, "", dial)
}

func validTelegramWebhookURL(raw string) bool {
	if raw == "" || len(raw) > 512 {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return false
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil || !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" || u.User != nil {
		return false
	}
	return true
}

func validTelegramSecretToken(secret string) bool {
	if len(secret) < 1 || len(secret) > 256 {
		return false
	}
	for i := 0; i < len(secret); i++ {
		c := secret[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func telegramManageWebhook(ctx context.Context, baseURL, token, method string, payload any, secretToken string, dial *Dial) error {
	if method != "setWebhook" && method != "deleteWebhook" {
		return ErrBad
	}
	body, err := json.Marshal(payload)
	if err != nil || tokenIn(token, string(body)) {
		return ErrBad
	}

	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	customBase := baseURL != ""
	var endpoint *url.URL
	var reqHost string
	var serverName string
	if customBase {
		parsed, perr := url.Parse(baseURL)
		if perr != nil || parsed == nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Hostname() == "" || parsed.User != nil {
			return ErrBad
		}
		endpoint = &url.URL{
			Scheme: parsed.Scheme,
			Host:   parsed.Host,
			Path:   strings.TrimRight(parsed.Path, "/") + "/bot" + token + "/" + method,
		}
		reqHost = parsed.Host
		serverName = parsed.Hostname()
	} else {
		endpoint = &url.URL{
			Scheme: "https",
			Host:   telegramHost,
			Path:   "/bot" + token + "/" + method,
		}
		reqHost = telegramHost
		serverName = telegramHost
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+telegramHost+"/", bytes.NewReader(body))
	if err != nil {
		return ErrBad
	}
	req.URL = endpoint
	req.Host = reqHost
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")

	roots := telegramRoots
	if dial != nil && dial.Roots != nil {
		roots = dial.Roots
	}
	var tr *http.Transport
	if !customBase && roots == nil && (dial == nil || dial.DialContext == nil) {
		tr = sharedTelegramTransport
	} else {
		tr = &http.Transport{
			Proxy:               nil,
			DisableKeepAlives:   true,
			IdleConnTimeout:     10 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
			ForceAttemptHTTP2:   false,
			TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: serverName},
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, port, splitErr := net.SplitHostPort(addr)
				if splitErr != nil {
					return nil, ErrAllow
				}
				if dial != nil && dial.DialContext != nil {
					return dial.DialContext(ctx, network, addr)
				}
				if customBase {
					var d net.Dialer
					return d.DialContext(ctx, network, addr)
				}
				return telegramTCP(ctx, host, port)
			},
		}
		defer tr.CloseIdleConnections()
	}
	client := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return ErrRedirect
		},
		Transport: tr,
	}
	res, err := client.Do(req)
	if err != nil {
		if errors.Is(err, ErrRedirect) {
			return ErrRedirect
		}
		if errors.Is(err, ErrAllow) {
			return ErrAllow
		}
		// Never return err directly because *url.Error embeds /bot<token>/<method>.
		return ErrUpstream
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		return ErrUpstream
	}
	redacted := Redact(token, string(raw))
	if secretToken != "" {
		redacted = Redact(secretToken, redacted)
	}
	var parsed struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal([]byte(redacted), &parsed); err != nil {
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			return ErrUpstream
		}
		return ErrUpstream
	}
	if res.StatusCode >= 200 && res.StatusCode < 300 && parsed.OK {
		return nil
	}
	desc := strings.TrimSpace(clipText(parsed.Description, 160))
	if desc != "" {
		return errors.New("telegram " + method + ": " + desc)
	}
	return ErrUpstream
}

func dialTelegramAPI(ctx context.Context, _, addr string) (net.Conn, error) {
	host, port, splitErr := net.SplitHostPort(addr)
	if splitErr != nil {
		return nil, ErrAllow
	}
	return telegramTCP(ctx, host, port)
}

var sharedTelegramTransport = &http.Transport{
	Proxy:               nil,
	MaxIdleConns:        32,
	MaxIdleConnsPerHost: 16,
	IdleConnTimeout:     60 * time.Second,
	TLSHandshakeTimeout: 10 * time.Second,
	ForceAttemptHTTP2:   true,
	TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12, ServerName: telegramHost},
	DialContext:         dialTelegramAPI,
}
