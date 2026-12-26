package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/store"
)

const (
	inboundChatMaxBody   = 1 << 20
	inboundChatRouteRate = 60
	slackReplayWindow    = 5 * time.Minute
	defaultSlackAPIBase  = "https://slack.com/api"
	slackAPIHost         = "slack.com"
	chatOutboundTimeout  = 10 * time.Second
	chatOutboundMaxResp  = 64 << 10
)

var (
	errChatRedirect  = errors.New("redirect refused")
	slackMentionLead = regexp.MustCompile(`^\s*(?:<@[UW][A-Z0-9]+(?:\|[^>]*)?>[:,]?\s*)+`)
)

type slackEventsEnvelope struct {
	Type      string          `json:"type"`
	Challenge string          `json:"challenge"`
	TeamID    string          `json:"team_id"`
	EventID   string          `json:"event_id"`
	Event     json.RawMessage `json:"event"`
}

type slackInnerEvent struct {
	Type        string `json:"type"`
	Subtype     string `json:"subtype"`
	BotID       string `json:"bot_id"`
	User        string `json:"user"`
	Text        string `json:"text"`
	Channel     string `json:"channel"`
	ChannelType string `json:"channel_type"`
	TS          string `json:"ts"`
	ThreadTS    string `json:"thread_ts"`
}

// SetSlackAPIBase overrides https://slack.com/api for outbound Slack chat replies in tests.
func (s *Server) SetSlackAPIBase(base string) {
	s.chatMu.Lock()
	s.slackAPIBase = strings.TrimRight(strings.TrimSpace(base), "/")
	s.chatMu.Unlock()
}

func (s *Server) slackAPIBaseURL() (string, bool) {
	s.chatMu.RLock()
	base := s.slackAPIBase
	s.chatMu.RUnlock()
	if base != "" {
		return base, true
	}
	return defaultSlackAPIBase, false
}

// SetChatHTTPClient overrides the HTTP client used by outbound chat reply senders in tests.
func (s *Server) SetChatHTTPClient(c *http.Client) {
	s.chatMu.Lock()
	s.chatHTTPClient = c
	s.chatMu.Unlock()
}

func (s *Server) customChatHTTPClient() *http.Client {
	s.chatMu.RLock()
	c := s.chatHTTPClient
	s.chatMu.RUnlock()
	return c
}

func (s *Server) postSlackWebhook(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	if ok, retry := s.allowWebhookRate(false, ip, s.webhookIPRateLimit()); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate_limited"})
		return
	}

	routeKey := r.PathValue("routeKey")
	route, signingSecret, _, err := s.store.LookupChatRouteByKey(r.Context(), routeKey)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if route.Provider != store.ChatProviderSlack {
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

	if !verifySlackSignature(r, signingSecret, rawBody, s.store.Now()) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_signature"})
		return
	}

	// Slack Interactive Components (block_actions) arrive as application/x-www-form-urlencoded
	// with a JSON document inside the `payload` form field.
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type"))), "application/x-www-form-urlencoded") {
		s.handleSlackInteractivePayload(w, r, route, rawBody)
		return
	}

	var env slackEventsEnvelope
	if err := json.Unmarshal(rawBody, &env); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request"})
		return
	}

	if env.Type == "url_verification" {
		writeJSON(w, http.StatusOK, map[string]string{"challenge": env.Challenge})
		return
	}
	if env.Type != "event_callback" {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}

	var ev slackInnerEvent
	if len(env.Event) == 0 || json.Unmarshal(env.Event, &ev) != nil {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}

	isMention := ev.Type == "app_mention"
	isDM := ev.Type == "message" && ev.ChannelType == "im"
	if !isMention && !isDM {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	if ev.BotID != "" || ev.Subtype != "" {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}

	cleanText := stripSlackLeadingMention(ev.Text)
	if strings.TrimSpace(cleanText) == "" {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}

	channel := strings.TrimSpace(ev.Channel)
	ts := strings.TrimSpace(ev.TS)
	eventID := strings.TrimSpace(env.EventID)
	if eventID == "" && channel != "" && ts != "" {
		eventID = channel + ":" + ts
	}
	if eventID == "" {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	threadKey := strings.TrimSpace(ev.ThreadTS)
	if threadKey == "" {
		threadKey = ts
	}
	scopeID := resolveSlackScopeID(route.ExternalScopeID, strings.TrimSpace(env.TeamID), channel)

	s.dispatchInboundChatAsync(InboundChatMessage{
		RouteKey:          route.RouteKey,
		RouteID:           route.ID,
		Provider:          store.ChatProviderSlack,
		ExternalEventID:   eventID,
		ExternalScopeID:   scopeID,
		ExternalChannelID: channel,
		ExternalThreadKey: threadKey,
		ExternalMessageID: ts,
		SenderID:          strings.TrimSpace(ev.User),
		IsBot:             false,
		Text:              cleanText,
	})

	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type slackInteractivePayload struct {
	Type string `json:"type"`
	Team struct {
		ID string `json:"id"`
	} `json:"team"`
	User struct {
		ID    string `json:"id"`
		IsBot bool   `json:"is_bot"`
	} `json:"user"`
	Channel struct {
		ID string `json:"id"`
	} `json:"channel"`
	Message struct {
		TS   string `json:"ts"`
		Text string `json:"text"`
	} `json:"message"`
	ResponseURL string `json:"response_url"`
	Actions     []struct {
		ActionID string `json:"action_id"`
		Value    string `json:"value"`
	} `json:"actions"`
}

func (s *Server) handleSlackInteractivePayload(w http.ResponseWriter, r *http.Request, route store.ChatRoute, rawBody []byte) {
	vals, err := url.ParseQuery(string(rawBody))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request"})
		return
	}
	payloadStr := strings.TrimSpace(vals.Get("payload"))
	if payloadStr == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request"})
		return
	}
	var p slackInteractivePayload
	if err := json.Unmarshal([]byte(payloadStr), &p); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request"})
		return
	}
	if p.Type != "block_actions" || len(p.Actions) == 0 {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	act := p.Actions[0]
	if act.ActionID != "castbot_approve" && act.ActionID != "castbot_deny" {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	scopeID := resolveSlackScopeID(route.ExternalScopeID, strings.TrimSpace(p.Team.ID), strings.TrimSpace(p.Channel.ID))
	res := s.handleExternalApprovalAction(r.Context(), route, externalApprovalRequest{
		Provider:        store.ChatProviderSlack,
		ExternalScopeID: scopeID,
		SenderID:        strings.TrimSpace(p.User.ID),
		IsBot:           p.User.IsBot,
		Token:           strings.TrimSpace(act.Value),
	})
	if res.UpdateMessage {
		updateCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), chatOutboundTimeout)
		defer cancel()
		s.updateSlackApprovalMessage(updateCtx, route.UserID, strings.TrimSpace(p.Channel.ID), strings.TrimSpace(p.Message.TS), p.Message.Text, res.StatusText, p.ResponseURL)
	}
	writeJSON(w, res.HTTPStatus, map[string]any{
		"ok":     res.HTTPStatus == http.StatusOK,
		"status": res.Outcome,
		"text":   res.StatusText,
	})
}

func (s *Server) dispatchInboundChatAsync(msg InboundChatMessage) {
	s.chatWG.Add(1)
	go func(in InboundChatMessage) {
		defer s.chatWG.Done()
		if s.base.Err() != nil {
			return
		}
		ctx, cancel := context.WithTimeout(s.base, 30*time.Second)
		defer cancel()
		if _, err := s.HandleInboundChat(ctx, in); err != nil {
			s.logger().Info("inbound chat dispatch failed", "route_id", in.RouteID, "provider", in.Provider, "err", connect.ScrubReason(scrubReplySecrets(err.Error())))
		}
	}(msg)
}

func verifySlackSignature(r *http.Request, signingSecret string, rawBody []byte, now time.Time) bool {
	if signingSecret == "" {
		return false
	}
	tsStr := strings.TrimSpace(r.Header.Get("X-Slack-Request-Timestamp"))
	sigHeader := strings.TrimSpace(r.Header.Get("X-Slack-Signature"))
	if tsStr == "" || sigHeader == "" {
		return false
	}
	ts, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil || ts <= 0 {
		return false
	}
	diff := now.Sub(time.Unix(ts, 0))
	if diff < -slackReplayWindow || diff > slackReplayWindow {
		return false
	}
	hexPart, ok := strings.CutPrefix(sigHeader, "v0=")
	if !ok {
		return false
	}
	got, err := hex.DecodeString(strings.TrimSpace(hexPart))
	if err != nil || len(got) != sha256.Size {
		return false
	}
	mac := hmac.New(sha256.New, []byte(signingSecret))
	_, _ = mac.Write([]byte("v0:"))
	_, _ = mac.Write([]byte(tsStr))
	_, _ = mac.Write([]byte(":"))
	_, _ = mac.Write(rawBody)
	return hmac.Equal(got, mac.Sum(nil))
}

func stripSlackLeadingMention(text string) string {
	return strings.TrimSpace(slackMentionLead.ReplaceAllString(text, ""))
}

func resolveSlackScopeID(routeScope, teamID, channelID string) string {
	routeScope = strings.TrimSpace(routeScope)
	if routeScope != "" {
		if teamID != "" && routeScope == teamID {
			return teamID
		}
		if channelID != "" && routeScope == channelID {
			return channelID
		}
		if teamID != "" && channelID != "" && routeScope == teamID+":"+channelID {
			return teamID + ":" + channelID
		}
	}
	if teamID != "" && channelID != "" {
		return teamID + ":" + channelID
	}
	if channelID != "" {
		return channelID
	}
	return teamID
}

type slackChatReplySender struct {
	srv *Server
}

func (rs *slackChatReplySender) SendReply(ctx context.Context, userID string, reply ChatReply) error {
	if rs == nil || rs.srv == nil {
		return errors.New("slack reply sender not configured")
	}
	on, err := rs.srv.store.ConnectionSwitchedOn(ctx, userID, connect.Slack)
	if err != nil {
		return errors.New("slack connection lookup failed")
	}
	if !on {
		return errors.New("slack connection is not enabled")
	}
	raw, err := rs.srv.store.ConnectionValue(ctx, userID, connect.Slack)
	if err != nil {
		return errors.New("slack connection token is not configured")
	}
	token, _, err := rs.srv.connectionAccess(ctx, userID, connect.Slack, raw)
	if err != nil {
		return errors.New("slack connection token unavailable")
	}
	token = strings.TrimSpace(token)
	if token == "" || strings.ContainsAny(token, "\x00\r\n") {
		return errors.New("slack connection token is invalid")
	}

	channelID, ok := validSlackReplyChannel(reply.ExternalChannelID)
	if !ok {
		return errors.New("invalid slack channel id")
	}
	payload := map[string]any{
		"channel": channelID,
		"text":    reply.Text,
	}
	if reply.ReplyMode == store.ChatReplyModeThread {
		if ts := normalizeSlackThreadTS(reply.ExternalThreadKey, channelID); ts != "" {
			payload["thread_ts"] = ts
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return errors.New("invalid slack reply payload")
	}

	baseURL, customBase := rs.srv.slackAPIBaseURL()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat.postMessage", bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid slack api url")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	client, cleanup := rs.srv.chatOutboundClient(slackAPIHost, customBase)
	if cleanup != nil {
		defer cleanup()
	}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("slack reply delivery failed: " + connect.Redact(token, safeOutboundErr(err)))
	}
	defer resp.Body.Close()
	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, chatOutboundMaxResp))
	if err != nil {
		return errors.New("slack reply read failed")
	}
	redacted := connect.Redact(token, string(rawResp))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New("slack api returned HTTP " + strconv.Itoa(resp.StatusCode))
	}
	var parsed struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(redacted), &parsed); err != nil {
		return errors.New("slack api returned invalid json")
	}
	if !parsed.OK {
		code := strings.TrimSpace(parsed.Error)
		if code == "" {
			code = "unknown_error"
		}
		if len(code) > 64 {
			code = code[:64]
		}
		return errors.New("slack chat.postMessage failed: " + connect.Redact(token, code))
	}
	return nil
}

func validSlackReplyChannel(id string) (string, bool) {
	id = strings.TrimSpace(id)
	if len(id) < 2 || len(id) > 32 {
		return "", false
	}
	if id[0] != 'C' && id[0] != 'G' && id[0] != 'D' {
		return "", false
	}
	for _, r := range id[1:] {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return "", false
		}
	}
	return id, true
}

func normalizeSlackThreadTS(threadKey, channelID string) string {
	ts := strings.TrimSpace(threadKey)
	if ts == "" {
		return ""
	}
	if channelID != "" {
		if trimmed, ok := strings.CutPrefix(ts, channelID+":"); ok {
			ts = trimmed
		}
	}
	if !validSlackTS(ts) {
		return ""
	}
	return ts
}

func validSlackTS(ts string) bool {
	if ts == "" || len(ts) > 32 {
		return false
	}
	dot := false
	digits := 0
	for _, r := range ts {
		if r == '.' {
			if dot || digits == 0 {
				return false
			}
			dot = true
			digits = 0
			continue
		}
		if r < '0' || r > '9' {
			return false
		}
		digits++
	}
	return digits > 0
}

var sharedChatTransports sync.Map

func pooledChatTransport(allowedHost string) *http.Transport {
	if v, ok := sharedChatTransports.Load(allowedHost); ok {
		return v.(*http.Transport)
	}
	tr := &http.Transport{
		Proxy:               nil,
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   true,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, connect.ErrAllow
			}
			if host != allowedHost || port != "443" {
				return nil, connect.ErrAllow
			}
			return connect.DialPublic(ctx, host, port)
		},
	}
	actual, _ := sharedChatTransports.LoadOrStore(allowedHost, tr)
	return actual.(*http.Transport)
}

func (s *Server) chatOutboundClient(allowedHost string, customBase bool) (*http.Client, func()) {
	if custom := s.customChatHTTPClient(); custom != nil {
		return custom, nil
	}
	dial := s.dial()
	if !customBase && (dial == nil || (dial.Roots == nil && dial.DialContext == nil)) {
		return &http.Client{
			Timeout:   chatOutboundTimeout,
			Transport: pooledChatTransport(allowedHost),
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errChatRedirect
			},
		}, nil
	}
	tlsConf := &tls.Config{MinVersion: tls.VersionTLS12}
	if dial != nil && dial.Roots != nil {
		tlsConf.RootCAs = dial.Roots
	}
	tr := &http.Transport{
		Proxy:               nil,
		DisableKeepAlives:   true,
		IdleConnTimeout:     10 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   false,
		TLSClientConfig:     tlsConf,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, connect.ErrAllow
			}
			if customBase {
				var d net.Dialer
				return d.DialContext(ctx, network, addr)
			}
			if host != allowedHost || port != "443" {
				return nil, connect.ErrAllow
			}
			if dial != nil && dial.DialContext != nil {
				return dial.DialContext(ctx, network, addr)
			}
			return connect.DialPublic(ctx, host, port)
		},
	}
	client := &http.Client{
		Timeout:   chatOutboundTimeout,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errChatRedirect
		},
	}
	return client, tr.CloseIdleConnections
}

func safeOutboundErr(err error) string {
	if err == nil {
		return ""
	}
	var ue *url.Error
	if errors.As(err, &ue) && ue != nil {
		err = ue.Err
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, errChatRedirect):
		return "redirect refused"
	case errors.Is(err, connect.ErrAllow):
		return "destination not allowed"
	default:
		return "network error"
	}
}
