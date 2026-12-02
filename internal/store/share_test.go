package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/scott/castbot/internal/auth"
)

func TestAgentShares(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 15, 4, 5, 0, time.UTC)
	s.SetNow(func() time.Time { return now })
	owner := makeUser(t, s, "owner-share@example.com", "Alex Rivera")
	other := makeUser(t, s, "other-share@example.com", "Blair Quinn")
	pip := acceptMember(t, s, owner, "pip-share@example.com", "Pip Lane")
	quinn := acceptMember(t, s, owner, "quinn-share@example.com", "Quinn Hale")
	sec, err := s.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, dm, err := s.CreateAgent(ctx, owner.ID, AgentInput{SectionID: sec.ID, Name: "Atlas", Title: "Helper", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	var sectionID string
	var position int
	if err := s.db.QueryRow(`SELECT section_id, position FROM agents WHERE id = ?`, agent.ID).Scan(&sectionID, &position); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchAgentUse(ctx, owner.ID, agent.ID); err != nil {
		t.Fatal(err)
	}
	ownerUsed := agentLastUsed(t, s, agent.ID)
	if ownerUsed == "" {
		t.Fatal("owner use was not recorded")
	}
	run, err := s.CreateRun(ctx, owner.ID, dm.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.TeamAccess(ctx, pip.ID, agent.ID); err != ErrNotFound {
		t.Fatalf("access before grant %v", err)
	}
	if _, err := s.TeamDM(ctx, pip.ID, agent.ID); err != ErrNotFound {
		t.Fatalf("dm before grant %v", err)
	}
	if _, _, _, err := s.TeamRun(ctx, pip.ID, run.ID); err != ErrNotFound {
		t.Fatalf("run before grant %v", err)
	}
	if _, _, _, err := s.TeamRun(ctx, pip.ID, "missing-run"); err != ErrNotFound {
		t.Fatalf("missing run %v", err)
	}
	if err := s.ShareAgent(ctx, owner.ID, agent.ID, pip.ID); err != nil {
		t.Fatal(err)
	}
	if n := shareLineCount(t, s, owner.ID, dm.ID); n != 1 {
		t.Fatalf("grant lines %d", n)
	}
	if n := auditCount(t, s, owner.ID, "share.granted"); n != 1 {
		t.Fatalf("grant audits %d", n)
	}
	var detail, target, actor string
	if err := s.db.QueryRow(`SELECT detail_json, target, actor_id FROM audit_log WHERE user_id = ? AND action = 'share.granted'`, owner.ID).Scan(&detail, &target, &actor); err != nil {
		t.Fatal(err)
	}
	if detail != `{"member_id":"`+pip.ID+`"}` || target != "agent:"+agent.ID || actor != owner.ID {
		t.Fatalf("audit %q %q %q", detail, target, actor)
	}
	notice := shareBodies(t, s, owner.ID, dm.ID)
	if len(notice) != 1 || notice[0].body != "Pip Lane can now use this chat." || notice[0].kind != "system" || notice[0].author != owner.ID || notice[0].origin != "share" || notice[0].user != owner.ID {
		t.Fatalf("notice %#v", notice)
	}
	if err := s.ShareAgent(ctx, owner.ID, agent.ID, pip.ID); err != nil {
		t.Fatal(err)
	}
	if n := shareLineCount(t, s, owner.ID, dm.ID); n != 1 {
		t.Fatalf("repeat grant lines %d", n)
	}
	if n := auditCount(t, s, owner.ID, "share.granted"); n != 1 {
		t.Fatalf("repeat grant audits %d", n)
	}
	if err := s.RevokeShare(ctx, owner.ID, agent.ID, quinn.ID); err != nil {
		t.Fatal(err)
	}
	if n := shareLineCount(t, s, owner.ID, dm.ID); n != 1 {
		t.Fatalf("revoke missing lines %d", n)
	}
	if n := auditCount(t, s, owner.ID, "share.revoked"); n != 0 {
		t.Fatalf("revoke missing audits %d", n)
	}
	if err := s.ShareAgent(ctx, pip.ID, agent.ID, quinn.ID); err != ErrNotFound {
		t.Fatalf("member grant %v", err)
	}
	if err := s.ShareAgent(ctx, other.ID, agent.ID, pip.ID); err != ErrNotFound {
		t.Fatalf("outsider grant %v", err)
	}
	if err := s.SetAgentShares(ctx, pip.ID, agent.ID, []string{quinn.ID}); err != ErrNotFound {
		t.Fatalf("member set %v", err)
	}
	if err := s.ShareAgent(ctx, owner.ID, agent.ID, other.ID); err != ErrInvalid {
		t.Fatalf("other workspace %v", err)
	}
	if err := s.ShareAgent(ctx, owner.ID, agent.ID, owner.ID); err != ErrInvalid {
		t.Fatalf("self grant %v", err)
	}
	inv, _, err := s.CreateInvite(ctx, owner.ID, "pending-share@example.com", "Pending")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ShareAgent(ctx, owner.ID, agent.ID, inv.ID); err != ErrInvalid {
		t.Fatalf("pending invite %v", err)
	}
	if err := s.SetAgentShares(ctx, owner.ID, agent.ID, []string{pip.ID, other.ID}); err != ErrInvalid {
		t.Fatalf("set with outsider %v", err)
	}
	shares, err := s.ListShares(ctx, owner.ID, agent.ID)
	if err != nil || len(shares) != 1 || shares[0].MemberID != pip.ID || shares[0].UserID != owner.ID {
		t.Fatalf("shares after bad set %#v %v", shares, err)
	}
	if n := shareLineCount(t, s, owner.ID, dm.ID); n != 1 {
		t.Fatalf("lines after rejected grants %d", n)
	}
	if err := s.SetAgentShares(ctx, owner.ID, agent.ID, []string{pip.ID, quinn.ID}); err != nil {
		t.Fatal(err)
	}
	if n := shareLineCount(t, s, owner.ID, dm.ID); n != 2 {
		t.Fatalf("second grant lines %d", n)
	}
	shares, err = s.ListShares(ctx, owner.ID, agent.ID)
	if err != nil || len(shares) != 2 {
		t.Fatalf("two shares %#v %v", shares, err)
	}
	linesBefore := shareLineCount(t, s, owner.ID, dm.ID)
	auditsBefore := auditCount(t, s, owner.ID, "share.granted") + auditCount(t, s, owner.ID, "share.revoked")
	if err := s.SetAgentShares(ctx, owner.ID, agent.ID, []string{quinn.ID, pip.ID, pip.ID}); err != nil {
		t.Fatal(err)
	}
	if shareLineCount(t, s, owner.ID, dm.ID) != linesBefore || auditCount(t, s, owner.ID, "share.granted")+auditCount(t, s, owner.ID, "share.revoked") != auditsBefore {
		t.Fatal("matching set wrote a row")
	}
	shared, err := s.ListSharedAgents(ctx, pip.ID)
	if err != nil || len(shared) != 1 || shared[0].ID != agent.ID || shared[0].UserID != owner.ID || shared[0].SectionID != "" || shared[0].Position != 0 {
		t.Fatalf("pip list %#v %v", shared, err)
	}
	if shared[0].Name != "Atlas" {
		t.Fatalf("name %q", shared[0].Name)
	}
	none, err := s.ListSharedAgents(ctx, other.ID)
	if err != nil || len(none) != 0 {
		t.Fatalf("outsider list %#v %v", none, err)
	}
	if _, err := s.ListShares(ctx, pip.ID, agent.ID); err != ErrNotFound {
		t.Fatalf("member list shares %v", err)
	}
	ownerUser, gotAgent, err := s.TeamAccess(ctx, pip.ID, agent.ID)
	if err != nil || ownerUser.ID != owner.ID || gotAgent.ID != agent.ID || gotAgent.UserID != owner.ID {
		t.Fatalf("access %#v %#v %v", ownerUser, gotAgent, err)
	}
	thread, err := s.TeamDM(ctx, pip.ID, agent.ID)
	if err != nil || thread.ID != dm.ID || thread.UserID != owner.ID || thread.Kind != "dm" {
		t.Fatalf("team dm %#v %v", thread, err)
	}
	runOwner, _, gotRun, err := s.TeamRun(ctx, pip.ID, run.ID)
	if err != nil || runOwner.ID != owner.ID || gotRun.ID != run.ID || gotRun.UserID != owner.ID {
		t.Fatalf("team run %#v %#v %v", runOwner, gotRun, err)
	}
	routine, err := s.CreateThread(ctx, owner.ID, "routine", agent.ID, "Daily")
	if err != nil {
		t.Fatal(err)
	}
	routineRun, err := s.CreateRun(ctx, owner.ID, routine.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.TeamRun(ctx, pip.ID, routineRun.ID); err != ErrNotFound {
		t.Fatalf("routine run %v", err)
	}
	msg, err := s.CreateSharedMessage(ctx, pip.ID, agent.ID, "  hello from pip  ")
	if err != nil {
		t.Fatal(err)
	}
	if msg.UserID != owner.ID || msg.AuthorID != pip.ID || msg.AuthorKind != "user" || msg.Body != "hello from pip" || msg.ThreadID != dm.ID || msg.WorkspaceID != owner.WorkspaceID {
		t.Fatalf("shared message %#v", msg)
	}
	if _, err := s.GetMessage(ctx, pip.ID, msg.ID); err != ErrNotFound {
		t.Fatalf("grantee get message %v", err)
	}
	if _, err := s.CreateSharedMessage(ctx, pip.ID, agent.ID, "  "); err != ErrInvalid {
		t.Fatalf("empty body %v", err)
	}
	if _, err := s.CreateSharedMessage(ctx, pip.ID, agent.ID, strings.Repeat("a", 8001)); err != ErrInvalid {
		t.Fatalf("long body %v", err)
	}
	if _, err := s.CreateSharedMessage(ctx, other.ID, agent.ID, "nope"); err != ErrNotFound {
		t.Fatalf("outsider post %v", err)
	}
	later := time.Date(2026, 12, 2, 16, 4, 5, 123456789, time.UTC)
	s.SetNow(func() time.Time { return later })
	if err := s.TouchSharedUse(ctx, pip.ID, agent.ID); err != nil {
		t.Fatal(err)
	}
	if got := agentLastUsed(t, s, agent.ID); got != ownerUsed {
		t.Fatalf("owner last_used_at changed %q %q", got, ownerUsed)
	}
	pipSec, err := s.CreateSection(ctx, pip.ID, "Later")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PlaceSharedAgent(ctx, pip.ID, agent.ID, pipSec.ID, true); err != nil {
		t.Fatal(err)
	}
	if got := agentLastUsed(t, s, agent.ID); got != ownerUsed {
		t.Fatalf("place changed last_used_at %q", got)
	}
	var gotSection string
	var gotPos int
	if err := s.db.QueryRow(`SELECT section_id, position FROM agents WHERE id = ?`, agent.ID).Scan(&gotSection, &gotPos); err != nil {
		t.Fatal(err)
	}
	if gotSection != sectionID || gotPos != position {
		t.Fatalf("owner layout %q %d", gotSection, gotPos)
	}
	placed, err := s.ListSharedAgents(ctx, pip.ID)
	if err != nil || len(placed) != 1 || !placed[0].Pinned || placed[0].PlaceSection != pipSec.ID || placed[0].SectionID != "" {
		t.Fatalf("placed %#v %v", placed, err)
	}
	if placed[0].LastUsedAt != later.UTC().Format(agentUseLayout) {
		t.Fatalf("place use %q", placed[0].LastUsedAt)
	}
	if placed[0].PinnedAt != s.stamp(later) {
		t.Fatalf("pinned_at %q", placed[0].PinnedAt)
	}
	again := later.Add(time.Minute)
	s.SetNow(func() time.Time { return again })
	if err := s.TouchSharedUse(ctx, pip.ID, agent.ID); err != nil {
		t.Fatal(err)
	}
	placed, err = s.ListSharedAgents(ctx, pip.ID)
	if err != nil || len(placed) != 1 || !placed[0].Pinned || placed[0].PlaceSection != pipSec.ID || placed[0].LastUsedAt != again.UTC().Format(agentUseLayout) {
		t.Fatalf("touch kept place %#v %v", placed, err)
	}
	if got := agentLastUsed(t, s, agent.ID); got != ownerUsed {
		t.Fatalf("second touch changed owner use %q", got)
	}
	if err := s.PlaceSharedAgent(ctx, other.ID, agent.ID, pipSec.ID, true); err != ErrNotFound {
		t.Fatalf("outsider place %v", err)
	}
	if err := s.TouchSharedUse(ctx, quinn.ID, agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAgentShares(ctx, owner.ID, agent.ID, nil); err != nil {
		t.Fatal(err)
	}
	if n := shareLineCount(t, s, owner.ID, dm.ID); n != 4 {
		t.Fatalf("revoke all lines %d", n)
	}
	bodies := shareBodies(t, s, owner.ID, dm.ID)
	sawPip, sawQuinn := false, false
	for _, line := range bodies {
		if line.body == "Pip Lane can no longer use this chat." && line.kind == "system" && line.author == owner.ID && line.origin == "share" {
			sawPip = true
		}
		if line.body == "Quinn Hale can no longer use this chat." && line.kind == "system" && line.author == owner.ID && line.origin == "share" {
			sawQuinn = true
		}
	}
	if len(bodies) != 4 || !sawPip || !sawQuinn {
		t.Fatalf("revoke everyone %#v", bodies)
	}
	shares, err = s.ListShares(ctx, owner.ID, agent.ID)
	if err != nil || len(shares) != 0 {
		t.Fatalf("shares after empty %#v %v", shares, err)
	}
	if _, _, err := s.TeamAccess(ctx, pip.ID, agent.ID); err != ErrNotFound {
		t.Fatalf("access after revoke %v", err)
	}
	if _, err := s.TeamDM(ctx, pip.ID, agent.ID); err != ErrNotFound {
		t.Fatalf("dm after revoke %v", err)
	}
	if _, _, _, err := s.TeamRun(ctx, pip.ID, run.ID); err != ErrNotFound {
		t.Fatalf("run after revoke %v", err)
	}
	if _, err := s.CreateSharedMessage(ctx, pip.ID, agent.ID, "after"); err != ErrNotFound {
		t.Fatalf("post after revoke %v", err)
	}
	emptyAgain := shareLineCount(t, s, owner.ID, dm.ID)
	if err := s.SetAgentShares(ctx, owner.ID, agent.ID, []string{}); err != nil {
		t.Fatal(err)
	}
	if shareLineCount(t, s, owner.ID, dm.ID) != emptyAgain {
		t.Fatal("second empty set wrote a line")
	}
	var places int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_share_places WHERE agent_id = ?`, agent.ID).Scan(&places); err != nil {
		t.Fatal(err)
	}
	if places != 0 {
		t.Fatalf("places left %d", places)
	}
	if err := s.ShareAgent(ctx, owner.ID, agent.ID, pip.ID); err != nil {
		t.Fatal(err)
	}
	fresh, err := s.ListSharedAgents(ctx, pip.ID)
	if err != nil || len(fresh) != 1 || fresh[0].Pinned || fresh[0].PlaceSection != "" || fresh[0].LastUsedAt != "" || fresh[0].PinnedAt != "" {
		t.Fatalf("regrant place %#v %v", fresh, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE users SET disabled_at = ? WHERE id = ?`, s.stamp(s.Now()), pip.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.TeamAccess(ctx, pip.ID, agent.ID); err != ErrNotFound {
		t.Fatalf("disabled access %v", err)
	}
	if _, err := s.TeamDM(ctx, pip.ID, agent.ID); err != ErrNotFound {
		t.Fatalf("disabled dm %v", err)
	}
	if _, _, _, err := s.TeamRun(ctx, pip.ID, run.ID); err != ErrNotFound {
		t.Fatalf("disabled run %v", err)
	}
	if err := s.TouchSharedUse(ctx, pip.ID, agent.ID); err != ErrNotFound {
		t.Fatalf("disabled touch %v", err)
	}
	if err := s.PlaceSharedAgent(ctx, pip.ID, agent.ID, pipSec.ID, true); err != ErrNotFound {
		t.Fatalf("disabled place %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE users SET disabled_at = NULL WHERE id = ?`, pip.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchSharedUse(ctx, pip.ID, agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.PlaceSharedAgent(ctx, pip.ID, agent.ID, pipSec.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAgent(ctx, owner.ID, agent.ID); err != nil {
		t.Fatal(err)
	}
	var shareN, placeN int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_shares WHERE agent_id = ?`, agent.ID).Scan(&shareN); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_share_places WHERE agent_id = ?`, agent.ID).Scan(&placeN); err != nil {
		t.Fatal(err)
	}
	if shareN != 0 || placeN != 0 {
		t.Fatalf("deleted bot rows %d %d", shareN, placeN)
	}
	if _, _, err := s.TeamAccess(ctx, pip.ID, agent.ID); err != ErrNotFound {
		t.Fatalf("deleted access %v", err)
	}
	if got := agentLastUsed(t, s, agent.ID); got != ownerUsed {
		t.Fatalf("delete changed last_used_at %q", got)
	}
	if err := s.db.QueryRow(`SELECT section_id FROM agents WHERE id = ?`, agent.ID).Scan(&gotSection); err != nil {
		t.Fatal(err)
	}
	if gotSection != sectionID {
		t.Fatalf("delete changed section %q", gotSection)
	}
}

func acceptMember(t *testing.T, s *Store, owner User, email, name string) User {
	t.Helper()
	ctx := context.Background()
	_, token, err := s.CreateInvite(ctx, owner.ID, email, name)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := auth.Hash("correct-horse-1", s.argon)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := auth.NewTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	member, err := s.AcceptInvite(ctx, token, hash, secret)
	if err != nil {
		t.Fatal(err)
	}
	return member
}

func shareLineCount(t *testing.T, s *Store, ownerID, threadID string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE user_id = ? AND thread_id = ? AND origin = 'share'`, ownerID, threadID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func auditCount(t *testing.T, s *Store, userID, action string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE user_id = ? AND action = ?`, userID, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

type shareLine struct {
	body, kind, author, origin, user string
}

func shareBodies(t *testing.T, s *Store, ownerID, threadID string) []shareLine {
	t.Helper()
	rows, err := s.db.Query(`SELECT body_md, author_kind, author_id, origin, user_id FROM messages WHERE user_id = ? AND thread_id = ? AND origin = 'share' ORDER BY rowid`, ownerID, threadID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []shareLine
	for rows.Next() {
		var line shareLine
		if err := rows.Scan(&line.body, &line.kind, &line.author, &line.origin, &line.user); err != nil {
			t.Fatal(err)
		}
		out = append(out, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSetAgentSharesOneTransaction(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	owner := makeUser(t, s, "set-owner@example.com", "Alex Rivera")
	other := makeUser(t, s, "set-other@example.com", "Blair Quinn")
	pip := acceptMember(t, s, owner, "set-pip@example.com", "Pip Lane")
	quinn := acceptMember(t, s, owner, "set-quinn@example.com", "Quinn Hale")
	sec, err := s.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, dm, err := s.CreateAgent(ctx, owner.ID, AgentInput{SectionID: sec.ID, Name: "Atlas", Title: "Helper", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ShareAgent(ctx, owner.ID, agent.ID, pip.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchSharedUse(ctx, pip.ID, agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAgentShares(ctx, owner.ID, agent.ID, []string{quinn.ID, other.ID}); err != ErrInvalid {
		t.Fatalf("invalid id %v", err)
	}
	shares, err := s.ListShares(ctx, owner.ID, agent.ID)
	if err != nil || len(shares) != 1 || shares[0].MemberID != pip.ID {
		t.Fatalf("rejected set %#v %v", shares, err)
	}
	if n := shareLineCount(t, s, owner.ID, dm.ID); n != 1 {
		t.Fatalf("rejected set lines %d", n)
	}
	var places int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_share_places WHERE agent_id = ? AND user_id = ?`, agent.ID, pip.ID).Scan(&places); err != nil {
		t.Fatal(err)
	}
	if places != 1 {
		t.Fatalf("place before replace %d", places)
	}
	if err := s.SetAgentShares(ctx, owner.ID, agent.ID, []string{quinn.ID}); err != nil {
		t.Fatal(err)
	}
	shares, err = s.ListShares(ctx, owner.ID, agent.ID)
	if err != nil || len(shares) != 1 || shares[0].MemberID != quinn.ID {
		t.Fatalf("replaced set %#v %v", shares, err)
	}
	if _, _, err := s.TeamAccess(ctx, pip.ID, agent.ID); err != ErrNotFound {
		t.Fatalf("old grant %v", err)
	}
	if _, _, err := s.TeamAccess(ctx, quinn.ID, agent.ID); err != nil {
		t.Fatalf("new grant %v", err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_share_places WHERE agent_id = ? AND user_id = ?`, agent.ID, pip.ID).Scan(&places); err != nil {
		t.Fatal(err)
	}
	if places != 0 {
		t.Fatalf("old place %d", places)
	}
	bodies := shareBodies(t, s, owner.ID, dm.ID)
	sawGrant, sawRevoke := false, false
	for _, line := range bodies {
		if line.body == "Quinn Hale can now use this chat." {
			sawGrant = true
		}
		if line.body == "Pip Lane can no longer use this chat." {
			sawRevoke = true
		}
	}
	if len(bodies) != 3 || !sawGrant || !sawRevoke {
		t.Fatalf("one save lines %#v", bodies)
	}
}

func TestSharedAgentUnpinnedOrder(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	older := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	s.SetNow(func() time.Time { return older })
	owner := makeUser(t, s, "order-owner@example.com", "Alex Rivera")
	pip := acceptMember(t, s, owner, "order-pip@example.com", "Pip Lane")
	sec, err := s.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	amber, _, err := s.CreateAgent(ctx, owner.ID, AgentInput{SectionID: sec.ID, Name: "Amber", Title: "Old", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ShareAgent(ctx, owner.ID, amber.ID, pip.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.TouchSharedUse(ctx, pip.ID, amber.ID); err != nil {
		t.Fatal(err)
	}
	s.SetNow(func() time.Time { return older.Add(time.Hour) })
	zed, _, err := s.CreateAgent(ctx, owner.ID, AgentInput{SectionID: sec.ID, Name: "Zed", Title: "New", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ShareAgent(ctx, owner.ID, zed.ID, pip.ID); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListSharedAgents(ctx, pip.ID)
	if err != nil || len(list) != 2 {
		t.Fatalf("list %#v %v", list, err)
	}
	if list[0].ID != zed.ID || list[1].ID != amber.ID {
		t.Fatalf("order %s then %s", list[0].Name, list[1].Name)
	}
	if list[0].Pinned || list[1].Pinned || list[0].LastUsedAt != "" || list[1].LastUsedAt == "" {
		t.Fatalf("places %#v", list)
	}
}

func agentLastUsed(t *testing.T, s *Store, agentID string) string {
	t.Helper()
	var used string
	if err := s.db.QueryRow(`SELECT COALESCE(last_used_at, '') FROM agents WHERE id = ?`, agentID).Scan(&used); err != nil {
		t.Fatal(err)
	}
	return used
}

func TestMessagesAfter(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	owner := makeUser(t, s, "after-owner@example.com", "Alex Rivera")
	sec, err := s.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	_, thread, err := s.CreateAgent(ctx, owner.ID, AgentInput{SectionID: sec.ID, Name: "Atlas", Title: "Helper", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.CreateMessage(ctx, owner.ID, thread.ID, "user", owner.ID, "first line")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.CreateMessage(ctx, owner.ID, thread.ID, "user", owner.ID, "second line")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.MessagesAfter(ctx, owner.ID, thread.ID, first.ID)
	if err != nil || len(got) != 1 || got[0].ID != second.ID {
		t.Fatalf("after first %#v %v", got, err)
	}
	got, err = s.MessagesAfter(ctx, owner.ID, thread.ID, second.ID)
	if err != nil || len(got) != 0 {
		t.Fatalf("after last %#v %v", got, err)
	}
	got, err = s.MessagesAfter(ctx, owner.ID, thread.ID, "")
	if err != nil || len(got) != 2 || got[0].ID != first.ID || got[1].ID != second.ID {
		t.Fatalf("empty since %#v %v", got, err)
	}
	got, err = s.MessagesAfter(ctx, owner.ID, thread.ID, "missing-id")
	if err != nil || len(got) != 0 {
		t.Fatalf("unknown since %#v %v", got, err)
	}
	if _, err := s.MessagesAfter(ctx, "missing-user", thread.ID, ""); err != ErrNotFound {
		t.Fatalf("other user %v", err)
	}
}
