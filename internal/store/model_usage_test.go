package store

import (
	"context"
	"testing"
	"time"
)

func TestModelUsageRecordAggregateAndIsolation(t *testing.T) {
	st := testStore(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	st.SetNow(func() time.Time { return now })
	ctx := context.Background()

	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 47`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("version 47 count = %d, err = %v", n, err)
	}

	owner := testUser(t, st)
	other := testUser(t, st)
	sec, err := st.CreateSection(ctx, owner.ID, "Work")
	if err != nil {
		t.Fatal(err)
	}
	agentA, _, err := st.CreateAgent(ctx, owner.ID, AgentInput{
		SectionID: sec.ID, Name: "Atlas", Title: "Helper", Status: "ready",
		Model: "openai-api/gpt-4o",
	})
	if err != nil {
		t.Fatal(err)
	}
	agentB, _, err := st.CreateAgent(ctx, owner.ID, AgentInput{
		SectionID: sec.ID, Name: "Nova", Title: "Helper", Status: "ready",
		Model: "anthropic-api/claude-sonnet-5-5",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Cross-user write is rejected.
	if err := st.RecordModelUsage(ctx, other.ID, ModelUsageInput{
		AgentID: agentA.ID, Provider: "openai-api", Model: "openai-api/gpt-4o",
		InputTokens: 100, OutputTokens: 50, CostMicro: 750, Status: 200,
	}); err != ErrNotFound {
		t.Fatalf("other user RecordModelUsage got %v, want ErrNotFound", err)
	}

	// Missing provider or model is rejected.
	if err := st.RecordModelUsage(ctx, owner.ID, ModelUsageInput{
		AgentID: agentA.ID, Provider: "", Model: "openai-api/gpt-4o",
	}); err != ErrInvalid {
		t.Fatalf("empty provider got %v, want ErrInvalid", err)
	}

	// Record calls across two timestamps and two agents.
	if err := st.RecordModelUsage(ctx, owner.ID, ModelUsageInput{
		AgentID: agentA.ID, RunID: "run-1", Provider: "openai-api", Model: "openai-api/gpt-4o",
		InputTokens: 1000, OutputTokens: 500, CacheReadTokens: 200, CostMicro: 7750, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(30 * time.Minute)
	if err := st.RecordModelUsage(ctx, owner.ID, ModelUsageInput{
		AgentID: agentA.ID, RunID: "run-2", Provider: "openai-api", Model: "openai-api/gpt-4o",
		InputTokens: 2000, OutputTokens: 1000, CacheReadTokens: 400, CostMicro: 15500, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordModelUsage(ctx, owner.ID, ModelUsageInput{
		AgentID: agentB.ID, Provider: "anthropic-api", Model: "anthropic-api/claude-sonnet-5-5",
		InputTokens: 500, OutputTokens: 300, CacheReadTokens: 100, CacheWriteTokens: 50, CostMicro: 6218, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}
	// Negative values clamp to zero.
	now = now.Add(2 * time.Hour)
	if err := st.RecordModelUsage(ctx, owner.ID, ModelUsageInput{
		AgentID: agentB.ID, Provider: "anthropic-api", Model: "anthropic-api/claude-sonnet-5-5",
		InputTokens: -5, OutputTokens: -2, CostMicro: -99, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}

	dayStart := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)

	// Per-agent query.
	rows, err := st.ModelUsageIn(ctx, owner.ID, agentA.ID, dayStart, dayEnd)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Calls != 2 || rows[0].InputTokens != 3000 || rows[0].OutputTokens != 1500 || rows[0].CacheReadTokens != 600 || rows[0].CostMicro != 23250 {
		t.Fatalf("agentA rows = %+v", rows)
	}

	// Account-wide query returns both agents.
	all, err := st.ModelUsageIn(ctx, owner.ID, "", dayStart, dayEnd)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("account rows len = %d, want 2: %+v", len(all), all)
	}

	// Window clipping excludes the later call when querying [10:00, 11:00).
	windowSpend, err := st.ModelSpendIn(ctx, owner.ID, "", time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC), time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if windowSpend != 23250+6218 {
		t.Fatalf("window spend = %d, want %d", windowSpend, 23250+6218)
	}

	// Cross-user reads return ErrNotFound for agent query and empty/zero for account query.
	if _, err := st.ModelUsageIn(ctx, other.ID, agentA.ID, dayStart, dayEnd); err != ErrNotFound {
		t.Fatalf("other user agent ModelUsageIn got %v, want ErrNotFound", err)
	}
	if _, err := st.ModelSpendIn(ctx, other.ID, agentA.ID, dayStart, dayEnd); err != ErrNotFound {
		t.Fatalf("other user agent ModelSpendIn got %v, want ErrNotFound", err)
	}
	otherRows, err := st.ModelUsageIn(ctx, other.ID, "", dayStart, dayEnd)
	if err != nil || len(otherRows) != 0 {
		t.Fatalf("other user account ModelUsageIn = %+v, err = %v", otherRows, err)
	}
	otherSpend, err := st.ModelSpendIn(ctx, other.ID, "", dayStart, dayEnd)
	if err != nil || otherSpend != 0 {
		t.Fatalf("other user account ModelSpendIn = %d, err = %v", otherSpend, err)
	}
}
