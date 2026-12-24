package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/notify"
	"github.com/scott/castbot/internal/store"
)

func signSlackInteractive(secret string, ts int64, body string) map[string]string {
	tsStr := strconv.FormatInt(ts, 10)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte("v0:" + tsStr + ":" + body))
	return map[string]string{
		"Content-Type":              "application/x-www-form-urlencoded",
		"X-Slack-Request-Timestamp": tsStr,
		"X-Slack-Signature":         "v0=" + hex.EncodeToString(mac.Sum(nil)),
	}
}

func TestApprovalCardSpoofingWarningAndAutoEscalation(t *testing.T) {
	// Command looks like harmless `ls` but contains bidi override U+202E and ANSI ESC.
	spoofedCmd := "ls \u202e\x1b[2Krm -rf /"
	h, _, user, agent, ip := newAsk(t, map[string]any{"command": spoofedCmd}, nil)
	ctx := context.Background()

	// Even with bash set to Auto, spoofed calls MUST escalate to High and stay pending.
	if err := h.st.SaveConnectionLevels(ctx, user.ID, connect.Shell, map[string]string{"bash": "auto"}); err != nil {
		t.Fatal(err)
	}
	cap := attachNotifyChannel(t, h, user.ID)
	sendPrompt(t, h, agent, ip, "Check workspace")
	ap := waitPending(t, h, user.ID)

	// Wait briefly to confirm Auto did not approve it.
	time.Sleep(150 * time.Millisecond)
	fresh, err := h.st.GetApproval(ctx, user.ID, ap.ID)
	if err != nil || fresh.Status != "pending" {
		t.Fatalf("spoofed approval should stay pending under Auto: %+v err=%v", fresh, err)
	}

	// Render the runtime approval card and verify warning banner + escaped markers + zero inline styles.
	code, htmlBody, _ := h.do(http.MethodGet, "/agents/"+agent.ID+"?panel=approvals", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("approvals panel status=%d", code)
	}
	if !strings.Contains(htmlBody, `class="appr-warn"`) || !strings.Contains(htmlBody, "Suspicious characters detected.") {
		t.Fatalf("missing spoof warning banner on runtime approval card")
	}
	unescaped := html.UnescapeString(htmlBody)
	if !strings.Contains(unescaped, `<U+202E>`) || !strings.Contains(unescaped, `<U+001B>`) {
		t.Fatalf("missing escaped unicode markers on runtime approval card")
	}
	if strings.Contains(htmlBody, `style="`) {
		t.Fatalf("inline style found in approval card HTML")
	}

	// Outbound alert notification must carry the spoofing warning and action tokens.
	events := waitNotifyCount(t, cap, 1)
	if events[0].SpoofWarning == "" || !strings.Contains(events[0].Body, "<U+202E>") {
		t.Fatalf("outbound alert missing spoof warning: %+v", events[0])
	}
	if events[0].ApproveToken == "" || events[0].DenyToken == "" || len(events[0].ApproveToken) > 64 {
		t.Fatalf("outbound alert missing compact action tokens: %+v", events[0])
	}

	// Connection approval card with invisible zero-width character in path must also warn.
	connAppr, err := h.st.CreateConnectApproval(ctx, user.ID, agent.ID, "", "", connect.GitHub, "Create issue", "POST", "/repos/o/r\u200b/issues", strings.Repeat("a", 64), time.Now().Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	view := h.srv.presentConnect(user, connAppr, "csrf")
	if view.SpoofWarning == "" || !strings.Contains(view.Args[1].Value, "<U+200B>") {
		t.Fatalf("connection card missing spoof warning or escaped marker: %+v", view)
	}
}

func TestSlackInteractiveApprovalActionsAndAuthz(t *testing.T) {
	const signingSecret = "fixture-slack-signing-secret"
	const botToken = "xoxb-fixture-slack-bot-tok"
	ip := "203.0.113.55:9"

	h, _, owner, agent, ownerIP := newAsk(t, map[string]any{"command": "echo hi"}, nil)
	ctx := context.Background()

	// Configure Slack connection and fake Slack API server to verify chat.update.
	var slackMu sync.Mutex
	var chatUpdates []map[string]any
	slackAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chat.update" {
			var doc map[string]any
			_ = json.NewDecoder(r.Body).Decode(&doc)
			slackMu.Lock()
			chatUpdates = append(chatUpdates, doc)
			slackMu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(slackAPI.Close)
	h.srv.SetSlackAPIBase(slackAPI.URL)
	h.srv.SetChatHTTPClient(slackAPI.Client())

	if _, err := h.st.SaveConnectionSecret(ctx, owner.ID, connect.Slack, botToken); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetConnectionSwitch(ctx, owner.ID, connect.Slack, true); err != nil {
		t.Fatal(err)
	}
	routeA, err := h.st.CreateChatRoute(ctx, owner.ID, store.ChatRouteInput{
		Provider:        store.ChatProviderSlack,
		AgentID:         agent.ID,
		ExternalScopeID: "T111:C222",
		AllowedSenders:  []string{"U_OWNER"},
		Enabled:         true,
		SigningSecret:   signingSecret,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Create User B with their own Slack route to prove cross-user isolation.
	otherUser, _ := h.account("bea-slack-appr@example.com", "Bea", "correct-horse-2")
	secB, _ := h.st.SystemSection(ctx, otherUser.ID, "agents")
	agentB, _, err := h.st.CreateAgent(ctx, otherUser.ID, store.AgentInput{SectionID: secB.ID, Name: "BeaBot", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	routeB, err := h.st.CreateChatRoute(ctx, otherUser.ID, store.ChatRouteInput{
		Provider:       store.ChatProviderSlack,
		AgentID:        agentB.ID,
		AllowedSenders: []string{"U_BEA"},
		Enabled:        true,
		SigningSecret:  signingSecret,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Trigger a pending runtime approval on Owner's agent.
	cap := attachNotifyChannel(t, h, owner.ID)
	sendPrompt(t, h, agent, ownerIP, "Say hi")
	ap := waitPending(t, h, owner.ID)
	events := waitNotifyCount(t, cap, 1)
	approveTok := events[0].ApproveToken

	postSlack := func(routeKey, teamID, channelID, userID string, isBot bool, actionID, val string) (int, string) {
		payloadJSON, _ := json.Marshal(map[string]any{
			"type":    "block_actions",
			"team":    map[string]string{"id": teamID},
			"channel": map[string]string{"id": channelID},
			"user":    map[string]any{"id": userID, "is_bot": isBot},
			"message": map[string]string{"ts": "1700000123.000456", "text": "Atlas needs approval"},
			"actions": []map[string]string{{"action_id": actionID, "value": val}},
		})
		form := url.Values{"payload": {string(payloadJSON)}}.Encode()
		hdrs := signSlackInteractive(signingSecret, h.st.Now().Unix(), form)
		code, body, _ := h.do(http.MethodPost, "/hooks/slack/"+routeKey, form, ip, hdrs)
		return code, body
	}

	// 1. Unauthorized sender in same channel -> 403 Forbidden.
	code, _ := postSlack(routeA.RouteKey, "T111", "C222", "U_RANDOM", false, "castbot_approve", approveTok)
	if code != http.StatusForbidden {
		t.Fatalf("unauthorized sender got %d, want 403", code)
	}
	// 2. Bot sender -> 403 Forbidden.
	code, _ = postSlack(routeA.RouteKey, "T111", "C222", "U_OWNER", true, "castbot_approve", approveTok)
	if code != http.StatusForbidden {
		t.Fatalf("bot sender got %d, want 403", code)
	}
	// 3. Wrong channel/scope -> 403 Forbidden.
	code, _ = postSlack(routeA.RouteKey, "T111", "C999", "U_OWNER", false, "castbot_approve", approveTok)
	if code != http.StatusForbidden {
		t.Fatalf("wrong scope got %d, want 403", code)
	}
	// 4. Cross-user route B attempting to approve Owner's token -> 404 Not Found.
	code, _ = postSlack(routeB.RouteKey, "T999", "C999", "U_BEA", false, "castbot_approve", approveTok)
	if code != http.StatusNotFound {
		t.Fatalf("cross-user route got %d, want 404", code)
	}
	// Approval must still be pending!
	still, _ := h.st.GetApproval(ctx, owner.ID, ap.ID)
	if still.Status != "pending" {
		t.Fatalf("approval mutated by rejected callbacks: %+v", still)
	}

	// 5. Authorized owner approves via Slack!
	code, body := postSlack(routeA.RouteKey, "T111", "C222", "U_OWNER", false, "castbot_approve", approveTok)
	if code != http.StatusOK || !strings.Contains(body, `"approved"`) {
		t.Fatalf("authorized slack approve failed: code=%d body=%s", code, body)
	}
	decided, _ := h.st.GetApproval(ctx, owner.ID, ap.ID)
	if decided.Status != "approved" {
		t.Fatalf("expected approved, got %+v", decided)
	}
	slackMu.Lock()
	if len(chatUpdates) != 1 {
		slackMu.Unlock()
		t.Fatalf("expected 1 Slack chat.update, got %d", len(chatUpdates))
	}
	updJSON, _ := json.Marshal(chatUpdates[0])
	slackMu.Unlock()
	if !strings.Contains(string(updJSON), "Approved via Slack") || strings.Contains(string(updJSON), "castbot_approve") {
		t.Fatalf("unexpected chat.update payload: %s", updJSON)
	}

	// 6. Connection approval denied via Slack!
	connRow, err := h.st.CreateConnectApproval(ctx, owner.ID, agent.ID, "", "", connect.GitHub, "Create issue", "POST", "/repos/o/r/issues", strings.Repeat("b", 64), time.Now().Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	_, denyConnTok, err := h.st.MintApprovalActionTokens(ctx, owner.ID, string(notify.KindConnectApproval), connRow.ID, connRow.RequestHash, time.Now().Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	code, body = postSlack(routeA.RouteKey, "T111", "C222", "U_OWNER", false, "castbot_deny", denyConnTok)
	if code != http.StatusOK || !strings.Contains(body, `"denied"`) {
		t.Fatalf("slack connect deny failed: code=%d body=%s", code, body)
	}
	connAfter, _ := h.st.GetConnectApproval(ctx, owner.ID, connRow.ID)
	if connAfter.Status != "denied" {
		t.Fatalf("expected connection approval denied, got %+v", connAfter)
	}
}

func TestTelegramCallbackQueryApprovalActionsAndAuthz(t *testing.T) {
	const tgSecret = "fixture-tg-secret-token"
	const botToken = "1234567:fixture_telegram_bot_token_12345"
	ip := "203.0.113.66:9"

	h, _, owner, agent, ownerIP := newAsk(t, map[string]any{"command": "echo tg"}, nil)
	ctx := context.Background()

	var tgMu sync.Mutex
	var answered []map[string]any
	var edited []map[string]any
	tgAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var doc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&doc)
		tgMu.Lock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/answerCallbackQuery"):
			answered = append(answered, doc)
		case strings.HasSuffix(r.URL.Path, "/editMessageText"):
			edited = append(edited, doc)
		}
		tgMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(tgAPI.Close)
	h.srv.SetTelegramAPIBase(tgAPI.URL)
	h.srv.SetChatHTTPClient(tgAPI.Client())

	if _, err := h.st.SaveConnectionSecret(ctx, owner.ID, connect.Telegram, botToken+"\t-100123456"); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetConnectionSwitch(ctx, owner.ID, connect.Telegram, true); err != nil {
		t.Fatal(err)
	}
	routeA, err := h.st.CreateChatRoute(ctx, owner.ID, store.ChatRouteInput{
		Provider:        store.ChatProviderTelegram,
		AgentID:         agent.ID,
		ExternalScopeID: "-100123456",
		AllowedSenders:  []string{"424242"},
		Enabled:         true,
		WebhookSecret:   tgSecret,
	})
	if err != nil {
		t.Fatal(err)
	}

	cap := attachNotifyChannel(t, h, owner.ID)
	sendPrompt(t, h, agent, ownerIP, "Run echo")
	ap := waitPending(t, h, owner.ID)
	events := waitNotifyCount(t, cap, 1)
	approveTok := events[0].ApproveToken

	postTG := func(secretHeader string, fromID int64, isBot bool, chatID int64, data string) (int, string) {
		payload, _ := json.Marshal(map[string]any{
			"update_id": 9001,
			"callback_query": map[string]any{
				"id":   "cbq-1",
				"from": map[string]any{"id": fromID, "is_bot": isBot, "username": "owner"},
				"message": map[string]any{
					"message_id": 88,
					"text":       "Atlas needs approval",
					"chat":       map[string]any{"id": chatID},
				},
				"data": data,
			},
		})
		hdrs := map[string]string{
			"Content-Type":                    "application/json",
			"X-Telegram-Bot-Api-Secret-Token": secretHeader,
		}
		code, body, _ := h.do(http.MethodPost, "/hooks/telegram/"+routeA.RouteKey, string(payload), ip, hdrs)
		return code, body
	}

	// Bad secret -> 401
	if code, _ := postTG("wrong-secret", 424242, false, -100123456, approveTok); code != http.StatusUnauthorized {
		t.Fatalf("bad secret got %d, want 401", code)
	}
	// Unauthorized sender -> 403
	if code, _ := postTG(tgSecret, 999999, false, -100123456, approveTok); code != http.StatusForbidden {
		t.Fatalf("unauth sender got %d, want 403", code)
	}
	// Bot sender -> 403
	if code, _ := postTG(tgSecret, 424242, true, -100123456, approveTok); code != http.StatusForbidden {
		t.Fatalf("bot sender got %d, want 403", code)
	}
	// Wrong chat scope -> 403
	if code, _ := postTG(tgSecret, 424242, false, -100999999, approveTok); code != http.StatusForbidden {
		t.Fatalf("wrong chat scope got %d, want 403", code)
	}

	// Authorized owner approves via Telegram!
	code, body := postTG(tgSecret, 424242, false, -100123456, approveTok)
	if code != http.StatusOK || !strings.Contains(body, `"approved"`) {
		t.Fatalf("telegram approve failed: code=%d body=%s", code, body)
	}
	decided, _ := h.st.GetApproval(ctx, owner.ID, ap.ID)
	if decided.Status != "approved" {
		t.Fatalf("expected approved, got %+v", decided)
	}
	tgMu.Lock()
	ansCount := len(answered)
	editCount := len(edited)
	var editJSON []byte
	if editCount > 0 {
		editJSON, _ = json.Marshal(edited[editCount-1])
	}
	tgMu.Unlock()
	if ansCount == 0 || editCount != 1 {
		t.Fatalf("expected answerCallbackQuery and 1 editMessageText, got ans=%d edit=%d", ansCount, editCount)
	}
	if !strings.Contains(string(editJSON), "Approved via Telegram") || !strings.Contains(string(editJSON), `"inline_keyboard":[]`) {
		t.Fatalf("unexpected editMessageText payload: %s", editJSON)
	}
}
