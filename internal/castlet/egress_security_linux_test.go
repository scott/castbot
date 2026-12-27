//go:build linux

package castlet

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEgressRuntimePeerEnforcementOnTCP(t *testing.T) {
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/egress"):
			_, _ = io.WriteString(w, `{"enabled":true,"providers":["github"]}`)
		default:
			_, _ = io.WriteString(w, `{"text":"ok","error":false}`)
		}
	}))
	t.Cleanup(cp.Close)

	sup, err := New(Config{
		Token:      "agent-token",
		ControlURL: cp.URL,
		AllowHTTP:  true,
		AgentID:    "agt1",
		AgentDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sup.Close)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(sup.ServeEgress), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	// Same-process caller succeeds on runtime-only MCP routes over real loopback TCP.
	client := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequest(http.MethodPost, "http://"+ln.Addr().String()+"/agents", strings.NewReader(`{"name":"list_agents","arguments":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("same-user /agents got %d, want 200", res.StatusCode)
	}

	// Point procTCP at a fixture attributing every socket to an untrusted UID (e.g. ToolUser).
	oldProc := procTCP
	t.Cleanup(func() { procTCP = oldProc })
	fakeProc := filepath.Join(t.TempDir(), "tcp")
	if err := os.WriteFile(fakeProc, []byte("  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	procTCP = fakeProc

	// Runtime-only routes must fail closed with 404 when the peer UID is not this process or RuntimeUser.
	for _, route := range []struct {
		path string
		body string
	}{
		{"/agents", `{"name":"list_agents","arguments":{}}`},
		{"/mcp", `{"server":"github","message":{"jsonrpc":"2.0","id":1,"method":"tools/list"}}`},
		{"/secret-request", `{"connection":"github","reason":"need repo"}`},
		{"/desktop-call", `{"name":"desktop_snapshot","arguments":{}}`},
		{"/desktop-handback", `{}`},
	} {
		req, err := http.NewRequest(http.MethodPost, "http://"+ln.Addr().String()+route.path, strings.NewReader(route.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Fatalf("untrusted peer on %s got %d, want 404", route.path, res.StatusCode)
		}
	}

	// Verify procTCP match with an unrelated non-root/non-runtime UID also fails closed.
	untrustedUID := os.Getuid() + 9999
	if untrustedUID < 10000 {
		untrustedUID = 65001
	}
	req2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8090/desktop-call", strings.NewReader(`{"name":"desktop_snapshot","arguments":{}}`))
	req2.Host = "127.0.0.1:8090"
	req2.RemoteAddr = "127.0.0.1:43210"
	req2.Header.Set("Content-Type", "application/json")
	line := fmt.Sprintf("   0: %s:%s %s:%s 01 00000000:00000000 00:00000000 00000000 %d 0 0\n",
		hexIPv4(net.ParseIP("127.0.0.1")), hexPort("43210"),
		hexIPv4(net.ParseIP("127.0.0.1")), hexPort("8090"),
		untrustedUID,
	)
	if err := os.WriteFile(fakeProc, []byte("sl local rem st tx rx tr tm retrnsmt uid timeout inode\n"+line), 0o600); err != nil {
		t.Fatal(err)
	}
	localAddr := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8090}
	req2 = req2.WithContext(context.WithValue(req2.Context(), http.LocalAddrContextKey, localAddr))
	rec := httptest.NewRecorder()
	sup.ServeEgress(rec, req2)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("non-runtime UID %d on /desktop-call got %d, want 404", untrustedUID, rec.Code)
	}
}
