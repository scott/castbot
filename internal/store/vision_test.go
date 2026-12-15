package store

import (
	"context"
	"testing"
)

func TestAgentVisionSnapshotsToggleAndIsolation(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 50`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("version 50 count = %d, err = %v", n, err)
	}

	owner := testUser(t, st)
	other := testUser(t, st)
	agent := testAgent(t, st, owner.ID)

	// Default is off.
	on, err := st.AgentVisionSnapshots(ctx, owner.ID, agent.ID)
	if err != nil || on {
		t.Fatalf("default vision = (%v, %v), want (false, nil)", on, err)
	}

	// Cross-user read and write are rejected.
	if _, err := st.AgentVisionSnapshots(ctx, other.ID, agent.ID); err != ErrNotFound {
		t.Fatalf("other read got %v, want ErrNotFound", err)
	}
	if err := st.SetAgentVisionSnapshots(ctx, other.ID, agent.ID, true); err != ErrNotFound {
		t.Fatalf("other write got %v, want ErrNotFound", err)
	}

	// Owner enables and disables.
	if err := st.SetAgentVisionSnapshots(ctx, owner.ID, agent.ID, true); err != nil {
		t.Fatal(err)
	}
	on, err = st.AgentVisionSnapshots(ctx, owner.ID, agent.ID)
	if err != nil || !on {
		t.Fatalf("enabled vision = (%v, %v), want (true, nil)", on, err)
	}
	if err := st.SetAgentVisionSnapshots(ctx, owner.ID, agent.ID, false); err != nil {
		t.Fatal(err)
	}
	on, err = st.AgentVisionSnapshots(ctx, owner.ID, agent.ID)
	if err != nil || on {
		t.Fatalf("disabled vision = (%v, %v), want (false, nil)", on, err)
	}
}
