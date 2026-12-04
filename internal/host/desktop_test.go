package host

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/scott/castbot/internal/desksock"
)

func TestDialDesktopReadsAFrame(t *testing.T) {
	var sawAuth bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer do-token" && r.Header.Get("X-Cast-Authorization") == "Bearer agent-token" {
			sawAuth = true
		} else {
			t.Error("auth mismatch")
		}
		if r.URL.Path == "/castlet/desktop/held" {
			raw, _ := io.ReadAll(io.LimitReader(r.Body, 64))
			if string(raw) != `{"held":true}` {
				t.Errorf("held body %q", raw)
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		conn, err := desksock.Hijack(w, r)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		payload := []byte(`{"t":"status"}`)
		frame := append([]byte{0x81, byte(len(payload))}, payload...)
		if _, err := conn.Write(frame); err != nil {
			t.Error(err)
			return
		}
		_, _ = io.Copy(io.Discard, conn)
	}))
	t.Cleanup(srv.Close)
	m, err := New(Options{Token: "do-token", InsecureEdge: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	conn, err := m.DialDesktop(ctx, srv.URL, "agent-token")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(conn, hdr); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, int(hdr[1]&0x7f))
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != `{"t":"status"}` || !sawAuth {
		t.Fatalf("frame %q auth %v", buf, sawAuth)
	}
	if err := m.HoldDesktop(ctx, srv.URL, "agent-token", true); err != nil {
		t.Fatal(err)
	}
	if _, err := m.DialDesktop(ctx, "http://evil.example", "agent-token"); err != ErrGuest {
		t.Fatalf("bad edge %v", err)
	}
}

func TestHoldDesktopRejectsAClosedComputer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "The computer is not open.", http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	m, err := New(Options{Token: "do-token", InsecureEdge: true})
	if err != nil {
		t.Fatal(err)
	}
	err = m.HoldDesktop(t.Context(), srv.URL, "agent-token", false)
	if err != ErrGuest || strings.Contains(err.Error(), "agent-token") {
		t.Fatal(err)
	}
}
