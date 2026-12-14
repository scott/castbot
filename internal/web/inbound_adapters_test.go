package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/runtime"
	"github.com/scott/castbot/internal/store"
)

func signSlackTestRequest(secret string, ts int64, body []byte) (string, string) {
	tsStr := strconv.FormatInt(ts, 10)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte("v0:" + tsStr + ":"))
	_, _ = mac.Write(body)
	return tsStr, "v0=" + hex.EncodeToString(mac.Sum(nil))
}

func postRawWebhook(t *testing.T, h *harness, path string, body []byte, ip string, headers map[string]string) (int, string, http.Header) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://castbot.test"+path, bytes.NewReader(body))
	req.RemoteAddr = ip
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.srv.Handler().ServeHTTP(rec, req)
	return rec.Code, rec.Body.String(), rec.Header()
}

func resetHarnessCookies(h *harness) {
	h.mu.Lock()
	h.jar = map[string]*http.Cookie{}
	h.csrf = ""
	h.mu.Unlock()
}

func TestSlackWebhookVerificationAndChallenge(t *testing.T) {
	h, user, agent := inboundChatFixture(t, "slack-verify@example.com")
	ctx := context.Background()

	const signingSecret = "demo_slack_signing_secret_001"
	route, err := h.st.CreateChatRoute(ctx, user.ID, store.ChatRouteInput{
		Provider:        store.ChatProviderSlack,
		RouteKey:        "slack-verify-key",
		AgentID:         agent.ID,
		ExternalScopeID: "T01DEMO",
		AllowedSenders:  []string{"U01ALICE"},
		ReplyMode:       store.ChatReplyModeThread,
		ApprovalPolicy:  store.ApprovalWait,
		Enabled:         true,
		SigningSecret:   signingSecret,
	})
	if err != nil {
		t.Fatal(err)
	}

	body := []byte(`{"type":"url_verification","challenge":"challenge-xyz-123"}`)
	now := h.st.Now().Unix()
	ip := "203.0.113.10:1234"

	// Unknown route key -> 404.
	tsStr, sig := signSlackTestRequest(signingSecret, now, body)
	code, _, _ := postRawWebhook(t, h, "/hooks/slack/does-not-exist", body, ip, map[string]string{
		"X-Slack-Request-Timestamp": tsStr,
		"X-Slack-Signature":         sig,
	})
	if code != http.StatusNotFound {
		t.Fatalf("unknown route code = %d, want 404", code)
	}

	// Bad signature -> 401.
	code, _, _ = postRawWebhook(t, h, "/hooks/slack/"+route.RouteKey, body, ip, map[string]string{
		"X-Slack-Request-Timestamp": tsStr,
		"X-Slack-Signature":         "v0=" + strings.Repeat("0", 64),
	})
	if code != http.StatusUnauthorized {
		t.Fatalf("bad sig code = %d, want 401", code)
	}

	// Stale timestamp (> 5m old) -> 401.
	staleTS, staleSig := signSlackTestRequest(signingSecret, now-600, body)
	code, _, _ = postRawWebhook(t, h, "/hooks/slack/"+route.RouteKey, body, ip, map[string]string{
		"X-Slack-Request-Timestamp": staleTS,
		"X-Slack-Signature":         staleSig,
	})
	if code != http.StatusUnauthorized {
		t.Fatalf("stale ts code = %d, want 401", code)
	}

	// Future timestamp (> 5m ahead) -> 401.
	futureTS, futureSig := signSlackTestRequest(signingSecret, now+600, body)
	code, _, _ = postRawWebhook(t, h, "/hooks/slack/"+route.RouteKey, body, ip, map[string]string{
		"X-Slack-Request-Timestamp": futureTS,
		"X-Slack-Signature":         futureSig,
	})
	if code != http.StatusUnauthorized {
		t.Fatalf("future ts code = %d, want 401", code)
	}

	// Valid challenge -> 200 OK with challenge echoed.
	code, respBody, _ := postRawWebhook(t, h, "/hooks/slack/"+route.RouteKey, body, ip, map[string]string{
		"X-Slack-Request-Timestamp": tsStr,
		"X-Slack-Signature":         sig,
	})
	if code != http.StatusOK {
		t.Fatalf("valid challenge code = %d, body = %s", code, respBody)
	}
	var parsed map[string]string
	if err := json.Unmarshal([]byte(respBody), &parsed); err != nil || parsed["challenge"] != "challenge-xyz-123" {
		t.Fatalf("unexpected challenge response: %s", respBody)
	}
}

func TestSlackWebhookMentionDMAndReplyDelivery(t *testing.T) {
	h, user, agent := inboundChatFixture(t, "slack-e2e@example.com")
	ctx := context.Background()

	// Create a second agent to test @AgentName override after stripping <@UBOT>.
	analyst := vaultAgent(t, h.st, user.ID, "Analyst")

	const botToken = "demo-slack-bot-token-0001"
	if _, err := h.st.SaveConnectionSecret(ctx, user.ID, connect.Slack, botToken); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetConnectionSwitch(ctx, user.ID, connect.Slack, true); err != nil {
		t.Fatal(err)
	}

	type slackPostReq struct {
		Auth     string
		Channel  string `json:"channel"`
		Text     string `json:"text"`
		ThreadTS string `json:"thread_ts"`
	}
	var mu sync.Mutex
	var posted []slackPostReq
	postCh := make(chan slackPostReq, 8)
	mockSlack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat.postMessage" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req slackPostReq
		_ = json.NewDecoder(r.Body).Decode(&req)
		req.Auth = r.Header.Get("Authorization")
		mu.Lock()
		posted = append(posted, req)
		mu.Unlock()
		postCh <- req
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"channel":"`+req.Channel+`","ts":"1700000100.000200"}`)
	}))
	t.Cleanup(mockSlack.Close)
	h.srv.SetSlackAPIBase(mockSlack.URL)

	rt := &scriptedChatRuntime{
		streams: []func(runtime.Send) runtime.Stream{
			func(runtime.Send) runtime.Stream {
				return &sliceStream{frames: textDoneFrames("Analyst checked the deploy.")}
			},
			func(runtime.Send) runtime.Stream {
				return &sliceStream{frames: textDoneFrames("DM reply ready.")}
			},
		},
	}
	h.srv.SetClient(rt)

	const signingSecret = "demo_slack_signing_secret_002"
	route, err := h.st.CreateChatRoute(ctx, user.ID, store.ChatRouteInput{
		Provider:        store.ChatProviderSlack,
		RouteKey:        "slack-live-route",
		AgentID:         agent.ID,
		ExternalScopeID: "T01LIVE",
		AllowedSenders:  []string{"U01ALICE"},
		ReplyMode:       store.ChatReplyModeThread,
		ApprovalPolicy:  store.ApprovalWait,
		Enabled:         true,
		SigningSecret:   signingSecret,
	})
	if err != nil {
		t.Fatal(err)
	}

	sendEvent := func(payload string) int {
		tsStr, sig := signSlackTestRequest(signingSecret, h.st.Now().Unix(), []byte(payload))
		code, _, _ := postRawWebhook(t, h, "/hooks/slack/"+route.RouteKey, []byte(payload), "203.0.113.11:1234", map[string]string{
			"X-Slack-Request-Timestamp": tsStr,
			"X-Slack-Signature":         sig,
		})
		return code
	}

	// 1. app_mention with <@UBOT> prefix and @Analyst override -> routes to Analyst and replies in thread.
	mentionPayload := `{"type":"event_callback","team_id":"T01LIVE","event_id":"EvMention1","event":{"type":"app_mention","user":"U01ALICE","text":"<@UBOT999> @Analyst check the deploy","channel":"C01OPS","ts":"1700000001.000100"}}`
	if code := sendEvent(mentionPayload); code != http.StatusOK {
		t.Fatalf("mention status = %d", code)
	}
	select {
	case got := <-postCh:
		if got.Auth != "Bearer "+botToken {
			t.Fatalf("unexpected auth header")
		}
		if got.Channel != "C01OPS" || got.ThreadTS != "1700000001.000100" || !strings.Contains(got.Text, "Analyst checked the deploy.") {
			t.Fatalf("unexpected slack reply: %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Slack mention reply")
	}

	// Verify routed to Analyst and leading bot mention stripped.
	threads, err := h.st.ListThreads(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundAnalyst := false
	for _, th := range threads {
		if th.Kind == store.ThreadKindExternal && th.AgentID == analyst.ID {
			foundAnalyst = true
		}
	}
	if !foundAnalyst {
		t.Fatal("expected external thread targeting Analyst via @Analyst override")
	}
	if strings.Contains(rt.promptAt(0), "<@UBOT999>") {
		t.Fatalf("bot mention was not stripped from prompt: %q", rt.promptAt(0))
	}

	// 2. Duplicate event_id -> deduped, no second run.
	if code := sendEvent(mentionPayload); code != http.StatusOK {
		t.Fatalf("dup status = %d", code)
	}

	// 3. Bot message -> ignored.
	botPayload := `{"type":"event_callback","team_id":"T01LIVE","event_id":"EvBot1","event":{"type":"app_mention","bot_id":"B999","user":"U01ALICE","text":"<@UBOT999> loop","channel":"C01OPS","ts":"1700000002.000100"}}`
	if code := sendEvent(botPayload); code != http.StatusOK {
		t.Fatalf("bot status = %d", code)
	}

	// 4. DM from unlisted sender -> blocked.
	unlistedDM := `{"type":"event_callback","team_id":"T01LIVE","event_id":"EvDMBlocked","event":{"type":"message","channel_type":"im","user":"U99STRANGER","text":"secret?","channel":"D01DM","ts":"1700000003.000100"}}`
	if code := sendEvent(unlistedDM); code != http.StatusOK {
		t.Fatalf("unlisted dm status = %d", code)
	}

	// 5. DM from allowlisted sender -> runs and replies to D... DM channel.
	allowedDM := `{"type":"event_callback","team_id":"T01LIVE","event_id":"EvDMAllowed","event":{"type":"message","channel_type":"im","user":"U01ALICE","text":"status please","channel":"D01DM","ts":"1700000004.000100"}}`
	if code := sendEvent(allowedDM); code != http.StatusOK {
		t.Fatalf("allowed dm status = %d", code)
	}
	select {
	case got := <-postCh:
		if got.Channel != "D01DM" || got.ThreadTS != "1700000004.000100" || !strings.Contains(got.Text, "DM reply ready.") {
			t.Fatalf("unexpected slack DM reply: %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Slack DM reply")
	}

	// Wait for any in-flight async dispatches to finish and assert only 2 runs ever opened.
	h.srv.chatWG.Wait()
	if got := rt.openCount(); got != 2 {
		t.Fatalf("runtime opens = %d, want 2", got)
	}
}

func TestSlackAndTelegramOversizedAndRateLimit(t *testing.T) {
	h, user, agent := inboundChatFixture(t, "chat-limits@example.com")
	ctx := context.Background()

	const slackSecret = "demo_slack_limit_secret"
	const tgSecret = "demo_tg_limit_secret_token_001"
	slackRoute, err := h.st.CreateChatRoute(ctx, user.ID, store.ChatRouteInput{
		Provider:       store.ChatProviderSlack,
		RouteKey:       "slack-limit-key",
		AgentID:        agent.ID,
		AllowedSenders: []string{"U1"},
		Enabled:        true,
		SigningSecret:  slackSecret,
	})
	if err != nil {
		t.Fatal(err)
	}
	tgRoute, err := h.st.CreateChatRoute(ctx, user.ID, store.ChatRouteInput{
		Provider:       store.ChatProviderTelegram,
		RouteKey:       "tg-limit-key",
		AgentID:        agent.ID,
		AllowedSenders: []string{"100"},
		Enabled:        true,
		WebhookSecret:  tgSecret,
	})
	if err != nil {
		t.Fatal(err)
	}

	bigBody := bytes.Repeat([]byte("a"), inboundChatMaxBody+128)
	code, _, _ := postRawWebhook(t, h, "/hooks/slack/"+slackRoute.RouteKey, bigBody, "203.0.113.20:1", nil)
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("slack oversized code = %d, want 413", code)
	}
	code, _, _ = postRawWebhook(t, h, "/hooks/telegram/"+tgRoute.RouteKey, bigBody, "203.0.113.21:1", map[string]string{
		"X-Telegram-Bot-Api-Secret-Token": tgSecret,
	})
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("telegram oversized code = %d, want 413", code)
	}

	h.srv.setWebhookIPRateLimit(2)
	ip := "203.0.113.22:9"
	body := []byte(`{"type":"url_verification","challenge":"c1"}`)
	tsStr, sig := signSlackTestRequest(slackSecret, h.st.Now().Unix(), body)
	hdrs := map[string]string{"X-Slack-Request-Timestamp": tsStr, "X-Slack-Signature": sig}
	for i := 0; i < 2; i++ {
		c, _, _ := postRawWebhook(t, h, "/hooks/slack/"+slackRoute.RouteKey, body, ip, hdrs)
		if c != http.StatusOK {
			t.Fatalf("call %d code = %d", i, c)
		}
	}
	code, _, respHdr := postRawWebhook(t, h, "/hooks/slack/"+slackRoute.RouteKey, body, ip, hdrs)
	if code != http.StatusTooManyRequests || respHdr.Get("Retry-After") == "" {
		t.Fatalf("rate limit code = %d Retry-After=%q", code, respHdr.Get("Retry-After"))
	}
}

func TestTelegramWebhookDeliveryDedupeBotAnd409Guard(t *testing.T) {
	h, user, agent := inboundChatFixture(t, "tg-e2e@example.com")
	ctx := context.Background()

	const botToken = "100000009:DEMO_TELEGRAM_TEST_TOKEN_0001"
	const chatID = "-100222333444"
	vaultVal, ok := connect.JoinVault(botToken, chatID)
	if !ok {
		t.Fatal("join vault")
	}
	if _, err := h.st.SaveConnectionSecret(ctx, user.ID, connect.Telegram, vaultVal); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetConnectionSwitch(ctx, user.ID, connect.Telegram, true); err != nil {
		t.Fatal(err)
	}
	if err := h.st.EnableConnection(ctx, user.ID, agent.ID, connect.Telegram); err != nil {
		t.Fatal(err)
	}

	type tgSendReq struct {
		Path            string
		ChatID          string `json:"chat_id"`
		Text            string `json:"text"`
		ReplyToMessage  int64  `json:"reply_to_message_id"`
		MessageThreadID int64  `json:"message_thread_id"`
	}
	sendCh := make(chan tgSendReq, 8)
	mockTG := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req tgSendReq
		_ = json.NewDecoder(r.Body).Decode(&req)
		req.Path = r.URL.Path
		sendCh <- req
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":777}}`)
	}))
	t.Cleanup(mockTG.Close)
	h.srv.SetTelegramAPIBase(mockTG.URL)

	rt := &scriptedChatRuntime{
		streams: []func(runtime.Send) runtime.Stream{
			func(runtime.Send) runtime.Stream {
				return &sliceStream{frames: textDoneFrames("Telegram reply delivered.")}
			},
		},
	}
	h.srv.SetClient(rt)

	const secretToken = "tg_webhook_secret_token_demo_12345"
	route, err := h.st.CreateChatRoute(ctx, user.ID, store.ChatRouteInput{
		Provider:        store.ChatProviderTelegram,
		RouteKey:        "tg-live-route",
		AgentID:         agent.ID,
		ExternalScopeID: chatID,
		AllowedSenders:  []string{"4242"},
		ReplyMode:       store.ChatReplyModeThread,
		ApprovalPolicy:  store.ApprovalWait,
		Transport:       store.ChatTransportWebhook,
		Enabled:         true,
		WebhookSecret:   secretToken,
	})
	if err != nil {
		t.Fatal(err)
	}

	ip := "203.0.113.30:1"
	upd := fmt.Sprintf(`{"update_id":9001,"message":{"message_id":55,"message_thread_id":7,"text":"hello bot","from":{"id":4242,"is_bot":false,"username":"alice"},"chat":{"id":%s}}}`, chatID)

	// Missing secret -> 401.
	if code, _, _ := postRawWebhook(t, h, "/hooks/telegram/"+route.RouteKey, []byte(upd), ip, nil); code != http.StatusUnauthorized {
		t.Fatalf("missing secret code = %d, want 401", code)
	}
	// Wrong secret -> 401.
	if code, _, _ := postRawWebhook(t, h, "/hooks/telegram/"+route.RouteKey, []byte(upd), ip, map[string]string{
		"X-Telegram-Bot-Api-Secret-Token": "wrong_secret_token",
	}); code != http.StatusUnauthorized {
		t.Fatalf("wrong secret code = %d, want 401", code)
	}
	// Unknown route -> 404.
	if code, _, _ := postRawWebhook(t, h, "/hooks/telegram/unknown-key", []byte(upd), ip, map[string]string{
		"X-Telegram-Bot-Api-Secret-Token": secretToken,
	}); code != http.StatusNotFound {
		t.Fatalf("unknown route code = %d, want 404", code)
	}

	// Valid secret -> 200 OK + runs agent + delivers sendMessage with reply_to_message_id and message_thread_id.
	if code, _, _ := postRawWebhook(t, h, "/hooks/telegram/"+route.RouteKey, []byte(upd), ip, map[string]string{
		"X-Telegram-Bot-Api-Secret-Token": secretToken,
	}); code != http.StatusOK {
		t.Fatalf("valid update code = %d", code)
	}
	select {
	case got := <-sendCh:
		if got.Path != "/bot"+botToken+"/sendMessage" {
			t.Fatalf("unexpected telegram path: %s", got.Path)
		}
		if got.ChatID != chatID || got.ReplyToMessage != 55 || got.MessageThreadID != 7 || !strings.Contains(got.Text, "Telegram reply delivered.") {
			t.Fatalf("unexpected telegram sendMessage payload: %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Telegram reply")
	}

	// Duplicate update_id -> deduped.
	if code, _, _ := postRawWebhook(t, h, "/hooks/telegram/"+route.RouteKey, []byte(upd), ip, map[string]string{
		"X-Telegram-Bot-Api-Secret-Token": secretToken,
	}); code != http.StatusOK {
		t.Fatalf("dup update code = %d", code)
	}

	// Bot sender -> ignored.
	botUpd := fmt.Sprintf(`{"update_id":9002,"message":{"message_id":56,"text":"bot echo","from":{"id":4242,"is_bot":true,"username":"otherbot"},"chat":{"id":%s}}}`, chatID)
	if code, _, _ := postRawWebhook(t, h, "/hooks/telegram/"+route.RouteKey, []byte(botUpd), ip, map[string]string{
		"X-Telegram-Bot-Api-Secret-Token": secretToken,
	}); code != http.StatusOK {
		t.Fatalf("bot update code = %d", code)
	}

	h.srv.chatWG.Wait()
	if rt.openCount() != 1 {
		t.Fatalf("runtime opens = %d, want 1", rt.openCount())
	}

	// Verify telegram_read MCP 409 conflict guard while Telegram webhook route is enabled.
	guestTok := guestToken(t, h, agent)
	readReq := `{"server":"telegram","message":{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"telegram_read","arguments":{"limit":"5"}}}}`
	code, body := machinePost(t, h, ip, guestTok, agent.ID, "/egress/mcp", readReq)
	if code != http.StatusOK {
		t.Fatalf("telegram_read status = %d body = %s", code, body)
	}
	if !strings.Contains(body, "inbound webhook routing is active") || strings.Contains(body, botToken) {
		t.Fatalf("expected 409 conflict guard message without token leak, got: %s", body)
	}
}

func TestChatRoutesUIActionsAuthorizationAndSecretRedaction(t *testing.T) {
	h := newHarness(t)
	h.srv.SetPublicURL("https://castbot.example")
	ctx := context.Background()

	var logBuf bytes.Buffer
	h.srv.SetLogger(slog.New(slog.NewTextHandler(&logBuf, nil)))

	ipA := "203.0.113.40:1"
	ipB := "203.0.113.41:1"
	userA, secretA := h.account("routes-a@example.com", "Alice", "correct-horse-1")
	userB, secretB := h.account("routes-b@example.com", "Bob", "correct-horse-2")
	agentA := vaultAgent(t, h.st, userA.ID, "Atlas")
	agentA2 := vaultAgent(t, h.st, userA.ID, "Beacon")
	_ = vaultAgent(t, h.st, userB.ID, "BobsAgent")

	// Configure Telegram connection for User A so setWebhook/deleteWebhook can be tested.
	const tgToken = "100000010:DEMO_TELEGRAM_ADMIN_TOKEN_0001"
	vaultVal, _ := connect.JoinVault(tgToken, "-100999888")
	if _, err := h.st.SaveConnectionSecret(ctx, userA.ID, connect.Telegram, vaultVal); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetConnectionSwitch(ctx, userA.ID, connect.Telegram, true); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var tgSetURL, tgSetSecret string
	var tgDeleted bool
	mockTG := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		if strings.HasSuffix(r.URL.Path, "/setWebhook") {
			tgSetURL, _ = body["url"].(string)
			tgSetSecret, _ = body["secret_token"].(string)
		} else if strings.HasSuffix(r.URL.Path, "/deleteWebhook") {
			tgDeleted = true
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
	}))
	t.Cleanup(mockTG.Close)
	h.srv.SetTelegramAPIBase(mockTG.URL)

	// Log in User A.
	h.login("routes-a@example.com", "correct-horse-1", secretA, ipA, false)

	// 1. User A creates a Slack inbound route.
	const slackSecret = "demo_ui_slack_signing_secret_xyz"
	code, _, hdr := h.do(http.MethodPost, "/settings/connections/routes", h.form(url.Values{
		"provider":          {"slack"},
		"agent_id":          {agentA.ID},
		"external_scope_id": {"T01UI"},
		"allowed_senders":   {"U01A, U02B"},
		"reply_mode":        {"thread"},
		"approval_policy":   {"wait"},
		"signing_secret":    {slackSecret},
	}), ipA, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "notice=route-created") {
		t.Fatalf("create slack route code=%d loc=%q", code, hdr.Get("Location"))
	}

	routesA, err := h.st.ListChatRoutes(ctx, userA.ID)
	if err != nil || len(routesA) != 1 {
		t.Fatalf("routesA = %+v err = %v", routesA, err)
	}
	slackRoute := routesA[0]

	// Render /settings/connections and ensure Slack signing secret is NEVER echoed.
	code, body, _ := h.do(http.MethodGet, "/settings/connections", "", ipA, nil)
	if code != http.StatusOK {
		t.Fatalf("connections page code = %d", code)
	}
	if strings.Contains(body, slackSecret) {
		t.Fatal("Slack signing secret was echoed in rendered HTML")
	}
	if strings.Contains(body, "\u2014") || strings.Contains(body, `style="`) {
		t.Fatal("rendered HTML contains em dash or inline style")
	}
	if !strings.Contains(body, "/hooks/slack/"+slackRoute.RouteKey) || !strings.Contains(body, "Signing secret saved") {
		t.Fatalf("connections page missing Slack route info")
	}

	// 2. User A creates a Telegram inbound route -> one-time secret shown on POST, NOT on subsequent GET.
	code, createBody, _ := h.do(http.MethodPost, "/settings/connections/routes", h.form(url.Values{
		"provider":          {"telegram"},
		"agent_id":          {agentA.ID},
		"external_scope_id": {"-100999888"},
		"allowed_senders":   {"777111"},
		"reply_mode":        {"thread"},
		"approval_policy":   {"deny"},
	}), ipA, nil)
	if code != http.StatusOK || !strings.Contains(createBody, "chat-route-secret-once") {
		t.Fatalf("create telegram route code=%d", code)
	}
	routesA, err = h.st.ListChatRoutes(ctx, userA.ID)
	if err != nil || len(routesA) != 2 {
		t.Fatalf("expected 2 routes, got %d", len(routesA))
	}
	var tgRoute store.ChatRoute
	for _, r := range routesA {
		if r.Provider == store.ChatProviderTelegram {
			tgRoute = r
		}
	}
	if tgRoute.ID == "" || !tgRoute.HasWebhookSecret {
		t.Fatalf("expected telegram route with webhook secret hash: %+v", tgRoute)
	}

	// Subsequent GET must NOT contain the one-time secret box.
	code, getBody, _ := h.do(http.MethodGet, "/settings/connections", "", ipA, nil)
	if code != http.StatusOK || strings.Contains(getBody, "chat-route-secret-once") {
		t.Fatal("one-time Telegram secret box reappeared on GET")
	}

	// 3. User A registers and removes the Telegram webhook.
	code, _, hdr = h.do(http.MethodPost, "/settings/connections/routes/"+tgRoute.ID+"/telegram-webhook", h.form(url.Values{
		"action": {"register"},
	}), ipA, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "notice=tg-webhook-set") {
		t.Fatalf("register tg webhook code=%d loc=%q", code, hdr.Get("Location"))
	}
	mu.Lock()
	gotSetURL, gotSetSecret := tgSetURL, tgSetSecret
	mu.Unlock()
	if gotSetURL != "https://castbot.example/hooks/telegram/"+tgRoute.RouteKey || gotSetSecret == "" {
		t.Fatalf("unexpected setWebhook args: url=%q secret_len=%d", gotSetURL, len(gotSetSecret))
	}
	// Verify the rotated secret works on the live Telegram webhook endpoint.
	code, _, _ = postRawWebhook(t, h, "/hooks/telegram/"+tgRoute.RouteKey, []byte(`{"update_id":1}`), ipA, map[string]string{
		"X-Telegram-Bot-Api-Secret-Token": gotSetSecret,
	})
	if code != http.StatusOK {
		t.Fatalf("webhook call with newly registered secret failed: %d", code)
	}

	code, _, hdr = h.do(http.MethodPost, "/settings/connections/routes/"+tgRoute.ID+"/telegram-webhook", h.form(url.Values{
		"action": {"remove"},
	}), ipA, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "notice=tg-webhook-removed") {
		t.Fatalf("remove tg webhook code=%d loc=%q", code, hdr.Get("Location"))
	}
	mu.Lock()
	wasDeleted := tgDeleted
	mu.Unlock()
	if !wasDeleted {
		t.Fatal("expected Telegram deleteWebhook to be called")
	}

	// 4. User A updates and toggles the Slack route.
	const rotatedSlackSecret = "demo_ui_slack_rotated_secret_999"
	code, _, hdr = h.do(http.MethodPost, "/settings/connections/routes/"+slackRoute.ID+"/update", h.form(url.Values{
		"agent_id":          {agentA2.ID},
		"external_scope_id": {"T01UI:C09"},
		"allowed_senders":   {"U03C"},
		"reply_mode":        {"channel"},
		"approval_policy":   {"deny"},
		"signing_secret":    {rotatedSlackSecret},
	}), ipA, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "notice=route-updated") {
		t.Fatalf("update route code=%d loc=%q", code, hdr.Get("Location"))
	}
	updated, err := h.st.GetChatRoute(ctx, userA.ID, slackRoute.ID)
	if err != nil || updated.AgentID != agentA2.ID || updated.ReplyMode != store.ChatReplyModeChannel || updated.ApprovalPolicy != store.ApprovalDeny {
		t.Fatalf("updated route = %+v err = %v", updated, err)
	}

	code, _, hdr = h.do(http.MethodPost, "/settings/connections/routes/"+slackRoute.ID+"/toggle", h.form(url.Values{}), ipA, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "notice=route-toggled") {
		t.Fatalf("toggle route code=%d", code)
	}
	toggled, _ := h.st.GetChatRoute(ctx, userA.ID, slackRoute.ID)
	if toggled.Enabled {
		t.Fatal("expected Slack route to be disabled after toggle")
	}

	// 5. Switch to User B: verify User B cannot read, toggle, update, register webhook on, or delete User A's routes!
	h.mu.Lock()
	jarA := map[string]*http.Cookie{}
	for k, v := range h.jar {
		jarA[k] = v
	}
	csrfA := h.csrf
	h.mu.Unlock()
	resetHarnessCookies(h)
	h.login("routes-b@example.com", "correct-horse-2", secretB, ipB, false)

	code, bodyB, _ := h.do(http.MethodGet, "/settings/connections", "", ipB, nil)
	if code != http.StatusOK || strings.Contains(bodyB, slackRoute.RouteKey) || strings.Contains(bodyB, tgRoute.RouteKey) {
		t.Fatal("User B saw User A's chat routes")
	}
	if code, _, _ := h.do(http.MethodPost, "/settings/connections/routes/"+slackRoute.ID+"/toggle", h.form(url.Values{}), ipB, nil); code != http.StatusNotFound {
		t.Fatalf("User B toggle User A route = %d, want 404", code)
	}
	if code, _, _ := h.do(http.MethodPost, "/settings/connections/routes/"+slackRoute.ID+"/update", h.form(url.Values{
		"external_scope_id": {"HIJACK"},
	}), ipB, nil); code != http.StatusNotFound {
		t.Fatalf("User B update User A route = %d, want 404", code)
	}
	if code, _, _ := h.do(http.MethodPost, "/settings/connections/routes/"+tgRoute.ID+"/telegram-webhook", h.form(url.Values{
		"action": {"register"},
	}), ipB, nil); code != http.StatusNotFound {
		t.Fatalf("User B telegram-webhook User A route = %d, want 404", code)
	}
	if code, _, _ := h.do(http.MethodPost, "/settings/connections/routes/"+slackRoute.ID+"/delete", h.form(url.Values{}), ipB, nil); code != http.StatusNotFound {
		t.Fatalf("User B delete User A route = %d, want 404", code)
	}

	// Restore User A session and delete Slack route.
	h.mu.Lock()
	h.jar = jarA
	h.csrf = csrfA
	h.mu.Unlock()
	if code, _, _ := h.do(http.MethodPost, "/settings/connections/routes/"+slackRoute.ID+"/delete", h.form(url.Values{}), ipA, nil); code != http.StatusSeeOther {
		t.Fatalf("User A delete route = %d, want 303", code)
	}
	if _, err := h.st.GetChatRoute(ctx, userA.ID, slackRoute.ID); err != store.ErrNotFound {
		t.Fatalf("deleted route lookup err = %v, want ErrNotFound", err)
	}

	// Verify no secrets or raw /hooks/ route keys were logged.
	logs := logBuf.String()
	for _, secret := range []string{slackSecret, rotatedSlackSecret, tgToken, gotSetSecret, slackRoute.RouteKey, tgRoute.RouteKey} {
		if secret != "" && strings.Contains(logs, secret) {
			t.Fatalf("secret or route key leaked into logs: %q", secret)
		}
	}
}
