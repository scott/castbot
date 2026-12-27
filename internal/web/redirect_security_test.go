package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSafeRelativePathAndBackRejectOpenRedirects(t *testing.T) {
	bad := []string{
		"",
		"https://evil.example/phish",
		"http://evil.example/phish",
		"//evil.example/phish",
		"/\\evil.example/phish",
		"/%5Cevil.example/phish",
		"/agents/1\r\nLocation: https://evil.example",
		"javascript:alert(1)",
		"agents/1",
	}
	for _, raw := range bad {
		if got := safeRelativePath(raw, "/fallback"); got != "/fallback" {
			t.Errorf("safeRelativePath(%q) = %q, want /fallback", raw, got)
		}
	}
	good := []string{
		"/agents/a1?panel=secrets",
		"/settings/secrets",
		"/groups/g1?tab=chat",
	}
	for _, raw := range good {
		if got := safeRelativePath(raw, "/fallback"); got != raw {
			t.Errorf("safeRelativePath(%q) = %q, want %q", raw, got, raw)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "https://app.example/sections/s1/fold", nil)
	req.Host = "app.example"
	req.Header.Set("Referer", `https://app.example/\evil.example`)
	if got := back(req); got != "/" {
		t.Fatalf("back(backslash referer) = %q, want /", got)
	}
	req2 := httptest.NewRequest(http.MethodPost, "https://app.example/sections/s1/fold", nil)
	req2.Host = "app.example"
	req2.Header.Set("Referer", "https://app.example/agents/a1?panel=files")
	if got := back(req2); got != "/agents/a1?panel=files" {
		t.Fatalf("back(same-origin referer) = %q", got)
	}
}
