package notify

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/hkdf"

	"github.com/scott/castbot/internal/store"
)

// decryptRFC8291 independently implements the User Agent (subscriber) side of
// RFC 8291 / RFC 8188 aes128gcm decryption to verify wire compliance.
func decryptRFC8291(t *testing.T, body []byte, uaPriv *ecdh.PrivateKey, authSecret []byte) []byte {
	t.Helper()
	if len(body) < webPushHeaderSize+17 {
		t.Fatalf("ciphertext too short: %d bytes", len(body))
	}
	salt := body[0:16]
	rs := binary.BigEndian.Uint32(body[16:20])
	if rs != 4096 {
		t.Fatalf("record size = %d, want 4096", rs)
	}
	idLen := int(body[20])
	if idLen != 65 {
		t.Fatalf("keyid len = %d, want 65", idLen)
	}
	asPubBytes := body[21 : 21+idLen]
	ciphertext := body[21+idLen:]

	asPub, err := ecdh.P256().NewPublicKey(asPubBytes)
	if err != nil {
		t.Fatalf("invalid sender public key: %v", err)
	}
	shared, err := uaPriv.ECDH(asPub)
	if err != nil {
		t.Fatalf("ecdh: %v", err)
	}

	uaPubBytes := uaPriv.PublicKey().Bytes()
	keyInfo := make([]byte, 0, len("WebPush: info\x00")+len(uaPubBytes)+len(asPubBytes))
	keyInfo = append(keyInfo, "WebPush: info\x00"...)
	keyInfo = append(keyInfo, uaPubBytes...)
	keyInfo = append(keyInfo, asPubBytes...)

	ikm := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, shared, authSecret, keyInfo), ikm); err != nil {
		t.Fatalf("hkdf ikm: %v", err)
	}
	prk := hkdf.Extract(sha256.New, ikm, salt)
	cek := make([]byte, 16)
	if _, err := io.ReadFull(hkdf.Expand(sha256.New, prk, []byte("Content-Encoding: aes128gcm\x00")), cek); err != nil {
		t.Fatalf("hkdf cek: %v", err)
	}
	nonce := make([]byte, 12)
	if _, err := io.ReadFull(hkdf.Expand(sha256.New, prk, []byte("Content-Encoding: nonce\x00")), nonce); err != nil {
		t.Fatalf("hkdf nonce: %v", err)
	}

	block, err := aes.NewCipher(cek)
	if err != nil {
		t.Fatalf("aes: %v", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatalf("gcm: %v", err)
	}
	padded, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		t.Fatalf("gcm open: %v", err)
	}
	// Strip trailing zero padding, then require final-record delimiter 0x02.
	end := len(padded)
	for end > 0 && padded[end-1] == 0x00 {
		end--
	}
	if end == 0 || padded[end-1] != 0x02 {
		t.Fatalf("missing 0x02 final record delimiter")
	}
	return padded[:end-1]
}

// verifyVAPIDHeader parses and cryptographically verifies an RFC 8292 Authorization header.
func verifyVAPIDHeader(t *testing.T, authHdr, wantPubB64, wantAud, wantSub string, now time.Time) {
	t.Helper()
	if !strings.HasPrefix(authHdr, "vapid ") {
		t.Fatalf("authorization header missing vapid scheme")
	}
	rest := strings.TrimPrefix(authHdr, "vapid ")
	parts := strings.Split(rest, ",")
	params := map[string]string{}
	for _, p := range parts {
		k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
		if !ok {
			t.Fatalf("malformed vapid param")
		}
		params[k] = v
	}
	jwtTok := params["t"]
	pubB64 := params["k"]
	if jwtTok == "" || pubB64 == "" {
		t.Fatalf("missing t or k in vapid header")
	}
	if pubB64 != wantPubB64 {
		t.Fatalf("vapid k mismatch")
	}
	pubBytes, err := base64.RawURLEncoding.DecodeString(pubB64)
	if err != nil || len(pubBytes) != 65 || pubBytes[0] != 0x04 {
		t.Fatalf("invalid uncompressed vapid public key (len=%d, err=%v)", len(pubBytes), err)
	}
	pubKey, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pubBytes)
	if err != nil {
		t.Fatalf("parse vapid public key: %v", err)
	}

	segs := strings.Split(jwtTok, ".")
	if len(segs) != 3 {
		t.Fatalf("jwt segments = %d, want 3", len(segs))
	}
	hdrRaw, err := base64.RawURLEncoding.DecodeString(segs[0])
	if err != nil {
		t.Fatalf("decode jwt header: %v", err)
	}
	var hdr struct {
		Typ string `json:"typ"`
		Alg string `json:"alg"`
	}
	if err := json.Unmarshal(hdrRaw, &hdr); err != nil {
		t.Fatalf("unmarshal jwt header: %v", err)
	}
	if hdr.Typ != "JWT" || hdr.Alg != "ES256" {
		t.Fatalf("jwt header = %+v, want typ=JWT alg=ES256", hdr)
	}

	claimsRaw, err := base64.RawURLEncoding.DecodeString(segs[1])
	if err != nil {
		t.Fatalf("decode jwt claims: %v", err)
	}
	var claims struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}
	if err := json.Unmarshal(claimsRaw, &claims); err != nil {
		t.Fatalf("unmarshal jwt claims: %v", err)
	}
	if claims.Aud != wantAud {
		t.Fatalf("aud = %q, want %q", claims.Aud, wantAud)
	}
	if claims.Sub != wantSub {
		t.Fatalf("sub = %q, want %q", claims.Sub, wantSub)
	}
	maxExp := now.UTC().Add(12 * time.Hour).Unix()
	if claims.Exp <= now.UTC().Unix() || claims.Exp > maxExp {
		t.Fatalf("exp = %d out of range (%d, %d]", claims.Exp, now.UTC().Unix(), maxExp)
	}

	sigBytes, err := base64.RawURLEncoding.DecodeString(segs[2])
	if err != nil || len(sigBytes) != 64 {
		t.Fatalf("invalid P1363 signature (len=%d, err=%v)", len(sigBytes), err)
	}
	r := new(big.Int).SetBytes(sigBytes[0:32])
	s := new(big.Int).SetBytes(sigBytes[32:64])
	digest := sha256.Sum256([]byte(segs[0] + "." + segs[1]))
	if !ecdsa.Verify(pubKey, digest[:], r, s) {
		t.Fatalf("ES256 signature verification failed")
	}
}

func makeSubscriberKeys(t *testing.T) (*ecdh.PrivateKey, []byte, string) {
	t.Helper()
	uaPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	authSecret := make([]byte, 16)
	if _, err := rand.Read(authSecret); err != nil {
		t.Fatal(err)
	}
	keysJSON, err := json.Marshal(pushSubscriptionKeys{
		P256DH: base64.RawURLEncoding.EncodeToString(uaPriv.PublicKey().Bytes()),
		Auth:   base64.RawURLEncoding.EncodeToString(authSecret),
	})
	if err != nil {
		t.Fatal(err)
	}
	return uaPriv, authSecret, string(keysJSON)
}

func TestRFC8291EncryptDecryptRoundTrip(t *testing.T) {
	uaPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	authSecret := make([]byte, 16)
	if _, err := rand.Read(authSecret); err != nil {
		t.Fatal(err)
	}

	want := []byte(`{"title":"Scout needs approval","body":"bash: ls","url":"/approvals/apr-1","tag":"approval:apr-1","kind":"approval","eventId":"apr-1"}`)
	encrypted, err := encryptWebPush(want, uaPriv.PublicKey().Bytes(), authSecret)
	if err != nil {
		t.Fatalf("encryptWebPush: %v", err)
	}
	if len(encrypted) > 4096 {
		t.Fatalf("encrypted length %d exceeds 4096", len(encrypted))
	}
	if strings.Contains(string(encrypted), "Scout needs approval") {
		t.Fatal("plaintext leaked into ciphertext")
	}

	got := decryptRFC8291(t, encrypted, uaPriv, authSecret)
	if string(got) != string(want) {
		t.Fatalf("decrypted = %q, want %q", string(got), string(want))
	}
}

func TestWebPushVAPIDPersistenceAndConcurrency(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := context.Background()

	s1 := NewWebPushSender(st, WebPushOptions{})
	const workers = 12
	pubs := make([]string, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			pubs[idx], errs[idx] = s1.PublicKey(ctx)
		}(i)
	}
	wg.Wait()

	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d PublicKey error: %v", i, errs[i])
		}
		if pubs[i] != pubs[0] {
			t.Fatalf("concurrent PublicKey mismatch across workers")
		}
	}
	rawPub, err := base64.RawURLEncoding.DecodeString(pubs[0])
	if err != nil || len(rawPub) != 65 || rawPub[0] != 0x04 {
		t.Fatalf("invalid uncompressed P-256 public key (len=%d, err=%v)", len(rawPub), err)
	}

	// Simulate restart with a fresh WebPushSender backed by the same SQLite store.
	s2 := NewWebPushSender(st, WebPushOptions{})
	pubAfterRestart, err := s2.PublicKey(ctx)
	if err != nil {
		t.Fatalf("PublicKey after restart: %v", err)
	}
	if pubAfterRestart != pubs[0] {
		t.Fatalf("VAPID key changed across restart")
	}
}

func TestWebPushSendEndToEndRFC8291AndRFC8292(t *testing.T) {
	st, user := openTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 13, 22, 0, 0, 0, time.UTC)

	uaPriv, authSecret, keysJSON := makeSubscriberKeys(t)

	var (
		mu          sync.Mutex
		gotAuth     string
		gotEncoding string
		gotTTL      string
		gotUrgency  string
		gotBody     []byte
	)
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		gotEncoding = r.Header.Get("Content-Encoding")
		gotTTL = r.Header.Get("TTL")
		gotUrgency = r.Header.Get("Urgency")
		gotBody = body
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	}))
	defer ts.Close()

	endpoint := ts.URL + "/push/sub-1"
	sub, err := st.UpsertPushSubscription(ctx, user.ID, store.PushSubscriptionInput{
		Endpoint: endpoint,
		KeysJSON: keysJSON,
		Label:    "Phone",
	})
	if err != nil {
		t.Fatal(err)
	}

	sender := NewWebPushSender(st, WebPushOptions{
		Subject:               "mailto:ops@castbot.example",
		PublicURL:             func() string { return "https://castbot.example" },
		Now:                   func() time.Time { return now },
		HTTPClient:            ts.Client(),
		AllowPrivateEndpoints: true,
	})
	pubB64, err := sender.PublicKey(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Approval notification: high urgency, 600s TTL, full PublicURL normalized to relative path.
	err = sender.Send(ctx, user.ID, sub.ID, Payload{
		Kind:    KindApproval,
		EventID: "apr-42",
		Title:   "Scout needs approval",
		Body:    "bash: git status",
		URL:     "https://castbot.example/approvals/apr-42?tab=1#card",
	})
	if err != nil {
		t.Fatalf("Send approval: %v", err)
	}

	mu.Lock()
	authHdr, enc, ttl, urg, body := gotAuth, gotEncoding, gotTTL, gotUrgency, gotBody
	mu.Unlock()

	if enc != "aes128gcm" {
		t.Fatalf("Content-Encoding = %q, want aes128gcm", enc)
	}
	if ttl != "600" || urg != "high" {
		t.Fatalf("approval headers TTL=%q Urgency=%q, want 600/high", ttl, urg)
	}
	verifyVAPIDHeader(t, authHdr, pubB64, ts.URL, "mailto:ops@castbot.example", now)

	plain := decryptRFC8291(t, body, uaPriv, authSecret)
	var msg webPushMessage
	if err := json.Unmarshal(plain, &msg); err != nil {
		t.Fatalf("unmarshal decrypted message: %v", err)
	}
	if msg.Title != "Scout needs approval" || msg.Body != "bash: git status" || msg.URL != "/approvals/apr-42?tab=1#card" || msg.Tag != "approval:apr-42" || msg.Kind != "approval" || msg.EventID != "apr-42" {
		t.Fatalf("unexpected decrypted message: %+v", msg)
	}

	// Routine notification: normal urgency, 86400s TTL.
	err = sender.Send(ctx, user.ID, sub.ID, Payload{
		Kind:    KindRoutineFailed,
		EventID: "rr-7",
		Title:   "Scout: Nightly failed",
		Body:    "Nightly: exited 1",
		URL:     "/agents/ag-1?thread=th-1",
	})
	if err != nil {
		t.Fatalf("Send routine: %v", err)
	}
	mu.Lock()
	ttl, urg = gotTTL, gotUrgency
	mu.Unlock()
	if ttl != "86400" || urg != "normal" {
		t.Fatalf("routine headers TTL=%q Urgency=%q, want 86400/normal", ttl, urg)
	}
}

func TestWebPushSSRFProtection(t *testing.T) {
	badEndpoints := []string{
		"",
		"http://fcm.googleapis.com/fcm/send/demo",
		"https://127.0.0.1/push",
		"https://127.0.0.1:8443/push",
		"https://10.0.0.1/push",
		"https://169.254.169.254/latest/meta-data/",
		"https://[::1]/push",
		"https://localhost/push",
		"https://sub.localhost/push",
		"https://user:pass@fcm.googleapis.com/push",
		"https://fcm.googleapis.com:8443/push",
		"https://fcm.googleapis.com/push\r\nX-Injected: 1",
		"https://fcm.googleapis.com/" + strings.Repeat("a", 2050),
	}
	for _, raw := range badEndpoints {
		if _, err := ValidatePushEndpoint(raw); err == nil {
			t.Fatalf("ValidatePushEndpoint unexpectedly accepted bad URL (len=%d)", len(raw))
		}
	}

	goodEndpoints := []string{
		"https://fcm.googleapis.com/fcm/send/demo-id",
		"https://updates.push.services.mozilla.com/wpush/v2/demo-id",
		"https://web.push.apple.com:443/demo-id",
	}
	for _, raw := range goodEndpoints {
		if _, err := ValidatePushEndpoint(raw); err != nil {
			t.Fatalf("ValidatePushEndpoint rejected valid URL: %v", err)
		}
	}

	// Ensure Send with production SSRF rules refuses a loopback endpoint and
	// does not leak the endpoint URL in the returned error.
	st, user := openTestStore(t)
	ctx := context.Background()
	_, _, keysJSON := makeSubscriberKeys(t)
	loopbackEndpoint := "https://127.0.0.1/secret-push-token-marker"
	sub, err := st.UpsertPushSubscription(ctx, user.ID, store.PushSubscriptionInput{
		Endpoint: loopbackEndpoint,
		KeysJSON: keysJSON,
	})
	if err != nil {
		t.Fatal(err)
	}
	sender := NewWebPushSender(st, WebPushOptions{})
	err = sender.Send(ctx, user.ID, sub.ID, Payload{
		Kind:    KindApproval,
		EventID: "apr-ssrf",
		Title:   "Approve",
		Body:    "check",
		URL:     "/approvals/apr-ssrf",
	})
	var de *DeliveryError
	if !errors.As(err, &de) || !de.Permanent {
		t.Fatalf("expected permanent DeliveryError for private endpoint, got %v", err)
	}
	if strings.Contains(err.Error(), "secret-push-token-marker") || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("endpoint leaked into error string: %q", err.Error())
	}
}

func TestWebPushStatusClassificationAndDispatcherDisable(t *testing.T) {
	st, user := openTestStore(t)
	ctx := context.Background()
	_, _, keysJSON := makeSubscriberKeys(t)

	var statusCode atomic.Int32
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(int(statusCode.Load()))
	}))
	defer ts.Close()

	sub, err := st.UpsertPushSubscription(ctx, user.ID, store.PushSubscriptionInput{
		Endpoint: ts.URL + "/push/status-test",
		KeysJSON: keysJSON,
	})
	if err != nil {
		t.Fatal(err)
	}
	sender := NewWebPushSender(st, WebPushOptions{
		HTTPClient:            ts.Client(),
		AllowPrivateEndpoints: true,
	})

	cases := []struct {
		status    int
		wantErr   bool
		permanent bool
		disable   bool
	}{
		{http.StatusOK, false, false, false},
		{http.StatusCreated, false, false, false},
		{http.StatusAccepted, false, false, false},
		{http.StatusNotFound, true, true, true},
		{http.StatusGone, true, true, true},
		{http.StatusBadRequest, true, true, false},
		{http.StatusUnauthorized, true, true, false},
		{http.StatusForbidden, true, true, false},
		{http.StatusRequestEntityTooLarge, true, true, false},
		{http.StatusTooManyRequests, true, false, false},
		{http.StatusInternalServerError, true, false, false},
		{http.StatusServiceUnavailable, true, false, false},
	}

	for _, tc := range cases {
		statusCode.Store(int32(tc.status))
		err := sender.Send(ctx, user.ID, sub.ID, Payload{
			Kind:    KindApproval,
			EventID: "apr-status",
			Title:   "Approve",
			Body:    "check",
			URL:     "/approvals/apr-status",
		})
		if !tc.wantErr {
			if err != nil {
				t.Fatalf("status %d: unexpected error %v", tc.status, err)
			}
			continue
		}
		var de *DeliveryError
		if !errors.As(err, &de) {
			t.Fatalf("status %d: expected DeliveryError, got %v", tc.status, err)
		}
		if de.Permanent != tc.permanent || de.Disable != tc.disable {
			t.Fatalf("status %d: got permanent=%v disable=%v, want permanent=%v disable=%v",
				tc.status, de.Permanent, de.Disable, tc.permanent, tc.disable)
		}
	}

	// End-to-end with Dispatcher: HTTP 410 disables subscription automatically.
	statusCode.Store(http.StatusGone)
	d := New(st, Options{
		PollInterval: 20 * time.Millisecond,
		BaseBackoff:  20 * time.Millisecond,
	})
	d.RegisterSender(ChannelWebPush, sender)
	d.Start(ctx)
	defer d.Stop()

	if err := d.Emit(ctx, Event{
		UserID:   user.ID,
		Kind:     KindApproval,
		EventID:  "apr-gone-e2e",
		Title:    "Approve",
		Body:     "run",
		DeepLink: "/approvals/apr-gone-e2e",
	}); err != nil {
		t.Fatal(err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		got, err := st.GetPushSubscription(ctx, user.ID, sub.ID)
		return err == nil && got.DisabledAt != ""
	})
}
