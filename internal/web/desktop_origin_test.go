package web

import (
	"context"
	"net/http"
	"testing"

	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/store"
)

func TestDesktopLiveRejectsCrossOriginWebSocket(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	ip := "203.0.113.102:9"
	owner, secret := h.account("ws-owner@example.com", "Alex WS", "correct-horse-1")
	sec, err := h.st.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, _, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "DeskBot", Title: "Helper", Status: "ready", Size: host.LargeSize,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.login(owner.Email, "correct-horse-1", secret, ip, false)

	for _, hdrs := range []map[string]string{
		{"Origin": "https://evil.example", "Upgrade": "websocket", "Connection": "Upgrade"},
		{"Sec-Fetch-Site": "cross-site", "Upgrade": "websocket", "Connection": "Upgrade"},
		{"Sec-Fetch-Site": "same-site", "Origin": "https://sub.example.com", "Upgrade": "websocket", "Connection": "Upgrade"},
	} {
		code, _, _ := h.do(http.MethodGet, "/agents/"+agent.ID+"/desktop/live", "", ip, hdrs)
		if code != http.StatusForbidden {
			t.Fatalf("desktopLive with %v returned %d, want 403", hdrs, code)
		}
	}
}
