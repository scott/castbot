package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"log/slog"
	"strings"
	"testing"

	"github.com/scott/castbot/internal/web"
)

func TestConfigureLoggingJSONBridgesStdlibAndFatal(t *testing.T) {
	var buf bytes.Buffer
	restore := configureLogging(&buf, "json", "info")
	defer restore()

	slog.Debug("suppressed debug")
	slog.Info("hello", "agent_id", "ag_1")
	slog.Log(context.Background(), web.LevelFatal, "fatal boom", "exception.type", "panic")
	log.Printf("castbot listening on %s", "127.0.0.1:8080")
	log.Printf("update check failed: timeout")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("got %d lines, want 4:\n%s", len(lines), buf.String())
	}

	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("line 0 json: %v", err)
	}
	if rec["level"] != "INFO" || rec["msg"] != "hello" || rec["agent_id"] != "ag_1" {
		t.Fatalf("line 0 = %v", rec)
	}
	if rec["time"] == "" {
		t.Fatalf("line 0 missing time: %v", rec)
	}

	rec = nil
	if err := json.Unmarshal([]byte(lines[1]), &rec); err != nil {
		t.Fatalf("line 1 json: %v", err)
	}
	if rec["level"] != "FATAL" || rec["msg"] != "fatal boom" || rec["exception.type"] != "panic" {
		t.Fatalf("line 1 = %v", rec)
	}

	rec = nil
	if err := json.Unmarshal([]byte(lines[2]), &rec); err != nil {
		t.Fatalf("line 2 json: %v", err)
	}
	if rec["level"] != "INFO" || rec["logger"] != "stdlib" || rec["msg"] != "castbot listening on 127.0.0.1:8080" {
		t.Fatalf("line 2 = %v", rec)
	}

	rec = nil
	if err := json.Unmarshal([]byte(lines[3]), &rec); err != nil {
		t.Fatalf("line 3 json: %v", err)
	}
	if rec["level"] != "ERROR" || rec["logger"] != "stdlib" || rec["msg"] != "update check failed: timeout" {
		t.Fatalf("line 3 = %v", rec)
	}
}

func TestConfigureLoggingTextRespectsLevel(t *testing.T) {
	var buf bytes.Buffer
	restore := configureLogging(&buf, "text", "warn")
	defer restore()

	slog.Info("hidden info")
	slog.Warn("visible warn", "k", "v")
	out := buf.String()
	if strings.Contains(out, "hidden info") {
		t.Fatalf("unexpected info line: %s", out)
	}
	if !strings.Contains(out, "visible warn") {
		t.Fatalf("missing warn line: %s", out)
	}
}
