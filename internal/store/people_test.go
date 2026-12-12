package store

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/scott/castbot/internal/auth"
)

func TestBotsSectionName(t *testing.T) {
	if got := BotsSectionName("Pip Lane"); got != "Pip Lane's bots" {
		t.Fatalf("name %q", got)
	}
	if got := BotsSectionName("  "); got != "Former member's bots" {
		t.Fatalf("empty %q", got)
	}
	long := BotsSectionName(strings.Repeat("A", 80))
	if len(long) > 40 || !strings.HasSuffix(long, "'s bots") {
		t.Fatalf("long %q (%d)", long, len(long))
	}
	wide := BotsSectionName(strings.Repeat("名", 30))
	if len(wide) > 40 || !strings.HasSuffix(wide, "'s bots") || !utf8OK(wide) {
		t.Fatalf("wide %q (%d)", wide, len(wide))
	}
}

func utf8OK(s string) bool {
	return strings.ToValidUTF8(s, "") == s
}

func TestPeopleRolesAccessResetAndRemove(t *testing.T) {
	s := testStore(t)
	if err := s.SetSecretsKey(bytes.Repeat([]byte{0x3c}, 32)); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 42`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("schema 42 %d %v", n, err)
	}
	owner := makeUser(t, s, "owner-people@example.com", "Alex Rivera")
	other := makeUser(t, s, "other-people@example.com", "Blair Quinn")
	const oldPassword = "correct-horse-1"
	secret, err := auth.NewTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	pip := joinPerson(t, s, owner, "pip-people@example.com", "Pip Lane", oldPassword, secret)
	quinn := joinPerson(t, s, owner, "quinn-people@example.com", "Quinn Hale", oldPassword, "")
	if on, err := s.HasTOTP(ctx, pip.ID); err != nil || !on {
		t.Fatalf("totp %v %v", on, err)
	}

	if err := s.SetMemberRole(ctx, pip.ID, quinn.ID, "owner"); err != ErrNotFound {
		t.Fatalf("member role %v", err)
	}
	if err := s.SetMemberRole(ctx, owner.ID, owner.ID, "member"); err != ErrNotFound {
		t.Fatalf("self role %v", err)
	}
	if err := s.SetMemberRole(ctx, owner.ID, pip.ID, "admin"); err != ErrInvalid {
		t.Fatalf("bad role %v", err)
	}
	if err := s.SetMemberRole(ctx, other.ID, pip.ID, "owner"); err != ErrNotFound {
		t.Fatalf("other workspace role %v", err)
	}
	if err := s.SetMemberRole(ctx, owner.ID, pip.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateInvite(ctx, pip.ID, "extra-people@example.com", "Extra"); err != nil {
		t.Fatalf("promoted invite %v", err)
	}
	if err := s.SetMemberRole(ctx, owner.ID, pip.ID, "member"); err != nil {
		t.Fatal(err)
	}
	pip, err = s.GetUser(ctx, pip.ID)
	if err != nil || pip.Role != "member" {
		t.Fatalf("demoted %#v %v", pip, err)
	}

	sec, err := s.SystemSection(ctx, pip.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	bot, thread, err := s.CreateAgent(ctx, pip.ID, AgentInput{SectionID: sec.ID, Name: "Notebook", Title: "Notes", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	gone, _, err := s.CreateAgent(ctx, pip.ID, AgentInput{SectionID: sec.ID, Name: "Old", Title: "Gone", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAgent(ctx, pip.ID, gone.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateMessage(ctx, pip.ID, thread.ID, "user", pip.ID, "pip wrote this"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginVM(ctx, pip.ID, bot.ID, "vm-pip", "example.invalid/castbot-runtime:people"); err != nil {
		t.Fatal(err)
	}
	run, err := s.CreateRun(ctx, pip.ID, thread.ID, bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	ownerSec, err := s.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	atlas, _, err := s.CreateAgent(ctx, owner.ID, AgentInput{SectionID: ownerSec.ID, Name: "Atlas", Title: "Helper", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	qsec, err := s.SystemSection(ctx, quinn.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	qbot, _, err := s.CreateAgent(ctx, quinn.ID, AgentInput{SectionID: qsec.ID, Name: "Quinn Bot", Title: "Q", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	otherSec, err := s.SystemSection(ctx, other.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	foreign, _, err := s.CreateAgent(ctx, other.ID, AgentInput{SectionID: otherSec.ID, Name: "Foreign", Title: "F", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateSecret(ctx, owner.ID, SecretInput{Name: "KEY_ONE", Value: "owner-value"}); err != nil {
		t.Fatal(err)
	}
	sharedSecret, err := s.CreateSecret(ctx, pip.ID, SecretInput{Name: "KEY_ONE", Value: "pip-value"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateSecret(ctx, pip.ID, SecretInput{Name: "ONLY_MINE", Value: "stay"}); err != nil {
		t.Fatal(err)
	}
	if err := s.GrantSecret(ctx, pip.ID, bot.ID, sharedSecret.ID); err != nil {
		t.Fatal(err)
	}

	acct, agent, err := s.StewardAccount(ctx, owner.ID, bot.ID)
	if err != nil || acct.ID != pip.ID || agent.ID != bot.ID {
		t.Fatalf("steward %#v %v", acct, err)
	}
	if _, _, err := s.StewardAccount(ctx, pip.ID, atlas.ID); err != ErrNotFound {
		t.Fatalf("member steward %v", err)
	}
	if _, _, err := s.StewardAccount(ctx, other.ID, bot.ID); err != ErrNotFound {
		t.Fatalf("other steward %v", err)
	}
	if _, _, err := s.StewardAccount(ctx, owner.ID, qbot.ID); err != nil {
		t.Fatalf("member bot %v", err)
	}
	if err := s.SetMemberRole(ctx, owner.ID, quinn.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.StewardAccount(ctx, owner.ID, qbot.ID); err != ErrNotFound {
		t.Fatalf("owner bot %v", err)
	}
	who, gotRun, err := s.StewardRun(ctx, owner.ID, run.ID)
	if err != nil || who.ID != pip.ID || gotRun.ID != run.ID {
		t.Fatalf("steward run %#v %v", who, err)
	}
	if _, _, err := s.StewardRun(ctx, pip.ID, run.ID); err != ErrNotFound {
		t.Fatalf("member run %v", err)
	}
	if _, _, err := s.StewardRun(ctx, other.ID, run.ID); err != ErrNotFound {
		t.Fatalf("other run %v", err)
	}

	if _, err := s.WorkspaceAgents(ctx, pip.ID); err != ErrNotFound {
		t.Fatalf("member agents %v", err)
	}
	if err := s.SetMemberAccess(ctx, pip.ID, owner.ID, []string{bot.ID}); err != ErrNotFound {
		t.Fatalf("member access %v", err)
	}
	if err := s.SetMemberAccess(ctx, other.ID, pip.ID, []string{atlas.ID}); err != ErrNotFound {
		t.Fatalf("other access %v", err)
	}
	if err := s.SetMemberAccess(ctx, owner.ID, pip.ID, []string{""}); err != ErrInvalid {
		t.Fatalf("blank access %v", err)
	}
	if err := s.SetMemberAccess(ctx, owner.ID, pip.ID, []string{bot.ID}); err != ErrInvalid {
		t.Fatalf("own bot %v", err)
	}
	if err := s.SetMemberAccess(ctx, owner.ID, pip.ID, []string{foreign.ID}); err != ErrNotFound {
		t.Fatalf("foreign bot %v", err)
	}
	if err := s.SetMemberAccess(ctx, owner.ID, pip.ID, []string{atlas.ID}); err != nil {
		t.Fatal(err)
	}
	access, err := s.MemberAccess(ctx, owner.ID, pip.ID)
	if err != nil || len(access) != 1 || access[0] != atlas.ID {
		t.Fatalf("access %#v %v", access, err)
	}
	if err := s.SetMemberAccess(ctx, owner.ID, quinn.ID, []string{bot.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMemberAccess(ctx, owner.ID, pip.ID, nil); err != nil {
		t.Fatal(err)
	}
	access, err = s.MemberAccess(ctx, owner.ID, pip.ID)
	if err != nil || len(access) != 0 {
		t.Fatalf("cleared %#v %v", access, err)
	}

	if _, _, err := s.CreateResetInvite(ctx, pip.ID, quinn.ID); err != ErrNotFound {
		t.Fatalf("member reset %v", err)
	}
	if _, err := s.PendingReset(ctx, pip.ID, pip.Email); err != ErrNotFound {
		t.Fatalf("member pending %v", err)
	}
	rows, err := s.ListInvites(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	reset, token, err := s.CreateResetInvite(ctx, owner.ID, pip.ID)
	if err != nil || !strings.HasPrefix(token, "cbi_") || reset.Kind != "reset" {
		t.Fatalf("reset %#v %q %v", reset, token, err)
	}
	if strings.Contains(mustInviteHash(t, s, reset.ID), token) {
		t.Fatal("plain token was stored")
	}
	listed, err := s.ListInvites(ctx, owner.ID)
	if err != nil || len(listed) != len(rows) {
		t.Fatalf("reset listed %#v %v", listed, err)
	}
	peek, err := s.PeekInvite(ctx, token)
	if err != nil || peek.Kind != "reset" {
		t.Fatalf("peek %#v %v", peek, err)
	}
	newHash, err := auth.Hash("fresh-password-1", s.argon)
	if err != nil {
		t.Fatal(err)
	}
	resetUser, err := s.AcceptInvite(ctx, token, newHash, "")
	if err != nil || resetUser.ID != pip.ID {
		t.Fatalf("accept reset %#v %v", resetUser, err)
	}
	if _, err := s.AcceptInvite(ctx, token, newHash, ""); err != ErrNotFound {
		t.Fatalf("second reset %v", err)
	}
	if on, err := s.HasTOTP(ctx, pip.ID); err != nil || on {
		t.Fatalf("totp stayed %v %v", on, err)
	}
	oldTry, err := s.CheckPassword(ctx, pip.Email, oldPassword, "203.0.113.9:9")
	if err != nil || oldTry.Status == "ok" {
		t.Fatalf("old password %#v %v", oldTry, err)
	}
	newTry, err := s.CheckPassword(ctx, pip.Email, "fresh-password-1", "203.0.113.9:10")
	if err != nil || newTry.Status != "ok" || newTry.User.ID != pip.ID {
		t.Fatalf("new password %#v %v", newTry, err)
	}

	if err := s.RemoveMember(ctx, owner.ID, owner.ID); err != ErrNotFound {
		t.Fatalf("remove self %v", err)
	}
	if err := s.RemoveMember(ctx, pip.ID, quinn.ID); err != ErrNotFound {
		t.Fatalf("member remove %v", err)
	}
	if err := s.RemoveMember(ctx, owner.ID, quinn.ID); err != ErrConflict {
		t.Fatalf("remove owner %v", err)
	}
	if _, _, err := s.CreateResetInvite(ctx, owner.ID, pip.ID); err != nil {
		t.Fatal(err)
	}
	before, err := s.ListSections(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveMember(ctx, owner.ID, pip.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PendingReset(ctx, owner.ID, pip.Email); err != ErrNotFound {
		t.Fatalf("pending survived %v", err)
	}
	if _, err := s.GetAgent(ctx, pip.ID, bot.ID); err != ErrNotFound {
		t.Fatalf("pip still owns %v", err)
	}
	moved, err := s.GetAgent(ctx, owner.ID, bot.ID)
	if err != nil || moved.UserID != owner.ID {
		t.Fatalf("moved %#v %v", moved, err)
	}
	if _, err := s.GetAgent(ctx, quinn.ID, bot.ID); err != ErrNotFound {
		t.Fatalf("quinn copied %v", err)
	}
	var copies int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agents WHERE id = ?`, bot.ID).Scan(&copies); err != nil || copies != 1 {
		t.Fatalf("copies %d %v", copies, err)
	}
	sections, err := s.ListSections(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundSection := false
	for _, sec := range sections {
		if sec.Name == "Pip Lane's bots" && sec.Kind == "custom" {
			foundSection = true
			if moved.SectionID != sec.ID {
				t.Fatalf("section %s vs %s", moved.SectionID, sec.ID)
			}
		}
	}
	if !foundSection {
		t.Fatal("section missing")
	}
	if len(sections) != len(before)+1 {
		t.Fatalf("sections %d %d", len(before), len(sections))
	}
	var msgUser, msgAuthor string
	if err := s.db.QueryRow(`SELECT user_id, author_id FROM messages WHERE body_md = ?`, "pip wrote this").Scan(&msgUser, &msgAuthor); err != nil {
		t.Fatal(err)
	}
	if msgUser != owner.ID || msgAuthor != pip.ID {
		t.Fatalf("message %s %s", msgUser, msgAuthor)
	}
	if _, err := s.GetRun(ctx, owner.ID, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetRun(ctx, pip.ID, run.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("pip run %v", err)
	}
	used, _, err := s.Quota(ctx, owner.ID)
	if err != nil || used != 1 {
		t.Fatalf("owner quota %d %v", used, err)
	}
	used, _, err = s.Quota(ctx, pip.ID)
	if err != nil || used != 0 {
		t.Fatalf("pip quota %d %v", used, err)
	}
	var vmUser string
	if err := s.db.QueryRow(`SELECT user_id FROM agent_vms WHERE agent_id = ?`, bot.ID).Scan(&vmUser); err != nil || vmUser != owner.ID {
		t.Fatalf("vm %s %v", vmUser, err)
	}
	var names []string
	nameRows, err := s.db.Query(`SELECT name FROM secrets WHERE user_id = ? ORDER BY name`, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	for nameRows.Next() {
		var name string
		if err := nameRows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := nameRows.Err(); err != nil {
		t.Fatal(err)
	}
	nameRows.Close()
	if strings.Join(names, ",") != "KEY_ONE,KEY_ONE_2" {
		t.Fatalf("secrets %v", names)
	}
	var stayed string
	if err := s.db.QueryRow(`SELECT user_id FROM secrets WHERE name = 'ONLY_MINE'`).Scan(&stayed); err != nil || stayed != pip.ID {
		t.Fatalf("personal secret %s %v", stayed, err)
	}
	var grantUser string
	if err := s.db.QueryRow(`SELECT user_id FROM agent_secret_grants WHERE agent_id = ?`, bot.ID).Scan(&grantUser); err != nil || grantUser != owner.ID {
		t.Fatalf("grant %s %v", grantUser, err)
	}
	var shareUser string
	if err := s.db.QueryRow(`SELECT user_id FROM agent_shares WHERE agent_id = ? AND member_id = ?`, bot.ID, quinn.ID).Scan(&shareUser); err != nil || shareUser != owner.ID {
		t.Fatalf("share %s %v", shareUser, err)
	}
	if _, err := s.MemberAccess(ctx, owner.ID, pip.ID); err != ErrNotFound {
		t.Fatalf("removed access %v", err)
	}
	var goneUser string
	if err := s.db.QueryRow(`SELECT user_id FROM agents WHERE id = ?`, gone.ID).Scan(&goneUser); err != nil || goneUser != pip.ID {
		t.Fatalf("deleted bot %s %v", goneUser, err)
	}
	off, err := s.CheckPassword(ctx, pip.Email, "fresh-password-1", "203.0.113.9:11")
	if err != nil || off.Status == "ok" {
		t.Fatalf("disabled login %#v %v", off, err)
	}
	people, err := s.ListMembers(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, person := range people {
		if person.ID == pip.ID {
			t.Fatal("removed person still listed")
		}
	}
}

func joinPerson(t *testing.T, s *Store, owner User, email, name, password, totp string) User {
	t.Helper()
	_, token, err := s.CreateInvite(context.Background(), owner.ID, email, name)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := auth.Hash(password, s.argon)
	if err != nil {
		t.Fatal(err)
	}
	user, err := s.AcceptInvite(context.Background(), token, hash, totp)
	if err != nil {
		t.Fatal(err)
	}
	return user
}

func TestRemoveMemberRevokesCLITokens(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	owner := makeUser(t, s, "cli-owner@example.com", "Alex Owner")
	pip := joinPerson(t, s, owner, "cli-pip@example.com", "Pip Lane", "correct-horse-1", "SECRET2")
	sec, err := s.SystemSection(ctx, pip.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	bot, _, err := s.CreateAgent(ctx, pip.ID, AgentInput{SectionID: sec.ID, Name: "CliBot", Title: "Helper", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	tokID, _, err := s.IssueCLIToken(ctx, pip.ID, bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	moved, err := s.RemoveMemberReturningBots(ctx, owner.ID, pip.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(moved) != 1 || moved[0] != bot.ID {
		t.Fatalf("moved bots = %v, want [%s]", moved, bot.ID)
	}
	hashes, err := s.ListCLITokenHashes(ctx, owner.ID, bot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(hashes) != 1 || hashes[0].ID != tokID || !hashes[0].Revoked {
		t.Fatalf("expected revoked CLI token after removal, got %+v", hashes)
	}
}
