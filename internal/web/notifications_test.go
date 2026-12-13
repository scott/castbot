package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/notify"
	"github.com/scott/castbot/internal/store"
)

func TestNotificationsPageAuthAndRendering(t *testing.T) {
	h := newHarness(t)

	// Unauthenticated requests redirect to /login or return 401 for htmx.
	code, _, hdr := h.do(http.MethodGet, "/settings/notifications", "", "", nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/login" {
		t.Fatalf("unauthenticated GET status=%d loc=%q, want 303 /login", code, hdr.Get("Location"))
	}
	code, _, _ = h.do(http.MethodGet, "/settings/notifications", "", "", map[string]string{
		"HX-Request": "true",
	})
	if code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated HX GET status=%d, want 401", code)
	}

	_, secret := h.account("notify-ui@example.com", "Ada", "correct-horse-1")
	ip := "203.0.113.91:9"
	h.login("notify-ui@example.com", "correct-horse-1", secret, ip, false)

	// Full HTML render.
	code, body, _ := h.do(http.MethodGet, "/settings/notifications", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /settings/notifications status=%d", code)
	}
	if !strings.Contains(body, "<!doctype html>") {
		t.Fatal("expected full HTML document")
	}
	for _, want := range []string{
		`id="notify-page"`,
		"Notifications",
		"Browser push",
		"Slack",
		"Telegram",
		"Email",
		"notify-ui@example.com",
		"Instance SMTP is not configured",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("full render missing %q", want)
		}
	}
	if strings.Contains(body, `style="`) {
		t.Fatal("rendered HTML contains inline style attribute")
	}
	if strings.Contains(body, "\u2014") || strings.Contains(body, "\u2013") {
		t.Fatal("rendered HTML contains em or en dash")
	}

	// htmx fragment render.
	code, frag, _ := h.do(http.MethodGet, "/settings/notifications", "", ip, map[string]string{
		"HX-Request": "true",
	})
	if code != http.StatusOK {
		t.Fatalf("HX GET /settings/notifications status=%d", code)
	}
	if strings.Contains(frag, "<!doctype html>") {
		t.Fatal("expected htmx fragment without doctype")
	}
	if !strings.Contains(frag, `id="notify-page"`) {
		t.Fatal("htmx fragment missing notify-page")
	}
}

func TestNotificationsPrefsChannelsAndTestSend(t *testing.T) {
	h := newHarness(t)
	h.srv.SetSMTP(notify.SMTPConfig{
		Host:    "smtp.example.invalid",
		Port:    587,
		From:    "castbot@example.invalid",
		TLSMode: notify.SMTPStartTLS,
	})
	user, secret := h.account("notify-cfg@example.com", "Ada", "correct-horse-1")
	ip := "203.0.113.92:9"
	h.login("notify-cfg@example.com", "correct-horse-1", secret, ip, false)
	h.do(http.MethodGet, "/settings/notifications", "", ip, nil)

	formHeaders := map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"X-CSRF-Token": h.csrf,
		"HX-Request":   "true",
	}

	// 1. Update event preferences.
	vals := url.Values{
		"csrf":               {h.csrf},
		"on_approval":        {"1"},
		"on_secret_request":  {"0"},
		"on_routine_failure": {"1"},
		"on_routine_success": {"1"},
	}
	code, body, _ := h.do(http.MethodPost, "/settings/notifications/prefs", vals.Encode(), ip, formHeaders)
	if code != http.StatusOK || !strings.Contains(body, "Notification preferences saved.") {
		t.Fatalf("save prefs status=%d", code)
	}
	prefs, err := h.st.GetNotificationPrefs(context.Background(), user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !prefs.OnApproval || prefs.OnSecretRequest || !prefs.OnRoutineFailure || !prefs.OnRoutineSuccess {
		t.Fatalf("unexpected saved prefs: %+v", prefs)
	}

	// 2. Slack connection mode validation + save.
	badSlack := url.Values{
		"csrf":       {h.csrf},
		"enabled":    {"1"},
		"mode":       {"connection"},
		"channel_id": {"invalid-channel"},
	}
	code, body, _ = h.do(http.MethodPost, "/settings/notifications/channels/slack", badSlack.Encode(), ip, formHeaders)
	if code != http.StatusBadRequest {
		t.Fatalf("bad slack channel status=%d, want 400", code)
	}

	goodSlack := url.Values{
		"csrf":       {h.csrf},
		"enabled":    {"1"},
		"mode":       {"connection"},
		"channel_id": {"C0123ABC"},
	}
	code, body, _ = h.do(http.MethodPost, "/settings/notifications/channels/slack", goodSlack.Encode(), ip, formHeaders)
	if code != http.StatusOK || !strings.Contains(body, "C0123ABC") {
		t.Fatalf("save slack connection status=%d", code)
	}

	// 3. Switch Slack to webhook mode and verify webhook secret is NEVER echoed in HTML.
	hookSecret := "whdemo445566"
	hookURL := "https://hooks.slack.com/services/T11/B22/" + hookSecret
	whVals := url.Values{
		"csrf":        {h.csrf},
		"enabled":     {"1"},
		"mode":        {"webhook"},
		"webhook_url": {hookURL},
	}
	code, body, _ = h.do(http.MethodPost, "/settings/notifications/channels/slack", whVals.Encode(), ip, formHeaders)
	if code != http.StatusOK {
		t.Fatalf("save slack webhook status=%d", code)
	}
	if strings.Contains(body, hookSecret) || strings.Contains(body, hookURL) {
		t.Fatal("slack webhook URL leaked in rendered HTML")
	}
	code, pageBody, _ := h.do(http.MethodGet, "/settings/notifications", "", ip, nil)
	if code != http.StatusOK || strings.Contains(pageBody, hookSecret) || strings.Contains(pageBody, hookURL) {
		t.Fatal("slack webhook URL leaked in GET /settings/notifications")
	}
	if !strings.Contains(pageBody, "A webhook URL is saved and hidden.") {
		t.Fatal("expected hidden webhook indicator")
	}

	// Blank webhook_url update keeps saved secret.
	whKeep := url.Values{
		"csrf":        {h.csrf},
		"enabled":     {"1"},
		"mode":        {"webhook"},
		"webhook_url": {""},
	}
	code, _, _ = h.do(http.MethodPost, "/settings/notifications/channels/slack", whKeep.Encode(), ip, formHeaders)
	if code != http.StatusOK {
		t.Fatalf("keep slack webhook status=%d", code)
	}
	channels, err := h.st.ListNotificationChannels(context.Background(), user.ID)
	if err != nil || len(channels) != 1 || !channels[0].HasSecret {
		t.Fatalf("expected slack channel with kept secret, got %+v (%v)", channels, err)
	}
	slackID := channels[0].ID

	// 4. Telegram invalid + valid save.
	badTG := url.Values{"csrf": {h.csrf}, "enabled": {"1"}, "chat_id": {"not-a-number"}}
	code, _, _ = h.do(http.MethodPost, "/settings/notifications/channels/telegram", badTG.Encode(), ip, formHeaders)
	if code != http.StatusBadRequest {
		t.Fatalf("bad telegram chat_id status=%d, want 400", code)
	}
	goodTG := url.Values{"csrf": {h.csrf}, "enabled": {"1"}, "chat_id": {"-100987654"}}
	code, body, _ = h.do(http.MethodPost, "/settings/notifications/channels/telegram", goodTG.Encode(), ip, formHeaders)
	if code != http.StatusOK || !strings.Contains(body, "-100987654") {
		t.Fatalf("save telegram status=%d", code)
	}

	// 5. Email enable save.
	emailVals := url.Values{"csrf": {h.csrf}, "enabled": {"1"}}
	code, body, _ = h.do(http.MethodPost, "/settings/notifications/channels/email", emailVals.Encode(), ip, formHeaders)
	if code != http.StatusOK || !strings.Contains(body, "Instance SMTP is configured.") {
		t.Fatalf("save email status=%d", code)
	}

	// 6. Test notification send via registered sender (success + safe error).
	var mu sync.Mutex
	var sentTargets []string
	var failNext bool
	h.srv.SetNotifySender(notify.ChannelSlack, notify.SenderFunc(func(_ context.Context, uid, targetID string, _ notify.Payload) error {
		mu.Lock()
		defer mu.Unlock()
		sentTargets = append(sentTargets, uid+":"+targetID)
		if failNext {
			return &notify.DeliveryError{Code: "http_404", Permanent: true}
		}
		return nil
	}))

	testHeaders := map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"X-CSRF-Token": h.csrf,
		"HX-Request":   "true",
		"HX-Target":    "notify-test-result",
	}
	testVals := url.Values{"csrf": {h.csrf}, "target": {"slack:" + slackID}}
	code, respBody, _ := h.do(http.MethodPost, "/settings/notifications/test", testVals.Encode(), ip, testHeaders)
	if code != http.StatusOK || !strings.Contains(respBody, "Test notification sent.") {
		t.Fatalf("test notification success status=%d body=%q", code, respBody)
	}
	mu.Lock()
	if len(sentTargets) != 1 || sentTargets[0] != user.ID+":"+slackID {
		t.Fatalf("unexpected sentTargets=%v", sentTargets)
	}
	failNext = true
	mu.Unlock()

	code, respBody, _ = h.do(http.MethodPost, "/settings/notifications/test", testVals.Encode(), ip, testHeaders)
	if code != http.StatusOK || !strings.Contains(respBody, "Test notification failed (http_404).") {
		t.Fatalf("test notification error status=%d body=%q", code, respBody)
	}
	if strings.Contains(respBody, hookSecret) {
		t.Fatal("test error banner leaked secret")
	}

	// 7. Delete Slack channel.
	delVals := url.Values{"csrf": {h.csrf}}
	code, body, _ = h.do(http.MethodPost, "/settings/notifications/channels/"+slackID+"/delete", delVals.Encode(), ip, formHeaders)
	if code != http.StatusOK || !strings.Contains(body, "Notification channel removed.") {
		t.Fatalf("delete slack channel status=%d", code)
	}
	if _, err := h.st.GetNotificationChannel(context.Background(), user.ID, slackID); err == nil {
		t.Fatal("expected slack channel to be deleted")
	}
}

func TestNotificationsCrossUserAuthorizationAndCSRF(t *testing.T) {
	hA := newHarness(t)
	userA, secretA := hA.account("notify-alice@example.com", "Alice", "correct-horse-1")
	_, secretB := hA.account("notify-bob@example.com", "Bob", "correct-horse-2")

	ipA := "203.0.113.93:9"
	hA.login("notify-alice@example.com", "correct-horse-1", secretA, ipA, false)
	hA.do(http.MethodGet, "/settings/notifications", "", ipA, nil)

	// Populate User A's channels, prefs, and push subscription.
	ctx := context.Background()
	if _, err := hA.st.UpsertNotificationPrefs(ctx, userA.ID, store.NotificationPrefs{
		OnApproval:       false,
		OnSecretRequest:  false,
		OnRoutineFailure: false,
		OnRoutineSuccess: true,
	}); err != nil {
		t.Fatal(err)
	}
	slackA, err := hA.st.CreateNotificationChannel(ctx, userA.ID, store.NotificationChannelInput{
		Kind:       store.NotifyKindSlack,
		Enabled:    true,
		ConfigJSON: `{"mode":"connection","channel_id":"C999ALICE"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	tgA, err := hA.st.CreateNotificationChannel(ctx, userA.ID, store.NotificationChannelInput{
		Kind:       store.NotifyKindTelegram,
		Enabled:    true,
		ConfigJSON: `{"chat_id":"-100777888"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	emailA, err := hA.st.CreateNotificationChannel(ctx, userA.ID, store.NotificationChannelInput{
		Kind:       store.NotifyKindEmail,
		Enabled:    true,
		ConfigJSON: `{}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	subA, err := hA.st.UpsertPushSubscription(ctx, userA.ID, store.PushSubscriptionInput{
		Endpoint:  "https://fcm.googleapis.com/fcm/send/alice-device",
		KeysJSON:  `{"p256dh":"a","auth":"b"}`,
		Label:     "Alice Private Laptop",
		UserAgent: "Chrome/120.0",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Track whether any sender is called on User B's unauthorized attempts.
	var mu sync.Mutex
	senderCalls := 0
	spy := notify.SenderFunc(func(_ context.Context, _, _ string, _ notify.Payload) error {
		mu.Lock()
		senderCalls++
		mu.Unlock()
		return nil
	})
	hA.srv.SetNotifySender(notify.ChannelSlack, spy)
	hA.srv.SetNotifySender(notify.ChannelTelegram, spy)
	hA.srv.SetNotifySender(notify.ChannelEmail, spy)
	hA.srv.SetNotifySender(notify.ChannelWebPush, spy)

	// User B shares the same Server and Store with separate session cookies.
	hB := &harness{t: t, srv: hA.srv, st: hA.st, jar: map[string]*http.Cookie{}}
	ipB := "203.0.113.94:9"
	hB.login("notify-bob@example.com", "correct-horse-2", secretB, ipB, false)
	code, bodyB, _ := hB.do(http.MethodGet, "/settings/notifications", "", ipB, nil)
	if code != http.StatusOK {
		t.Fatalf("user B GET /settings/notifications status=%d", code)
	}
	// User B must not see any of User A's settings, labels, or channel IDs.
	for _, secretStr := range []string{"C999ALICE", "-100777888", "Alice Private Laptop", slackA.ID, tgA.ID, emailA.ID, subA.ID, "notify-alice@example.com"} {
		if strings.Contains(bodyB, secretStr) {
			t.Fatalf("user B saw user A notification data: %q", secretStr)
		}
	}

	hdrB := map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"X-CSRF-Token": hB.csrf,
	}

	// User B cannot delete User A's channels -> 404.
	for _, chID := range []string{slackA.ID, tgA.ID, emailA.ID} {
		code, _, _ = hB.do(http.MethodPost, "/settings/notifications/channels/"+chID+"/delete", url.Values{"csrf": {hB.csrf}}.Encode(), ipB, hdrB)
		if code != http.StatusNotFound {
			t.Fatalf("user B delete user A channel %s status=%d, want 404", chID, code)
		}
		if _, err := hA.st.GetNotificationChannel(ctx, userA.ID, chID); err != nil {
			t.Fatalf("user A channel %s was deleted by user B: %v", chID, err)
		}
	}

	// User B cannot remove User A's push device -> 404.
	code, _, _ = hB.do(http.MethodPost, "/settings/notifications/push/remove", url.Values{"csrf": {hB.csrf}, "id": {subA.ID}}.Encode(), ipB, hdrB)
	if code != http.StatusNotFound {
		t.Fatalf("user B remove user A push status=%d, want 404", code)
	}
	if _, err := hA.st.GetPushSubscription(ctx, userA.ID, subA.ID); err != nil {
		t.Fatalf("user A push subscription was deleted by user B: %v", err)
	}

	// User B cannot trigger test notifications on User A's channels or push device -> 404.
	for _, ref := range []string{
		"slack:" + slackA.ID,
		"telegram:" + tgA.ID,
		"email:" + emailA.ID,
		"webpush:" + subA.ID,
	} {
		code, _, _ = hB.do(http.MethodPost, "/settings/notifications/test", url.Values{"csrf": {hB.csrf}, "target": {ref}}.Encode(), ipB, hdrB)
		if code != http.StatusNotFound {
			t.Fatalf("user B test user A target %s status=%d, want 404", ref, code)
		}
	}
	mu.Lock()
	if senderCalls != 0 {
		t.Fatalf("sender was invoked %d times for unauthorized user B tests", senderCalls)
	}
	mu.Unlock()

	// CSRF enforcement: every POST endpoint rejects missing CSRF token with 403.
	noCSRF := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/settings/notifications/prefs", "on_approval=1"},
		{"/settings/notifications/push/remove", "id=" + subA.ID},
		{"/settings/notifications/channels/slack", "enabled=1&mode=connection&channel_id=C0123ABC"},
		{"/settings/notifications/channels/telegram", "enabled=1"},
		{"/settings/notifications/channels/email", "enabled=1"},
		{"/settings/notifications/channels/" + slackA.ID + "/delete", ""},
		{"/settings/notifications/test", "target=slack:" + slackA.ID},
	} {
		code, _, _ = hA.do(http.MethodPost, tc.path, tc.body, ipA, noCSRF)
		if code != http.StatusForbidden {
			t.Fatalf("POST %s without CSRF status=%d, want 403", tc.path, code)
		}
	}

	// User A can remove their own push device cleanly.
	hdrA := map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
		"X-CSRF-Token": hA.csrf,
	}
	code, _, _ = hA.do(http.MethodPost, "/settings/notifications/push/remove", url.Values{"csrf": {hA.csrf}, "id": {subA.ID}}.Encode(), ipA, hdrA)
	if code != http.StatusSeeOther {
		t.Fatalf("user A remove own push status=%d, want 303", code)
	}
	if _, err := hA.st.GetPushSubscription(ctx, userA.ID, subA.ID); err == nil {
		t.Fatal("expected user A push subscription to be removed")
	}

	// Verify notifyConnectionToken respects connection switch state.
	if _, err := hA.st.SaveConnectionSecret(ctx, userA.ID, connect.Slack, "demo-slack-tok"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := hA.srv.notifyConnectionToken(ctx, userA.ID, connect.Slack); err == nil {
		t.Fatal("expected error when connection is switched off")
	}
	if err := hA.st.SetConnectionSwitch(ctx, userA.ID, connect.Slack, true); err != nil {
		t.Fatal(err)
	}
	tok, _, err := hA.srv.notifyConnectionToken(ctx, userA.ID, connect.Slack)
	if err != nil || tok != "demo-slack-tok" {
		t.Fatalf("notifyConnectionToken failed when switched on: err=%v", err)
	}
}
