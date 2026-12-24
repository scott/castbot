package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/store"
)

func TestSlackAndTelegramApprovalButtonsAndSpoofPrefix(t *testing.T) {
	st, user := openTestStore(t)
	ctx := context.Background()

	// 1. Slack connection mode: Block Kit actions + spoofing warning + message tracking.
	slackCh, err := st.CreateNotificationChannel(ctx, user.ID, store.NotificationChannelInput{
		Kind:       store.NotifyKindSlack,
		Enabled:    true,
		ConfigJSON: `{"mode":"connection","channel_id":"C0123ABC"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	var slackReq map[string]any
	slackTS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&slackReq)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"channel":"C0123ABC","ts":"1700000001.000200"}`))
	}))
	defer slackTS.Close()

	slackSender := NewSlackSender(st, SlackOptions{
		ConnectionToken: func(context.Context, string, string) (string, string, error) {
			return "demo-slack-bot-tok", "", nil
		},
		HTTPClient: slackTS.Client(),
		APIBaseURL: slackTS.URL + "/api",
	})
	payload := Payload{
		Kind:         KindApproval,
		EventID:      "appr-slack-1",
		Title:        "Atlas needs approval",
		Body:         "bash: ls <U+202E>txt",
		URL:          "https://castbot.example/approvals/appr-slack-1",
		SpoofWarning: "Contains bidirectional control characters.",
		ApproveToken: "cb1:approve_tok_1234567890",
		DenyToken:    "cb1:deny_tok_1234567890123",
	}
	if err := slackSender.Send(ctx, user.ID, slackCh.ID, payload); err != nil {
		t.Fatal(err)
	}
	rawSlack, _ := json.Marshal(slackReq)
	slackStr := string(rawSlack)
	if !strings.Contains(slackStr, "WARNING: Suspicious") || !strings.Contains(slackStr, `"castbot_approve"`) || !strings.Contains(slackStr, `"castbot_deny"`) || !strings.Contains(slackStr, payload.ApproveToken) || !strings.Contains(slackStr, payload.DenyToken) {
		t.Fatalf("slack payload missing buttons or spoof warning: %s", slackStr)
	}
	slackMsgs, err := st.ListApprovalAlertMessages(ctx, user.ID, string(KindApproval), "appr-slack-1")
	if err != nil || len(slackMsgs) != 1 || slackMsgs[0].ExternalMessageID != "1700000001.000200" {
		t.Fatalf("slack alert message not tracked: %+v err=%v", slackMsgs, err)
	}

	// 2. Telegram: inline_keyboard with <= 64-byte callback_data + spoofing prefix + message tracking.
	tgCh, err := st.CreateNotificationChannel(ctx, user.ID, store.NotificationChannelInput{
		Kind:       store.NotifyKindTelegram,
		Enabled:    true,
		ConfigJSON: `{"chat_id":"123456789"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	var tgReq map[string]any
	tgTS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&tgReq)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":777}}`))
	}))
	defer tgTS.Close()

	tgSender := NewTelegramSender(st, TelegramOptions{
		ConnectionToken: func(context.Context, string, string) (string, string, error) {
			return "1234567:demo_telegram_bot_token_12345", "123456789", nil
		},
		HTTPClient: tgTS.Client(),
		APIBaseURL: tgTS.URL,
	})
	payload.Kind = KindConnectApproval
	payload.EventID = "cappr-tg-1"
	if err := tgSender.Send(ctx, user.ID, tgCh.ID, payload); err != nil {
		t.Fatal(err)
	}
	rawTG, _ := json.Marshal(tgReq)
	tgStr := string(rawTG)
	if !strings.Contains(tgStr, "WARNING: Suspicious") || !strings.Contains(tgStr, `"inline_keyboard"`) || !strings.Contains(tgStr, payload.ApproveToken) || !strings.Contains(tgStr, payload.DenyToken) {
		t.Fatalf("telegram payload missing inline_keyboard or spoof warning: %s", tgStr)
	}
	tgMsgs, err := st.ListApprovalAlertMessages(ctx, user.ID, string(KindConnectApproval), "cappr-tg-1")
	if err != nil || len(tgMsgs) != 1 || tgMsgs[0].ExternalMessageID != "777" {
		t.Fatalf("telegram alert message not tracked: %+v err=%v", tgMsgs, err)
	}
	_ = connect.Telegram
}
