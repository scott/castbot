package connect

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestGoogleAuthorizeScopes(t *testing.T) {
	spec := googleEntry().OAuth
	want := []string{
		"https://www.googleapis.com/auth/gmail.readonly",
		"https://www.googleapis.com/auth/gmail.compose",
		"https://www.googleapis.com/auth/gmail.send",
		"https://www.googleapis.com/auth/calendar.events",
		"https://www.googleapis.com/auth/drive.readonly",
		"https://www.googleapis.com/auth/drive.file",
		"https://www.googleapis.com/auth/spreadsheets",
	}
	if spec == nil || spec.AuthorizeURL != "https://accounts.google.com/o/oauth2/v2/auth" || spec.TokenURL != "https://oauth2.googleapis.com/token" || spec.Auth != "body" || !spec.PKCE || spec.OmitScope {
		t.Fatal("spec")
	}
	if len(spec.Scopes) != len(want) {
		t.Fatal("scope count")
	}
	for i := range want {
		if spec.Scopes[i] != want[i] {
			t.Fatal("scope")
		}
	}
	if spec.ExtraAuthorize["access_type"] != "offline" || spec.ExtraAuthorize["prompt"] != "consent" || spec.ExtraAuthorize["include_granted_scopes"] != "" {
		t.Fatal("extra")
	}
	host, path, q := authorizeParts(t, spec)
	if host != "accounts.google.com" || path != "/o/oauth2/v2/auth" || q.Get("scope") != strings.Join(want, " ") || q.Get("access_type") != "offline" || q.Get("prompt") != "consent" || q.Get("code_challenge_method") != "S256" {
		t.Fatal("url")
	}
	if q.Get("include_granted_scopes") != "" {
		t.Fatal("granted scopes")
	}
	raw := q.Encode()
	for _, banned := range []string{"gmail.modify", "mail.google.com", "include_granted_scopes", "calendar.readonly"} {
		if strings.Contains(raw, banned) {
			t.Fatal(banned)
		}
	}
}

func TestGoogleExchangeStoresTheRefreshToken(t *testing.T) {
	const access = "ya29.access-0001"
	const refresh = "1//refresh-0002"
	body := `{"access_token":"` + access + `","refresh_token":"` + refresh + `","expires_in":3600,"token_type":"Bearer"}`
	cap, tok := exchangeGrant(t, googleEntry().OAuth, 200, body)
	if cap.Path != "/token" || cap.Method != "POST" || cap.Accept != "application/json" || cap.Basic || cap.SecretInQuery || !cap.SecretInBody {
		t.Fatal("request")
	}
	if cap.Form.Get("grant_type") != "authorization_code" || cap.Form.Get("client_id") != oauthClientID || cap.Form.Get("code_verifier") != oauthVerifier {
		t.Fatal("form")
	}
	if tok.Access != access || tok.Refresh != refresh || tok.Expiry.IsZero() {
		t.Fatal("token")
	}
	packed, ok := JoinOAuth(tok.Access, tok.Refresh, tok.Expiry, "")
	if !ok || VaultSecret(packed) != access || strings.Contains(VaultSecret(packed), refresh) {
		t.Fatal("vault")
	}
}

func TestGoogleRefreshReplacesTheAccessToken(t *testing.T) {
	const next = "ya29.access-next-0003"
	const refresh = "1//refresh-0004"
	spec := googleEntry().OAuth
	if strings.Contains(spec.TokenURL, "gmail.googleapis.com") || strings.Contains(spec.TokenURL, "www.googleapis.com") {
		t.Fatal(spec.TokenURL)
	}
	previous := OAuthToken{Access: "ya29.access-old-0005", Refresh: refresh, Expiry: time.Now().Add(time.Minute), Extra: "ada@gmail.com"}
	cap, tok := refreshGrant(t, spec, 200, `{"access_token":"`+next+`","expires_in":3600,"token_type":"Bearer"}`, previous)
	if cap.Path != "/token" || cap.Form.Get("grant_type") != "refresh_token" || cap.Form.Get("refresh_token") != refresh {
		t.Fatal("request")
	}
	if strings.Contains(cap.Path, "/gmail/") || strings.Contains(cap.Path, "/calendar/") {
		t.Fatal("api")
	}
	if tok.Access != next || tok.Refresh != refresh || tok.Extra != "ada@gmail.com" || tok.Expiry.IsZero() {
		t.Fatal("token")
	}
}

func TestGoogleOAuthCallsTheAPI(t *testing.T) {
	const mine = "ya29.mine-token-0006"
	const other = "ya29.other-token-0007"
	const refresh = "1//refresh-0008"
	packed, ok := JoinOAuth(mine, refresh, time.Now().Add(time.Hour), "")
	if !ok || VaultSecret(packed) != mine || OAuthVault(packed) != true {
		t.Fatal("pack")
	}
	otherPacked, ok := JoinOAuth(other, "1//other-refresh", time.Now().Add(time.Hour), "")
	if !ok || VaultSecret(otherPacked) == mine {
		t.Fatal("other")
	}
	var mu sync.Mutex
	var hits []string
	var auth string
	dials := ServeGoogleAPIForTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		mu.Lock()
		auth = r.Header.Get("Authorization")
		hits = append(hits, r.Host+" "+r.Method+" "+r.URL.RequestURI()+" "+auth+"\n"+string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/gmail/v1/users/me/messages" && r.Method == http.MethodGet:
			if r.URL.Query().Get("labelIds") != "INBOX" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"messages":[{"id":"msg1"}]}`))
		case r.URL.Path == "/gmail/v1/users/me/messages/msg1":
			text := base64.RawURLEncoding.EncodeToString([]byte("Hello there"))
			_, _ = w.Write([]byte(`{"payload":{"mimeType":"multipart/mixed","headers":[{"name":"From","value":"a@b.com"},{"name":"To","value":"ada@gmail.com"},{"name":"Subject","value":"` + mine + `"},{"name":"Date","value":"Mon, 1 Jan 2026 00:00:00 +0000"}],"parts":[{"mimeType":"text/plain","body":{"data":"` + text + `"}},{"filename":"note.pdf","mimeType":"application/pdf","body":{"size":12}}]}}`))
		case r.URL.Path == "/gmail/v1/users/me/drafts" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"id":"draft1"}`))
		case r.URL.Path == "/gmail/v1/users/me/messages/send" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"id":"sent1"}`))
		case r.URL.Path == "/calendar/v3/calendars/primary/events" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"items":[{"id":"evt1","summary":"Meet","start":{"dateTime":"2026-01-02T15:00:00Z"},"end":{"dateTime":"2026-01-02T16:00:00Z"}}]}`))
		case r.URL.Path == "/calendar/v3/calendars/primary/events" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"id":"evt2"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ctx = WithOAuthGrant(WithVault(ctx, mine, ""))

	listed, err := HandleRPC(ctx, Google, rpcCall("google_list_messages", map[string]any{"limit": "5"}), true, nil)
	if err != nil {
		t.Fatal(err)
	}
	listText := rpcText(t, listed)
	absentText(t, "list", listText, mine, other, refresh)
	if !strings.Contains(listText, "[redacted]") || !strings.Contains(listText, `"uid":"msg1"`) {
		t.Fatal("list")
	}

	got, err := HandleRPC(ctx, Google, rpcCall("google_get_message", map[string]any{"uid": "msg1"}), true, nil)
	if err != nil {
		t.Fatal(err)
	}
	gotText := rpcText(t, got)
	absentText(t, "get", gotText, mine, other, refresh)
	if !strings.Contains(gotText, "Hello there") || !strings.Contains(gotText, "note.pdf") || !strings.Contains(gotText, "[redacted]") {
		t.Fatal("get")
	}

	draft, err := HandleRPC(ctx, Google, rpcCall("google_create_draft", map[string]any{"to": "bob@example.com", "subject": "Hello", "body": "See you"}), true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rpcText(t, draft), `"draft":true`) {
		t.Fatal("draft")
	}
	sent, err := HandleRPC(ctx, Google, rpcCall("google_send", map[string]any{"to": "bob@example.com", "subject": "Hello", "body": "See you"}), true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rpcText(t, sent), `"sent":true`) {
		t.Fatal("send")
	}

	events, err := HandleRPC(ctx, Google, rpcCall("google_list_events", map[string]any{"start": "2026-01-01T00:00:00Z", "end": "2026-01-08T00:00:00Z"}), true, nil)
	if err != nil {
		t.Fatal(err)
	}
	eventText := rpcText(t, events)
	absentText(t, "events", eventText, mine, other, refresh)
	if !strings.Contains(eventText, `"uid":"evt1"`) || !strings.Contains(eventText, "Meet") {
		t.Fatal("events")
	}
	created, err := HandleRPC(ctx, Google, rpcCall("google_create_event", map[string]any{"title": "Meet", "start": "2026-01-02T15:00:00Z", "end": "2026-01-02T16:00:00Z"}), true, nil)
	if err != nil {
		t.Fatal(err)
	}
	createdText := rpcText(t, created)
	if !strings.Contains(createdText, `"uid":"evt2"`) || !strings.Contains(createdText, `"created":true`) || strings.Contains(createdText, "@castbot") {
		t.Fatal("created")
	}

	mu.Lock()
	seen := append([]string(nil), hits...)
	gotAuth := auth
	mu.Unlock()
	if gotAuth != "Bearer "+mine || strings.Contains(gotAuth, other) || strings.Contains(gotAuth, refresh) {
		t.Fatal("auth")
	}
	var sawMail, sawCalendar, sawDraft, sawSend bool
	for _, hit := range seen {
		if !strings.Contains(hit, "Bearer "+mine) {
			t.Fatal("auth")
		}
		absentText(t, "upstream", hit, other, refresh)
		if strings.Contains(hit, googleIMAP) || strings.Contains(hit, googleSMTP) || strings.Contains(hit, "imap") || strings.Contains(hit, "smtp") {
			t.Fatal("mail host")
		}
		if strings.Contains(hit, "POST /gmail/v1/users/me/drafts") || strings.Contains(hit, "POST /gmail/v1/users/me/messages/send") {
			raw := hit[strings.Index(hit, "\n")+1:]
			var payload map[string]any
			if json.Unmarshal([]byte(raw), &payload) != nil {
				t.Fatal("post")
			}
			encoded, _ := payload["raw"].(string)
			if encoded == "" {
				if message, ok := payload["message"].(map[string]any); ok {
					encoded, _ = message["raw"].(string)
				}
			}
			decoded, err := base64.RawURLEncoding.DecodeString(encoded)
			if err != nil || strings.Contains(string(decoded), "From:") || !strings.Contains(string(decoded), "To: bob@example.com") || strings.Contains(string(decoded), mine) {
				t.Fatal("rfc822")
			}
		}
		switch {
		case strings.Contains(hit, googleGmailAPI+" GET /gmail/v1/users/me/messages?"):
			sawMail = true
		case strings.Contains(hit, googleCalendarAPI+" GET /calendar/v3/calendars/primary/events?"):
			sawCalendar = true
		case strings.Contains(hit, "POST /gmail/v1/users/me/drafts"):
			sawDraft = true
		case strings.Contains(hit, "POST /gmail/v1/users/me/messages/send"):
			sawSend = true
		}
	}
	if !sawMail || !sawCalendar || !sawDraft || !sawSend {
		t.Fatal("paths")
	}
	for _, host := range dials() {
		if host == googleIMAP+":993" || host == googleSMTP+":465" {
			t.Fatal("dial")
		}
		if host != googleGmailAPI+":443" && host != googleCalendarAPI+":443" {
			t.Fatal("dial")
		}
	}
	if yml, ok := ShimYAML(Google); !ok || strings.Contains(yml, mine) || strings.Contains(yml, other) || strings.Contains(yml, refresh) {
		t.Fatal("shim")
	}
}

func TestGoogleOAuthWriteDoesNotReachUpstream(t *testing.T) {
	const mine = "ya29.mine-token-0009"
	dials := ServeGoogleAPIForTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	ctx := WithOAuthGrant(WithVault(context.Background(), mine, ""))
	args := map[string]any{"to": "bob@example.com", "subject": "Hello", "body": "See you", "title": "Meet", "start": "2026-01-02T15:00:00Z", "end": "2026-01-02T16:00:00Z"}
	for _, name := range []string{"google_send", "google_create_draft", "google_create_event"} {
		_, err := HandleRPC(ctx, Google, rpcCall(name, args), false, nil)
		if !errors.Is(err, ErrDenied) || len(dials()) != 0 {
			t.Fatalf("%s %v", name, err)
		}
	}
}

func TestGooglePastedTokenStillUsesIMAP(t *testing.T) {
	const pasted = "pastedapppassword1"
	if OAuthVault(pasted) {
		t.Fatal("prefix")
	}
	var hosts []string
	prev := googleDial
	googleDial = func(ctx context.Context, host, port string) (net.Conn, error) {
		hosts = append(hosts, host+":"+port)
		return nil, ErrUpstream
	}
	t.Cleanup(func() { googleDial = prev })
	_, err := googleListMessages(WithVault(context.Background(), pasted, "ada@gmail.com"), nil)
	if err == nil || len(hosts) == 0 || hosts[0] != googleIMAP+":993" {
		t.Fatal("imap")
	}
	for _, host := range hosts {
		if strings.HasPrefix(host, googleGmailAPI) || strings.HasPrefix(host, googleSMTP) || strings.HasPrefix(host, googleCalendarAPI) {
			t.Fatal("api")
		}
	}
}

func TestGoogleAPIRefusesMailHosts(t *testing.T) {
	const mine = "ya29.mine-token-0010"
	var hits int
	prev := googleDial
	googleDial = func(context.Context, string, string) (net.Conn, error) {
		hits++
		return nil, ErrUpstream
	}
	t.Cleanup(func() { googleDial = prev })
	ctx := WithOAuthGrant(WithVault(context.Background(), mine, ""))
	for _, raw := range []string{"https://" + googleIMAP + "/", "https://" + googleSMTP + "/", "https://evil.example/"} {
		if _, err := googleAPI(ctx, http.MethodGet, raw, "", nil); !errors.Is(err, ErrAllow) || hits != 0 {
			t.Fatal("allow")
		}
	}
	if _, err := googleAPI(WithVault(context.Background(), mine, "ada@gmail.com"), http.MethodGet, "https://"+googleGmailAPI+"/gmail/v1/users/me/messages", "", nil); !errors.Is(err, ErrBad) || hits != 0 {
		t.Fatal("flag")
	}
}
