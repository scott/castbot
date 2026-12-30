package main

import (
	"bytes"
	"context"
	"io"
	"log"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/scott/castbot/internal/web"
)

const maxStdlibLineBytes = 8192

// configureLogging sets up the default slog logger and, when format is "json",
// bridges standard library log output into structured JSON slog records on out.
// It returns a restore function for clean teardown in tests.
func configureLogging(out io.Writer, format, level string) func() {
	if out == nil {
		out = io.Discard
	}
	prevSlog := slog.Default()
	prevLogOut := log.Writer()

	lvl := parseSlogLevel(level)
	opts := &slog.HandlerOptions{
		Level: lvl,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.LevelKey {
				if l, ok := a.Value.Any().(slog.Level); ok && l >= web.LevelFatal {
					return slog.String(slog.LevelKey, "FATAL")
				}
			}
			return a
		},
	}

	if strings.EqualFold(strings.TrimSpace(format), "json") {
		h := slog.NewJSONHandler(out, opts)
		slog.SetDefault(slog.New(h))
		log.SetOutput(&stdlibBridgeWriter{h: h})
		return func() {
			slog.SetDefault(prevSlog)
			log.SetOutput(prevLogOut)
		}
	}

	h := slog.NewTextHandler(out, opts)
	slog.SetDefault(slog.New(h))
	return func() {
		slog.SetDefault(prevSlog)
		log.SetOutput(prevLogOut)
	}
}

func parseSlogLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

type stdlibBridgeWriter struct {
	mu  sync.Mutex
	h   slog.Handler
	buf bytes.Buffer
}

func (w *stdlibBridgeWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	for {
		b := w.buf.Bytes()
		idx := bytes.IndexByte(b, '\n')
		if idx < 0 {
			if w.buf.Len() > maxStdlibLineBytes {
				line := strings.TrimSpace(w.buf.String())
				w.buf.Reset()
				w.emit(line)
			}
			break
		}
		line := strings.TrimSpace(string(b[:idx]))
		w.buf.Next(idx + 1)
		w.emit(line)
	}
	return len(p), nil
}

func (w *stdlibBridgeWriter) emit(line string) {
	if line == "" {
		return
	}
	lvl := inferStdlibLevel(line)
	if !w.h.Enabled(context.Background(), lvl) {
		return
	}
	rec := slog.NewRecord(time.Now().UTC(), lvl, line, 0)
	rec.AddAttrs(slog.String("logger", "stdlib"))
	_ = w.h.Handle(context.Background(), rec)
}

func inferStdlibLevel(line string) slog.Level {
	lower := strings.ToLower(line)
	switch {
	case strings.Contains(lower, "panic:") || strings.Contains(lower, "fatal"):
		return web.LevelFatal
	case strings.Contains(lower, "error") || strings.Contains(lower, "failed"):
		return slog.LevelError
	case strings.Contains(lower, "warn"):
		return slog.LevelWarn
	default:
		return slog.LevelInfo
	}
}
