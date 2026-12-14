package notify

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scott/castbot/internal/auth"
	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/store"
)

func createExtraNotifyUser(t *testing.T, st *store.Store, email string) store.User {
	t.Helper()
	hash, err := auth.Hash("demo-password-1234", st.Argon())
	if err != nil {
		t.Fatal(err)
	}
	u, err := st.CreateUser(context.Background(), store.NewUser{
		Email:        email,
		DisplayName:  "Extra",
		Workspace:    "Extra",
		PasswordHash: hash,
		Theme:        "dark",
	})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestSlackValidators(t *testing.T) {
	if got, err := ValidateSlackChannelID(" C0123ABC "); err != nil || got != "C0123ABC" {
		t.Fatalf("valid channel id failed: got=%q err=%v", got, err)
	}
	if got, err := ValidateSlackChannelID("G9876XYZ"); err != nil || got != "G9876XYZ" {
		t.Fatalf("valid private channel id failed: got=%q err=%v", got, err)
	}
	for _, bad := range []string{"", "D12345", "C", "C123-bad", "c12345", "C12345\n"} {
		if _, err := ValidateSlackChannelID(bad); err == nil {
			t.Fatalf("expected invalid slack channel id for %q", bad)
		}
	}

	validHook := "https://" + "hooks.slack.com" + "/services/T11/B22/demo33"
	if u, err := ValidateSlackWebhookURL(validHook); err != nil || u.Hostname() != "hooks.slack.com" {
		t.Fatalf("expected valid webhook url, got u=%v err=%v", u, err)
	}
	for _, bad := range []string{
		"",
		"http://hooks.slack.com/services/T11/B22/demo33",
		"https://evil.example/services/T11/B22/demo33",
		"https://user:pass@hooks.slack.com/services/T11/B22/demo33",
		"https://hooks.slack.com:8443/services/T11/B22/demo33",
		"https://hooks.slack.com/services/T11/B22",
		"https://hooks.slack.com/services/T11/../demo33",
		"https://hooks.slack.com/services/T11/B22/demo33?x=1",
		"https://hooks.slack.com/services/T11/B22/demo33\r\n",
	} {
		if _, err := ValidateSlackWebhookURL(bad); err == nil {
			t.Fatalf("expected invalid webhook url for %q", bad)
		}
	}
}

func TestSlackSenderConnectionMode(t *testing.T) {
	st, userA := openTestStore(t)
	ctx := context.Background()
	userB := createExtraNotifyUser(t, st, "slack-b@example.com")

	ch, err := st.CreateNotificationChannel(ctx, userA.ID, store.NotificationChannelInput{
		Kind:       store.NotifyKindSlack,
		Enabled:    true,
		ConfigJSON: `{"mode":"connection","channel_id":"C0123ABC"}`,
	})
	if err != nil {
		t.Fatal(err)
	}

	testToken := "demo-slack-bot-tok-999"
	var mu sync.Mutex
	var gotAuth string
	var gotReq struct {
		Channel string `json:"channel"`
		Text    string `json:"text"`
	}
	nextStatus := http.StatusOK
	nextBody := `{"ok":true}`

	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotReq)
		stCode := nextStatus
		body := nextBody
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(stCode)
		_, _ = w.Write([]byte(body))
	}))
	defer ts.Close()

	sender := NewSlackSender(st, SlackOptions{
		ConnectionToken: func(_ context.Context, uid, conn string) (string, string, error) {
			if uid == userA.ID && conn == connect.Slack {
				return testToken, "", nil
			}
			return "", "", connect.ErrNoGrant
		},
		HTTPClient: ts.Client(),
		APIBaseURL: ts.URL + "/api",
	})

	payload := Payload{
		Kind:  KindApproval,
		Title: "Scout needs approval",
		Body:  "Run deploy script",
		URL:   "https://castbot.example/approvals/a1",
	}
	if err := sender.Send(ctx, userA.ID, ch.ID, payload); err != nil {
		t.Fatalf("slack connection send failed: %v", err)
	}
	mu.Lock()
	if gotAuth != "Bearer "+testToken {
		t.Fatalf("unexpected auth header")
	}
	if gotReq.Channel != "C0123ABC" {
		t.Fatalf("channel = %q, want C0123ABC", gotReq.Channel)
	}
	if !strings.Contains(gotReq.Text, "Scout needs approval") || !strings.Contains(gotReq.Text, "https://castbot.example/approvals/a1") {
		t.Fatalf("unexpected slack text: %q", gotReq.Text)
	}
	mu.Unlock()

	// Cross-user target isolation.
	err = sender.Send(ctx, userB.ID, ch.ID, payload)
	var de *DeliveryError
	if !errors.As(err, &de) || !de.Permanent || de.Code != "channel_not_found" {
		t.Fatalf("expected permanent channel_not_found for cross-user send, got %v", err)
	}

	// Slack API permanent error (invalid_auth).
	mu.Lock()
	nextStatus = http.StatusOK
	nextBody = `{"ok":false,"error":"invalid_auth"}`
	mu.Unlock()
	err = sender.Send(ctx, userA.ID, ch.ID, payload)
	if !errors.As(err, &de) || !de.Permanent || de.Code != "slack_invalid_auth" {
		t.Fatalf("expected permanent slack_invalid_auth, got %v", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatal("error leaked slack token")
	}

	// Slack API transient error (ratelimited).
	mu.Lock()
	nextStatus = http.StatusOK
	nextBody = `{"ok":false,"error":"ratelimited"}`
	mu.Unlock()
	err = sender.Send(ctx, userA.ID, ch.ID, payload)
	if !errors.As(err, &de) || de.Permanent {
		t.Fatalf("expected transient error for ratelimited, got %v", err)
	}

	// HTTP 500 -> transient retry.
	mu.Lock()
	nextStatus = http.StatusInternalServerError
	nextBody = `internal error`
	mu.Unlock()
	err = sender.Send(ctx, userA.ID, ch.ID, payload)
	if !errors.As(err, &de) || de.Permanent || de.Code != "http_500" {
		t.Fatalf("expected transient http_500, got %v", err)
	}

	// HTTP 401 -> permanent.
	mu.Lock()
	nextStatus = http.StatusUnauthorized
	nextBody = `unauthorized`
	mu.Unlock()
	err = sender.Send(ctx, userA.ID, ch.ID, payload)
	if !errors.As(err, &de) || !de.Permanent || de.Code != "http_401" {
		t.Fatalf("expected permanent http_401, got %v", err)
	}
}

func TestSlackSenderWebhookModeAndRedaction(t *testing.T) {
	st, user := openTestStore(t)
	ctx := context.Background()

	var mu sync.Mutex
	var gotText string
	nextStatus := http.StatusOK
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		var body struct {
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotText = body.Text
		code := nextStatus
		mu.Unlock()
		w.WriteHeader(code)
		_, _ = w.Write([]byte("ok"))
	}))
	defer ts.Close()

	secretSegment := "hookdemo98765"
	hookURL := ts.URL + "/services/T11/B22/" + secretSegment
	ch, err := st.CreateNotificationChannel(ctx, user.ID, store.NotificationChannelInput{
		Kind:       store.NotifyKindSlack,
		Enabled:    true,
		ConfigJSON: `{"mode":"webhook"}`,
		Secret:     hookURL,
	})
	if err != nil {
		t.Fatal(err)
	}

	sender := NewSlackSender(st, SlackOptions{
		HTTPClient:           ts.Client(),
		AllowPrivateWebhooks: true,
	})
	payload := Payload{
		Kind:  KindRoutineFailed,
		Title: "Nightly backup failed",
		Body:  "Exit code 1",
		URL:   "https://castbot.example/agents/a1",
	}
	if err := sender.Send(ctx, user.ID, ch.ID, payload); err != nil {
		t.Fatalf("slack webhook send failed: %v", err)
	}
	mu.Lock()
	if !strings.Contains(gotText, "Nightly backup failed") {
		t.Fatalf("unexpected webhook text: %q", gotText)
	}
	mu.Unlock()

	// HTTP 404 -> permanent, no webhook URL leaked.
	mu.Lock()
	nextStatus = http.StatusNotFound
	mu.Unlock()
	err = sender.Send(ctx, user.ID, ch.ID, payload)
	var de *DeliveryError
	if !errors.As(err, &de) || !de.Permanent || de.Code != "http_404" {
		t.Fatalf("expected permanent http_404, got %v", err)
	}
	if strings.Contains(err.Error(), secretSegment) || strings.Contains(err.Error(), ts.URL) {
		t.Fatal("webhook error leaked secret URL")
	}

	// Network error (closed server) -> transient, no webhook URL leaked.
	ts.Close()
	err = sender.Send(ctx, user.ID, ch.ID, payload)
	if !errors.As(err, &de) || de.Permanent || de.Code != "network_error" {
		t.Fatalf("expected transient network_error, got %v", err)
	}
	if strings.Contains(err.Error(), secretSegment) || strings.Contains(err.Error(), ts.URL) {
		t.Fatal("network error leaked webhook URL")
	}
}

func TestTelegramSenderAndTokenRedaction(t *testing.T) {
	st, user := openTestStore(t)
	ctx := context.Background()

	chDefault, err := st.CreateNotificationChannel(ctx, user.ID, store.NotificationChannelInput{
		Kind:       store.NotifyKindTelegram,
		Enabled:    true,
		ConfigJSON: `{}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	chOverride, err := st.CreateNotificationChannel(ctx, user.ID, store.NotificationChannelInput{
		Kind:       store.NotifyKindTelegram,
		Enabled:    true,
		ConfigJSON: `{"chat_id":"-100987654"}`,
	})
	if err != nil {
		t.Fatal(err)
	}

	botToken := "123456:demobotsecretvalue999"
	var mu sync.Mutex
	var gotPath string
	var gotReq struct {
		ChatID                string `json:"chat_id"`
		Text                  string `json:"text"`
		DisableWebPagePreview bool   `json:"disable_web_page_preview"`
	}
	nextStatus := http.StatusOK
	nextBody := `{"ok":true,"result":{"message_id":42}}`

	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotReq)
		code := nextStatus
		body := nextBody
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	defer ts.Close()

	sender := NewTelegramSender(st, TelegramOptions{
		ConnectionToken: func(_ context.Context, uid, conn string) (string, string, error) {
			if uid == user.ID && conn == connect.Telegram {
				return botToken, "5551234", nil
			}
			return "", "", connect.ErrNoGrant
		},
		HTTPClient: ts.Client(),
		APIBaseURL: ts.URL,
	})

	payload := Payload{
		Kind:  KindSecretRequest,
		Title: "Scout requested a secret",
		Body:  "API_KEY",
		URL:   "https://castbot.example/secret-requests/s1",
	}
	// Default chat_id from TELEGRAM_CONNECTION.
	if err := sender.Send(ctx, user.ID, chDefault.ID, payload); err != nil {
		t.Fatalf("telegram default chat send failed: %v", err)
	}
	mu.Lock()
	if gotPath != "/bot"+botToken+"/sendMessage" {
		t.Fatalf("unexpected telegram path")
	}
	if gotReq.ChatID != "5551234" || !gotReq.DisableWebPagePreview {
		t.Fatalf("unexpected telegram request: chat=%q preview=%v", gotReq.ChatID, gotReq.DisableWebPagePreview)
	}
	mu.Unlock()

	// Override chat_id in config_json.
	if err := sender.Send(ctx, user.ID, chOverride.ID, payload); err != nil {
		t.Fatalf("telegram override chat send failed: %v", err)
	}
	mu.Lock()
	if gotReq.ChatID != "-100987654" {
		t.Fatalf("expected override chat_id -100987654, got %q", gotReq.ChatID)
	}
	mu.Unlock()

	// HTTP 403 -> permanent, token never leaked.
	mu.Lock()
	nextStatus = http.StatusForbidden
	nextBody = `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`
	mu.Unlock()
	err = sender.Send(ctx, user.ID, chDefault.ID, payload)
	var de *DeliveryError
	if !errors.As(err, &de) || !de.Permanent || de.Code != "http_403" {
		t.Fatalf("expected permanent http_403, got %v", err)
	}
	if strings.Contains(err.Error(), botToken) || (de.Err != nil && strings.Contains(de.Err.Error(), botToken)) {
		t.Fatal("telegram error leaked bot token")
	}

	// HTTP 429 -> transient retry.
	mu.Lock()
	nextStatus = http.StatusTooManyRequests
	nextBody = `{"ok":false,"error_code":429}`
	mu.Unlock()
	err = sender.Send(ctx, user.ID, chDefault.ID, payload)
	if !errors.As(err, &de) || de.Permanent || de.Code != "http_429" {
		t.Fatalf("expected transient http_429, got %v", err)
	}

	// Closed server -> network error must NOT leak bot token from *url.Error!
	ts.Close()
	err = sender.Send(ctx, user.ID, chDefault.ID, payload)
	if !errors.As(err, &de) || de.Permanent || de.Code != "network_error" {
		t.Fatalf("expected transient network_error, got %v", err)
	}
	if strings.Contains(err.Error(), botToken) || (de.Err != nil && strings.Contains(de.Err.Error(), botToken)) {
		t.Fatal("telegram network error leaked bot token")
	}
}

type mockSMTPServer struct {
	ln          net.Listener
	tlsCfg      *tls.Config
	implicitTLS bool
	offerTLS    bool
	authCode    string
	rcptCode    string

	mu       sync.Mutex
	mailFrom string
	rcptTo   []string
	authRaw  string
	data     string
	usedTLS  bool
}

func startMockSMTP(t *testing.T, implicitTLS, offerStartTLS bool) (*mockSMTPServer, *x509.CertPool) {
	t.Helper()
	cert, pool := makeLocalhostCert(t)
	tlsCfg := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m := &mockSMTPServer{
		ln:          ln,
		tlsCfg:      tlsCfg,
		implicitTLS: implicitTLS,
		offerTLS:    offerStartTLS,
		authCode:    "235 2.7.0 Authentication successful",
		rcptCode:    "250 2.1.5 Ok",
	}
	go m.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return m, pool
}

func (m *mockSMTPServer) hostPort() (string, int) {
	addr := m.ln.Addr().(*net.TCPAddr)
	return "127.0.0.1", addr.Port
}

func (m *mockSMTPServer) serve() {
	for {
		conn, err := m.ln.Accept()
		if err != nil {
			return
		}
		go m.handle(conn)
	}
}

func (m *mockSMTPServer) handle(conn net.Conn) {
	defer conn.Close()
	if m.implicitTLS {
		tc := tls.Server(conn, m.tlsCfg)
		if err := tc.Handshake(); err != nil {
			return
		}
		conn = tc
		m.mu.Lock()
		m.usedTLS = true
		m.mu.Unlock()
	}
	rw := bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
	writeLine := func(s string) {
		_, _ = rw.WriteString(s + "\r\n")
		_ = rw.Flush()
	}
	writeLine("220 localhost ESMTP mock")
	inTLS := m.implicitTLS
	for {
		line, err := rw.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
			writeLine("250-localhost")
			if m.offerTLS && !inTLS {
				writeLine("250-STARTTLS")
			}
			writeLine("250 AUTH PLAIN")
		case upper == "STARTTLS":
			writeLine("220 Ready to start TLS")
			tc := tls.Server(conn, m.tlsCfg)
			if err := tc.Handshake(); err != nil {
				return
			}
			conn = tc
			inTLS = true
			m.mu.Lock()
			m.usedTLS = true
			m.mu.Unlock()
			rw = bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
		case strings.HasPrefix(upper, "AUTH PLAIN"):
			parts := strings.Fields(line)
			if len(parts) >= 3 {
				if raw, derr := base64.StdEncoding.DecodeString(parts[2]); derr == nil {
					m.mu.Lock()
					m.authRaw = string(raw)
					code := m.authCode
					m.mu.Unlock()
					writeLine(code)
					continue
				}
			}
			m.mu.Lock()
			code := m.authCode
			m.mu.Unlock()
			writeLine(code)
		case strings.HasPrefix(upper, "MAIL FROM:"):
			m.mu.Lock()
			m.mailFrom = strings.Trim(strings.TrimSpace(line[len("MAIL FROM:"):]), "<>")
			m.mu.Unlock()
			writeLine("250 2.1.0 Ok")
		case strings.HasPrefix(upper, "RCPT TO:"):
			m.mu.Lock()
			code := m.rcptCode
			m.rcptTo = append(m.rcptTo, strings.Trim(strings.TrimSpace(line[len("RCPT TO:"):]), "<>"))
			m.mu.Unlock()
			writeLine(code)
		case upper == "DATA":
			writeLine("354 End data with <CR><LF>.<CR><LF>")
			var body strings.Builder
			for {
				dl, derr := rw.ReadString('\n')
				if derr != nil {
					return
				}
				if dl == ".\r\n" || dl == ".\n" {
					break
				}
				body.WriteString(dl)
			}
			m.mu.Lock()
			m.data = body.String()
			m.mu.Unlock()
			writeLine("250 2.0.0 Queued")
		case upper == "QUIT":
			writeLine("221 Bye")
			return
		default:
			writeLine("250 Ok")
		}
	}
}

func makeLocalhostCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(parsed)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}, pool
}

func TestEmailSenderSTARTTLSAndPlainAndSecurity(t *testing.T) {
	st, user := openTestStore(t)
	ctx := context.Background()

	// Even if config_json attempts to inject an arbitrary recipient, EmailSender ignores it.
	ch, err := st.CreateNotificationChannel(ctx, user.ID, store.NotificationChannelInput{
		Kind:       store.NotifyKindEmail,
		Enabled:    true,
		ConfigJSON: `{"to":"attacker@evil.example"}`,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. STARTTLS + AUTH PLAIN.
	srv, pool := startMockSMTP(t, false, true)
	host, port := srv.hostPort()
	smtpPass := "demo-smtp-secret-777"
	sender := NewEmailSender(st, EmailOptions{
		SMTP: SMTPConfig{
			Host:    host,
			Port:    port,
			User:    "alerts",
			Pass:    smtpPass,
			From:    "castbot@example.invalid",
			TLSMode: SMTPStartTLS,
		},
		TLSConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	})
	payload := Payload{
		Kind:  KindApproval,
		Title: "Scout needs approval",
		Body:  "Run database backup",
		URL:   "https://castbot.example/approvals/a2",
	}
	if err := sender.Send(ctx, user.ID, ch.ID, payload); err != nil {
		t.Fatalf("STARTTLS send failed: %v", err)
	}
	srv.mu.Lock()
	if !srv.usedTLS {
		t.Fatal("expected STARTTLS upgrade")
	}
	if srv.mailFrom != "castbot@example.invalid" {
		t.Fatalf("MAIL FROM = %q", srv.mailFrom)
	}
	if len(srv.rcptTo) != 1 || srv.rcptTo[0] != "owner@example.com" {
		t.Fatalf("RCPT TO = %v, want [owner@example.com]", srv.rcptTo)
	}
	if !strings.Contains(srv.authRaw, "\x00alerts\x00"+smtpPass) {
		t.Fatal("expected AUTH PLAIN credentials")
	}
	if !strings.Contains(srv.data, "Subject: castbot: Scout needs approval\r\n") ||
		!strings.Contains(srv.data, "Content-Type: text/plain; charset=utf-8\r\n") ||
		!strings.Contains(srv.data, "Run database backup") {
		t.Fatalf("unexpected email data: %q", srv.data)
	}
	srv.mu.Unlock()

	// 2. Implicit TLS (port 465 mode).
	impSrv, impPool := startMockSMTP(t, true, false)
	impHost, impPort := impSrv.hostPort()
	impSender := NewEmailSender(st, EmailOptions{
		SMTP: SMTPConfig{
			Host:    impHost,
			Port:    impPort,
			User:    "alerts",
			Pass:    smtpPass,
			From:    "castbot@example.invalid",
			TLSMode: SMTPImplicit,
		},
		TLSConfig: &tls.Config{RootCAs: impPool, MinVersion: tls.VersionTLS12},
	})
	if err := impSender.Send(ctx, user.ID, ch.ID, payload); err != nil {
		t.Fatalf("implicit TLS send failed: %v", err)
	}
	impSrv.mu.Lock()
	if !impSrv.usedTLS || len(impSrv.rcptTo) != 1 || impSrv.rcptTo[0] != "owner@example.com" {
		t.Fatalf("implicit TLS server did not receive expected message")
	}
	impSrv.mu.Unlock()

	// 3. Plain local relay (TLSMode == "none").
	plainSrv, _ := startMockSMTP(t, false, false)
	pHost, pPort := plainSrv.hostPort()
	plainSender := NewEmailSender(st, EmailOptions{
		SMTP: SMTPConfig{
			Host:    pHost,
			Port:    pPort,
			From:    "castbot@example.invalid",
			TLSMode: SMTPNoTLS,
		},
	})
	if err := plainSender.Send(ctx, user.ID, ch.ID, payload); err != nil {
		t.Fatalf("plain local relay send failed: %v", err)
	}

	// 4. CRLF header injection rejection.
	badPayload := payload
	badPayload.Title = "Legit\r\nBcc: attacker@evil.example"
	err = sender.Send(ctx, user.ID, ch.ID, badPayload)
	var de *DeliveryError
	if !errors.As(err, &de) || !de.Permanent || de.Code != "invalid_email_headers" {
		t.Fatalf("expected permanent invalid_email_headers for CRLF injection, got %v", err)
	}
	if _, err := buildEmailMessage("a@example.com\r\n", "b@example.com", "ok", "body", time.Now()); err == nil {
		t.Fatal("expected CRLF in From to be rejected")
	}
	if _, err := buildEmailMessage("a@example.com", "b@example.com\nBcc: c@example.com", "ok", "body", time.Now()); err == nil {
		t.Fatal("expected LF in To to be rejected")
	}

	// 5. SMTP 535 auth failure -> permanent, never leaks password.
	srv.mu.Lock()
	srv.authCode = "535 5.7.8 Authentication failed"
	srv.mu.Unlock()
	err = sender.Send(ctx, user.ID, ch.ID, payload)
	if !errors.As(err, &de) || !de.Permanent || de.Code != "smtp_535" {
		t.Fatalf("expected permanent smtp_535, got %v", err)
	}
	if strings.Contains(err.Error(), smtpPass) {
		t.Fatal("smtp error leaked password")
	}

	// 6. SMTP 451 temporary failure -> transient retry.
	srv.mu.Lock()
	srv.authCode = "235 2.7.0 Authentication successful"
	srv.rcptCode = "451 4.3.0 Temporary local problem"
	srv.mu.Unlock()
	err = sender.Send(ctx, user.ID, ch.ID, payload)
	if !errors.As(err, &de) || de.Permanent || de.Code != "smtp_451" {
		t.Fatalf("expected transient smtp_451, got %v", err)
	}
}
