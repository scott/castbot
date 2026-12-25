package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/scott/castbot/internal/store"
)

func TestSidebarCollapseMarkupAndAssets(t *testing.T) {
	h := newHarness(t)
	ip := "203.0.113.144:9"
	user, secret := h.account("sb-collapse@example.com", "Alex Rivera", "correct-horse-1")
	h.login("sb-collapse@example.com", "correct-horse-1", secret, ip, false)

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
	pip, _, err := h.st.CreateAgent(ctx, user.ID, store.AgentInput{
		SectionID: agentSec, Name: "Pip", Title: "Researcher",
		Model: "digitalocean/deepseek-v3.2", Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	grp, err := h.st.CreateGroup(ctx, user.ID, "Standup", []string{atlas.ID, pip.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}

	code, body, _ := h.do(http.MethodGet, "/agents/"+atlas.ID, "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /agents/%s status %d", atlas.ID, code)
	}
	for _, want := range []string{
		`data-sb-toggle`,
		`id="sb-resizer"`,
		`aria-label="Resize sidebar"`,
		`aria-expanded="true"`,
		`aria-label="Collapse sidebar"`,
		`title="Collapse sidebar"`,
		`data-name="Atlas" title="Atlas"`,
		`data-name="Pip" title="Pip"`,
		`href="/groups/` + grp.ID + `" title="Standup"`,
		`title="castbot home"`,
		`title="New agent"`,
		`title="Documentation"`,
		`title="Account and settings"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("agent page sidebar missing %q", want)
		}
	}

	code, css, _ := h.do(http.MethodGet, staticHref("castbot.css"), "", ip, nil)
	if code != http.StatusOK || !strings.Contains(css, "html.sb-collapsed { --sb-w: 72px; }") || !strings.Contains(css, ".sb-resizer") {
		t.Fatalf("castbot.css missing collapsed/resizable sidebar rules (code %d)", code)
	}

	code, js, _ := h.do(http.MethodGet, staticHref("app.js"), "", ip, nil)
	if code != http.StatusOK || !strings.Contains(js, "castbot.sidebar") || !strings.Contains(js, "castbot.sidebarWidth") || !strings.Contains(js, "data-sb-toggle") || !strings.Contains(js, "sb-resizer") {
		t.Fatalf("app.js missing sidebar collapse/resize persistence (code %d)", code)
	}
}
