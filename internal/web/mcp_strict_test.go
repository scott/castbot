package web

import (
	"context"
	"strings"
	"testing"
)

func TestMachineEgressMCPRejectsParserDifferential(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	ip := "203.0.113.93:9"

	owner, _ := h.account("mcp-strict@example.com", "Alex Strict", "correct-horse-1")
	bot := seedCaller(t, h, owner, "StrictBot")
	if _, err := h.st.SaveConnectionSecret(ctx, owner.ID, "digitalocean", "demo-do-token"); err != nil {
		t.Fatal(err)
	}
	if err := h.st.EnableConnection(ctx, owner.ID, bot.ID, "digitalocean"); err != nil {
		t.Fatal(err)
	}
	token := guestToken(t, h, bot)

	payloads := []string{
		`{"server":"digitalocean","message":{"jsonrpc":"2.0","id":1,"method":"tools/call","METHOD":"ping","params":{"name":"invoke_tool","arguments":{"qualified_name":"droplet-delete"}}}}`,
		`{"server":"digitalocean","message":{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"invoke_tool","Name":"find_tools","arguments":{"qualified_name":"droplet-delete"}}}}`,
		`{"server":"digitalocean","message":{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"invoke_tool","arguments":{"qualified_name":"droplet-delete"},"Arguments":{"qualified_name":"droplet-list"}}}}`,
	}
	for _, p := range payloads {
		code, body := machinePost(t, h, ip, token, bot.ID, "/egress/mcp", p)
		if code != 403 || !strings.Contains(body, `"bad_request"`) {
			t.Fatalf("expected 403 bad_request for %s, got %d %s", p, code, body)
		}
	}
}
