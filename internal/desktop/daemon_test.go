package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestDaemonLockOverSocket(t *testing.T) {
	s := NewSession()
	s.UseDriver(&fakeDriver{})
	s.SetMemory(func() int { return 16384 })
	s.SetProfile(t.TempDir())
	s.SetDownloads(t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = Serve(ctx, ln, s) }()
	base := "http://" + ln.Addr().String()
	post := func(name string, args map[string]any) (string, bool) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"name": name, "arguments": args})
		req, err := http.NewRequest(http.MethodPost, base+"/call", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out struct {
			Text  string `json:"text"`
			Error bool   `json:"error"`
		}
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out.Text, out.Error
	}
	text, isErr := post(ToolOpen, nil)
	if isErr || text != Opened {
		t.Fatalf("open %s %v", text, isErr)
	}
	ws, err := dialWS(context.Background(), ln.Addr().String(), "/live")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	deadline := time.Now().Add(2 * time.Second)
	var saw bool
	for time.Now().Before(deadline) {
		_ = ws.c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		op, payload, err := ws.Read()
		if err != nil {
			continue
		}
		if op == 1 && bytes.Contains(payload, []byte(`"held":false`)) {
			saw = true
			break
		}
	}
	if !saw {
		t.Fatal("no status")
	}
	if err := ws.WriteText([]byte(`{"t":"take"}`)); err != nil {
		t.Fatal(err)
	}
	saw = false
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_ = ws.c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		op, payload, err := ws.Read()
		if err != nil {
			continue
		}
		if op == 1 && bytes.Contains(payload, []byte(`"held":true`)) {
			saw = true
			break
		}
	}
	if !saw {
		t.Fatal("take did not lock")
	}
	text, isErr = post(ToolClick, map[string]any{"ref": "e1"})
	if !isErr || text != PersonHas {
		t.Fatalf("locked click %s %v", text, isErr)
	}
	if err := ws.WriteText([]byte(`{"t":"release"}`)); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !s.Held() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	text, isErr = post(ToolClick, map[string]any{"ref": "e1"})
	if isErr || text != "Clicked e1." {
		t.Fatalf("released click %s %v", text, isErr)
	}
}

func TestHeldRouteLocksWithoutReplacingTheViewer(t *testing.T) {
	s := NewSession()
	s.UseDriver(&fakeDriver{})
	s.SetMemory(func() int { return 16384 })
	s.SetProfile(t.TempDir())
	s.SetDownloads(t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = Serve(ctx, ln, s) }()
	base := "http://" + ln.Addr().String()
	raw, _ := json.Marshal(map[string]any{"name": ToolOpen})
	res, err := http.Post(base+"/call", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	ws, err := dialWS(context.Background(), ln.Addr().String(), "/live")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	hold, err := http.Post(base+"/held", "application/json", strings.NewReader(`{"held":true}`))
	if err != nil {
		t.Fatal(err)
	}
	hold.Body.Close()
	if hold.StatusCode != http.StatusOK {
		t.Fatal(hold.StatusCode)
	}
	deadline := time.Now().Add(2 * time.Second)
	var saw bool
	for time.Now().Before(deadline) {
		_ = ws.c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		op, payload, err := ws.Read()
		if err != nil {
			continue
		}
		if op == 1 && bytes.Contains(payload, []byte(`"held":true`)) {
			saw = true
			break
		}
	}
	if !saw || !s.Held() {
		t.Fatal("held did not reach the open viewer")
	}
	click, _ := json.Marshal(map[string]any{"name": ToolClick, "arguments": map[string]any{"ref": "e1"}})
	res, err = http.Post(base+"/call", "application/json", bytes.NewReader(click))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out struct {
		Text  string `json:"text"`
		Error bool   `json:"error"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if !out.Error || out.Text != PersonHas {
		t.Fatalf("click %s %v", out.Text, out.Error)
	}
}

func TestDesktopCommandAcceptsTheToolServer(t *testing.T) {
	path, argv, err := desktopCommand("/usr/local/bin/castbot-mcp", "/usr/local/bin/castbot-mcp")
	if err != nil || path == "" || len(argv) != 2 || argv[0] != "castbot-guest" || argv[1] != "desktop" {
		t.Fatalf("mcp %s %v %v", path, argv, err)
	}
	if _, _, err := desktopCommand("/tmp/desktop.test", "/tmp/desktop.test"); err == nil {
		t.Fatal("test binary was allowed to launch")
	}
	if _, argv, err := desktopCommand("castbot-guest", "/usr/local/bin/castbot-guest"); err != nil || argv[0] != "castbot-guest" {
		t.Fatalf("guest %v %v", argv, err)
	}
}

func TestLiveViewOpensTheComputer(t *testing.T) {
	t.Setenv("CASTBOT_DESKTOP_ON_VIEW", "1")
	fake := &fakeDriver{}
	s := NewSession()
	s.UseDriver(fake)
	s.SetMemory(func() int { return 16384 })
	s.SetProfile(t.TempDir())
	s.SetDownloads(t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = Serve(ctx, ln, s) }()
	ws, err := dialWS(context.Background(), ln.Addr().String(), "/live")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	deadline := time.Now().Add(2 * time.Second)
	var sawFrame bool
	for time.Now().Before(deadline) && !sawFrame {
		_ = ws.c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		op, payload, err := ws.Read()
		if err != nil {
			continue
		}
		if op == 2 && len(payload) > 0 {
			sawFrame = true
		}
	}
	if !sawFrame || !s.Opened() || fake.opens != 1 {
		t.Fatalf("frame %v open %v opens %d", sawFrame, s.Opened(), fake.opens)
	}
}

func TestLiveViewRefusesASmallMachine(t *testing.T) {
	t.Setenv("CASTBOT_DESKTOP_ON_VIEW", "1")
	fake := &fakeDriver{}
	s := NewSession()
	s.UseDriver(fake)
	s.SetMemory(func() int { return 2048 })
	s.SetProfile(t.TempDir())
	s.SetDownloads(t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = Serve(ctx, ln, s) }()
	ws, err := dialWS(context.Background(), ln.Addr().String(), "/live")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	deadline := time.Now().Add(2 * time.Second)
	var saw bool
	for time.Now().Before(deadline) && !saw {
		_ = ws.c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		op, payload, err := ws.Read()
		if err != nil {
			continue
		}
		if op == 1 && bytes.Contains(payload, []byte(TooSmall)) {
			saw = true
		}
	}
	if !saw || s.Opened() || fake.opens != 0 {
		t.Fatalf("refusal %v open %v opens %d", saw, s.Opened(), fake.opens)
	}
}

func TestLiveViewStopsCleanlyOnDisconnectAndDeduplicatesFrames(t *testing.T) {
	fake := &fakeDriver{}
	s := NewSession()
	s.UseDriver(fake)
	s.SetMemory(func() int { return 16384 })
	s.SetProfile(t.TempDir())
	s.SetDownloads(t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = Serve(ctx, ln, s) }()

	// Open the browser, connect a live viewer, and verify identical frames are sent once.
	raw, _ := json.Marshal(map[string]any{"name": ToolOpen})
	res, err := http.Post("http://"+ln.Addr().String()+"/call", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()

	ws, err := dialWS(context.Background(), ln.Addr().String(), "/live")
	if err != nil {
		t.Fatal(err)
	}
	frames := 0
	deadline := time.Now().Add(1300 * time.Millisecond)
	for time.Now().Before(deadline) {
		_ = ws.c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		op, payload, err := ws.Read()
		if err != nil {
			continue
		}
		if op == 2 && len(payload) > 0 {
			frames++
		}
	}
	if frames != 1 {
		t.Fatalf("expected 1 deduplicated binary frame for static screen, got %d", frames)
	}
	_ = ws.Close()

	// Closing the session and connecting a viewer that disconnects immediately must not loop openForView.
	s.Close()
	opensBefore := fake.opens
	ws2, err := dialWS(context.Background(), ln.Addr().String(), "/live")
	if err != nil {
		t.Fatal(err)
	}
	_ = ws2.Close()
	time.Sleep(150 * time.Millisecond)
	if fake.opens != opensBefore {
		t.Fatalf("disconnected viewer triggered reopen: before=%d after=%d", opensBefore, fake.opens)
	}
}
