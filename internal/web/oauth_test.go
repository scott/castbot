package web

import (
	"bytes"
	"context"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/store"
)

func registerOAuthTest(t *testing.T, spec *connect.OAuthSpec) *connect.OAuthSpec {
	t.Helper()
	if spec == nil {
		spec = &connect.OAuthSpec{
			AuthorizeURL: "https://auth.example/authorize",
			TokenURL:     "https://auth.example/token",
			Scopes:       []string{"read"},
			PKCE:         true,
		}
	}
	connect.RegisterForTest(t, connect.Entry{
		ID: "oauthtest", Title: "Sample", SecretName: "OAUTHTEST_CONNECTION",
		Detail: "A sample account.", TokenLabel: "Access token",
		Hosts: []string{"api.github.com"}, APIHost: "api.github.com", Auth: connect.AuthBearer,
		Tools: []connect.Tool{{Name: "sample_read", Title: "Read a sample", Method: "GET", Path: "/user"}},
		OAuth: spec,
	})
	return spec
}

func useOAuth(t *testing.T, h *harness, spec *connect.OAuthSpec) *connect.OAuthSpec {
	t.Helper()
	spec = registerOAuthTest(t, spec)
	t.Setenv("CASTBOT_OAUTH_OAUTHTEST_CLIENT_ID", "client-test-id")
	t.Setenv("CASTBOT_OAUTH_OAUTHTEST_CLIENT_SECRET", "client-test-secret")
	h.srv.SetHost(nil, "", "https://castbot.example")
	return spec
}

func absentOAuth(t *testing.T, where, text string) {
	t.Helper()
	for _, needle := range []string{
		"access-test-value", "refresh-test-value", "access-test-next",
		"client-test-secret", "oauth.v1", "acce-xxxxxxx", "refr-xxxxxxx",
	} {
		if strings.Contains(text, needle) {
			t.Fatalf("%s held %s", where, needle)
		}
	}
}

func startOAuth(t *testing.T, h *harness, ip string) (string, string) {
	t.Helper()
	code, body, hdr := h.do(http.MethodPost, "/settings/connections/oauthtest/oauth/start", h.form(nil), ip, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("start %d %s", code, body)
	}
	loc := hdr.Get("Location")
	u, err := url.Parse(loc)
	if err != nil || u.Query().Get("state") == "" {
		t.Fatalf("location %s", loc)
	}
	absentOAuth(t, "authorize", loc)
	if !strings.Contains(loc, "client_id=client-test-id") || !strings.Contains(loc, "https://auth.example/authorize") {
		t.Fatal(loc)
	}
	return u.Query().Get("state"), loc
}

func TestOAuthStartCSRFAndNotReady(t *testing.T) {
	ip := "203.0.113.80:9"
	h := newHarness(t)
	_, secret := h.account("ada@example.com", "Ada", "correct-horse-1")
	h.login("ada@example.com", "correct-horse-1", secret, ip, false)
	registerOAuthTest(t, nil)
	h.srv.SetHost(nil, "", "https://castbot.example")
	code, body, _ := h.do(http.MethodPost, "/settings/connections/oauthtest/oauth/start", "unused=1", ip, nil)
	if code != http.StatusForbidden || !strings.Contains(body, "The form expired.") {
		t.Fatalf("csrf %d %s", code, body)
	}
	code, body, _ = h.do(http.MethodPost, "/settings/connections/oauthtest/oauth/start", h.form(nil), ip, nil)
	if code != http.StatusNotFound || !strings.Contains(body, "Not found") {
		t.Fatalf("not ready %d %s", code, body)
	}
	t.Setenv("CASTBOT_OAUTH_OAUTHTEST_CLIENT_ID", "client-test-id")
	t.Setenv("CASTBOT_OAUTH_OAUTHTEST_CLIENT_SECRET", "client-test-secret")
	h.srv.SetHost(nil, "", "")
	code, _, _ = h.do(http.MethodPost, "/settings/connections/oauthtest/oauth/start", h.form(nil), ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("public %d", code)
	}
	h.srv.SetHost(nil, "", "https://castbot.example")
	code, _, _ = h.do(http.MethodPost, "/settings/connections/github/oauth/start", h.form(nil), ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("github %d", code)
	}
	code, _, _ = h.do(http.MethodPost, "/settings/connections/nope/oauth/start", h.form(nil), ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("unknown %d", code)
	}
	anon := newHarness(t)
	anon.srv.SetHost(nil, "", "https://castbot.example")
	code, _, hdr := anon.do(http.MethodPost, "/settings/connections/oauthtest/oauth/start", anon.form(nil), ip, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/login" {
		t.Fatalf("signed out %d %s", code, hdr.Get("Location"))
	}
}

func TestOAuthCallbackIsolation(t *testing.T) {
	ip := "203.0.113.81:9"
	otherIP := "203.0.113.82:9"
	var hits int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		t.Errorf("token server %s", r.URL.Path)
	}))
	defer ts.Close()
	spec := &connect.OAuthSpec{
		AuthorizeURL: "https://auth.example/authorize",
		TokenURL:     "https://auth.example/token",
		PKCE:         true,
	}
	h := newHarness(t)
	owner, secret := h.account("ada@example.com", "Ada", "correct-horse-1")
	other, otherSecret := h.account("bea@example.com", "Bea", "correct-horse-1")
	useOAuth(t, h, spec)
	spec.TokenURL = ts.URL + "/token"
	h.login("ada@example.com", "correct-horse-1", secret, ip, false)
	state, _ := startOAuth(t, h, ip)
	h.logout(ip)
	h.login("bea@example.com", "correct-horse-1", otherSecret, otherIP, false)
	code, _, hdr := h.do(http.MethodGet, "/settings/connections/oauth/callback?state="+url.QueryEscape(state)+"&code=code-test-value&error=provider-boom", "", otherIP, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/settings/connections?error=oauth" {
		t.Fatalf("other %d %s", code, hdr.Get("Location"))
	}
	if hits != 0 {
		t.Fatal("token server")
	}
	code, list, _ := h.do(http.MethodGet, "/settings/connections?error=oauth", "", otherIP, nil)
	if code != 200 || !strings.Contains(list, "The connection could not be connected. Try again.") || strings.Contains(list, "provider-boom") || strings.Contains(list, "access-test-value") {
		t.Fatalf("error copy %d", code)
	}
	conn, verifier, err := h.st.TakeOAuthState(context.Background(), owner.ID, state)
	if err != nil || conn != "oauthtest" || verifier == "" {
		t.Fatal(err)
	}
	if _, _, err := h.st.TakeOAuthState(context.Background(), other.ID, state); err != store.ErrNotFound {
		t.Fatal("other take")
	}

	signedOut := newHarness(t)
	user, _ := signedOut.account("ada@example.com", "Ada", "correct-horse-1")
	id, err := signedOut.st.CreateOAuthState(context.Background(), user.ID, "oauthtest", "verifier-test-value", signedOut.st.Now().Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	code, body, hdr := signedOut.do(http.MethodGet, "/settings/connections/oauth/callback?code=access-test-value&state="+url.QueryEscape(id), "", ip, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/login" {
		t.Fatalf("login %d %s", code, hdr.Get("Location"))
	}
	absentOAuth(t, "login redirect", hdr.Get("Location")+body)
	if _, _, err := signedOut.st.TakeOAuthState(context.Background(), user.ID, id); err != nil {
		t.Fatal("state was taken")
	}
	if hits != 0 {
		t.Fatal("signed out called the token server")
	}
}

func TestOAuthCallbackConnects(t *testing.T) {
	ip := "203.0.113.83:9"
	var hits int
	var logs, std bytes.Buffer
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path != "/token" {
			t.Errorf("path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"access-test-value","refresh_token":"refresh-test-value","expires_in":3600,"authed_user":{"access_token":"nested-token-value"}}`))
	}))
	defer ts.Close()
	spec := &connect.OAuthSpec{
		AuthorizeURL: "https://auth.example/authorize",
		TokenURL:     "https://auth.example/token",
		Scopes:       []string{"read"},
		PKCE:         true,
	}
	h := newHarness(t)
	h.srv.SetLogger(slog.New(slog.NewTextHandler(&logs, nil)))
	log.SetOutput(&std)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	user, secret := h.account("ada@example.com", "Ada", "correct-horse-1")
	h.login("ada@example.com", "correct-horse-1", secret, ip, false)
	useOAuth(t, h, spec)
	spec.TokenURL = ts.URL + "/token"
	agent := vaultAgent(t, h.st, user.ID, "Atlas")
	machine := guestToken(t, h, agent)
	done := make(chan string, 1)
	go func() {
		_, body := machinePost(t, h, ip, machine, agent.ID, "/egress/secret-request", `{"connection":"oauthtest","reason":"connect the sample"}`)
		done <- body
	}()
	row := waitSecretCard(t, h, user.ID, agent.ID)
	state, loc := startOAuth(t, h, ip)
	absentOAuth(t, "start", loc)
	code, body, hdr := h.do(http.MethodGet, "/settings/connections/oauth/callback?state="+url.QueryEscape(state)+"&code=code-test-value", "", ip, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "/settings/connections/oauthtest?notice=connected") {
		t.Fatalf("callback %d %s %s", code, hdr.Get("Location"), body)
	}
	absentOAuth(t, "callback", hdr.Get("Location")+body)
	if hits != 1 {
		t.Fatalf("hits %d", hits)
	}
	select {
	case result := <-done:
		if !strings.Contains(result, `"result":"saved"`) || strings.Contains(result, "access-test-value") {
			t.Fatal(result)
		}
	case <-time.After(5 * time.Second):
		_, _ = h.st.ResolveSecretRequest(context.Background(), user.ID, row.ID, "declined")
		t.Fatal("secret request")
	}
	saved, err := h.st.ConnectionValue(context.Background(), user.ID, "oauthtest")
	if err != nil {
		t.Fatal(err)
	}
	access, refresh, _, _, ok := connect.ParseOAuth(saved)
	if !ok || access != "access-test-value" || refresh != "refresh-test-value" {
		t.Fatal("vault")
	}
	on, err := h.st.ConnectionSwitchedOn(context.Background(), user.ID, "oauthtest")
	if err != nil || !on {
		t.Fatal("switch")
	}
	code, page, _ := h.do(http.MethodGet, "/settings/connections/oauthtest", "", ip, nil)
	if code != 200 || !strings.Contains(page, `id="conn-oauth"`) || strings.Contains(page, `id="conn-token"`) || !strings.Contains(page, ">Save<") {
		t.Fatalf("page %d", code)
	}
	absentOAuth(t, "page", page)
	absentOAuth(t, "log", logs.String()+std.String())
	audits, err := h.st.ListAudit(context.Background(), user.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, audit := range audits {
		absentOAuth(t, "audit", audit.Detail)
	}
	code, _, hdr = h.do(http.MethodGet, "/settings/connections/oauth/callback?state="+url.QueryEscape(state)+"&code=code-test-value", "", ip, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/settings/connections?error=oauth" || hits != 1 {
		t.Fatalf("reuse %d %s hits %d", code, hdr.Get("Location"), hits)
	}

	before := saved
	code, _, hdr = h.do(http.MethodPost, "/settings/connections/oauthtest", h.form(url.Values{"token": {"evil-paste-value"}}), ip, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("save %d", code)
	}
	kept, err := h.st.ConnectionValue(context.Background(), user.ID, "oauthtest")
	if err != nil || kept != before || strings.Contains(kept, "evil-paste-value") {
		t.Fatal("replaced")
	}
	_ = hdr

	expired := newHarness(t)
	_, expSecret := expired.account("ada@example.com", "Ada", "correct-horse-1")
	expired.login("ada@example.com", "correct-horse-1", expSecret, ip, false)
	expired.srv.SetHost(nil, "", "https://castbot.example")
	expState, _ := startOAuth(t, expired, ip)
	expired.st.SetNow(func() time.Time { return time.Now().Add(15 * time.Minute) })
	code, _, hdr = expired.do(http.MethodGet, "/settings/connections/oauth/callback?state="+url.QueryEscape(expState)+"&code=code-test-value", "", ip, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/settings/connections?error=oauth" || hits != 1 {
		t.Fatalf("expired %d %s hits %d", code, hdr.Get("Location"), hits)
	}
	code, list, _ := expired.do(http.MethodGet, hdr.Get("Location"), "", ip, nil)
	if code != 200 || !strings.Contains(list, "The connection could not be connected. Try again.") || strings.Contains(list, "access-test-value") {
		t.Fatalf("error copy %d", code)
	}
}

func TestOAuthSettingsPage(t *testing.T) {
	ip := "203.0.113.84:9"
	h := newHarness(t)
	user, secret := h.account("ada@example.com", "Ada", "correct-horse-1")
	h.login("ada@example.com", "correct-horse-1", secret, ip, false)
	useOAuth(t, h, nil)
	code, page, _ := h.do(http.MethodGet, "/settings/connections/oauthtest", "", ip, nil)
	if code != 200 || !strings.Contains(page, `id="conn-oauth"`) || strings.Contains(page, `id="conn-token"`) || !strings.Contains(page, ">Connect<") || !strings.Contains(page, ">Save<") {
		t.Fatalf("oauth page %d", code)
	}
	code, paste, _ := h.do(http.MethodGet, "/settings/connections/github", "", ip, nil)
	if code != 200 || !strings.Contains(paste, `id="conn-token"`) || strings.Contains(paste, `id="conn-oauth"`) {
		t.Fatalf("paste page %d", code)
	}
	code, body, hdr := h.do(http.MethodPost, "/settings/connections/oauthtest", h.form(url.Values{"token": {"evil-paste-value"}}), ip, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "notice=saved") || strings.Contains(body, "needs a token") {
		t.Fatalf("levels %d %s", code, hdr.Get("Location"))
	}
	on, err := h.st.ConnectionSwitchedOn(context.Background(), user.ID, "oauthtest")
	if err != nil || on {
		t.Fatal("turned on")
	}
	if _, err := h.st.ConnectionValue(context.Background(), user.ID, "oauthtest"); err == nil {
		t.Fatal("pasted")
	}
	packed, ok := connect.JoinOAuth("access-test-value", "refresh-test-value", time.Now().Add(time.Hour), "")
	if !ok {
		t.Fatal("pack")
	}
	if _, err := h.st.SaveConnectionSecret(context.Background(), user.ID, "oauthtest", packed); err != nil {
		t.Fatal(err)
	}
	code, page, _ = h.do(http.MethodGet, "/settings/connections/oauthtest", "", ip, nil)
	if code != 200 || !strings.Contains(page, `id="conn-oauth"`) || strings.Contains(page, `id="conn-token"`) {
		t.Fatalf("saved page %d", code)
	}
	absentOAuth(t, "saved page", page)
}

func TestOAuthRefreshBeforeUpstream(t *testing.T) {
	ip := "203.0.113.85:9"
	var tokenHits atomic.Int32
	var upstream atomic.Int32
	var auth atomic.Value
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenHits.Add(1)
		if r.URL.Path != "/token" {
			t.Errorf("token path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"access-test-next","expires_in":7200}`))
	}))
	defer tokenSrv.Close()
	up, dial := connectUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		upstream.Add(1)
		auth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	defer up.Close()
	spec := &connect.OAuthSpec{AuthorizeURL: "https://auth.example/authorize", TokenURL: "https://auth.example/token"}
	h := newHarness(t)
	user, secret := h.account("ada@example.com", "Ada", "correct-horse-1")
	h.login("ada@example.com", "correct-horse-1", secret, ip, false)
	useOAuth(t, h, spec)
	spec.TokenURL = tokenSrv.URL + "/token"
	h.srv.SetConnectDial(dial)
	agent := vaultAgent(t, h.st, user.ID, "Atlas")
	packed, ok := connect.JoinOAuth("access-test-value", "refresh-test-value", time.Now().Add(30*time.Second), "desk")
	if !ok {
		t.Fatal("pack")
	}
	if _, err := h.st.SaveConnectionSecret(context.Background(), user.ID, "oauthtest", packed); err != nil {
		t.Fatal(err)
	}
	if err := h.st.EnableConnection(context.Background(), user.ID, agent.ID, "oauthtest"); err != nil {
		t.Fatal(err)
	}
	machine := guestToken(t, h, agent)
	code, body := machinePost(t, h, ip, machine, agent.ID, "/egress/http", `{"provider":"oauthtest","method":"GET","path":"/user"}`)
	if code != 200 || strings.Contains(body, "access-test-value") || strings.Contains(body, "refresh-test-value") || strings.Contains(body, "access-test-next") {
		t.Fatalf("refresh proxy %d %s", code, body)
	}
	if tokenHits.Load() != 1 || upstream.Load() != 1 || auth.Load() != "Bearer access-test-next" {
		t.Fatalf("hits %d upstream %d auth %v", tokenHits.Load(), upstream.Load(), auth.Load())
	}
	saved, err := h.st.ConnectionValue(context.Background(), user.ID, "oauthtest")
	if err != nil {
		t.Fatal(err)
	}
	access, refresh, _, extra, ok := connect.ParseOAuth(saved)
	if !ok || access != "access-test-next" || refresh != "refresh-test-value" || extra != "desk" {
		t.Fatalf("%s %s %s", access, refresh, extra)
	}
	if got, _ := auth.Load().(string); strings.Contains(got, "{") || strings.Contains(got, "refresh-test-value") {
		t.Fatal(got)
	}

	failHits := tokenHits.Load()
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"access-test-value"}`))
	}))
	defer failSrv.Close()
	spec.TokenURL = failSrv.URL + "/token"
	due, ok := connect.JoinOAuth("access-test-value", "refresh-test-value", time.Now().Add(20*time.Second), "")
	if !ok {
		t.Fatal("due")
	}
	if _, err := h.st.SaveConnectionSecret(context.Background(), user.ID, "oauthtest", due); err != nil {
		t.Fatal(err)
	}
	beforeUp := upstream.Load()
	code, body = machinePost(t, h, ip, machine, agent.ID, "/egress/http", `{"provider":"oauthtest","method":"GET","path":"/user"}`)
	if code != http.StatusForbidden || !strings.Contains(body, `"error":"reconnect"`) || !strings.Contains(body, "This connection needs to be connected again.") {
		t.Fatalf("fail %d %s", code, body)
	}
	absentOAuth(t, "fail", body)
	if upstream.Load() != beforeUp || tokenHits.Load() != failHits+1 {
		t.Fatalf("upstream %d token %d", upstream.Load(), tokenHits.Load())
	}
	kept, err := h.st.ConnectionValue(context.Background(), user.ID, "oauthtest")
	if err != nil || !strings.Contains(kept, "access-test-value") || strings.Contains(kept, "access-test-next") {
		t.Fatal("vault changed")
	}
	code, body = machinePost(t, h, ip, machine, agent.ID, "/egress/mcp", `{"server":"oauthtest","message":{"jsonrpc":"2.0","id":1,"method":"tools/list"}}`)
	if code != 200 || !strings.Contains(body, "This connection needs to be connected again.") || upstream.Load() != beforeUp {
		t.Fatalf("mcp %d %s", code, body)
	}
	absentOAuth(t, "mcp", body)

	if _, err := h.st.SaveConnectionSecret(context.Background(), user.ID, "oauthtest", "paste-test-value"); err != nil {
		t.Fatal(err)
	}
	tokenBefore := tokenHits.Load()
	code, body = machinePost(t, h, ip, machine, agent.ID, "/egress/http", `{"provider":"oauthtest","method":"GET","path":"/user"}`)
	if code != 200 || upstream.Load() != beforeUp+1 || auth.Load() != "Bearer paste-test-value" || tokenHits.Load() != tokenBefore {
		t.Fatalf("paste %d upstream %d auth %v", code, upstream.Load(), auth.Load())
	}
	if strings.Contains(body, "paste-test-value") {
		t.Fatal("echo")
	}
}

func TestOAuthChatCard(t *testing.T) {
	ip := "203.0.113.86:9"
	h := newHarness(t)
	user, secret := h.account("ada@example.com", "Ada", "correct-horse-1")
	h.login("ada@example.com", "correct-horse-1", secret, ip, false)
	useOAuth(t, h, nil)
	agent := vaultAgent(t, h.st, user.ID, "Atlas")
	row, _, err := h.st.CreateSecretRequest(context.Background(), user.ID, agent.ID, "", "", "oauthtest", "connect the sample", h.st.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	code, page, _ := h.do(http.MethodGet, "/agents/"+agent.ID, "", ip, nil)
	if code != 200 || !strings.Contains(page, "Connect this from Settings. The token stays in your vault.") || !strings.Contains(page, `href="/settings/connections/oauthtest"`) || !strings.Contains(page, ">Decline<") || strings.Contains(page, "secret-in-") {
		t.Fatalf("card %d", code)
	}
	code, card, _ := h.do(http.MethodPost, "/agents/"+agent.ID+"/secret-requests/"+row.ID+"/submit", h.form(url.Values{"value": {"evil-paste-value"}}), ip, map[string]string{"HX-Request": "true"})
	if code != 200 || !strings.Contains(card, "Connect this from Settings. The token stays in your vault.") || strings.Contains(card, "secret-in-") || strings.Contains(card, "evil-paste-value") {
		t.Fatalf("post %d", code)
	}
	if _, err := h.st.ConnectionValue(context.Background(), user.ID, "oauthtest"); err == nil {
		t.Fatal("pasted from the card")
	}
	packed, ok := connect.JoinOAuth("access-test-value", "refresh-test-value", time.Now().Add(time.Hour), "")
	if !ok {
		t.Fatal("pack")
	}
	if _, err := h.st.SaveConnectionSecret(context.Background(), user.ID, "oauthtest", packed); err != nil {
		t.Fatal(err)
	}
	code, card, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/secret-requests/"+row.ID+"/submit", h.form(url.Values{"value": {"evil-paste-value"}}), ip, map[string]string{"HX-Request": "true"})
	if code != 200 || !strings.Contains(card, "Saved.") || strings.Contains(card, "access-test-value") {
		t.Fatalf("use saved %d %s", code, card)
	}
	kept, err := h.st.ConnectionValue(context.Background(), user.ID, "oauthtest")
	if err != nil || kept != packed {
		t.Fatal("grant replaced")
	}

	paste := newHarness(t)
	pasteUser, pasteSecret := paste.account("ada@example.com", "Ada", "correct-horse-1")
	paste.login("ada@example.com", "correct-horse-1", pasteSecret, ip, false)
	pasteAgent := vaultAgent(t, paste.st, pasteUser.ID, "Atlas")
	if _, _, err := paste.st.CreateSecretRequest(context.Background(), pasteUser.ID, pasteAgent.ID, "", "", connect.GitHub, "ship the notes", paste.st.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	code, page, _ = paste.do(http.MethodGet, "/agents/"+pasteAgent.ID, "", ip, nil)
	if code != 200 || !strings.Contains(page, "secret-in-") || strings.Contains(page, "Connect this from Settings. The token stays in your vault.") {
		t.Fatalf("paste card %d", code)
	}
}

func clearOAuthTestEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"CASTBOT_OAUTH_OAUTHTEST_CLIENT_ID",
		"CASTBOT_OAUTH_OAUTHTEST_CLIENT_SECRET",
		"CASTBOT_OAUTH_GITHUB_CLIENT_ID",
		"CASTBOT_OAUTH_GITHUB_CLIENT_SECRET",
	} {
		t.Setenv(key, "")
		os.Unsetenv(key)
	}
}

func TestOAuthFilePairShowsConnect(t *testing.T) {
	ip := "203.0.113.87:9"
	clearOAuthTestEnv(t)
	var matched atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		if r.PostForm.Get("client_id") == "client-file-id" && r.PostForm.Get("client_secret") == "client-file-secret" {
			matched.Store(true)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"access-test-value","refresh_token":"refresh-test-value","expires_in":3600}`))
			return
		}
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	defer ts.Close()
	spec := &connect.OAuthSpec{
		AuthorizeURL: "https://auth.example/authorize",
		TokenURL:     "https://auth.example/token",
		Scopes:       []string{"read"},
		PKCE:         true,
	}
	h := newHarness(t)
	user, secret := h.account("ada@example.com", "Ada", "correct-horse-1")
	h.login("ada@example.com", "correct-horse-1", secret, ip, false)
	registerOAuthTest(t, spec)
	spec.TokenURL = ts.URL + "/token"
	h.srv.SetOAuthFile(map[string]string{
		"CASTBOT_OAUTH_OAUTHTEST_CLIENT_ID":     "client-file-id",
		"CASTBOT_OAUTH_OAUTHTEST_CLIENT_SECRET": "client-file-secret",
		"CASTBOT_OAUTH_OAUTHTEST_CLIENT_EXTRA":  "",
	})
	h.srv.SetHost(nil, "", "")
	code, page, _ := h.do(http.MethodGet, "/settings/connections/oauthtest", "", ip, nil)
	if code != 200 || !strings.Contains(page, `id="conn-token"`) || strings.Contains(page, `id="conn-oauth"`) {
		t.Fatalf("no public %d", code)
	}
	h.srv.SetHost(nil, "", "https://castbot.example")
	code, page, _ = h.do(http.MethodGet, "/settings/connections/oauthtest", "", ip, nil)
	if code != 200 || !strings.Contains(page, `id="conn-oauth"`) || strings.Contains(page, `id="conn-token"`) || strings.Contains(page, "client-file-secret") {
		t.Fatalf("file page %d", code)
	}
	code, paste, _ := h.do(http.MethodGet, "/settings/connections/github", "", ip, nil)
	if code != 200 || !strings.Contains(paste, `id="conn-token"`) || strings.Contains(paste, `id="conn-oauth"`) {
		t.Fatalf("github paste %d", code)
	}
	agent := vaultAgent(t, h.st, user.ID, "Atlas")
	if _, _, err := h.st.CreateSecretRequest(context.Background(), user.ID, agent.ID, "", "", "oauthtest", "connect the sample", h.st.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	code, card, _ := h.do(http.MethodGet, "/agents/"+agent.ID, "", ip, nil)
	if code != 200 || !strings.Contains(card, "Connect this from Settings. The token stays in your vault.") || strings.Contains(card, "secret-in-") || strings.Contains(card, "client-file-secret") {
		t.Fatalf("card %d", code)
	}
	code, body, hdr := h.do(http.MethodPost, "/settings/connections/oauthtest/oauth/start", h.form(nil), ip, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("start %d", code)
	}
	loc := hdr.Get("Location")
	if !strings.Contains(loc, "client_id=client-file-id") || strings.Contains(loc, "client-file-secret") {
		t.Fatal("start id")
	}
	u, err := url.Parse(loc)
	if err != nil || u.Query().Get("state") == "" {
		t.Fatal("start state")
	}
	code, body, hdr = h.do(http.MethodGet, "/settings/connections/oauth/callback?state="+url.QueryEscape(u.Query().Get("state"))+"&code=code-test-value", "", ip, nil)
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "/settings/connections/oauthtest?notice=connected") || strings.Contains(body, "client-file-secret") {
		t.Fatalf("callback %d", code)
	}
	if !matched.Load() {
		t.Fatal("token pair")
	}
	saved, err := h.st.ConnectionValue(context.Background(), user.ID, "oauthtest")
	if err != nil {
		t.Fatal(err)
	}
	access, refresh, _, _, ok := connect.ParseOAuth(saved)
	if !ok || access != "access-test-value" || refresh != "refresh-test-value" || strings.Contains(saved, "client-file-secret") {
		t.Fatal("vault")
	}
}

func TestOAuthFileEnvSideWins(t *testing.T) {
	ip := "203.0.113.88:9"
	clearOAuthTestEnv(t)
	type pair struct{ id, secret string }
	var want atomic.Value
	want.Store(pair{id: "client-env-id", secret: "client-file-secret"})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		exp := want.Load().(pair)
		if r.PostForm.Get("client_id") != exp.id || r.PostForm.Get("client_secret") != exp.secret {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"access-test-value","refresh_token":"refresh-test-value","expires_in":3600}`))
	}))
	defer ts.Close()
	h := newHarness(t)
	_, secret := h.account("ada@example.com", "Ada", "correct-horse-1")
	h.login("ada@example.com", "correct-horse-1", secret, ip, false)
	spec := registerOAuthTest(t, &connect.OAuthSpec{
		AuthorizeURL: "https://auth.example/authorize",
		TokenURL:     "https://auth.example/token",
		Scopes:       []string{"read"},
		PKCE:         true,
	})
	spec.TokenURL = ts.URL + "/token"
	h.srv.SetOAuthFile(map[string]string{
		"CASTBOT_OAUTH_OAUTHTEST_CLIENT_ID":     "client-file-id",
		"CASTBOT_OAUTH_OAUTHTEST_CLIENT_SECRET": "client-file-secret",
	})
	h.srv.SetHost(nil, "", "https://castbot.example")
	t.Setenv("CASTBOT_OAUTH_OAUTHTEST_CLIENT_ID", "client-env-id")
	start := func() string {
		t.Helper()
		code, _, hdr := h.do(http.MethodPost, "/settings/connections/oauthtest/oauth/start", h.form(nil), ip, nil)
		if code != http.StatusSeeOther {
			t.Fatalf("start %d", code)
		}
		loc := hdr.Get("Location")
		if strings.Contains(loc, "client-file-secret") || strings.Contains(loc, "client-env-secret") || strings.Contains(loc, "client-file-id") {
			t.Fatal("start leaked")
		}
		if !strings.Contains(loc, "client_id=client-env-id") {
			t.Fatal("start id")
		}
		u, err := url.Parse(loc)
		if err != nil || u.Query().Get("state") == "" {
			t.Fatal("start state")
		}
		return u.Query().Get("state")
	}
	finish := func(state string) {
		t.Helper()
		code, body, hdr := h.do(http.MethodGet, "/settings/connections/oauth/callback?state="+url.QueryEscape(state)+"&code=code-test-value", "", ip, nil)
		if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "notice=connected") || strings.Contains(body, "client-file-secret") || strings.Contains(body, "client-env-secret") {
			t.Fatalf("callback %d", code)
		}
	}
	finish(start())
	t.Setenv("CASTBOT_OAUTH_OAUTHTEST_CLIENT_SECRET", "client-env-secret")
	want.Store(pair{id: "client-env-id", secret: "client-env-secret"})
	finish(start())
}

func TestOAuthFileHalfPairStaysPaste(t *testing.T) {
	ip := "203.0.113.89:9"
	clearOAuthTestEnv(t)
	h := newHarness(t)
	_, secret := h.account("ada@example.com", "Ada", "correct-horse-1")
	h.login("ada@example.com", "correct-horse-1", secret, ip, false)
	registerOAuthTest(t, nil)
	h.srv.SetOAuthFile(map[string]string{
		"CASTBOT_OAUTH_OAUTHTEST_CLIENT_ID":     "client-file-id",
		"CASTBOT_OAUTH_OAUTHTEST_CLIENT_SECRET": "",
	})
	h.srv.SetHost(nil, "", "https://castbot.example")
	id, gotSecret := h.srv.oauthClient("oauthtest")
	if id != "client-file-id" || gotSecret != "" {
		t.Fatal("half")
	}
	code, page, _ := h.do(http.MethodGet, "/settings/connections/oauthtest", "", ip, nil)
	if code != 200 || !strings.Contains(page, `id="conn-token"`) || strings.Contains(page, `id="conn-oauth"`) || strings.Contains(page, "client-file-id") {
		t.Fatalf("paste %d", code)
	}
	t.Setenv("CASTBOT_OAUTH_OAUTHTEST_CLIENT_SECRET", "client-env-secret")
	code, page, _ = h.do(http.MethodGet, "/settings/connections/oauthtest", "", ip, nil)
	if code != 200 || !strings.Contains(page, `id="conn-oauth"`) || strings.Contains(page, `id="conn-token"`) || strings.Contains(page, "client-env-secret") || strings.Contains(page, "client-file-id") {
		t.Fatalf("merged %d", code)
	}
}
