package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"testing"
)

func gunzipBody(t *testing.T, raw string) string {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewBufferString(raw))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer gr.Close()
	out, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	return string(out)
}

func TestGzipStaticAndDynamicResponses(t *testing.T) {
	h := newHarness(t)

	// 1. Pre-compressed static CSS with Accept-Encoding: gzip and ETag 304.
	cssURL := staticHref("castbot.css")
	code, gzCSS, hdr := h.do(http.MethodGet, cssURL, "", "", map[string]string{
		"Accept-Encoding": "gzip, deflate",
	})
	if code != http.StatusOK {
		t.Fatalf("static gzip status = %d", code)
	}
	if hdr.Get("Content-Encoding") != "gzip" {
		t.Fatalf("static Content-Encoding = %q, want gzip", hdr.Get("Content-Encoding"))
	}
	if !strings.Contains(hdr.Get("Vary"), "Accept-Encoding") {
		t.Fatalf("static Vary = %q", hdr.Get("Vary"))
	}
	gzTag := hdr.Get("ETag")
	if !strings.HasSuffix(gzTag, `-gz"`) {
		t.Fatalf("static gzip ETag = %q", gzTag)
	}
	plainCSS := gunzipBody(t, gzCSS)
	if len(gzCSS) >= len(plainCSS) {
		t.Fatalf("gzipped CSS (%d) not smaller than plain (%d)", len(gzCSS), len(plainCSS))
	}
	if !strings.Contains(plainCSS, ".m-agent") {
		t.Fatalf("gunzipped CSS missing expected selector")
	}

	code304, body304, _ := h.do(http.MethodGet, cssURL, "", "", map[string]string{
		"Accept-Encoding": "gzip",
		"If-None-Match":   gzTag,
	})
	if code304 != http.StatusNotModified || body304 != "" {
		t.Fatalf("static gzip 304: code=%d len=%d", code304, len(body304))
	}

	// 2. Dynamic HTML page compresses with gzip and preserves content.
	code, gzHTML, hdr := h.do(http.MethodGet, "/login", "", "", map[string]string{
		"Accept-Encoding": "gzip",
	})
	if code != http.StatusOK {
		t.Fatalf("login gzip status = %d", code)
	}
	if hdr.Get("Content-Encoding") != "gzip" {
		t.Fatalf("login Content-Encoding = %q, want gzip", hdr.Get("Content-Encoding"))
	}
	if !strings.Contains(hdr.Get("Vary"), "Accept-Encoding") {
		t.Fatalf("login Vary = %q", hdr.Get("Vary"))
	}
	html := gunzipBody(t, gzHTML)
	if !strings.Contains(html, "Sign in") || !strings.Contains(html, staticHref("theme.js")) {
		t.Fatalf("gunzipped login page missing expected content")
	}

	// 3. Accept-Encoding: gzip;q=0 does not compress.
	code, plainHTML, hdr := h.do(http.MethodGet, "/login", "", "", map[string]string{
		"Accept-Encoding": "gzip;q=0",
	})
	if code != http.StatusOK || hdr.Get("Content-Encoding") != "" || !strings.Contains(plainHTML, "Sign in") {
		t.Fatalf("q=0 response: code=%d enc=%q", code, hdr.Get("Content-Encoding"))
	}

	// 4. PWA manifest and service worker support ETag 304.
	for _, p := range []string{"/manifest.webmanifest", "/sw.js"} {
		c, _, h1 := h.do(http.MethodGet, p, "", "", nil)
		if c != http.StatusOK || h1.Get("ETag") == "" {
			t.Fatalf("%s: code=%d etag=%q", p, c, h1.Get("ETag"))
		}
		c2, b2, _ := h.do(http.MethodGet, p, "", "", map[string]string{"If-None-Match": h1.Get("ETag")})
		if c2 != http.StatusNotModified || b2 != "" {
			t.Fatalf("%s 304: code=%d len=%d", p, c2, len(b2))
		}
	}

	// 5. SSE and binary/stream paths skip gzip middleware.
	for _, p := range []string{
		"/runs/run-1/events",
		"/agents/ag-1/desktop/live",
		"/agents/ag-1/files/f-1/download",
		"/agents/ag-1/files/archive",
		"/agents/ag-1/avatar",
		"/api/castlet/agents/ag-1/bundle",
		"/static/app.js",
	} {
		if !skipGzipPath(p) {
			t.Fatalf("skipGzipPath(%q) = false, want true", p)
		}
	}
}
