package notify

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/hkdf"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/store"
)

const (
	vapidSecretKey      = "vapid_private_key"
	defaultVAPIDSubject = "mailto:notifications@castbot.invalid"

	webPushRecordSize   = 4096
	webPushHeaderSize   = 16 + 4 + 1 + 65 // salt(16) + rs(4) + idlen(1) + keyid(65)
	webPushMaxPlaintext = 4096 - webPushHeaderSize - 1 - 16
	webPushMaxEndpoint  = 2048
	webPushTTLApproval  = "600"
	webPushTTLRoutine   = "86400"
	webPushTimeout      = 10 * time.Second
)

var (
	errPushEndpoint = errors.New("invalid push endpoint")
	errPushKeys     = errors.New("invalid push keys")
	errPushPrivate  = errors.New("push endpoint resolved to non-public address")
	errPushRedirect = errors.New("push endpoint redirect refused")
)

// WebPushOptions configures a WebPushSender.
type WebPushOptions struct {
	// Subject overrides the VAPID JWT "sub" claim. When empty, CASTBOT_VAPID_SUBJECT,
	// PublicURL (when https), or mailto:notifications@castbot.invalid is used.
	Subject string
	// PublicURL returns the instance's browser-facing base URL, used for normalizing
	// deep links and as a fallback VAPID subject.
	PublicURL func() string
	// Now overrides the clock for tests. Defaults to time.Now.
	Now func() time.Time
	// HTTPClient overrides the outbound HTTP client. Intended for unit tests only.
	HTTPClient *http.Client
	// AllowPrivateEndpoints relaxes endpoint host/IP checks for unit tests against
	// httptest.NewTLSServer. Never enable in production.
	AllowPrivateEndpoints bool
}

// WebPushSender delivers RFC 8291 encrypted, RFC 8292 VAPID-authenticated
// Web Push notifications using pure Go cryptography.
type WebPushSender struct {
	store                 *store.Store
	subject               string
	publicURL             func() string
	now                   func() time.Time
	client                *http.Client
	allowPrivateEndpoints bool

	vapidMu   sync.Mutex
	vapidPriv *ecdsa.PrivateKey
	vapidPub  string
}

type pushSubscriptionKeys struct {
	P256DH string `json:"p256dh"`
	Auth   string `json:"auth"`
}

type webPushMessage struct {
	Title   string `json:"title"`
	Body    string `json:"body"`
	URL     string `json:"url"`
	Tag     string `json:"tag"`
	Kind    string `json:"kind"`
	EventID string `json:"eventId"`
}

// NewWebPushSender builds a pure-Go Web Push sender backed by st.
func NewWebPushSender(st *store.Store, opt WebPushOptions) *WebPushSender {
	nowFn := opt.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	client := opt.HTTPClient
	if client == nil {
		client = newSafeWebPushClient()
	}
	return &WebPushSender{
		store:                 st,
		subject:               strings.TrimSpace(opt.Subject),
		publicURL:             opt.PublicURL,
		now:                   nowFn,
		client:                client,
		allowPrivateEndpoints: opt.AllowPrivateEndpoints,
	}
}

func newSafeWebPushClient() *http.Client {
	transport := &http.Transport{
		Proxy:               nil,
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: webPushTimeout,
		ForceAttemptHTTP2:   true,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		DialContext:         dialPublicWebPush,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   webPushTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errPushRedirect
		},
	}
}

func dialPublicWebPush(ctx context.Context, _, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, errPushEndpoint
	}
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" || net.ParseIP(host) != nil {
		return nil, errPushPrivate
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	var public []net.IP
	for _, a := range addrs {
		if a.IP != nil && connect.PublicIP(a.IP) {
			public = append(public, a.IP)
		}
	}
	if len(public) == 0 {
		return nil, errPushPrivate
	}
	if len(public) > 3 {
		public = public[:3]
	}
	d := &net.Dialer{Timeout: webPushTimeout}
	var lastErr error
	for _, ip := range public {
		conn, dialErr := d.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

// ValidatePushEndpoint validates a browser push subscription endpoint URL
// against SSRF rules: https only, valid non-IP hostname, no userinfo,
// no control characters, port empty or 443, and max length 2048.
func ValidatePushEndpoint(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > webPushMaxEndpoint || hasControlChar(raw) {
		return nil, errPushEndpoint
	}
	u, err := connect.CheckPublicURL(raw)
	if err != nil {
		return nil, errPushEndpoint
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return nil, errPushEndpoint
	}
	return u, nil
}

func validatePushEndpointAllowPrivate(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > webPushMaxEndpoint || hasControlChar(raw) {
		return nil, errPushEndpoint
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil || u.Hostname() == "" {
		return nil, errPushEndpoint
	}
	return u, nil
}

func hasControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// ValidatePushKeys validates and canonicalizes browser push subscription keys.
// p256dh must be a valid 65-byte uncompressed P-256 public key and auth must be
// a 16-byte authentication secret (both base64url encoded).
func ValidatePushKeys(p256dh, auth string) (string, string, error) {
	pubBytes, err := decodeBase64URL(p256dh)
	if err != nil || len(pubBytes) != 65 {
		return "", "", errPushKeys
	}
	if _, err := ecdh.P256().NewPublicKey(pubBytes); err != nil {
		return "", "", errPushKeys
	}
	authBytes, err := decodeBase64URL(auth)
	if err != nil || len(authBytes) != 16 {
		return "", "", errPushKeys
	}
	return base64.RawURLEncoding.EncodeToString(pubBytes), base64.RawURLEncoding.EncodeToString(authBytes), nil
}

func decodeBase64URL(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" || hasControlChar(s) {
		return nil, errPushKeys
	}
	s = strings.TrimRight(s, "=")
	return base64.RawURLEncoding.DecodeString(s)
}

// PublicKey returns the instance's uncompressed 65-byte base64url VAPID public
// key, lazily generating and persisting the P-256 keypair in SQLite on first call.
func (w *WebPushSender) PublicKey(ctx context.Context) (string, error) {
	_, pub, err := w.ensureVAPID(ctx)
	if err != nil {
		return "", err
	}
	return pub, nil
}

func (w *WebPushSender) ensureVAPID(ctx context.Context) (*ecdsa.PrivateKey, string, error) {
	if w == nil || w.store == nil {
		return nil, "", errors.New("webpush store unavailable")
	}
	w.vapidMu.Lock()
	defer w.vapidMu.Unlock()
	if w.vapidPriv != nil && w.vapidPub != "" {
		return w.vapidPriv, w.vapidPub, nil
	}

	raw, err := w.store.GetInstanceSecret(ctx, vapidSecretKey)
	if err == nil {
		priv, pub, perr := parseVAPIDPrivateKey(raw)
		if perr != nil {
			return nil, "", perr
		}
		w.vapidPriv = priv
		w.vapidPub = pub
		return priv, pub, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, "", err
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, "", err
	}
	privBytes, err := priv.Bytes()
	if err != nil {
		return nil, "", err
	}
	pubBytes, err := priv.PublicKey.Bytes()
	if err != nil {
		return nil, "", err
	}
	encodedPriv := base64.RawURLEncoding.EncodeToString(privBytes)
	if err := w.store.SetInstanceSecret(ctx, vapidSecretKey, encodedPriv); err != nil {
		return nil, "", err
	}
	pub := base64.RawURLEncoding.EncodeToString(pubBytes)
	w.vapidPriv = priv
	w.vapidPub = pub
	return priv, pub, nil
}

func parseVAPIDPrivateKey(encoded string) (*ecdsa.PrivateKey, string, error) {
	raw, err := decodeBase64URL(encoded)
	if err != nil || len(raw) != 32 {
		return nil, "", errors.New("invalid stored vapid key")
	}
	priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
	if err != nil {
		return nil, "", errors.New("invalid stored vapid key")
	}
	pubBytes, err := priv.PublicKey.Bytes()
	if err != nil || len(pubBytes) != 65 {
		return nil, "", errors.New("invalid vapid public key")
	}
	return priv, base64.RawURLEncoding.EncodeToString(pubBytes), nil
}

// Send encrypts and pushes one notification payload to the user's push subscription.
func (w *WebPushSender) Send(ctx context.Context, userID, targetID string, payload Payload) error {
	if w == nil || w.store == nil {
		return &DeliveryError{Code: "webpush_unconfigured", Permanent: true}
	}
	sec, err := w.store.GetPushSubscriptionSecrets(ctx, userID, targetID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return &DeliveryError{Code: "subscription_not_found", Permanent: true}
		}
		return &DeliveryError{Code: "subscription_load_failed", Permanent: false}
	}

	var endpointURL *url.URL
	if w.allowPrivateEndpoints {
		endpointURL, err = validatePushEndpointAllowPrivate(sec.Endpoint)
	} else {
		endpointURL, err = ValidatePushEndpoint(sec.Endpoint)
	}
	if err != nil {
		return &DeliveryError{Code: "invalid_endpoint", Permanent: true, Disable: true}
	}

	var keys pushSubscriptionKeys
	if err := json.Unmarshal([]byte(sec.KeysJSON), &keys); err != nil {
		return &DeliveryError{Code: "invalid_keys", Permanent: true, Disable: true}
	}
	uaPubBytes, err := decodeBase64URL(keys.P256DH)
	if err != nil || len(uaPubBytes) != 65 {
		return &DeliveryError{Code: "invalid_keys", Permanent: true, Disable: true}
	}
	authBytes, err := decodeBase64URL(keys.Auth)
	if err != nil || len(authBytes) != 16 {
		return &DeliveryError{Code: "invalid_keys", Permanent: true, Disable: true}
	}

	priv, pubB64, err := w.ensureVAPID(ctx)
	if err != nil {
		return &DeliveryError{Code: "vapid_unavailable", Permanent: false}
	}

	msgBytes, err := w.marshalMessage(payload)
	if err != nil {
		return &DeliveryError{Code: "invalid_payload", Permanent: true}
	}

	encrypted, err := encryptWebPush(msgBytes, uaPubBytes, authBytes)
	if err != nil {
		return &DeliveryError{Code: "encrypt_failed", Permanent: true, Disable: true}
	}

	aud := vapidAudience(endpointURL)
	sub := w.vapidSubject()
	exp := w.now().UTC().Add(12 * time.Hour)
	authHeader, err := signVAPID(priv, pubB64, aud, sub, exp)
	if err != nil {
		return &DeliveryError{Code: "vapid_sign_failed", Permanent: false}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL.String(), bytes.NewReader(encrypted))
	if err != nil {
		return &DeliveryError{Code: "invalid_endpoint", Permanent: true}
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Authorization", authHeader)
	if IsActionableKind(payload.Kind) {
		req.Header.Set("TTL", webPushTTLApproval)
		req.Header.Set("Urgency", "high")
	} else {
		req.Header.Set("TTL", webPushTTLRoutine)
		req.Header.Set("Urgency", "normal")
	}

	resp, err := w.client.Do(req)
	if err != nil {
		// Never expose err directly because *url.Error embeds the push endpoint URL.
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return &DeliveryError{Code: "timeout", Permanent: false}
		case errors.Is(err, context.Canceled):
			return &DeliveryError{Code: "cancelled", Permanent: false}
		case errors.Is(err, errPushPrivate):
			return &DeliveryError{Code: "private_endpoint", Permanent: true}
		case errors.Is(err, errPushRedirect):
			return &DeliveryError{Code: "redirect_refused", Permanent: true}
		default:
			return &DeliveryError{Code: "network_error", Permanent: false}
		}
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated, http.StatusAccepted:
		return nil
	case http.StatusNotFound, http.StatusGone:
		return &DeliveryError{Code: "gone", Permanent: true, Disable: true}
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusRequestEntityTooLarge:
		return &DeliveryError{Code: fmt.Sprintf("http_%d", resp.StatusCode), Permanent: true}
	case http.StatusTooManyRequests:
		return &DeliveryError{Code: "http_429", Permanent: false}
	default:
		if resp.StatusCode >= 500 {
			return &DeliveryError{Code: fmt.Sprintf("http_%d", resp.StatusCode), Permanent: false}
		}
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			return &DeliveryError{Code: fmt.Sprintf("http_%d", resp.StatusCode), Permanent: true}
		}
		return &DeliveryError{Code: fmt.Sprintf("http_%d", resp.StatusCode), Permanent: false}
	}
}

func (w *WebPushSender) vapidSubject() string {
	candidates := []string{
		w.subject,
		strings.TrimSpace(os.Getenv("CASTBOT_VAPID_SUBJECT")),
	}
	if w.publicURL != nil {
		candidates = append(candidates, strings.TrimSpace(w.publicURL()))
	}
	for _, c := range candidates {
		if validVAPIDSubject(c) {
			return c
		}
	}
	return defaultVAPIDSubject
}

func validVAPIDSubject(s string) bool {
	if s == "" || len(s) > 256 || hasControlChar(s) || strings.ContainsAny(s, " \t") {
		return false
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "mailto:") {
		addr := s[len("mailto:"):]
		return strings.Contains(addr, "@") && len(addr) >= 3
	}
	if strings.HasPrefix(lower, "https://") {
		u, err := url.Parse(s)
		return err == nil && u != nil && u.Hostname() != "" && u.User == nil
	}
	return false
}

func vapidAudience(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port != "" && !(scheme == "https" && port == "443") {
		return scheme + "://" + net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		return scheme + "://[" + host + "]"
	}
	return scheme + "://" + host
}

func (w *WebPushSender) marshalMessage(p Payload) ([]byte, error) {
	title := strings.TrimSpace(p.Title)
	if title == "" {
		title = "castbot"
	}
	tag := strings.TrimSpace(string(p.Kind))
	if p.EventID != "" {
		if tag != "" {
			tag += ":" + p.EventID
		} else {
			tag = p.EventID
		}
	}
	if tag == "" {
		tag = "castbot"
	}
	msg := webPushMessage{
		Title:   title,
		Body:    strings.TrimSpace(p.Body),
		URL:     w.relativeDeepLink(p.URL),
		Tag:     tag,
		Kind:    string(p.Kind),
		EventID: p.EventID,
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	if len(raw) <= webPushMaxPlaintext {
		return raw, nil
	}
	// Trim body so the encrypted aes128gcm payload stays within the 4096-byte RFC 8291 limit.
	excess := len(raw) - webPushMaxPlaintext + 32
	if len(msg.Body) > excess {
		msg.Body = strings.TrimSpace(msg.Body[:len(msg.Body)-excess])
	} else {
		msg.Body = ""
	}
	raw, err = json.Marshal(msg)
	if err != nil || len(raw) > webPushMaxPlaintext {
		return nil, errors.New("payload too large")
	}
	return raw, nil
}

func (w *WebPushSender) relativeDeepLink(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || hasControlChar(raw) {
		return "/"
	}
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") && !strings.Contains(raw, "\\") {
		return raw
	}
	if w.publicURL != nil {
		baseStr := strings.TrimSpace(w.publicURL())
		if baseStr != "" {
			baseU, berr := url.Parse(baseStr)
			linkU, lerr := url.Parse(raw)
			if berr == nil && lerr == nil && baseU != nil && linkU != nil &&
				strings.EqualFold(baseU.Scheme, linkU.Scheme) &&
				strings.EqualFold(baseU.Host, linkU.Host) {
				rel := linkU.EscapedPath()
				if rel == "" {
					rel = "/"
				}
				if linkU.RawQuery != "" {
					rel += "?" + linkU.RawQuery
				}
				if linkU.Fragment != "" {
					rel += "#" + linkU.Fragment
				}
				if strings.HasPrefix(rel, "/") && !strings.HasPrefix(rel, "//") && !strings.Contains(rel, "\\") {
					return rel
				}
			}
		}
	}
	return "/"
}

// encryptWebPush encrypts plaintext using RFC 8291 / RFC 8188 aes128gcm content coding.
func encryptWebPush(plaintext, uaPubBytes, authSecret []byte) ([]byte, error) {
	asPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return encryptWebPushWith(plaintext, uaPubBytes, authSecret, asPriv, salt)
}

func encryptWebPushWith(plaintext, uaPubBytes, authSecret []byte, asPriv *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(plaintext) > webPushMaxPlaintext {
		return nil, errors.New("plaintext exceeds single aes128gcm record limit")
	}
	if len(authSecret) != 16 || len(salt) != 16 || asPriv == nil {
		return nil, errPushKeys
	}
	uaPub, err := ecdh.P256().NewPublicKey(uaPubBytes)
	if err != nil {
		return nil, errPushKeys
	}
	sharedSecret, err := asPriv.ECDH(uaPub)
	if err != nil {
		return nil, err
	}
	asPubBytes := asPriv.PublicKey().Bytes()

	// RFC 8291 Section 3.3:
	// PRK_key = HMAC-SHA-256(auth_secret, ecdh_secret)
	// key_info = "WebPush: info" || 0x00 || ua_public || as_public
	// IKM = HKDF-Expand(PRK_key, key_info, 32)
	keyInfo := make([]byte, 0, len("WebPush: info\x00")+len(uaPubBytes)+len(asPubBytes))
	keyInfo = append(keyInfo, "WebPush: info\x00"...)
	keyInfo = append(keyInfo, uaPubBytes...)
	keyInfo = append(keyInfo, asPubBytes...)

	ikm := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, sharedSecret, authSecret, keyInfo), ikm); err != nil {
		return nil, err
	}

	// RFC 8291 Section 3.4 / RFC 8188 Section 2.2-2.3:
	// PRK = HMAC-SHA-256(salt, IKM)
	// CEK = HKDF-Expand(PRK, "Content-Encoding: aes128gcm\x00", 16)
	// NONCE = HKDF-Expand(PRK, "Content-Encoding: nonce\x00", 12)
	prk := hkdf.Extract(sha256.New, ikm, salt)
	cek := make([]byte, 16)
	if _, err := io.ReadFull(hkdf.Expand(sha256.New, prk, []byte("Content-Encoding: aes128gcm\x00")), cek); err != nil {
		return nil, err
	}
	nonce := make([]byte, 12)
	if _, err := io.ReadFull(hkdf.Expand(sha256.New, prk, []byte("Content-Encoding: nonce\x00")), nonce); err != nil {
		return nil, err
	}

	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	// Single final record: plaintext || 0x02 delimiter.
	record := make([]byte, len(plaintext)+1)
	copy(record, plaintext)
	record[len(plaintext)] = 0x02

	ciphertext := gcm.Seal(nil, nonce, record, nil)

	// RFC 8188 header: salt(16) || rs(4) || idlen(1) || keyid(65).
	out := make([]byte, 0, webPushHeaderSize+len(ciphertext))
	out = append(out, salt...)
	var rs [4]byte
	binary.BigEndian.PutUint32(rs[:], webPushRecordSize)
	out = append(out, rs[:]...)
	out = append(out, byte(len(asPubBytes)))
	out = append(out, asPubBytes...)
	out = append(out, ciphertext...)
	return out, nil
}

// signVAPID builds an RFC 8292 Authorization header using ES256 with IEEE P1363 signature.
func signVAPID(priv *ecdsa.PrivateKey, pubB64, aud, sub string, exp time.Time) (string, error) {
	headerJSON, err := json.Marshal(struct {
		Typ string `json:"typ"`
		Alg string `json:"alg"`
	}{
		Typ: "JWT",
		Alg: "ES256",
	})
	if err != nil {
		return "", err
	}
	claimsJSON, err := json.Marshal(struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}{
		Aud: aud,
		Exp: exp.Unix(),
		Sub: sub,
	})
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(headerJSON) + "." + base64.RawURLEncoding.EncodeToString(claimsJSON)
	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[0:32])
	s.FillBytes(sig[32:64])

	token := signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
	return "vapid t=" + token + ", k=" + pubB64, nil
}
