package castlet

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEgressRejectsDNSRebindingBrowserHeadersAndNonJSON(t *testing.T) {
	sup, hit := newEgress(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/egress"):
			_, _ = io.WriteString(w, `{"enabled":true,"providers":["github"]}`)
		default:
			_, _ = io.WriteString(w, `{"ok":true}`)
		}
	})

	// DNS rebinding Host headers must be rejected on every route.
	for _, host := range []string{"attacker.example", "attacker.example:8090", "localhost:8090", "127.0.0.1.evil.com:8090", ""} {
		req := localReq(http.MethodGet, "/status", "")
		req.Host = host
		rec := httptest.NewRecorder()
		sup.ServeEgress(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("host %q got %d, want 404", host, rec.Code)
		}
	}

	// Browser fetch and cross-origin headers must be rejected.
	for _, hdr := range []struct{ k, v string }{
		{"Origin", "https://evil.example"},
		{"Sec-Fetch-Site", "cross-site"},
		{"Sec-Fetch-Mode", "no-cors"},
		{"Sec-Fetch-Dest", "empty"},
		{"Referer", "https://evil.example/page"},
	} {
		req := localReq(http.MethodPost, "/agents", `{"name":"list_agents","arguments":{}}`)
		req.Header.Set(hdr.k, hdr.v)
		rec := httptest.NewRecorder()
		sup.ServeEgress(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("header %s=%q got %d, want 404", hdr.k, hdr.v, rec.Code)
		}
	}

	// JSON POST routes must reject CORS-safelisted content types and missing Content-Type.
	jsonRoutes := []struct {
		path string
		body string
	}{
		{"/http", `{"provider":"github","method":"GET","path":"/user"}`},
		{"/mcp", `{"server":"github","message":{"jsonrpc":"2.0","id":1,"method":"tools/list"}}`},
		{"/secret-request", `{"connection":"github","reason":"need repo"}`},
		{"/agents", `{"name":"list_agents","arguments":{}}`},
		{"/desktop-handback", `{}`},
		{"/desktop-call", `{"name":"desktop_snapshot","arguments":{}}`},
	}
	for _, route := range jsonRoutes {
		for _, ct := range []string{"", "text/plain", "text/plain; charset=utf-8", "application/x-www-form-urlencoded", "multipart/form-data"} {
			req := localReq(http.MethodPost, route.path, route.body)
			if ct == "" {
				req.Header.Del("Content-Type")
			} else {
				req.Header.Set("Content-Type", ct)
			}
			rec := httptest.NewRecorder()
			sup.ServeEgress(rec, req)
			if rec.Code != http.StatusUnsupportedMediaType {
				t.Fatalf("route %s content-type %q got %d, want 415", route.path, ct, rec.Code)
			}
		}
	}

	if hit.count("/agents") != 0 || hit.count("/egress/http") != 0 || hit.count("/egress/mcp") != 0 || hit.count("/egress/secret-request") != 0 {
		t.Fatalf("blocked requests reached control plane: %s", hit.blob())
	}
}
