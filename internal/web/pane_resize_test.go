package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/scott/castbot/internal/store"
)

func TestPaneResizeMarkupAndAssets(t *testing.T) {
	h := newHarness(t)
	ip := "203.0.113.145:9"
	user, secret := h.account("pane-resize@example.com", "Alex Rivera", "correct-horse-1")
	h.login("pane-resize@example.com", "correct-horse-1", secret, ip, false)

	ctx := context.Background()
	secs, err := h.st.ListSections(ctx, user.ID)
	if err != nil || len(secs) == 0 {
		t.Fatalf("list sections: %v", err)
	}
	var agentSec string
	for _, s := range secs {
		if s.Kind == "agents" {
			agentSec = s.ID
			break
		}
	}
	atlas, _, err := h.st.CreateAgent(ctx, user.ID, store.AgentInput{
		SectionID: agentSec, Name: "Atlas", Title: "Ops helper",
		Model: "digitalocean/deepseek-v3.2", Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}

	code, body, _ := h.do(http.MethodGet, "/agents/"+atlas.ID+"?panel=agent", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /agents/%s?panel=agent status %d", atlas.ID, code)
	}
	for _, want := range []string{
		`id="pane-resizer"`,
		`class="pane-resizer dt-only"`,
		`aria-label="Resize agent panel"`,
		`aria-valuemin="300"`,
		`aria-valuemax="760"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("agent page missing %q", want)
		}
	}

	code, css, _ := h.do(http.MethodGet, staticHref("castbot.css"), "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("GET castbot.css status %d", code)
	}
	for _, want := range []string{
		".app.with-pane { --pane-w: var(--pane-w-user, 400px);",
		".app.with-pane.wide-pane { --pane-w: var(--pane-w-user, 540px);",
		".app.with-pane:not(.wide-pane) { --pane-w: var(--pane-w-user, 480px); }",
		".app.pane-w-300 { --pane-w-user: 300px; }",
		".app.pane-w-760 { --pane-w-user: 760px; }",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("castbot.css missing %q", want)
		}
	}

	code, js, _ := h.do(http.MethodGet, staticHref("app.js"), "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("GET app.js status %d", code)
	}
	for _, want := range []string{
		"castbot.paneWidth",
		"pane-resizer",
		"readStoredPaneWidth",
		"bindPaneResizer",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js missing %q", want)
		}
	}
}
