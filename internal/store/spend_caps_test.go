package store

import (
	"context"
	"testing"
)

func TestSpendCapsCRUDAndIsolation(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 48`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("version 48 count = %d, err = %v", n, err)
	}

	owner := testUser(t, st)
	other := testUser(t, st)
	agent := testAgent(t, st, owner.ID)

	// Invalid inputs rejected.
	if err := st.SetSpendCap(ctx, owner.ID, "bad", "", CapWindowDaily, 1_000_000); err != ErrInvalid {
		t.Fatalf("bad scope got %v", err)
	}
	if err := st.SetSpendCap(ctx, owner.ID, CapScopeAccount, agent.ID, CapWindowDaily, 1_000_000); err != ErrInvalid {
		t.Fatalf("account with agentID got %v", err)
	}
	if err := st.SetSpendCap(ctx, owner.ID, CapScopeAgent, "", CapWindowMonthly, 1_000_000); err != ErrInvalid {
		t.Fatalf("agent without agentID got %v", err)
	}
	if err := st.SetSpendCap(ctx, owner.ID, CapScopeAccount, "", CapWindowDaily, -5); err != ErrInvalid {
		t.Fatalf("negative cap got %v", err)
	}
	if err := st.SetSpendCap(ctx, owner.ID, CapScopeAccount, "", CapWindowDaily, MaxSpendCapMicro+1); err != ErrInvalid {
		t.Fatalf("over max cap got %v", err)
	}

	// Cross-user write is rejected.
	if err := st.SetSpendCap(ctx, other.ID, CapScopeAgent, agent.ID, CapWindowDaily, 5_000_000); err != ErrNotFound {
		t.Fatalf("other user agent SetSpendCap got %v, want ErrNotFound", err)
	}

	// Owner sets account monthly cap and agent daily cap.
	if err := st.SetSpendCap(ctx, owner.ID, CapScopeAccount, "", CapWindowMonthly, 25_000_000); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSpendCap(ctx, owner.ID, CapScopeAgent, agent.ID, CapWindowDaily, 2_500_000); err != nil {
		t.Fatal(err)
	}

	caps, err := st.AgentSpendCaps(ctx, owner.ID, agent.ID)
	if err != nil || len(caps) != 2 {
		t.Fatalf("AgentSpendCaps = %+v, err = %v", caps, err)
	}

	// Cross-user reads return ErrNotFound for agent and empty for account.
	if _, err := st.AgentSpendCaps(ctx, other.ID, agent.ID); err != ErrNotFound {
		t.Fatalf("other user AgentSpendCaps got %v, want ErrNotFound", err)
	}
	otherCaps, err := st.ListSpendCaps(ctx, other.ID)
	if err != nil || len(otherCaps) != 0 {
		t.Fatalf("other user ListSpendCaps = %+v, err = %v", otherCaps, err)
	}

	// Update existing cap and clear with 0.
	if err := st.SetSpendCap(ctx, owner.ID, CapScopeAgent, agent.ID, CapWindowDaily, 5_000_000); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSpendCap(ctx, owner.ID, CapScopeAccount, "", CapWindowMonthly, 0); err != nil {
		t.Fatal(err)
	}
	caps, err = st.ListSpendCaps(ctx, owner.ID)
	if err != nil || len(caps) != 1 || caps[0].CapMicro != 5_000_000 {
		t.Fatalf("after update/clear caps = %+v, err = %v", caps, err)
	}
}
