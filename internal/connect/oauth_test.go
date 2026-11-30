package connect

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testOAuthSpec() *OAuthSpec {
	return &OAuthSpec{
		AuthorizeURL:   "https://auth.example/authorize",
		TokenURL:       "https://auth.example/token",
		Scopes:         []string{"read", "write"},
		PKCE:           true,
		ExtraAuthorize: map[string]string{"audience": "sample"},
	}
}

func testOAuthEntry(spec *OAuthSpec) Entry {
	if spec == nil {
		spec = testOAuthSpec()
	}
	return Entry{
		ID: "oauthtest", Title: "Sample", SecretName: "OAUTHTEST_CONNECTION",
		Detail: "A sample account.", TokenLabel: "Access token",
		Hosts: []string{"api.github.com"}, APIHost: "api.github.com", Auth: AuthBearer,
		Tools: []Tool{{Name: "sample_read", Title: "Read a sample", Method: "GET", Path: "/user"}},
		OAuth: spec,
	}
}

func TestCatalogOAuth(t *testing.T) {
	wired := map[string]bool{
		Slack: true, Notion: true, Linear: true, Todoist: true, Sentry: true, Cloudflare: true, DigitalOcean: true, GitHub: true, Google: true,
	}
	for _, id := range []string{"telegram", "web", "stripe"} {
		entry, ok := Lookup(id)
		if !ok || entry.OAuth != nil {
			t.Fatalf("%s stays paste", id)
		}
	}
	for _, entry := range Catalog() {
		if entry.OAuth != nil != wired[entry.ID] {
			t.Fatalf("%s oauth %v", entry.ID, entry.OAuth != nil)
		}
	}
}

func TestRegisterForTestRestores(t *testing.T) {
	before := len(Catalog())
	t.Run("registered", func(t *testing.T) {
		RegisterForTest(t, testOAuthEntry(nil))
		entry, ok := Lookup("oauthtest")
		if !ok || entry.OAuth == nil || entry.OAuth.AuthorizeURL == "" {
			t.Fatal("missing")
		}
	})
	if _, ok := Lookup("oauthtest"); ok {
		t.Fatal("left registered")
	}
	if len(Catalog()) != before {
		t.Fatalf("catalog %d want %d", len(Catalog()), before)
	}
}

func TestRegisterRejectsOAuthURL(t *testing.T) {
	prev := append([]Entry(nil), registry...)
	t.Cleanup(func() { registry = prev })
	bad := []OAuthSpec{
		{AuthorizeURL: "http://auth.example/authorize", TokenURL: "https://auth.example/token"},
		{AuthorizeURL: "https://user:pw@auth.example/authorize", TokenURL: "https://auth.example/token"},
		{AuthorizeURL: "https://auth.example/authorize", TokenURL: "http://auth.example/token"},
		{AuthorizeURL: "https://auth.example/authorize", TokenURL: "https://auth.example/token", Auth: "query"},
	}
	for _, spec := range bad {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatal("expected panic")
				}
			}()
			entry := testOAuthEntry(&spec)
			entry.ID = "oauthtest"
			register(entry)
			t.Fatal("register returned")
		}()
	}
	if _, ok := Lookup("oauthtest"); ok {
		t.Fatal("bad entry stayed")
	}
}

func TestOAuthReadyAndRedirect(t *testing.T) {
	entry := testOAuthEntry(nil)
	if OAuthReady(entry, "https://castbot.example") {
		t.Fatal("env empty")
	}
	t.Setenv("CASTBOT_OAUTH_OAUTHTEST_CLIENT_ID", "client-test-id")
	t.Setenv("CASTBOT_OAUTH_OAUTHTEST_CLIENT_SECRET", "client-test-secret")
	if OAuthReady(entry, "  ") {
		t.Fatal("public url")
	}
	plain := entry
	plain.OAuth = nil
	if OAuthReady(plain, "https://castbot.example") {
		t.Fatal("nil spec")
	}
	if !OAuthReady(entry, "https://castbot.example") {
		t.Fatal("ready")
	}
	if got := RedirectURI("https://castbot.example/"); got != "https://castbot.example/settings/connections/oauth/callback" {
		t.Fatal(got)
	}
	id, secret := OAuthClient("oauthtest")
	if id != "client-test-id" || secret != "client-test-secret" {
		t.Fatal("env")
	}
}

func TestAuthorizeURL(t *testing.T) {
	spec := testOAuthSpec()
	verifier := "verifier-test-value"
	loc, err := AuthorizeURL(spec, "client-test-id", "https://castbot.example/settings/connections/oauth/callback", "state-test", verifier)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(loc, "client-test-secret") || strings.Contains(loc, verifier) {
		t.Fatal(loc)
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	for _, part := range []string{
		"response_type=code",
		"client_id=client-test-id",
		"state=state-test",
		"scope=read+write",
		"audience=sample",
		"code_challenge=" + challenge,
		"code_challenge_method=S256",
		"https://auth.example/authorize?",
	} {
		if !strings.Contains(loc, part) {
			t.Fatalf("missing %s in %s", part, loc)
		}
	}
	spec.OmitScope = true
	loc, err = AuthorizeURL(spec, "client-test-id", "https://castbot.example/cb", "state-test", verifier)
	if err != nil || strings.Contains(loc, "scope=") {
		t.Fatalf("scope %v %s", err, loc)
	}
	spec.PKCE = false
	spec.OmitScope = false
	loc, err = AuthorizeURL(spec, "client-test-id", "https://castbot.example/cb", "state-test", "")
	if err != nil || strings.Contains(loc, "code_challenge") {
		t.Fatalf("pkce %v %s", err, loc)
	}
	if _, err := AuthorizeURL(spec, "", "https://castbot.example/cb", "state-test", ""); err == nil {
		t.Fatal("client")
	}
}

func TestOAuthVaultRoundTrip(t *testing.T) {
	expiry := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	packed, ok := JoinOAuth("access-test-value", "refresh-test-value", expiry, "desk")
	if !ok || !strings.HasPrefix(packed, "oauth.v1\n") {
		t.Fatal(packed)
	}
	access, refresh, gotExpiry, extra, ok := ParseOAuth(packed)
	if !ok || access != "access-test-value" || refresh != "refresh-test-value" || extra != "desk" || !gotExpiry.Equal(expiry) {
		t.Fatalf("%s %s %s %s", access, refresh, extra, gotExpiry)
	}
	secret, kept, ok := SplitVault(packed)
	if !ok || secret != "access-test-value" || kept != "desk" || VaultSecret(packed) != "access-test-value" {
		t.Fatal("split")
	}
	if strings.Contains(secret, "{") || strings.Contains(VaultSecret(packed), "refresh-test-value") {
		t.Fatal("json in the access token")
	}
	pasted, ok := JoinVault("access-test-value", "desk")
	if !ok || OAuthVault(pasted) || strings.Contains(pasted, "oauth.v1") {
		t.Fatal(pasted)
	}
	secret, kept, ok = SplitVault(pasted)
	if !ok || secret != "access-test-value" || kept != "desk" {
		t.Fatal("paste")
	}
	if _, _, ok := SplitVault("oauth.v1\n{"); ok {
		t.Fatal("broken")
	}
	if VaultSecret("oauth.v1\n{") != "" {
		t.Fatal("broken secret")
	}
	if _, ok := JoinOAuth("", "refresh-test-value", time.Time{}, ""); ok {
		t.Fatal("empty access")
	}
	none, ok := JoinOAuth("access-test-value", "", time.Time{}, "")
	if !ok {
		t.Fatal("zero expiry")
	}
	_, _, gotExpiry, _, ok = ParseOAuth(none)
	if !ok || !gotExpiry.IsZero() {
		t.Fatal("expiry")
	}
}

func TestExchangePostsOnlyToTokenURL(t *testing.T) {
	var tokenHits, stolen int
	var sawBody, sawAuth string
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		tokenHits++
		if r.Method != http.MethodPost {
			t.Errorf("method %s", r.Method)
		}
		raw, _ := io.ReadAll(r.Body)
		sawBody = string(raw)
		sawAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"access-test-value","refresh_token":"refresh-test-value","expires_in":60,"authed_user":{"access_token":"nested-token-value"}}`))
	})
	mux.HandleFunc("/stolen", func(w http.ResponseWriter, r *http.Request) {
		stolen++
		w.WriteHeader(http.StatusOK)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("other host %s", r.URL.Path)
	}))
	defer other.Close()

	spec := &OAuthSpec{AuthorizeURL: "https://auth.example/authorize", TokenURL: ts.URL + "/token", Auth: "body", PKCE: true}
	tok, err := Exchange(context.Background(), spec, "client-test-id", "client-test-secret", "code-test-value", "https://castbot.example/settings/connections/oauth/callback", "verifier-test-value")
	if err != nil {
		t.Fatal(err)
	}
	if tok.Access != "access-test-value" || tok.Refresh != "refresh-test-value" || tok.Expiry.IsZero() {
		t.Fatalf("%+v", tok)
	}
	if tokenHits != 1 || stolen != 0 {
		t.Fatalf("hits %d stolen %d", tokenHits, stolen)
	}
	if !strings.Contains(sawBody, "grant_type=authorization_code") || !strings.Contains(sawBody, "code=code-test-value") || !strings.Contains(sawBody, "code_verifier=verifier-test-value") {
		t.Fatal(sawBody)
	}
	if !strings.Contains(sawBody, "client_id=client-test-id") || !strings.Contains(sawBody, "client_secret=client-test-secret") {
		t.Fatal("body auth")
	}
	if sawAuth != "" {
		t.Fatal(sawAuth)
	}

	spec.TokenURL = ts.URL + "/token"
	spec.Auth = "basic"
	spec.PKCE = false
	tokenHits = 0
	tok, err = Exchange(context.Background(), spec, "client-test-id", "client-test-secret", "code-test-value", "https://castbot.example/cb", "")
	if err != nil || tokenHits != 1 {
		t.Fatalf("%v hits %d", err, tokenHits)
	}
	if strings.Contains(sawBody, "client_secret") || strings.Contains(sawBody, "client-test-secret") || strings.Contains(sawBody, "client_id=") {
		t.Fatal(sawBody)
	}
	if !strings.HasPrefix(sawAuth, "Basic ") {
		t.Fatal(sawAuth)
	}

	spec.TokenURL = ts.URL + "/token"
	spec.Auth = "body"
	redir := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			tokenHits++
			http.Redirect(w, r, ts.URL+"/stolen", http.StatusFound)
			return
		}
		stolen++
	})
	redirectSrv := httptest.NewServer(redir)
	defer redirectSrv.Close()
	tokenHits, stolen = 0, 0
	spec.TokenURL = redirectSrv.URL + "/token"
	if _, err := Exchange(context.Background(), spec, "client-test-id", "client-test-secret", "code-test-value", "https://castbot.example/cb", ""); err == nil {
		t.Fatal("followed")
	}
	if tokenHits != 1 || stolen != 0 {
		t.Fatalf("redirect hits %d stolen %d", tokenHits, stolen)
	}

	for _, raw := range []string{"http://auth.example/token", "https://user:pw@auth.example/token", "http://localhost/token"} {
		spec.TokenURL = raw
		if _, err := Exchange(context.Background(), spec, "client-test-id", "client-test-secret", "code-test-value", "https://castbot.example/cb", ""); err == nil {
			t.Fatal(raw)
		}
	}
}

func TestRefreshKeepsPrevious(t *testing.T) {
	var hits int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		raw, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(raw), "grant_type=refresh_token") || !strings.Contains(string(raw), "refresh_token=refresh-test-value") {
			t.Errorf("form %s", raw)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"access-test-next","expires_in":120}`))
	}))
	defer ts.Close()
	spec := &OAuthSpec{TokenURL: ts.URL + "/token"}
	prev := OAuthToken{Access: "access-test-value", Refresh: "refresh-test-value", Extra: "desk"}
	next, err := Refresh(context.Background(), spec, "client-test-id", "client-test-secret", prev)
	if err != nil {
		t.Fatal(err)
	}
	if next.Access != "access-test-next" || next.Refresh != "refresh-test-value" || next.Extra != "desk" || next.Expiry.IsZero() {
		t.Fatalf("%+v", next)
	}
	if hits != 1 {
		t.Fatal(hits)
	}

	fail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"access-test-value"}`))
	}))
	defer fail.Close()
	spec.TokenURL = fail.URL + "/token"
	got, err := Refresh(context.Background(), spec, "client-test-id", "client-test-secret", prev)
	if err == nil || got.Access != "" || got.Refresh != "" || strings.Contains(err.Error(), "access-test-value") {
		t.Fatalf("%v %+v", err, got)
	}
}

func TestCodeReconnect(t *testing.T) {
	if Code(ErrReconnect) != OutcomeReconnect {
		t.Fatal(Code(ErrReconnect))
	}
}
