package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestPasswordChangeHTMXRedirectsWithFreshCSRF(t *testing.T) {
	h := newHarness(t)
	ip := "203.0.113.103:9"
	const oldPass = "correct-horse-1"
	const newPass = "correct-horse-2"
	owner, secret := h.account("pw-htmx@example.com", "Alex PW", oldPass)
	h.login(owner.Email, oldPass, secret, ip, false)
	oldCSRF := h.csrf

	code, _, hdr := h.do(http.MethodPost, "/settings/password", h.form(url.Values{
		"current": {oldPass},
		"next":    {newPass},
		"again":   {newPass},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK {
		t.Fatalf("password change returned %d, want 200", code)
	}
	if got := hdr.Get("HX-Redirect"); got != "/settings?notice=password" {
		t.Fatalf("HX-Redirect = %q, want /settings?notice=password", got)
	}

	// Follow the redirect to refresh the page and CSRF token.
	code, body, _ := h.do(http.MethodGet, "/settings?notice=password", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, "Password changed.") {
		t.Fatalf("settings after redirect: %d", code)
	}
	if h.csrf == "" || h.csrf == oldCSRF {
		t.Fatalf("expected rotated CSRF token, old=%q new=%q", oldCSRF, h.csrf)
	}

	// Old CSRF must be rejected; new CSRF must succeed.
	code, _, _ = h.do(http.MethodPost, "/settings/account", url.Values{
		"csrf": {oldCSRF},
		"name": {"Stale"},
	}.Encode(), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusForbidden {
		t.Fatalf("stale CSRF returned %d, want 403", code)
	}
	code, _, _ = h.do(http.MethodPost, "/settings/account", h.form(url.Values{
		"name": {"Alex Updated"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK {
		t.Fatalf("post with rotated CSRF returned %d, want 200", code)
	}
}
