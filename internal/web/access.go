package web

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path"
	"runtime/debug"
	"strings"
	"time"
)

// LevelFatal represents unrecoverable or panicked conditions (mapped to "FATAL").
const LevelFatal = slog.Level(12)

const maxStackBytes = 6000

type traceCtxKey struct{}

type traceContext struct {
	traceID string
	spanID  string
}

// WithTrace attaches a valid W3C trace_id (32 lowercase hex, non-zero) and
// optional span_id (16 lowercase hex, non-zero) to ctx.
func WithTrace(ctx context.Context, traceID, spanID string) context.Context {
	traceID = strings.ToLower(strings.TrimSpace(traceID))
	spanID = strings.ToLower(strings.TrimSpace(spanID))
	if !validHexID(traceID, 32) {
		return ctx
	}
	if !validHexID(spanID, 16) {
		spanID = ""
	}
	return context.WithValue(ctx, traceCtxKey{}, traceContext{traceID: traceID, spanID: spanID})
}

// TraceFromContext returns the W3C trace_id and span_id attached to ctx, if any.
func TraceFromContext(ctx context.Context) (traceID, spanID string) {
	if ctx == nil {
		return "", ""
	}
	tc, ok := ctx.Value(traceCtxKey{}).(traceContext)
	if !ok {
		return "", ""
	}
	return tc.traceID, tc.spanID
}

// logRequests writes one structured record when the handler returns: method,
// path, status, bytes, duration_ms, trace_id, and span_id. The path has no
// query string and redacts capability tokens. Bodies, headers, cookies, and
// query values are never logged. /static/ is skipped. A server-sent stream
// stays open inside the handler, so this line is written once, at close, and
// keepalive comments are not separate lines.
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		traceID, spanID := traceFromRequest(r)
		ctx := WithTrace(r.Context(), traceID, spanID)
		r = r.WithContext(ctx)

		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		p := requestLogPath(r.URL.Path)

		defer func() {
			if rec := recover(); rec != nil {
				stack := truncateUTF8(string(debug.Stack()), maxStackBytes)
				s.logger().LogAttrs(ctx, LevelFatal, "http panic",
					slog.String("method", r.Method),
					slog.String("path", p),
					slog.Int64("duration_ms", time.Since(start).Milliseconds()),
					slog.String("trace_id", traceID),
					slog.String("span_id", spanID),
					slog.String("exception.type", "panic"),
					slog.String("exception.message", fmt.Sprintf("%v", rec)),
					slog.String("exception.stacktrace", stack),
				)
				panic(rec)
			}
			if p == "/static" || strings.HasPrefix(p, "/static/") {
				return
			}
			lvl := slog.LevelInfo
			switch {
			case sw.status >= 500:
				lvl = slog.LevelError
			case sw.status >= 400:
				lvl = slog.LevelWarn
			}
			attrs := []slog.Attr{
				slog.String("method", r.Method),
				slog.String("path", p),
				slog.Int("status", sw.status),
				slog.Int64("bytes", sw.bytes),
				slog.Int64("duration_ms", time.Since(start).Milliseconds()),
				slog.String("trace_id", traceID),
				slog.String("span_id", spanID),
			}
			if sw.status >= 500 {
				attrs = append(attrs,
					slog.String("exception.type", "HTTP5xxError"),
					slog.String("exception.message", fmt.Sprintf("%s %s returned %d", r.Method, p, sw.status)),
				)
			}
			s.logger().LogAttrs(ctx, lvl, "request", attrs...)
		}()
		next.ServeHTTP(sw, r)
	})
}

func traceAttrs(ctx context.Context) []slog.Attr {
	traceID, spanID := TraceFromContext(ctx)
	if traceID == "" {
		return nil
	}
	if spanID != "" {
		return []slog.Attr{
			slog.String("trace_id", traceID),
			slog.String("span_id", spanID),
		}
	}
	return []slog.Attr{slog.String("trace_id", traceID)}
}

func traceFromRequest(r *http.Request) (traceID, spanID string) {
	if tp := strings.TrimSpace(r.Header.Get("traceparent")); tp != "" {
		parts := strings.Split(tp, "-")
		if len(parts) == 4 && len(parts[0]) == 2 && validHexID(strings.ToLower(parts[1]), 32) {
			traceID = strings.ToLower(parts[1])
		}
	}
	if traceID == "" {
		traceID = randomHexID(16)
	}
	spanID = randomHexID(8)
	return traceID, spanID
}

func randomHexID(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		b[0] = 1
	}
	allZero := true
	for _, v := range b {
		if v != 0 {
			allZero = false
			break
		}
	}
	if allZero {
		b[len(b)-1] = 1
	}
	return hex.EncodeToString(b)
}

func validHexID(s string, wantLen int) bool {
	if len(s) != wantLen {
		return false
	}
	allZero := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
		if c != '0' {
			allZero = false
		}
	}
	return !allZero
}

// requestLogPath is the URL path only. Query strings stay off the log line.
// Invite, webhook, and page capability URLs carry tokens in the path, so those
// segments are redacted before logging.
func requestLogPath(p string) string {
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	p = path.Clean(p)
	if p == "/invite" || strings.HasPrefix(p, "/invite/") {
		return "/invite/redacted"
	}
	if p == "/hooks" || strings.HasPrefix(p, "/hooks/") {
		return "/hooks/redacted"
	}
	if p == "/p" || strings.HasPrefix(p, "/p/") {
		return "/p/redacted"
	}
	if strings.HasPrefix(p, "/pages/") {
		return "/pages/redacted"
	}
	return p
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
	wrote  bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status = code
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.status = http.StatusOK
		w.wrote = true
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("hijack")
	}
	if !w.wrote {
		w.status = http.StatusSwitchingProtocols
		w.wrote = true
	}
	return hj.Hijack()
}
