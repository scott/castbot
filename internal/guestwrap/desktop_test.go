package guestwrap

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/scott/castbot/internal/desktop"
	"github.com/scott/castbot/internal/desktoptool"
)

func TestDesktopMCPUsesTheLocalSession(t *testing.T) {
	s := desktop.NewSession()
	s.UseDriver(&recordingDriver{})
	s.SetMemory(func() int { return 16384 })
	s.SetProfile(t.TempDir())
	s.SetDownloads(t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = desktop.Serve(ctx, ln, s) }()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CASTBOT_DESKTOP_ADDR", "127.0.0.1:"+port)

	var handbacks int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/desktop-handback" {
			http.NotFound(w, r)
			return
		}
		handbacks++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()

	act := Plan("castbot-mcp", []string{"desktop"}, nil)
	if act.Serve != "desktop" {
		t.Fatalf("plan %+v", act)
	}
	var out strings.Builder
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"` + desktoptool.ToolOpen + `","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"` + desktoptool.ToolSnapshot + `","arguments":{"user_id":"nope"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"` + desktoptool.ToolHandback + `","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"` + desktoptool.ToolClick + `","arguments":{"ref":"e1"}}}`,
		"",
	}, "\n")
	if err := ServeMCP("desktop", srv.URL, strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, desktoptool.ToolGoto) || !strings.Contains(text, "[e1] button") {
		t.Fatalf("list or snapshot %s", text)
	}
	if !strings.Contains(text, desktop.HandbackWait) || !strings.Contains(text, desktop.PersonHas) {
		t.Fatalf("lock %s", text)
	}
	if strings.Contains(text, "nope") {
		t.Fatal("user id was echoed")
	}
	if handbacks != 1 {
		t.Fatalf("handbacks %d", handbacks)
	}
}

// recordingDriver is the browser the MCP test drives. It lives here so the
// guest test does not start Chromium.
type recordingDriver struct{}

func (recordingDriver) Open(context.Context, desktop.OpenOpt) error { return nil }
func (recordingDriver) Goto(context.Context, string) error          { return nil }
func (recordingDriver) Snapshot(context.Context) (string, error) {
	return "[e1] button \"Submit\"", nil
}
func (recordingDriver) Click(context.Context, string) error             { return nil }
func (recordingDriver) Type(context.Context, string, string) error      { return nil }
func (recordingDriver) Key(context.Context, string) error               { return nil }
func (recordingDriver) Scroll(context.Context, int) error               { return nil }
func (recordingDriver) Frame(context.Context) ([]byte, error)           { return nil, nil }
func (recordingDriver) Pointer(context.Context, string, int, int) error { return nil }
func (recordingDriver) Press(context.Context, string, bool) error       { return nil }
func (recordingDriver) Close()                                          {}
