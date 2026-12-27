package desktop

import (
	"context"
	"strings"
	"testing"
)

func TestSmallMachineDoesNotOpen(t *testing.T) {
	s := NewSession()
	d := &fakeDriver{}
	s.UseDriver(d)
	s.SetMemory(func() int { return 2048 })
	text, isErr := s.Call(context.Background(), ToolOpen, nil)
	if !isErr || text != TooSmall || d.opens != 0 {
		t.Fatalf("%s %v opens=%d", text, isErr, d.opens)
	}
	text, isErr = s.Call(context.Background(), ToolSnapshot, nil)
	if !isErr || text != NotOpen {
		t.Fatalf("snapshot %s %v", text, isErr)
	}
}

func TestToolProtocolAndLock(t *testing.T) {
	s := NewSession()
	d := &fakeDriver{}
	s.UseDriver(d)
	s.SetMemory(func() int { return 16384 })
	s.SetProfile(t.TempDir())
	s.SetDownloads(t.TempDir())
	text, isErr := s.Call(context.Background(), ToolOpen, nil)
	if isErr || text != Opened || d.opens != 1 {
		t.Fatalf("open %s %v %d", text, isErr, d.opens)
	}
	text, isErr = s.Call(context.Background(), ToolOpen, nil)
	if isErr || text != Opened || d.opens != 1 {
		t.Fatalf("second open %s %v %d", text, isErr, d.opens)
	}
	text, isErr = s.Call(context.Background(), ToolGoto, map[string]any{"url": "javascript:alert(1)"})
	if !isErr || text != BadURL {
		t.Fatalf("bad url %s %v", text, isErr)
	}
	text, isErr = s.Call(context.Background(), ToolGoto, map[string]any{"url": "https://user:pw@example.com/a"})
	if !isErr || text != BadURL {
		t.Fatalf("userinfo %s %v", text, isErr)
	}
	text, isErr = s.Call(context.Background(), ToolGoto, map[string]any{"url": "https://example.com/docs"})
	if isErr || text != "Opened https://example.com/docs" {
		t.Fatalf("goto %s %v", text, isErr)
	}
	text, isErr = s.Call(context.Background(), ToolSnapshot, nil)
	if isErr || !strings.Contains(text, "[e1] button \"Submit\"") || !strings.Contains(text, "[e2] textbox \"Email\"") {
		t.Fatalf("snapshot %s", text)
	}
	text, isErr = s.Call(context.Background(), ToolClick, map[string]any{"ref": "e9"})
	if !isErr || text != NotOnPage {
		t.Fatalf("missing %s %v", text, isErr)
	}
	text, isErr = s.Call(context.Background(), ToolClick, map[string]any{"ref": "e1"})
	if isErr || text != "Clicked e1." || len(d.clicks) != 1 {
		t.Fatalf("click %s %v", text, isErr)
	}
	long := strings.Repeat("a", typeCap+1)
	text, isErr = s.Call(context.Background(), ToolType, map[string]any{"ref": "e2", "text": long})
	if !isErr || text != TextTooLong {
		t.Fatalf("long %s %v", text, isErr)
	}
	text, isErr = s.Call(context.Background(), ToolType, map[string]any{"ref": "e2", "text": "ada@example.com"})
	if isErr || text != "Typed into e2." || len(d.typed) != 1 {
		t.Fatalf("type %s %v", text, isErr)
	}
	text, isErr = s.Call(context.Background(), ToolKey, map[string]any{"key": "F1"})
	if !isErr || text != KeyRefused {
		t.Fatalf("key %s %v", text, isErr)
	}
	text, isErr = s.Call(context.Background(), ToolKey, map[string]any{"key": "Enter"})
	if isErr || text != "Pressed Enter." {
		t.Fatalf("enter %s %v", text, isErr)
	}
	text, isErr = s.Call(context.Background(), ToolScroll, map[string]any{"dy": float64(4000)})
	if isErr || text != "Scrolled." {
		t.Fatalf("scroll %s %v", text, isErr)
	}
	text, isErr = s.Call(context.Background(), ToolHandback, nil)
	if isErr || text != HandbackWait || !s.Held() {
		t.Fatalf("handback %s %v held=%v", text, isErr, s.Held())
	}
	for _, name := range []string{ToolGoto, ToolSnapshot, ToolClick, ToolType, ToolKey, ToolScroll} {
		text, isErr = s.Call(context.Background(), name, map[string]any{"url": "https://example.com", "ref": "e1", "text": "x", "key": "Enter", "dy": 10})
		if !isErr || text != PersonHas {
			t.Fatalf("%s while held %s %v", name, text, isErr)
		}
	}
	s.SetHeld(false)
	text, isErr = s.Call(context.Background(), ToolSnapshot, nil)
	if isErr || !strings.Contains(text, "[e1]") {
		t.Fatalf("snapshot after release %s %v", text, isErr)
	}
	text, isErr = s.Call(context.Background(), ToolClick, map[string]any{"ref": "e1"})
	if isErr || text != "Clicked e1." {
		t.Fatalf("after release %s %v", text, isErr)
	}
	if _, ok := s.Frame(context.Background()); !ok {
		t.Fatal("no frame")
	}
}

func TestOpenReopensWhenCaptureFails(t *testing.T) {
	old := launchDriver
	defer func() { launchDriver = old }()
	var drivers []*fakeDriver
	launchDriver = func(context.Context, OpenOpt) (Driver, error) {
		d := &fakeDriver{}
		drivers = append(drivers, d)
		d.opens++
		return d, nil
	}
	s := NewSession()
	s.SetMemory(func() int { return 16384 })
	s.SetProfile(t.TempDir())
	s.SetDownloads(t.TempDir())
	if text, isErr := s.Call(context.Background(), ToolOpen, nil); isErr || text != Opened || len(drivers) != 1 {
		t.Fatalf("first open %s %v drivers=%d", text, isErr, len(drivers))
	}
	drivers[0].framesBroken = true
	if text, isErr := s.Call(context.Background(), ToolOpen, nil); isErr || text != Opened || len(drivers) != 2 {
		t.Fatalf("reopen %s %v drivers=%d", text, isErr, len(drivers))
	}
	if _, ok := s.Frame(context.Background()); !ok {
		t.Fatal("no frame after reopen")
	}
}

func TestAddrStaysOnLoopback(t *testing.T) {
	t.Setenv("CASTBOT_DESKTOP_ADDR", "0.0.0.0:8091")
	if Addr() != DefaultAddr {
		t.Fatalf("addr %s", Addr())
	}
	t.Setenv("CASTBOT_DESKTOP_ADDR", "127.0.0.1:18091")
	if Addr() != "127.0.0.1:18091" {
		t.Fatalf("addr %s", Addr())
	}
}

func TestDesktopGotoBlocksSSRFAddresses(t *testing.T) {
	s := NewSession()
	d := &fakeDriver{}
	s.UseDriver(d)
	s.SetMemory(func() int { return 16384 })
	s.SetProfile(t.TempDir())
	s.SetDownloads(t.TempDir())
	if text, isErr := s.Call(context.Background(), ToolOpen, nil); isErr || text != Opened {
		t.Fatalf("open %s %v", text, isErr)
	}
	blocked := []string{
		"http://127.0.0.1:8090/status",
		"http://localhost:8080/",
		"http://foo.localhost/",
		"http://[::1]:8090/",
		"http://[::ffff:127.0.0.1]/",
		"http://169.254.169.254/metadata/v1/",
		"http://metadata.google.internal/computeMetadata/v1/",
		"http://host.docker.internal:11434/",
		"http://10.0.0.1/",
		"http://172.16.0.1/",
		"http://192.168.1.1/",
		"http://100.64.0.1/",
		"http://0.0.0.0/",
		"http://0x7f000001/",
		"http://2130706433/",
		"http://127.1/",
		"http://0177.0.0.1/",
		"http://service.internal/",
		"http://printer.local/",
	}
	for _, raw := range blocked {
		text, isErr := s.Call(context.Background(), ToolGoto, map[string]any{"url": raw})
		if !isErr || text != BadURL {
			t.Errorf("ToolGoto %q -> (%q, %v), want BadURL error", raw, text, isErr)
		}
	}
	if text, isErr := s.Call(context.Background(), ToolGoto, map[string]any{"url": "https://1.1.1.1/"}); isErr || text != "Opened https://1.1.1.1/" {
		t.Fatalf("public IP rejected: %q %v", text, isErr)
	}
}
