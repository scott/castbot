package web

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"net/http"
	"strings"
	"testing"
)

func makeTestPushSubscriptionPayload(t *testing.T, endpoint, label string) (string, string, string) {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		t.Fatal(err)
	}
	p256dh := base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes())
	authB64 := base64.RawURLEncoding.EncodeToString(auth)
	body, err := json.Marshal(map[string]any{
		"endpoint": endpoint,
		"keys": map[string]string{
			"p256dh": p256dh,
			"auth":   authB64,
		},
		"label": label,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body), p256dh, authB64
}

func TestPWAManifestServiceWorkerAndIcons(t *testing.T) {
	h := newHarness(t)

	// Manifest works without session and sets no cookie.
	code, body, hdr := h.do(http.MethodGet, "/manifest.webmanifest", "", "", map[string]string{
		"Cookie": "castbot_session=not-a-session",
	})
	if code != http.StatusOK {
		t.Fatalf("manifest status = %d", code)
	}
	if hdr.Get("Set-Cookie") != "" {
		t.Fatalf("manifest set a cookie: %q", hdr.Get("Set-Cookie"))
	}
	if hdr.Get("Content-Type") != "application/manifest+json" {
		t.Fatalf("manifest content-type = %q", hdr.Get("Content-Type"))
	}
	if hdr.Get("Cache-Control") != "public, max-age=3600" {
		t.Fatalf("manifest cache-control = %q", hdr.Get("Cache-Control"))
	}
	var manifest struct {
		Name            string `json:"name"`
		ShortName       string `json:"short_name"`
		StartURL        string `json:"start_url"`
		Scope           string `json:"scope"`
		Display         string `json:"display"`
		BackgroundColor string `json:"background_color"`
		ThemeColor      string `json:"theme_color"`
		Icons           []struct {
			Src   string `json:"src"`
			Sizes string `json:"sizes"`
			Type  string `json:"type"`
		} `json:"icons"`
	}
	if err := json.Unmarshal([]byte(body), &manifest); err != nil {
		t.Fatalf("manifest json: %v", err)
	}
	if manifest.Name != "castbot" || manifest.ShortName != "castbot" || manifest.StartURL != "/" || manifest.Scope != "/" || manifest.Display != "standalone" {
		t.Fatalf("unexpected manifest fields: %+v", manifest)
	}
	if manifest.BackgroundColor == "" || manifest.ThemeColor == "" {
		t.Fatalf("manifest missing palette colors: %+v", manifest)
	}
	seenIcons := map[string]bool{}
	for _, ic := range manifest.Icons {
		seenIcons[ic.Src] = true
	}
	for _, want := range []string{"/static/icon-192.png", "/static/icon-512.png", "/static/icon.svg"} {
		if !seenIcons[want] {
			t.Fatalf("manifest missing icon %s", want)
		}
	}

	// Service worker works without session and sets strict headers.
	code, swBody, hdr := h.do(http.MethodGet, "/sw.js", "", "", map[string]string{
		"Cookie": "castbot_session=not-a-session",
	})
	if code != http.StatusOK {
		t.Fatalf("sw.js status = %d", code)
	}
	if hdr.Get("Set-Cookie") != "" {
		t.Fatalf("sw.js set a cookie: %q", hdr.Get("Set-Cookie"))
	}
	if hdr.Get("Content-Type") != "application/javascript; charset=utf-8" {
		t.Fatalf("sw.js content-type = %q", hdr.Get("Content-Type"))
	}
	if hdr.Get("Cache-Control") != "no-cache" {
		t.Fatalf("sw.js cache-control = %q", hdr.Get("Cache-Control"))
	}
	if hdr.Get("Service-Worker-Allowed") != "/" {
		t.Fatalf("sw.js Service-Worker-Allowed = %q", hdr.Get("Service-Worker-Allowed"))
	}
	if !strings.Contains(swBody, `addEventListener("push"`) || !strings.Contains(swBody, `addEventListener("notificationclick"`) {
		t.Fatalf("sw.js missing push or notificationclick listener")
	}
	if strings.Contains(swBody, "actions:") {
		t.Fatalf("sw.js must be deep-link-only with no notification action buttons")
	}

	// Icons serve without session with exact Content-Types and valid dimensions.
	for _, tc := range []struct {
		path string
		size int
	}{
		{"/static/icon-192.png", 192},
		{"/static/icon-512.png", 512},
	} {
		code, raw, hdr := h.do(http.MethodGet, tc.path, "", "", nil)
		if code != http.StatusOK {
			t.Fatalf("%s status = %d", tc.path, code)
		}
		if hdr.Get("Set-Cookie") != "" {
			t.Fatalf("%s set a cookie", tc.path)
		}
		if hdr.Get("Content-Type") != "image/png" {
			t.Fatalf("%s content-type = %q", tc.path, hdr.Get("Content-Type"))
		}
		cfg, err := png.DecodeConfig(bytes.NewReader([]byte(raw)))
		if err != nil {
			t.Fatalf("%s invalid png: %v", tc.path, err)
		}
		if cfg.Width != tc.size || cfg.Height != tc.size {
			t.Fatalf("%s dimensions = %dx%d, want %dx%d", tc.path, cfg.Width, cfg.Height, tc.size, tc.size)
		}
	}

	code, svgBody, hdr := h.do(http.MethodGet, "/static/icon.svg", "", "", nil)
	if code != http.StatusOK || hdr.Get("Content-Type") != "image/svg+xml" || !strings.Contains(svgBody, "<svg") {
		t.Fatalf("icon.svg: code=%d ct=%q", code, hdr.Get("Content-Type"))
	}
	if hdr.Get("Set-Cookie") != "" {
		t.Fatalf("icon.svg set a cookie")
	}

	// CSP includes manifest-src 'self' and worker-src 'self', and HTML head includes PWA links.
	code, loginHTML, loginHdr := h.do(http.MethodGet, "/login", "", "", nil)
	if code != http.StatusOK {
		t.Fatalf("login status = %d", code)
	}
	cspHdr := loginHdr.Get("Content-Security-Policy")
	if !strings.Contains(cspHdr, "manifest-src 'self'") || !strings.Contains(cspHdr, "worker-src 'self'") {
		t.Fatalf("CSP missing PWA directives: %q", cspHdr)
	}
	for _, want := range []string{
		`<link rel="manifest" href="/manifest.webmanifest">`,
		`<meta name="theme-color" content="#0d1214">`,
		`href="` + staticHref("icon.svg") + `"`,
		`href="` + staticHref("icon-192.png") + `"`,
	} {
		if !strings.Contains(loginHTML, want) {
			t.Fatalf("head missing %s", want)
		}
	}

	// Authenticated app shell includes notify.js.
	_, secret := h.account("pwa-head@example.com", "Ada", "correct-horse-1")
	ip := "203.0.113.81:9"
	h.login("pwa-head@example.com", "correct-horse-1", secret, ip, false)
	code, appHTML, _ := h.do(http.MethodGet, "/?list=1", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("app status = %d", code)
	}
	if !strings.Contains(appHTML, `src="`+staticHref("notify.js")+`"`) {
		t.Fatalf("app shell missing notify.js")
	}
}

func TestPWAVAPIDKeyEndpoint(t *testing.T) {
	h := newHarness(t)

	// Unauthenticated requests are rejected (303 for browser, 401 for HX-Request).
	code, _, _ := h.do(http.MethodGet, "/settings/notifications/vapid-key", "", "", nil)
	if code != http.StatusSeeOther {
		t.Fatalf("unauthenticated vapid-key status = %d, want 303", code)
	}
	code, _, _ = h.do(http.MethodGet, "/settings/notifications/vapid-key", "", "", map[string]string{
		"HX-Request": "true",
	})
	if code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated HX vapid-key status = %d, want 401", code)
	}

	_, secret := h.account("vapid-user@example.com", "Ada", "correct-horse-1")
	ip := "203.0.113.82:9"
	h.login("vapid-user@example.com", "correct-horse-1", secret, ip, false)

	code, body, hdr := h.do(http.MethodGet, "/settings/notifications/vapid-key", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("authenticated vapid-key status = %d", code)
	}
	if hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("vapid-key cache-control = %q", hdr.Get("Cache-Control"))
	}
	var resp struct {
		PublicKey string `json:"publicKey"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("vapid-key json: %v", err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(resp.PublicKey)
	if err != nil || len(raw) != 65 || raw[0] != 0x04 {
		t.Fatalf("invalid vapid public key (len=%d, err=%v)", len(raw), err)
	}
	if _, err := ecdh.P256().NewPublicKey(raw); err != nil {
		t.Fatalf("vapid public key is not a valid P-256 point: %v", err)
	}

	// Second call returns the exact same persisted key.
	code, body2, _ := h.do(http.MethodGet, "/settings/notifications/vapid-key", "", ip, nil)
	if code != http.StatusOK || body2 != body {
		t.Fatalf("second vapid-key call mismatch (code=%d)", code)
	}
}

func TestPWAPushSubscribeValidationAndCSRF(t *testing.T) {
	h := newHarness(t)
	user, secret := h.account("push-sub@example.com", "Ada", "correct-horse-1")
	ip := "203.0.113.83:9"
	h.login("push-sub@example.com", "correct-horse-1", secret, ip, false)
	h.do(http.MethodGet, "/?list=1", "", ip, nil)

	endpoint := "https://fcm.googleapis.com/fcm/send/demo-device-token"
	payload, p256dh, authB64 := makeTestPushSubscriptionPayload(t, endpoint, "Laptop Firefox")

	// Missing CSRF token is rejected with 403.
	code, _, _ := h.do(http.MethodPost, "/settings/notifications/push/subscribe", payload, ip, map[string]string{
		"Content-Type": "application/json",
	})
	if code != http.StatusForbidden {
		t.Fatalf("subscribe without CSRF status = %d, want 403", code)
	}

	// Cross-origin request is rejected with 403.
	code, _, _ = h.do(http.MethodPost, "/settings/notifications/push/subscribe", payload, ip, map[string]string{
		"Content-Type": "application/json",
		"X-CSRF-Token": h.csrf,
		"Origin":       "https://evil.example",
	})
	if code != http.StatusForbidden {
		t.Fatalf("cross-origin subscribe status = %d, want 403", code)
	}

	// SSRF bad endpoints are rejected with 400.
	for _, bad := range []string{
		"http://fcm.googleapis.com/fcm/send/demo",
		"https://127.0.0.1/push",
		"https://10.0.0.1/push",
		"https://169.254.169.254/latest/meta-data/",
		"https://[::1]/push",
	} {
		badBody, _, _ := makeTestPushSubscriptionPayload(t, bad, "Bad")
		code, _, _ := h.do(http.MethodPost, "/settings/notifications/push/subscribe", badBody, ip, map[string]string{
			"Content-Type": "application/json",
			"X-CSRF-Token": h.csrf,
		})
		if code != http.StatusBadRequest {
			t.Fatalf("bad endpoint subscribe status = %d, want 400", code)
		}
	}

	// Invalid keys are rejected with 400.
	badKeysBody := `{"endpoint":"https://fcm.googleapis.com/fcm/send/demo","keys":{"p256dh":"not-a-key","auth":"short"},"label":"Bad"}`
	code, _, _ = h.do(http.MethodPost, "/settings/notifications/push/subscribe", badKeysBody, ip, map[string]string{
		"Content-Type": "application/json",
		"X-CSRF-Token": h.csrf,
	})
	if code != http.StatusBadRequest {
		t.Fatalf("bad keys subscribe status = %d, want 400", code)
	}

	// Valid subscribe succeeds and does not echo endpoint or keys.
	code, respBody, _ := h.do(http.MethodPost, "/settings/notifications/push/subscribe", payload, ip, map[string]string{
		"Content-Type": "application/json",
		"X-CSRF-Token": h.csrf,
	})
	if code != http.StatusOK {
		t.Fatalf("valid subscribe status = %d body=%q", code, respBody)
	}
	if strings.Contains(respBody, endpoint) || strings.Contains(respBody, p256dh) || strings.Contains(respBody, authB64) {
		t.Fatalf("subscribe response leaked secrets: %q", respBody)
	}
	var resp struct {
		ID    string `json:"id"`
		Label string `json:"label"`
	}
	if err := json.Unmarshal([]byte(respBody), &resp); err != nil {
		t.Fatalf("subscribe json: %v", err)
	}
	if resp.ID == "" || resp.Label != "Laptop Firefox" {
		t.Fatalf("unexpected subscribe response: %+v", resp)
	}

	subs, err := h.st.ListPushSubscriptions(context.Background(), user.ID)
	if err != nil || len(subs) != 1 || subs[0].ID != resp.ID {
		t.Fatalf("stored push subscriptions mismatch: %+v (%v)", subs, err)
	}
}

func TestPWAPushUnsubscribeAuthorization(t *testing.T) {
	hA := newHarness(t)
	userA, secretA := hA.account("push-user-a@example.com", "Alice", "correct-horse-1")
	_, secretB := hA.account("push-user-b@example.com", "Bob", "correct-horse-2")

	ipA := "203.0.113.84:9"
	hA.login("push-user-a@example.com", "correct-horse-1", secretA, ipA, false)
	hA.do(http.MethodGet, "/?list=1", "", ipA, nil)

	endpointA := "https://updates.push.services.mozilla.com/wpush/v2/demo-user-a"
	subPayloadA, _, _ := makeTestPushSubscriptionPayload(t, endpointA, "Alice Phone")
	code, bodyA, _ := hA.do(http.MethodPost, "/settings/notifications/push/subscribe", subPayloadA, ipA, map[string]string{
		"Content-Type": "application/json",
		"X-CSRF-Token": hA.csrf,
	})
	if code != http.StatusOK {
		t.Fatalf("user A subscribe failed: %d %q", code, bodyA)
	}
	var subA struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(bodyA), &subA); err != nil {
		t.Fatal(err)
	}

	// Separate cookie jar for User B sharing the same Server and Store.
	hB := &harness{t: t, srv: hA.srv, st: hA.st, jar: map[string]*http.Cookie{}}
	ipB := "203.0.113.85:9"
	hB.login("push-user-b@example.com", "correct-horse-2", secretB, ipB, false)
	hB.do(http.MethodGet, "/?list=1", "", ipB, nil)

	// User B cannot delete User A's subscription by ID -> must receive 404.
	byID, _ := json.Marshal(map[string]string{"id": subA.ID})
	code, _, _ = hB.do(http.MethodPost, "/settings/notifications/push/unsubscribe", string(byID), ipB, map[string]string{
		"Content-Type": "application/json",
		"X-CSRF-Token": hB.csrf,
	})
	if code != http.StatusNotFound {
		t.Fatalf("user B unsubscribe by A's id status = %d, want 404", code)
	}
	if _, err := hA.st.GetPushSubscription(context.Background(), userA.ID, subA.ID); err != nil {
		t.Fatalf("user A subscription was deleted by user B (by id): %v", err)
	}

	// User B cannot delete User A's subscription by endpoint either.
	byEndpoint, _ := json.Marshal(map[string]string{"endpoint": endpointA})
	code, _, _ = hB.do(http.MethodPost, "/settings/notifications/push/unsubscribe", string(byEndpoint), ipB, map[string]string{
		"Content-Type": "application/json",
		"X-CSRF-Token": hB.csrf,
	})
	if code != http.StatusOK {
		t.Fatalf("user B unsubscribe by endpoint status = %d, want 200", code)
	}
	if _, err := hA.st.GetPushSubscription(context.Background(), userA.ID, subA.ID); err != nil {
		t.Fatalf("user A subscription was deleted by user B (by endpoint): %v", err)
	}

	// User A can delete their own subscription by ID.
	code, respBody, _ := hA.do(http.MethodPost, "/settings/notifications/push/unsubscribe", string(byID), ipA, map[string]string{
		"Content-Type": "application/json",
		"X-CSRF-Token": hA.csrf,
	})
	if code != http.StatusOK || !strings.Contains(respBody, `"ok":true`) {
		t.Fatalf("user A unsubscribe by id: %d %q", code, respBody)
	}
	subs, err := hA.st.ListPushSubscriptions(context.Background(), userA.ID)
	if err != nil || len(subs) != 0 {
		t.Fatalf("user A subscription still present after delete by id: %+v (%v)", subs, err)
	}

	// User A re-subscribes and deletes by endpoint.
	code, _, _ = hA.do(http.MethodPost, "/settings/notifications/push/subscribe", subPayloadA, ipA, map[string]string{
		"Content-Type": "application/json",
		"X-CSRF-Token": hA.csrf,
	})
	if code != http.StatusOK {
		t.Fatalf("user A re-subscribe status = %d", code)
	}
	code, respBody, _ = hA.do(http.MethodPost, "/settings/notifications/push/unsubscribe", string(byEndpoint), ipA, map[string]string{
		"Content-Type": "application/json",
		"X-CSRF-Token": hA.csrf,
	})
	if code != http.StatusOK || !strings.Contains(respBody, `"ok":true`) {
		t.Fatalf("user A unsubscribe by endpoint: %d %q", code, respBody)
	}
	subs, err = hA.st.ListPushSubscriptions(context.Background(), userA.ID)
	if err != nil || len(subs) != 0 {
		t.Fatalf("user A subscription still present after delete by endpoint: %+v (%v)", subs, err)
	}
}
