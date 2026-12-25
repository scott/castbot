package store

import (
	"context"
	"errors"
	"testing"
)

func TestAgentAndVMHostKindPersistenceAndIsolation(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	u1, err := st.CreateUser(ctx, NewUser{Email: "alice@example.com", DisplayName: "Alice", Workspace: "W1", PasswordHash: "h1", Theme: "dark"})
	if err != nil {
		t.Fatal(err)
	}
	u2, err := st.CreateUser(ctx, NewUser{Email: "bob@example.com", DisplayName: "Bob", Workspace: "W2", PasswordHash: "h2", Theme: "dark"})
	if err != nil {
		t.Fatal(err)
	}
	sec1, err := st.SystemSection(ctx, u1.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}

	// Reject unknown host_kind on create.
	if _, _, err := st.CreateAgent(ctx, u1.ID, AgentInput{
		SectionID: sec1.ID, Name: "BadHost", Model: "m", HostKind: "kubernetes",
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for bad host_kind, got %v", err)
	}

	// Create one MicroVM agent and one Docker agent.
	microAgent, _, err := st.CreateAgent(ctx, u1.ID, AgentInput{
		SectionID: sec1.ID, Name: "CloudBot", Model: "m", Size: "2:4096", HostKind: HostKindMicroVM,
	})
	if err != nil {
		t.Fatal(err)
	}
	dockerAgent, _, err := st.CreateAgent(ctx, u1.ID, AgentInput{
		SectionID: sec1.ID, Name: "LocalBot", Model: "m", Size: "0:0", HostKind: HostKindDocker,
	})
	if err != nil {
		t.Fatal(err)
	}
	if microAgent.HostKind != HostKindMicroVM || dockerAgent.HostKind != HostKindDocker {
		t.Fatalf("unexpected host kinds: micro=%q docker=%q", microAgent.HostKind, dockerAgent.HostKind)
	}

	// Legacy agent with empty HostKind gets backfilled by BeginVMOnHost.
	legacyAgent, _, err := st.CreateAgent(ctx, u1.ID, AgentInput{
		SectionID: sec1.ID, Name: "LegacyBot", Model: "m",
	})
	if err != nil {
		t.Fatal(err)
	}
	if legacyAgent.HostKind != "" {
		t.Fatalf("expected empty legacy host kind, got %q", legacyAgent.HostKind)
	}
	if _, err := st.BeginVMOnHost(ctx, u1.ID, legacyAgent.ID, "castbot-legacy", "img:1", HostKindDocker); err != nil {
		t.Fatal(err)
	}
	legacyFresh, err := st.GetAgent(ctx, u1.ID, legacyAgent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if legacyFresh.HostKind != HostKindDocker {
		t.Fatalf("expected legacy agent host_kind backfilled to docker, got %q", legacyFresh.HostKind)
	}

	// Cross-user isolation on SetAgentHostKind.
	if err := st.SetAgentHostKind(ctx, u2.ID, microAgent.ID, HostKindDocker); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-user SetAgentHostKind, got %v", err)
	}

	// BeginVM inherits agent.HostKind and RunningVMs / ListLiveVMs / SwitchReplacement preserve it.
	if _, err := st.BeginVM(ctx, u1.ID, dockerAgent.ID, "castbot-local", "img:1"); err != nil {
		t.Fatal(err)
	}
	if err := st.FinishVM(ctx, u1.ID, dockerAgent.ID, "ctr-123", "http://127.0.0.1:49001", "running", ""); err != nil {
		t.Fatal(err)
	}
	boot, err := st.IssueBootstrap(ctx, u1.ID, dockerAgent.ID)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := st.ExchangeBootstrap(ctx, dockerAgent.ID, boot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PlaceVMToken(ctx, dockerAgent.ID, tok); err != nil {
		t.Fatal(err)
	}
	vm, err := st.LiveVM(ctx, u1.ID, dockerAgent.ID)
	if err != nil || vm.HostKind != HostKindDocker {
		t.Fatalf("LiveVM host_kind=%q err=%v", vm.HostKind, err)
	}
	summaries, err := st.ListLiveVMs(ctx, u1.ID)
	if err != nil || summaries[dockerAgent.ID].HostKind != HostKindDocker {
		t.Fatalf("ListLiveVMs host_kind=%q err=%v", summaries[dockerAgent.ID].HostKind, err)
	}
	running, err := st.RunningVMs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	foundDocker := false
	for _, r := range running {
		if r.AgentID == dockerAgent.ID && r.HostKind == HostKindDocker {
			foundDocker = true
		}
	}
	if !foundDocker {
		t.Fatalf("RunningVMs did not return docker host_kind: %+v", running)
	}

	// Replacement preserves host_kind on the new agent_vms row.
	row, _, err := st.BeginReplacement(ctx, u1.ID, dockerAgent.ID, "web:alice@example.com", "img:2", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.NoteReplacementMachine(ctx, u1.ID, row.ID, "ctr-456", "http://127.0.0.1:49002", "castbot-local-r1"); err != nil {
		t.Fatal(err)
	}
	if err := st.SwitchReplacement(ctx, u1.ID, row.ID, "tok-new", "v1", ""); err != nil {
		t.Fatal(err)
	}
	switched, err := st.LiveVM(ctx, u1.ID, dockerAgent.ID)
	if err != nil || switched.HostKind != HostKindDocker || switched.MicroVMID != "ctr-456" {
		t.Fatalf("switched VM lost host_kind: %+v err=%v", switched, err)
	}
}
