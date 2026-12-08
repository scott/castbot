package host

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestExportStateNamesAnUnreadablePath(t *testing.T) {
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unreadable memory/notes.md", http.StatusConflict)
	}))
	t.Cleanup(edge.Close)
	m := newTestClient(t, newScriptAPI(t, ""), "machine-token-for-tests")
	_, err := m.ExportState(context.Background(), edge.URL, "agent-token")
	var unread *Unreadable
	if !errors.As(err, &unread) || unread.Path != "memory/notes.md" {
		t.Fatal(err)
	}
}

func TestExportStateDropsABadUnreadablePath(t *testing.T) {
	bodies := []string{
		"unreadable memory/notes.md\nevil",
		"unreadable " + strings.Repeat("a", 181),
		"nope",
	}
	for _, body := range bodies {
		edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, body, http.StatusConflict)
		}))
		m := newTestClient(t, newScriptAPI(t, ""), "machine-token-for-tests")
		_, err := m.ExportState(context.Background(), edge.URL, "agent-token")
		edge.Close()
		var unread *Unreadable
		if !errors.As(err, &unread) || unread.Path != "" {
			t.Fatalf("%q %v", body, err)
		}
	}
}

func TestShareGuestReadPostsChmod(t *testing.T) {
	const token = "machine-token-for-tests"
	var calls int
	var auth, raw string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v2/microvms/vm-old/exec" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		auth = r.Header.Get("Authorization")
		buf, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		raw = string(buf)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"stdout":"","stderr":"","exit_code":1}`)
	}))
	t.Cleanup(srv.Close)
	m, err := New(Options{Token: token, BaseURL: srv.URL, Interval: time.Millisecond, RetryFor: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ShareGuestRead(context.Background(), "vm-old"); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || auth != "Bearer "+token {
		t.Fatalf("calls %d", calls)
	}
	if !strings.Contains(raw, "chmod -R g+rX /app/agent/memory /app/agent/workspace /app/.local") {
		t.Fatalf("body %s", raw)
	}
	before := calls
	for _, id := range []string{"", "pending", "vm/old"} {
		if err := m.ShareGuestRead(context.Background(), id); err == nil {
			t.Fatalf("accepted %q", id)
		}
	}
	if calls != before {
		t.Fatal("rejected id called exec")
	}
	denied := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusForbidden)
	}))
	t.Cleanup(denied.Close)
	blocked, err := New(Options{Token: token, BaseURL: denied.URL, Interval: time.Millisecond, RetryFor: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := blocked.ShareGuestRead(context.Background(), "vm-old"); err == nil {
		t.Fatal("403 accepted")
	}
}
