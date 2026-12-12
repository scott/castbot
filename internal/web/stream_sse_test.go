package web

import (
	"bytes"
	"strings"
	"testing"
)

func TestWriteSSESanitizesCarriageReturnAndHeaders(t *testing.T) {
	var buf bytes.Buffer
	payload := "hello\r\revent: stop\rdata: forged\r\nline2"
	if err := writeSSE(&buf, "1", "token", payload); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.Contains(out, "\r") {
		t.Fatalf("SSE output contains raw CR: %q", out)
	}
	// Every payload line must be prefixed with "data: " so none can forge an event directive.
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n\n"), "\n") {
		if line == "id: 1" || line == "event: token" {
			continue
		}
		if !strings.HasPrefix(line, "data: ") {
			t.Fatalf("forged SSE directive line %q in:\n%s", line, out)
		}
	}
	if err := writeSSE(&buf, "1\r\nevent: stop", "token", "hi"); err == nil {
		t.Fatal("writeSSE accepted CR/LF in id")
	}
	if err := writeSSE(&buf, "1", "token\rstop", "hi"); err == nil {
		t.Fatal("writeSSE accepted CR/LF in event")
	}
}
