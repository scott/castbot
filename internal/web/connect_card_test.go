package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/store"
)

func TestWebCardHidesTheKeyFromAnotherUser(t *testing.T) {
	ip := "203.0.113.80:9"
	h := newHarness(t)
	owner, secret := h.account("web-owner@example.com", "Ada", "correct-horse-1")
	other, _ := h.account("web-other@example.com", "Bea", "correct-horse-1")
	h.login("web-owner@example.com", "correct-horse-1", secret, ip, false)
	const key = "wk-sample-search-key"
	code, body, hdr := h.do(http.MethodPost, "/settings/connections/web", h.form(url.Values{
		"token": {key},
	}), ip, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "notice=connected") || strings.Contains(body, key) {
		t.Fatalf("connect %d %s", code, hdr.Get("Location"))
	}
	code, body, _ = h.do(http.MethodGet, "/settings/connections/web", "", ip, nil)
	if code != 200 || !strings.Contains(body, "Search key") || !strings.Contains(body, "web_search") || !strings.Contains(body, "web_read") || strings.Contains(body, key) {
		t.Fatalf("detail %d", code)
	}
	if !strings.Contains(body, "wk-s-xxxxxxx") {
		t.Fatal("mask")
	}
	saved, err := h.st.ConnectionValue(context.Background(), owner.ID, connect.Web)
	if err != nil || saved != key {
		t.Fatal("owner vault")
	}
	if _, err := h.st.ConnectionValue(context.Background(), other.ID, connect.Web); err == nil {
		t.Fatal("other user read the key")
	}
	if err := h.st.EnableConnection(context.Background(), other.ID, "missing-agent", connect.Web); err == nil {
		t.Fatal("other user enabled web")
	}
}

func TestLinearCardHidesTheKeyFromAnotherUser(t *testing.T) {
	ip := "203.0.113.81:9"
	h := newHarness(t)
	owner, secret := h.account("linear-owner@example.com", "Ada", "correct-horse-1")
	other, _ := h.account("linear-other@example.com", "Bea", "correct-horse-1")
	h.login("linear-owner@example.com", "correct-horse-1", secret, ip, false)
	const key = "lin_sample_api_key_value"
	code, body, hdr := h.do(http.MethodPost, "/settings/connections/linear", h.form(url.Values{
		"token": {key},
	}), ip, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "notice=connected") || strings.Contains(body, key) {
		t.Fatalf("connect %d %s", code, hdr.Get("Location"))
	}
	code, body, _ = h.do(http.MethodGet, "/settings/connections/linear", "", ip, nil)
	if code != 200 || !strings.Contains(body, "API key") || !strings.Contains(body, "linear_create_issue") || !strings.Contains(body, "linear_list_issues") || strings.Contains(body, key) {
		t.Fatalf("detail %d", code)
	}
	if !strings.Contains(body, "lin_-xxxxxxx") {
		t.Fatal("mask")
	}
	saved, err := h.st.ConnectionValue(context.Background(), owner.ID, connect.Linear)
	if err != nil || saved != key {
		t.Fatal("owner vault")
	}
	if _, err := h.st.ConnectionValue(context.Background(), other.ID, connect.Linear); err == nil {
		t.Fatal("other user read the key")
	}
}

func TestGoogleCardHidesTheKeyFromAnotherUser(t *testing.T) {
	ip := "203.0.113.82:9"
	h := newHarness(t)
	owner, secret := h.account("google-owner@example.com", "Ada", "correct-horse-1")
	other, _ := h.account("google-other@example.com", "Bea", "correct-horse-1")
	h.login("google-owner@example.com", "correct-horse-1", secret, ip, false)
	const key = "abcdapppasswordvalue"
	const email = "ada@example.com"
	code, body, hdr := h.do(http.MethodPost, "/settings/connections/google", h.form(url.Values{
		"token": {key},
		"extra": {email},
	}), ip, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "notice=connected") || strings.Contains(body, key) {
		t.Fatalf("connect %d %s", code, hdr.Get("Location"))
	}
	code, body, _ = h.do(http.MethodGet, "/settings/connections/google", "", ip, nil)
	if code != 200 || !strings.Contains(body, "App password") || !strings.Contains(body, "Gmail address") || !strings.Contains(body, email) || !strings.Contains(body, "google_list_messages") || !strings.Contains(body, "google_send") || strings.Contains(body, key) {
		t.Fatalf("detail %d", code)
	}
	if !strings.Contains(body, "abcd-xxxxxxx") {
		t.Fatal("mask")
	}
	saved, err := h.st.ConnectionValue(context.Background(), owner.ID, connect.Google)
	if err != nil {
		t.Fatal(err)
	}
	gotKey, gotEmail, ok := connect.SplitVault(saved)
	if !ok || gotKey != key || gotEmail != email {
		t.Fatal("owner vault")
	}
	if _, err := h.st.ConnectionValue(context.Background(), other.ID, connect.Google); err == nil {
		t.Fatal("other user read the key")
	}
	if err := h.st.EnableConnection(context.Background(), other.ID, "missing-agent", connect.Google); err == nil {
		t.Fatal("other user enabled google")
	}
}

func TestSlackCardHidesTheKeyFromAnotherUser(t *testing.T) {
	ip := "203.0.113.83:9"
	h := newHarness(t)
	owner, secret := h.account("slack-owner@example.com", "Ada", "correct-horse-1")
	other, _ := h.account("slack-other@example.com", "Bea", "correct-horse-1")
	h.login("slack-owner@example.com", "correct-horse-1", secret, ip, false)
	const key = "xoxb-sample-bot-token"
	code, body, hdr := h.do(http.MethodPost, "/settings/connections/slack", h.form(url.Values{
		"token": {key},
	}), ip, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "notice=connected") || strings.Contains(body, key) {
		t.Fatalf("connect %d %s", code, hdr.Get("Location"))
	}
	code, body, _ = h.do(http.MethodGet, "/settings/connections/slack", "", ip, nil)
	if code != 200 || !strings.Contains(body, "Bot token") || !strings.Contains(body, "slack_list_channels") || !strings.Contains(body, "slack_post") || strings.Contains(body, key) {
		t.Fatalf("detail %d", code)
	}
	if !strings.Contains(body, "xoxb-xxxxxxx") {
		t.Fatal("mask")
	}
	saved, err := h.st.ConnectionValue(context.Background(), owner.ID, connect.Slack)
	if err != nil || saved != key {
		t.Fatal("owner vault")
	}
	if _, err := h.st.ConnectionValue(context.Background(), other.ID, connect.Slack); err == nil {
		t.Fatal("other user read the key")
	}
	if err := h.st.EnableConnection(context.Background(), other.ID, "missing-agent", connect.Slack); err == nil {
		t.Fatal("other user enabled slack")
	}
}

func TestNotionCardHidesTheKeyFromAnotherUser(t *testing.T) {
	ip := "203.0.113.84:9"
	h := newHarness(t)
	owner, secret := h.account("notion-owner@example.com", "Ada", "correct-horse-1")
	other, _ := h.account("notion-other@example.com", "Bea", "correct-horse-1")
	h.login("notion-owner@example.com", "correct-horse-1", secret, ip, false)
	const key = "ntn_sample_integration_key"
	code, body, hdr := h.do(http.MethodPost, "/settings/connections/notion", h.form(url.Values{
		"token": {key},
	}), ip, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "notice=connected") || strings.Contains(body, key) {
		t.Fatalf("connect %d %s", code, hdr.Get("Location"))
	}
	code, body, _ = h.do(http.MethodGet, "/settings/connections/notion", "", ip, nil)
	if code != 200 || !strings.Contains(body, "Integration token") || !strings.Contains(body, "notion_search") || !strings.Contains(body, "notion_append") || strings.Contains(body, key) {
		t.Fatalf("detail %d", code)
	}
	if !strings.Contains(body, "ntn_-xxxxxxx") {
		t.Fatal("mask")
	}
	saved, err := h.st.ConnectionValue(context.Background(), owner.ID, connect.Notion)
	if err != nil || saved != key {
		t.Fatal("owner vault")
	}
	if _, err := h.st.ConnectionValue(context.Background(), other.ID, connect.Notion); err == nil {
		t.Fatal("other user read the key")
	}
	if err := h.st.EnableConnection(context.Background(), other.ID, "missing-agent", connect.Notion); err == nil {
		t.Fatal("other user enabled notion")
	}
}

func TestTelegramCardHidesTheKeyFromAnotherUser(t *testing.T) {
	ip := "203.0.113.85:9"
	h := newHarness(t)
	owner, secret := h.account("telegram-owner@example.com", "Ada", "correct-horse-1")
	other, _ := h.account("telegram-other@example.com", "Bea", "correct-horse-1")
	h.login("telegram-owner@example.com", "correct-horse-1", secret, ip, false)
	const key = "110201543:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDs"
	const chat = "987654321"
	code, body, hdr := h.do(http.MethodPost, "/settings/connections/telegram", h.form(url.Values{
		"token": {key},
		"extra": {chat},
	}), ip, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "notice=connected") || strings.Contains(body, key) {
		t.Fatalf("connect %d %s", code, hdr.Get("Location"))
	}
	code, body, _ = h.do(http.MethodGet, "/settings/connections/telegram", "", ip, nil)
	if code != 200 || !strings.Contains(body, "Bot token") || !strings.Contains(body, "Chat id") || !strings.Contains(body, chat) || !strings.Contains(body, "telegram_read") || !strings.Contains(body, "telegram_send") || strings.Contains(body, key) {
		t.Fatalf("detail %d", code)
	}
	if !strings.Contains(body, "1102-xxxxxxx") {
		t.Fatal("mask")
	}
	saved, err := h.st.ConnectionValue(context.Background(), owner.ID, connect.Telegram)
	if err != nil {
		t.Fatal(err)
	}
	gotKey, gotChat, ok := connect.SplitVault(saved)
	if !ok || gotKey != key || gotChat != chat {
		t.Fatal("owner vault")
	}
	if _, err := h.st.ConnectionValue(context.Background(), other.ID, connect.Telegram); err == nil {
		t.Fatal("other user read the key")
	}
	if err := h.st.EnableConnection(context.Background(), other.ID, "missing-agent", connect.Telegram); err == nil {
		t.Fatal("other user enabled telegram")
	}
}

func TestSentryCardHidesTheKeyFromAnotherUser(t *testing.T) {
	ip := "203.0.113.86:9"
	h := newHarness(t)
	owner, secret := h.account("sentry-owner@example.com", "Ada", "correct-horse-1")
	other, _ := h.account("sentry-other@example.com", "Bea", "correct-horse-1")
	h.login("sentry-owner@example.com", "correct-horse-1", secret, ip, false)
	const key = "sntry_sample_auth_token"
	code, body, hdr := h.do(http.MethodPost, "/settings/connections/sentry", h.form(url.Values{
		"token": {key},
	}), ip, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "notice=connected") || strings.Contains(body, key) {
		t.Fatalf("connect %d %s", code, hdr.Get("Location"))
	}
	code, body, _ = h.do(http.MethodGet, "/settings/connections/sentry", "", ip, nil)
	if code != 200 || !strings.Contains(body, "Auth token") || !strings.Contains(body, "sentry_list_orgs") || !strings.Contains(body, "sentry_resolve") || strings.Contains(body, key) {
		t.Fatalf("detail %d", code)
	}
	if !strings.Contains(body, "sntr-xxxxxxx") {
		t.Fatal("mask")
	}
	saved, err := h.st.ConnectionValue(context.Background(), owner.ID, connect.Sentry)
	if err != nil || saved != key {
		t.Fatal("owner vault")
	}
	if _, err := h.st.ConnectionValue(context.Background(), other.ID, connect.Sentry); err == nil {
		t.Fatal("other user read the key")
	}
	if err := h.st.EnableConnection(context.Background(), other.ID, "missing-agent", connect.Sentry); err == nil {
		t.Fatal("other user enabled sentry")
	}
}

func TestCloudflareCardHidesTheKeyFromAnotherUser(t *testing.T) {
	ip := "203.0.113.87:9"
	h := newHarness(t)
	owner, secret := h.account("cloudflare-owner@example.com", "Ada", "correct-horse-1")
	other, _ := h.account("cloudflare-other@example.com", "Bea", "correct-horse-1")
	h.login("cloudflare-owner@example.com", "correct-horse-1", secret, ip, false)
	const key = "cfut_sample_api_token"
	code, body, hdr := h.do(http.MethodPost, "/settings/connections/cloudflare", h.form(url.Values{
		"token": {key},
	}), ip, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "notice=connected") || strings.Contains(body, key) {
		t.Fatalf("connect %d %s", code, hdr.Get("Location"))
	}
	code, body, _ = h.do(http.MethodGet, "/settings/connections/cloudflare", "", ip, nil)
	if code != 200 || !strings.Contains(body, "API token") || !strings.Contains(body, "cloudflare_list_zones") || !strings.Contains(body, "cloudflare_purge_cache") || strings.Contains(body, key) {
		t.Fatalf("detail %d", code)
	}
	if !strings.Contains(body, "cfut-xxxxxxx") {
		t.Fatal("mask")
	}
	saved, err := h.st.ConnectionValue(context.Background(), owner.ID, connect.Cloudflare)
	if err != nil || saved != key {
		t.Fatal("owner vault")
	}
	if _, err := h.st.ConnectionValue(context.Background(), other.ID, connect.Cloudflare); err == nil {
		t.Fatal("other user read the key")
	}
	if err := h.st.EnableConnection(context.Background(), other.ID, "missing-agent", connect.Cloudflare); err == nil {
		t.Fatal("other user enabled cloudflare")
	}
}

func TestTodoistCardHidesTheKeyFromAnotherUser(t *testing.T) {
	ip := "203.0.113.88:9"
	h := newHarness(t)
	owner, secret := h.account("todoist-owner@example.com", "Ada", "correct-horse-1")
	other, _ := h.account("todoist-other@example.com", "Bea", "correct-horse-1")
	h.login("todoist-owner@example.com", "correct-horse-1", secret, ip, false)
	const key = "tdst_sample_api_token"
	code, body, hdr := h.do(http.MethodPost, "/settings/connections/todoist", h.form(url.Values{
		"token": {key},
	}), ip, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "notice=connected") || strings.Contains(body, key) {
		t.Fatalf("connect %d %s", code, hdr.Get("Location"))
	}
	code, body, _ = h.do(http.MethodGet, "/settings/connections/todoist", "", ip, nil)
	if code != 200 || !strings.Contains(body, "API token") || !strings.Contains(body, "todoist_list_tasks") || !strings.Contains(body, "todoist_complete") || strings.Contains(body, key) {
		t.Fatalf("detail %d", code)
	}
	if !strings.Contains(body, "tdst-xxxxxxx") {
		t.Fatal("mask")
	}
	saved, err := h.st.ConnectionValue(context.Background(), owner.ID, connect.Todoist)
	if err != nil || saved != key {
		t.Fatal("owner vault")
	}
	if _, err := h.st.ConnectionValue(context.Background(), other.ID, connect.Todoist); err == nil {
		t.Fatal("other user read the key")
	}
	if err := h.st.EnableConnection(context.Background(), other.ID, "missing-agent", connect.Todoist); err == nil {
		t.Fatal("other user enabled todoist")
	}
}

func TestStripeCardHidesTheKeyFromAnotherUser(t *testing.T) {
	ip := "203.0.113.89:9"
	h := newHarness(t)
	owner, secret := h.account("stripe-owner@example.com", "Ada", "correct-horse-1")
	other, _ := h.account("stripe-other@example.com", "Bea", "correct-horse-1")
	h.login("stripe-owner@example.com", "correct-horse-1", secret, ip, false)
	const key = "rk_sample_restricted_key"
	code, body, hdr := h.do(http.MethodPost, "/settings/connections/stripe", h.form(url.Values{
		"token": {key},
	}), ip, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "notice=connected") || strings.Contains(body, key) {
		t.Fatalf("connect %d %s", code, hdr.Get("Location"))
	}
	code, body, _ = h.do(http.MethodGet, "/settings/connections/stripe", "", ip, nil)
	if code != 200 || !strings.Contains(body, "Restricted key") || !strings.Contains(body, "stripe_balance") || !strings.Contains(body, "stripe_list_charges") || !strings.Contains(body, "stripe_get_customer") || !strings.Contains(body, "stripe_list_payment_intents") || strings.Contains(body, key) || strings.Contains(body, "stripe_refund") {
		t.Fatalf("detail %d", code)
	}
	if !strings.Contains(body, "rk_s-xxxxxxx") {
		t.Fatal("mask")
	}
	saved, err := h.st.ConnectionValue(context.Background(), owner.ID, connect.Stripe)
	if err != nil || saved != key {
		t.Fatal("owner vault")
	}
	if _, err := h.st.ConnectionValue(context.Background(), other.ID, connect.Stripe); err == nil {
		t.Fatal("other user read the key")
	}
	if err := h.st.EnableConnection(context.Background(), other.ID, "missing-agent", connect.Stripe); err == nil {
		t.Fatal("other user enabled stripe")
	}
}

func TestDecideConnectCardScopedToAgentAndUser(t *testing.T) {
	ip := "203.0.113.90:9"
	h := newHarness(t)
	ctx := context.Background()
	owner, ownerSecret := h.account("card-owner@example.com", "Ada", "correct-horse-1")
	_, otherSecret := h.account("card-other@example.com", "Bea", "correct-horse-1")
	sec, err := h.st.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agentA, _, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "AgentA", Title: "A", Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	agentB, _, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "AgentB", Title: "B", Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	card, err := h.st.CreateConnectApproval(
		ctx, owner.ID, agentA.ID, "", "", connect.GitHub,
		"POST /repos/octo/demo/issues", "POST", "/repos/octo/demo/issues",
		strings.Repeat("a1", 32), h.st.Now().Add(time.Minute),
	)
	if err != nil {
		t.Fatal(err)
	}

	// Owner posting under a different agent ID must get 404 without mutating the card.
	h.login("card-owner@example.com", "correct-horse-1", ownerSecret, ip, false)
	code, _, _ := h.do(http.MethodPost, "/agents/"+agentB.ID+"/connect-approvals/"+card.ID+"/approve", h.form(url.Values{}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusNotFound {
		t.Fatalf("wrong-agent approve got %d, want 404", code)
	}
	got, err := h.st.GetConnectApproval(ctx, owner.ID, card.ID)
	if err != nil || got.Status != "pending" {
		t.Fatalf("card mutated on wrong-agent approve: err=%v status=%q", err, got.Status)
	}

	// Another user posting under agentA's ID must get 404 without mutating the card.
	ownerJar := h.jar
	ownerCSRF := h.csrf
	h.jar = map[string]*http.Cookie{}
	h.login("card-other@example.com", "correct-horse-1", otherSecret, ip, false)
	code, _, _ = h.do(http.MethodPost, "/agents/"+agentA.ID+"/connect-approvals/"+card.ID+"/approve", h.form(url.Values{}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusNotFound {
		t.Fatalf("cross-user approve got %d, want 404", code)
	}
	got, err = h.st.GetConnectApproval(ctx, owner.ID, card.ID)
	if err != nil || got.Status != "pending" {
		t.Fatalf("card mutated on cross-user approve: err=%v status=%q", err, got.Status)
	}

	// Owner posting under the matching agent ID approves it.
	h.jar = ownerJar
	h.csrf = ownerCSRF
	code, _, _ = h.do(http.MethodPost, "/agents/"+agentA.ID+"/connect-approvals/"+card.ID+"/approve", h.form(url.Values{}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK {
		t.Fatalf("owner matching-agent approve got %d, want 200", code)
	}
	got, err = h.st.GetConnectApproval(ctx, owner.ID, card.ID)
	if err != nil || got.Status != "approved" {
		t.Fatalf("card not approved: err=%v status=%q", err, got.Status)
	}
}
