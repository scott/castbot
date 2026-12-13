package host

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scott/castbot/internal/desksock"
	"github.com/scott/castbot/internal/runtime"
)

func loopbackValidator(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" {
		return errors.New("loopback endpoint required")
	}
	return nil
}

func TestCastletClientValidatorRejectsDisallowedEndpoints(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	// Default validator enforces strict https .microvm.ondigitalocean.com.
	strict := &castletClient{}
	ctx := context.Background()
	if err := strict.Probe(ctx, srv.URL, "agent-token"); err == nil {
		t.Fatal("default validator accepted http loopback")
	}
	if _, err := strict.Health(ctx, "https://evil.example.com", "agent-token"); err == nil {
		t.Fatal("default validator accepted arbitrary https host")
	}
	if _, err := strict.DialDesktop(ctx, srv.URL, "agent-token"); !errors.Is(err, ErrGuest) {
		t.Fatalf("strict DialDesktop got %v, want ErrGuest", err)
	}
	if hits != 0 {
		t.Fatalf("strict validator sent %d requests", hits)
	}

	// Custom validator rejects non-loopback URLs without making network calls.
	localOnly := &castletClient{validateEdge: loopbackValidator}
	if err := localOnly.Probe(ctx, "https://vm.mkc1.microvm.ondigitalocean.com", "agent-token"); err == nil {
		t.Fatal("loopback validator accepted remote https host")
	}
	if err := localOnly.HoldDesktop(ctx, "http://192.0.2.1:8080", "agent-token", true); !errors.Is(err, ErrGuest) {
		t.Fatalf("loopback HoldDesktop got %v, want ErrGuest", err)
	}
	if err := localOnly.Probe(ctx, srv.URL, ""); err == nil {
		t.Fatal("empty agent token accepted")
	}
}

func TestCastletClientSingleHeaderMode(t *testing.T) {
	const agent = "agent-local-token"
	var mu sync.Mutex
	var authHeaders []string
	var castHeaders []string

	record := func(r *http.Request) {
		mu.Lock()
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		castHeaders = append(castHeaders, r.Header.Get("X-Cast-Authorization"))
		mu.Unlock()
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r)
		switch r.URL.Path {
		case "/castlet/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ready":true,"version":"v1"}`)
		case "/castlet/desktop":
			conn, err := desksock.Hijack(w, r)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			payload := []byte(`{"t":"ok"}`)
			frame := append([]byte{0x81, byte(len(payload))}, payload...)
			_, _ = conn.Write(frame)
		case "/castlet/desktop/held":
			w.WriteHeader(http.StatusOK)
		case "/":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(srv.Close)

	// No edgeHeaders configured: sends only X-Cast-Authorization and no Authorization.
	c := &castletClient{validateEdge: loopbackValidator}
	ctx := context.Background()

	ver, err := c.Health(ctx, srv.URL, agent)
	if err != nil || ver != "v1" {
		t.Fatalf("Health = %q, %v", ver, err)
	}
	stream, err := c.Stream(ctx, srv.URL, agent, runtime.Send{Text: "hi", StreamID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	frame, err := stream.Next()
	stream.Close()
	if err != nil || frame.Data != "[DONE]" {
		t.Fatalf("Stream frame %+v err %v", frame, err)
	}
	conn, err := c.DialDesktop(ctx, srv.URL, agent)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(conn, hdr); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, int(hdr[1]&0x7f))
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if string(buf) != `{"t":"ok"}` {
		t.Fatalf("desktop frame %q", buf)
	}
	if err := c.HoldDesktop(ctx, srv.URL, agent, true); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(castHeaders) != 4 {
		t.Fatalf("expected 4 requests, got %d", len(castHeaders))
	}
	for i := range castHeaders {
		if authHeaders[i] != "" {
			t.Errorf("request %d unexpectedly sent Authorization header", i)
		}
		if castHeaders[i] != "Bearer "+agent {
			t.Errorf("request %d X-Cast-Authorization mismatch", i)
		}
	}
}

func TestCastletClientEndpointsAndCustomHeaders(t *testing.T) {
	const edgeTok = "edge-bearer-test"
	const agentTok = "agent-bearer-test"
	sumHex := strings.Repeat("cd", 32)

	var reloadHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+edgeTok {
			t.Errorf("%s %s missing Authorization", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-Cast-Authorization") != "Bearer "+agentTok {
			t.Errorf("%s %s missing X-Cast-Authorization", r.Method, r.URL.Path)
		}
		switch {
		case r.URL.Path == "/castlet/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ready":true,"version":"v2"}`)
		case r.URL.Path == "/castlet/reload":
			reloadHits++
			if reloadHits == 1 {
				http.Error(w, "busy", http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/castlet/logs":
			_, _ = io.WriteString(w, "boot ok\n")
		case r.URL.Path == "/castlet/memory" && r.Method == http.MethodGet:
			_, _ = io.WriteString(w, "mem-tar")
		case r.URL.Path == "/castlet/memory" && r.Method == http.MethodPut:
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/castlet/archive" && r.Method == http.MethodGet:
			w.Header().Set(archivePartialHeader, "1")
			_, _ = io.WriteString(w, "arc-bytes")
		case r.URL.Path == "/castlet/archive" && r.Method == http.MethodPut:
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"sha256":"`+sumHex+`","files":3,"memory":10,"bytes":99}`)
		case r.URL.Path == "/castlet/files" && r.Method == http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"name":"a.txt","size":5}]`)
		case r.URL.Path == "/castlet/files/a.txt" && r.Method == http.MethodPut:
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/castlet/files/a.txt" && r.Method == http.MethodGet:
			_, _ = io.WriteString(w, "hello")
		case r.URL.Path == "/castlet/cli-tokens":
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/castlet/journal":
			_, _ = io.WriteString(w, `[{"seq":1}]`)
		case r.URL.Path == "/" && r.Method == http.MethodPost:
			raw, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(string(raw), "task/cancel") {
				_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":"r1","result":{"ok":true}}`)
				return
			}
			if strings.Contains(string(raw), "permission/respond") {
				_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":"p1","result":{}}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	var customDialCalled bool
	c := &castletClient{
		interval:     5 * time.Millisecond,
		retryFor:     100 * time.Millisecond,
		validateEdge: loopbackValidator,
		edgeHeaders: func(h http.Header, agentToken string) {
			h.Set("Authorization", "Bearer "+edgeTok)
			h.Set("X-Cast-Authorization", "Bearer "+agentToken)
		},
		dialDesktop: func(ctx context.Context, rawURL string, header http.Header) (net.Conn, error) {
			customDialCalled = true
			if !strings.HasSuffix(rawURL, "/castlet/desktop") {
				return nil, errors.New("bad path")
			}
			if header.Get("Authorization") != "Bearer "+edgeTok || header.Get("X-Cast-Authorization") != "Bearer "+agentTok {
				return nil, errors.New("bad headers")
			}
			a, b := net.Pipe()
			_ = b.Close()
			return a, nil
		},
	}
	ctx := context.Background()

	if err := c.Probe(ctx, srv.URL, agentTok); err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if ver, err := c.Health(ctx, srv.URL, agentTok); err != nil || ver != "v2" {
		t.Fatalf("Health: %q %v", ver, err)
	}
	if err := c.Reload(ctx, srv.URL, agentTok); err != nil || reloadHits != 2 {
		t.Fatalf("Reload: %v hits=%d", err, reloadHits)
	}
	if logs, err := c.Logs(ctx, srv.URL, agentTok); err != nil || logs != "boot ok\n" {
		t.Fatalf("Logs: %q %v", logs, err)
	}
	if err := c.PutFile(ctx, srv.URL, agentTok, "a.txt", strings.NewReader("hello")); err != nil {
		t.Fatalf("PutFile: %v", err)
	}
	rc, err := c.GetFile(ctx, srv.URL, agentTok, "a.txt")
	if err != nil {
		t.Fatalf("GetFile: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "hello" {
		t.Fatalf("GetFile body %q", got)
	}
	if err := c.ImportMemory(ctx, srv.URL, agentTok, strings.NewReader("tar")); err != nil {
		t.Fatalf("ImportMemory: %v", err)
	}
	rc, err = c.ExportMemory(ctx, srv.URL, agentTok)
	if err != nil {
		t.Fatalf("ExportMemory: %v", err)
	}
	got, _ = io.ReadAll(rc)
	rc.Close()
	if string(got) != "mem-tar" {
		t.Fatalf("ExportMemory body %q", got)
	}
	files, err := c.ListWorkspace(ctx, srv.URL, agentTok)
	if err != nil || len(files) != 1 || files[0].Name != "a.txt" {
		t.Fatalf("ListWorkspace: %+v %v", files, err)
	}
	if err := c.WriteWorkspace(ctx, srv.URL, agentTok, "a.txt", strings.NewReader("hello")); err != nil {
		t.Fatalf("WriteWorkspace: %v", err)
	}
	rc, err = c.ReadWorkspace(ctx, srv.URL, agentTok, "a.txt")
	if err != nil {
		t.Fatalf("ReadWorkspace: %v", err)
	}
	rc.Close()
	rc, partial, err := c.ExportArchive(ctx, srv.URL, agentTok)
	if err != nil || !partial {
		t.Fatalf("ExportArchive: partial=%v err=%v", partial, err)
	}
	got, _ = io.ReadAll(rc)
	rc.Close()
	if string(got) != "arc-bytes" {
		t.Fatalf("ExportArchive body %q", got)
	}
	rc, err = c.ExportState(ctx, srv.URL, agentTok)
	if err != nil {
		t.Fatalf("ExportState: %v", err)
	}
	rc.Close()
	receipt, err := c.PutArchive(ctx, srv.URL, agentTok, strings.NewReader("arc"), 1024, false)
	if err != nil || receipt.Files != 3 || receipt.Memory != 10 || receipt.Bytes != 99 {
		t.Fatalf("PutArchive: %+v %v", receipt, err)
	}
	receipt, err = c.ImportState(ctx, srv.URL, agentTok, strings.NewReader("arc"), 1024)
	if err != nil || receipt.Files != 3 {
		t.Fatalf("ImportState: %+v %v", receipt, err)
	}
	if err := c.PushCLI(ctx, srv.URL, agentTok, []byte(`{"tokens":[]}`)); err != nil {
		t.Fatalf("PushCLI: %v", err)
	}
	jraw, err := c.PullJournal(ctx, srv.URL, agentTok, 0)
	if err != nil || string(jraw) != `[{"seq":1}]` {
		t.Fatalf("PullJournal: %q %v", jraw, err)
	}
	if err := c.Approve(ctx, srv.URL, agentTok, "p1", true); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if err := c.Cancel(ctx, srv.URL, agentTok, "r1"); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	stream, err := c.Stream(ctx, srv.URL, agentTok, runtime.Send{Text: "hi", StreamID: "s2"})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	stream.Close()
	conn, err := c.DialDesktop(ctx, srv.URL, agentTok)
	if err != nil || !customDialCalled {
		t.Fatalf("DialDesktop: called=%v err=%v", customDialCalled, err)
	}
	conn.Close()

	// CRLF in token or header must be rejected before dialing.
	customDialCalled = false
	if _, err := c.DialDesktop(ctx, srv.URL, "bad\r\ntoken"); !errors.Is(err, ErrGuest) || customDialCalled {
		t.Fatalf("CRLF token dial: called=%v err=%v", customDialCalled, err)
	}
}
