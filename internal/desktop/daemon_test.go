package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestDaemonLockOverSocket(t *testing.T) {
	s := NewSession()
	s.UseDriver(&fakeDriver{})
	s.SetMemory(func() int { return 4096 })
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
