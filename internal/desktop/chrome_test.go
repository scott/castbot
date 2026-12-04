package desktop

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestChromeReadsAndFillsAPage(t *testing.T) {
	if FindChrome() == "" {
		t.Skip("no browser")
	}
	if _, err := exec.LookPath("Xvfb"); err != nil {
		t.Skip("no xvfb")
	}
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><title>Desk</title>
<label>Email <input id="email" name="email"></label>
<button id="go" type="button">Submit</button>
<p id="out"></p>
<script>document.getElementById('go').onclick=function(){var el=document.getElementById('email'); el.value='sent '+el.value}</script>`))
	}))
	defer page.Close()

	s := NewSession()
	s.SetMemory(func() int { return 4096 })
	s.SetProfile(t.TempDir())
	s.SetDownloads(t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	defer s.Close()
	text, isErr := s.Call(ctx, ToolOpen, nil)
	if isErr || text != Opened {
		t.Fatalf("open %s %v", text, isErr)
	}
	text, isErr = s.Call(ctx, ToolGoto, map[string]any{"url": page.URL})
	if isErr || !strings.Contains(text, page.URL) {
		t.Fatalf("goto %s %v", text, isErr)
	}
	var email, button string
	text, isErr = s.Call(ctx, ToolSnapshot, nil)
	if isErr {
		t.Fatalf("snapshot %s", text)
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "Email") {
			email = refOf(line)
		}
		if strings.Contains(line, "Submit") {
			button = refOf(line)
		}
	}
	if email == "" || button == "" {
		t.Fatalf("tree %s", text)
	}
	text, isErr = s.Call(ctx, ToolType, map[string]any{"ref": email, "text": "ada@example.com"})
	if isErr {
		t.Fatalf("type %s", text)
	}
	text, isErr = s.Call(ctx, ToolClick, map[string]any{"ref": button})
	if isErr {
		t.Fatalf("click %s", text)
	}
	text, isErr = s.Call(ctx, ToolSnapshot, nil)
	if isErr || !strings.Contains(text, "sent ada@example.com") {
		t.Fatalf("after click %s", text)
	}
	buf, ok := s.Frame(ctx)
	if !ok || len(buf) < 4 || buf[0] != 0xff || buf[1] != 0xd8 {
		t.Fatalf("frame %d %v", len(buf), ok)
	}
}

func refOf(line string) string {
	if !strings.HasPrefix(line, "[e") {
		return ""
	}
	end := strings.Index(line, "]")
	if end < 2 {
		return ""
	}
	return line[1:end]
}
