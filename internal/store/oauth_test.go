package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/scott/castbot/internal/connect"
)

func TestOAuthStateIsUserScoped(t *testing.T) {
	s := connectStore(t)
	ctx := context.Background()
	owner := makeUser(t, s, "ada@example.com", "Ada")
	other := makeUser(t, s, "bea@example.com", "Bea")
	expiry := s.Now().Add(10 * time.Minute)
	id, err := s.CreateOAuthState(ctx, owner.ID, connect.GitHub, "verifier-test-value", expiry)
	if err != nil || id == "" {
		t.Fatal(err)
	}
	var ws, uid, connection, verifier string
	if err := s.db.QueryRow(`SELECT workspace_id, user_id, connection, verifier FROM oauth_states WHERE id = ?`, id).Scan(&ws, &uid, &connection, &verifier); err != nil {
		t.Fatal(err)
	}
	if ws != owner.WorkspaceID || uid != owner.ID || connection != connect.GitHub || verifier != "verifier-test-value" {
		t.Fatalf("%s %s %s %s", ws, uid, connection, verifier)
	}
	if _, _, err := s.TakeOAuthState(ctx, other.ID, id); err != ErrNotFound {
		t.Fatal(err)
	}
	gotConn, gotVerifier, err := s.TakeOAuthState(ctx, owner.ID, id)
	if err != nil || gotConn != connect.GitHub || gotVerifier != "verifier-test-value" {
		t.Fatal(err)
	}
	if _, _, err := s.TakeOAuthState(ctx, owner.ID, id); err != ErrNotFound {
		t.Fatal("reused")
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM oauth_states WHERE id = ?`, id).Scan(&n); err != nil || n != 0 {
		t.Fatal(n)
	}
}

func TestOAuthStateExpiryDoesNotDeleteAnotherUser(t *testing.T) {
	s := connectStore(t)
	ctx := context.Background()
	owner := makeUser(t, s, "ada@example.com", "Ada")
	other := makeUser(t, s, "bea@example.com", "Bea")
	past := s.Now().Add(-time.Minute)
	otherID, err := s.CreateOAuthState(ctx, other.ID, connect.GitHub, "verifier-test-value", past)
	if err != nil {
		t.Fatal(err)
	}
	live, err := s.CreateOAuthState(ctx, owner.ID, connect.GitHub, "verifier-live", s.Now().Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.TakeOAuthState(ctx, owner.ID, otherID); err != ErrNotFound {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM oauth_states WHERE id = ?`, otherID).Scan(&n); err != nil || n != 1 {
		t.Fatal("other row")
	}
	if _, _, err := s.TakeOAuthState(ctx, other.ID, otherID); err != ErrNotFound {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM oauth_states WHERE id = ?`, otherID).Scan(&n); err != nil || n != 0 {
		t.Fatal("expired row stayed")
	}
	conn, verifier, err := s.TakeOAuthState(ctx, owner.ID, live)
	if err != nil || conn != connect.GitHub || verifier != "verifier-live" {
		t.Fatal(err)
	}
	ownPast, err := s.CreateOAuthState(ctx, owner.ID, connect.GitHub, "", s.Now().Add(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.TakeOAuthState(ctx, owner.ID, ownPast); err != ErrNotFound {
		t.Fatal("expired")
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM oauth_states WHERE user_id = ?`, owner.ID).Scan(&n); err != nil || n != 0 {
		t.Fatal(n)
	}
}

func TestResolvePendingSecretRequests(t *testing.T) {
	s := connectStore(t)
	ctx := context.Background()
	owner := makeUser(t, s, "ada@example.com", "Ada")
	other := makeUser(t, s, "bea@example.com", "Bea")
	sec, err := s.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, _, err := s.CreateAgent(ctx, owner.ID, AgentInput{SectionID: sec.ID, Name: "Atlas", Title: "Helper", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	otherSec, err := s.SystemSection(ctx, other.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	otherAgent, _, err := s.CreateAgent(ctx, other.ID, AgentInput{SectionID: otherSec.ID, Name: "Bea", Title: "Helper", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	row, _, err := s.CreateSecretRequest(ctx, owner.ID, agent.ID, "", "", connect.GitHub, "ship the notes", s.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	otherRow, _, err := s.CreateSecretRequest(ctx, other.ID, otherAgent.ID, "", "", connect.GitHub, "leave this", s.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	agents, err := s.ResolvePendingSecretRequests(ctx, owner.ID, connect.GitHub)
	if err != nil || len(agents) != 1 || agents[0] != agent.ID {
		t.Fatalf("%v %v", agents, err)
	}
	got, err := s.GetSecretRequest(ctx, owner.ID, row.ID)
	if err != nil || got.Status != "saved" {
		t.Fatal(got.Status)
	}
	again, err := s.ResolvePendingSecretRequests(ctx, owner.ID, connect.GitHub)
	if err != nil || len(again) != 0 {
		t.Fatal(again)
	}
	kept, err := s.GetSecretRequest(ctx, other.ID, otherRow.ID)
	if err != nil || kept.Status != "pending" {
		t.Fatal(kept.Status)
	}
	packed, ok := connect.JoinOAuth("access-test-value", "refresh-test-value", time.Time{}, "")
	if !ok {
		t.Fatal("pack")
	}
	if _, err := s.SaveConnectionSecret(ctx, owner.ID, connect.GitHub, packed); err != nil {
		t.Fatal(err)
	}
	saved, err := s.ConnectionValue(ctx, owner.ID, connect.GitHub)
	if err != nil || saved != packed || !strings.HasPrefix(saved, "oauth.v1\n") {
		t.Fatal("vault")
	}
	if _, err := s.SaveConnectionSecret(ctx, owner.ID, connect.GitHub, "oauth.v1\n{"); err == nil {
		t.Fatal("broken oauth")
	}
	if _, err := s.SaveConnectionSecret(ctx, owner.ID, connect.GitHub, "has\nline"); err == nil {
		t.Fatal("newline")
	}
	audits, err := s.ListAudit(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, audit := range audits {
		if strings.Contains(audit.Detail, "access-test-value") || strings.Contains(audit.Detail, "refresh-test-value") {
			t.Fatal(audit.Detail)
		}
	}
}
