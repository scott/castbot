package web

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRequestLogFieldsOmitSecrets(t *testing.T) {
	h := newHarness(t)
	var buf bytes.Buffer
	h.srv.SetLogger(slog.New(slog.NewTextHandler(&buf, nil)))

	req := httptest.NewRequest(http.MethodGet, "/login?token=sekrit-query-value&next=/private", nil)
	req.AddCookie(&http.Cookie{Name: "castbot_session", Value: "sekrit-cookie-value"})
	req.Header.Set("Authorization", "Bearer sekrit-header-token")
	rec := httptest.NewRecorder()
	h.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login %d", rec.Code)
	}
	line := buf.String()
	assertRequestLine(t, line, "GET", "/login", 200)
	assertNoSecrets(t, line)

	buf.Reset()
	staticReq := httptest.NewRequest(http.MethodGet, "/static/app.js?v=sekrit-static-query", nil)
	staticReq.AddCookie(&http.Cookie{Name: "castbot_session", Value: "sekrit-cookie-value"})
	h.srv.Handler().ServeHTTP(httptest.NewRecorder(), staticReq)
	if buf.Len() != 0 {
		t.Fatalf("static was logged: %s", buf.String())
	}
}

func TestRequestLogHidesInviteToken(t *testing.T) {
	h := newHarness(t)
	var buf bytes.Buffer
	h.srv.SetLogger(slog.New(slog.NewTextHandler(&buf, nil)))
	const token = "cbi_sekrit-invite-token"
	req := httptest.NewRequest(http.MethodGet, "/invite/"+token, nil)
	h.srv.Handler().ServeHTTP(httptest.NewRecorder(), req)
	line := buf.String()
	assertRequestLine(t, line, "GET", "/invite/redacted", 404)
	if strings.Contains(line, token) || strings.Contains(line, "sekrit") || strings.Contains(line, "cbi_") {
		t.Fatalf("invite token was logged: %s", line)
	}
}

func TestRequestLogStatusAndBody(t *testing.T) {
	var buf bytes.Buffer
	s := &Server{}
	s.SetLogger(slog.New(slog.NewTextHandler(&buf, nil)))
	h := s.logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "body-secret nope", http.StatusNotFound)
	}))
	req := httptest.NewRequest(http.MethodPost, "/missing?x=sekrit-query-value", strings.NewReader("posted-body-secret"))
	req.Header.Set("Cookie", "castbot_session=sekrit-cookie-value")
	h.ServeHTTP(httptest.NewRecorder(), req)
	line := buf.String()
	assertRequestLine(t, line, "POST", "/missing", 404)
	assertNoSecrets(t, line)
	if strings.Contains(line, "body-secret") || strings.Contains(line, "posted-body") || strings.Contains(line, "nope") {
		t.Fatalf("log included a body: %s", line)
	}
}

func TestRequestLogSSEAtClose(t *testing.T) {
	var buf bytes.Buffer
	s := &Server{}
	s.SetLogger(slog.New(slog.NewTextHandler(&buf, nil)))
	h := s.logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		_, _ = io.WriteString(w, ": ka\n\n")
		time.Sleep(30 * time.Millisecond)
		_, _ = io.WriteString(w, ": ka\n\n")
	}))
	req := httptest.NewRequest(http.MethodGet, "/runs/abc/events?token=sekrit-query-value", nil)
	req.AddCookie(&http.Cookie{Name: "castbot_session", Value: "sekrit-cookie-value"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Body.String() != ": ka\n\n: ka\n\n" {
		t.Fatalf("body %q", rec.Body.String())
	}
	line := buf.String()
	assertRequestLine(t, line, "GET", "/runs/abc/events", 200)
	assertNoSecrets(t, line)
	if strings.Contains(line, ": ka") || strings.Contains(line, "ka") {
		t.Fatalf("keepalive was logged: %s", line)
	}
	if d := durationMS(line); d < 20 {
		t.Fatalf("duration_ms %d in %s", d, line)
	}
}

func assertRequestLine(t *testing.T, line, method, path string, status int) {
	t.Helper()
	if strings.Count(line, "msg=request") != 1 {
		t.Fatalf("want one request line, got %q", line)
	}
	for _, part := range []string{
		"method=" + method,
		"path=" + path,
		"status=" + itoa(status),
		"duration_ms=",
	} {
		if !strings.Contains(line, part) {
			t.Fatalf("missing %s in %s", part, line)
		}
	}
}

func assertNoSecrets(t *testing.T, line string) {
	t.Helper()
	for _, secret := range []string{
		"sekrit-query-value",
		"sekrit-cookie-value",
		"sekrit-header-token",
		"sekrit-static-query",
		"castbot_session",
		"Bearer",
		"?",
		"token=",
		"Cookie",
	} {
		if strings.Contains(line, secret) {
			t.Fatalf("log leaked %q in %s", secret, line)
		}
	}
}

func durationMS(line string) int {
	const marker = "duration_ms="
	i := strings.Index(line, marker)
	if i < 0 {
		return -1
	}
	n := 0
	for _, c := range line[i+len(marker):] {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func TestRequestLogRedactsCapabilityPaths(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"/invite/secret-tok", "/invite/redacted"},
		{"/hooks/r/secret-hook", "/hooks/redacted"},
		{"/hooks/email/secret-hook", "/hooks/redacted"},
		{"/p/secret-page-tok", "/p/redacted"},
		{"/p/secret-page-tok/share", "/p/redacted"},
		{"/pages/secret-page-tok", "/pages/redacted"},
		{"/pages/secret-page-tok/action/run", "/pages/redacted"},
		{"/pages", "/pages"},
		{"/agents/ag_1", "/agents/ag_1"},
	}
	for _, tc := range cases {
		if got := requestLogPath(tc.in); got != tc.want {
			t.Errorf("requestLogPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRequestLogJSONTraceAndErrorLevels(t *testing.T) {
	var buf bytes.Buffer
	s := &Server{}
	s.SetLogger(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.LevelKey {
				if l, ok := a.Value.Any().(slog.Level); ok && l >= LevelFatal {
					return slog.String(slog.LevelKey, "FATAL")
				}
			}
			return a
		},
	})))

	const incomingTrace = "0123456789abcdef0123456789abcdef"
	var seenTrace, seenSpan string
	h := s.logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenTrace, seenSpan = TraceFromContext(r.Context())
		switch r.URL.Path {
		case "/boom":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("err"))
		case "/panic":
			panic("synthetic panic")
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))

	// 4xx logs WARN with propagated traceparent.
	req400 := httptest.NewRequest(http.MethodGet, "/bad", nil)
	req400.Header.Set("traceparent", "00-"+incomingTrace+"-1111111111111111-01")
	h.ServeHTTP(httptest.NewRecorder(), req400)
	if seenTrace != incomingTrace || len(seenSpan) != 16 {
		t.Fatalf("context trace = (%q, %q)", seenTrace, seenSpan)
	}
	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatalf("400 json: %v", err)
	}
	if rec["level"] != "WARN" || rec["trace_id"] != incomingTrace || rec["span_id"] != seenSpan {
		t.Fatalf("400 rec = %v", rec)
	}

	// 5xx logs ERROR with HTTP5xxError exception fields.
	buf.Reset()
	req500 := httptest.NewRequest(http.MethodPost, "/boom", nil)
	h.ServeHTTP(httptest.NewRecorder(), req500)
	rec = nil
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatalf("500 json: %v", err)
	}
	if rec["level"] != "ERROR" || rec["exception.type"] != "HTTP5xxError" || rec["bytes"] != float64(3) {
		t.Fatalf("500 rec = %v", rec)
	}
	if tid, _ := rec["trace_id"].(string); !validHexID(tid, 32) {
		t.Fatalf("500 missing generated trace_id: %v", rec)
	}

	// Panic logs FATAL with stacktrace and re-panics.
	buf.Reset()
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		reqPanic := httptest.NewRequest(http.MethodGet, "/panic", nil)
		h.ServeHTTP(httptest.NewRecorder(), reqPanic)
	}()
	if recovered != "synthetic panic" {
		t.Fatalf("recovered = %v, want synthetic panic", recovered)
	}
	rec = nil
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatalf("panic json: %v", err)
	}
	if rec["level"] != "FATAL" || rec["msg"] != "http panic" || rec["exception.type"] != "panic" || rec["exception.message"] != "synthetic panic" {
		t.Fatalf("panic rec = %v", rec)
	}
	if st, _ := rec["exception.stacktrace"].(string); !strings.Contains(st, "TestRequestLogJSONTraceAndErrorLevels") {
		t.Fatalf("panic stacktrace missing caller: %q", st)
	}
}
