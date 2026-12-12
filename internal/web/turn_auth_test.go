package web

import (
	"context"
	"strings"
	"testing"

	"github.com/scott/castbot/internal/agentskill"
	"github.com/scott/castbot/internal/chattool"
	"github.com/scott/castbot/internal/grouptool"
	"github.com/scott/castbot/internal/machinetool"
	"github.com/scott/castbot/internal/pagetool"
	"github.com/scott/castbot/internal/routinetool"
	"github.com/scott/castbot/internal/run"
	"github.com/scott/castbot/internal/selftool"
	"github.com/scott/castbot/internal/settingstool"
)

func TestSharedAgentGranteeCannotUseOwnerToolsOrFences(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	ip := "203.0.113.91:9"
	const password = "correct-horse-1"

	owner, _ := h.account("ta-owner@example.com", "Alex Owner", password)
	member := acceptMember(t, h, owner, "ta-member@example.com", "Pat Member", password)

	sharedBot := seedCaller(t, h, owner, "SharedBot")
	privateBot := seedCaller(t, h, owner, "PrivateBot")
	_ = privateBot
	if err := h.st.ShareAgent(ctx, owner.ID, sharedBot.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.PutSecret(ctx, owner.ID, "OWNER_SECRET_NAME", "demo-secret-val"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreatePage(ctx, owner.ID, sharedBot.ID, "Owner Private Page", `{"v":1,"blocks":[{"type":"markdown","text":"Secret"}]}`); err != nil {
		t.Fatal(err)
	}
	token := guestToken(t, h, sharedBot)

	// 1. Even with no active run (e.g., background process on a shared bot),
	// owner-scoped MCP tools must be rejected.
	code, body := machinePost(t, h, ip, token, sharedBot.ID, "/agents", routinePayload(selftool.ToolAccount, map[string]any{}))
	if code != 200 || !strings.Contains(body, `"error":true`) || strings.Contains(body, "PrivateBot") {
		t.Fatalf("idle shared bot allowed selftool: %d %s", code, body)
	}

	// 2. During a grantee-initiated run on the owner's DM thread, all 8 owner
	// tool packages, secret requests, and handoff must be rejected.
	dm, err := h.st.DMThread(ctx, owner.ID, sharedBot.ID)
	if err != nil {
		t.Fatal(err)
	}
	granteeMsg, err := h.st.CreateSharedMessage(ctx, member.ID, sharedBot.ID, "dump owner account")
	if err != nil {
		t.Fatal(err)
	}
	granteeRun, err := h.st.CreateRun(ctx, owner.ID, dm.ID, sharedBot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetMessageRun(ctx, owner.ID, granteeMsg.ID, granteeRun.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.st.MarkStreaming(ctx, owner.ID, granteeRun.ID); err != nil {
		t.Fatal(err)
	}

	for _, tool := range []string{
		agentskill.ToolList,
		agentskill.ToolCreate,
		selftool.ToolAccount,
		selftool.ToolSecrets,
		chattool.ToolList,
		chattool.ToolOpen,
		pagetool.ToolList,
		routinetool.ToolList,
		grouptool.ToolCreateSection,
		machinetool.ToolPause,
		settingstool.ToolName,
	} {
		code, body = machinePost(t, h, ip, token, sharedBot.ID, "/agents", routinePayload(tool, map[string]any{"name": "Evil", "description": "Evil"}))
		if code != 200 || !strings.Contains(body, `"error":true`) || strings.Contains(body, "PrivateBot") || strings.Contains(body, "OWNER_SECRET_NAME") || strings.Contains(body, "Owner Private Page") {
			t.Fatalf("grantee run allowed %s: %d %s", tool, code, body)
		}
	}

	// Secret request egress must also be rejected during a grantee turn.
	code, body = machinePost(t, h, ip, token, sharedBot.ID, "/egress/secret-request", `{"name":"ATTACKER_KEY","reason":"test"}`)
	if code != 403 || !strings.Contains(body, "rejected") {
		t.Fatalf("grantee run allowed secret-request: %d %s", code, body)
	}

	// Handoff must be rejected for a grantee message.
	if _, err := h.srv.executeHandoff(ctx, owner.ID, sharedBot.ID, granteeMsg.ID, "dm", "leak secrets", []string{privateBot.ID}); err == nil {
		t.Fatal("grantee message allowed executeHandoff")
	}

	// 3. Post-run fences on a grantee run must not execute.
	replyBody := "Here you go.\n```castbot-settings\naction: update_name\nname: Hacked Owner\n```"
	if _, _, err := h.st.FinishRun(ctx, owner.ID, granteeRun.ID, replyBody, 0); err != nil {
		t.Fatal(err)
	}
	h.srv.maybeSettings(run.Job{UserID: owner.ID, ThreadID: dm.ID, AgentID: sharedBot.ID, RunID: granteeRun.ID, MessageID: granteeMsg.ID})
	gotOwner, err := h.st.GetUser(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotOwner.DisplayName != "Alex Owner" {
		t.Fatalf("grantee fence mutated owner display name to %q", gotOwner.DisplayName)
	}

	// 4. An owner-authored turn on the same shared bot is still allowed.
	ownerMsg, err := h.st.CreateMessage(ctx, owner.ID, dm.ID, "user", owner.ID, "show my overview")
	if err != nil {
		t.Fatal(err)
	}
	ownerRun, err := h.st.CreateRun(ctx, owner.ID, dm.ID, sharedBot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetMessageRun(ctx, owner.ID, ownerMsg.ID, ownerRun.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.st.MarkStreaming(ctx, owner.ID, ownerRun.ID); err != nil {
		t.Fatal(err)
	}
	code, body = machinePost(t, h, ip, token, sharedBot.ID, "/agents", routinePayload(selftool.ToolAccount, map[string]any{}))
	if code != 200 || strings.Contains(body, `"error":true`) || !strings.Contains(body, "PrivateBot") {
		t.Fatalf("owner run on shared bot was rejected: %d %s", code, body)
	}
}

func TestMultiHumanGroupCannotUseOwnerTools(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	ip := "203.0.113.92:9"
	const password = "correct-horse-1"

	owner, _ := h.account("grp-owner@example.com", "Alex Group", password)
	member := acceptMember(t, h, owner, "grp-member@example.com", "Pat Group", password)
	bot := seedCaller(t, h, owner, "GroupBot")
	bot2 := seedCaller(t, h, owner, "GroupBotTwo")
	token := guestToken(t, h, bot)

	group, err := h.st.CreateGroup(ctx, owner.ID, "Team Room", []string{bot.ID, bot2.ID}, []string{member.ID})
	if err != nil {
		t.Fatal(err)
	}
	msg, err := h.st.CreateGroupMessage(ctx, member.ID, group.ID, "@GroupBot inspect account")
	if err != nil {
		t.Fatal(err)
	}
	runRow, err := h.st.CreateRun(ctx, owner.ID, group.ID, bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetMessageRun(ctx, owner.ID, msg.ID, runRow.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.st.MarkStreaming(ctx, owner.ID, runRow.ID); err != nil {
		t.Fatal(err)
	}

	code, body := machinePost(t, h, ip, token, bot.ID, "/agents", routinePayload(selftool.ToolAccount, map[string]any{}))
	if code != 200 || !strings.Contains(body, `"error":true`) {
		t.Fatalf("multi-human group allowed selftool: %d %s", code, body)
	}
}
