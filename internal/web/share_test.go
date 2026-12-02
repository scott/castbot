package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scott/castbot/internal/auth"
	"github.com/scott/castbot/internal/store"
)

func TestShareChatRead(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	ip := "203.0.113.46:9"
	const password = "correct-horse-1"
	owner, secret := h.account("share-owner@example.com", "Alex Rivera", password)
	other, otherSecret := h.account("share-other@example.com", "Blair Quinn", password)
	// A TOTP step is accepted once. Later sign-ins move the clock.
	var clockMu sync.Mutex
	clock := time.Date(2026, 11, 16, 15, 0, 0, 0, time.UTC)
	h.st.SetNow(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clock
	})
	signIn := func(email, totp string) {
		t.Helper()
		clockMu.Lock()
		clock = clock.Add(31 * time.Second)
		clockMu.Unlock()
		h.login(email, password, totp, ip, false)
	}
	signIn("share-owner@example.com", secret)

	sec, err := h.st.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, thread, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "Atlas", Title: "Helper", Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	const note = "owner private note share"
	if _, err := h.st.CreateMessage(ctx, owner.ID, thread.ID, "user", owner.ID, note); err != nil {
		t.Fatal(err)
	}
	png := tinyPNG()
	if err := h.st.PutAvatar(ctx, owner.ID, agent.ID, "image/png", png); err != nil {
		t.Fatal(err)
	}

	h.logout(ip)
	signIn("share-other@example.com", otherSecret)
	code, body, _ := h.do(http.MethodGet, "/agents/"+agent.ID, "", ip, nil)
	if code != http.StatusNotFound || strings.Contains(body, note) {
		t.Fatalf("other workspace %d", code)
	}
	code, body, _ = h.do(http.MethodGet, "/agents/"+agent.ID+"/avatar", "", ip, nil)
	if code != http.StatusNotFound || strings.Contains(body, string(png[:8])) {
		t.Fatalf("other avatar %d", code)
	}
	code, body, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/share", h.form(url.Values{"share": {"1"}, "member": {other.ID}}), ip, nil)
	if code != http.StatusNotFound || strings.Contains(body, note) {
		t.Fatalf("other share %d", code)
	}

	h.logout(ip)
	signIn("share-owner@example.com", secret)
	pip := acceptMember(t, h, owner, "share-pip@example.com", "Pip Lane", password)
	quinn := acceptMember(t, h, owner, "share-quinn@example.com", "Quinn Hale", password)

	code, body, _ = h.do(http.MethodGet, "/agents/"+agent.ID+"?panel=agent", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, `data-share-bot="Atlas"`) || !strings.Contains(body, `name="share" value="1"`) || !strings.Contains(body, `data-share-name="Pip Lane"`) || !strings.Contains(body, `data-share-name="Quinn Hale"`) {
		t.Fatalf("people form %d", code)
	}
	if strings.Contains(body, "You can read this chat.") {
		t.Fatal("owner saw the grantee line")
	}
	if strings.Contains(body, `id="chat-poll"`) {
		t.Fatal("poll mounted before anyone was shared")
	}
	code, settings, _ := h.do(http.MethodGet, "/settings", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(settings, "People here can be added to a group chat, or to one bot and its chat.") || strings.Contains(settings, "People here share group chats you add them to.") {
		t.Fatal("settings people copy")
	}

	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/share", h.form(url.Values{"member": {pip.ID}}), ip, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("missing share field %d", code)
	}
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/share", h.form(url.Values{"share": {"1"}, "member": {owner.ID}}), ip, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("share with self %d", code)
	}

	code, _, hdr := h.do(http.MethodPost, "/agents/"+agent.ID+"/share", h.form(url.Values{"share": {"1"}, "member": {pip.ID}}), ip, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/agents/"+agent.ID+"?panel=agent" {
		t.Fatalf("grant %d %s", code, hdr.Get("Location"))
	}
	code, _, hdr = h.do(http.MethodPost, "/agents/"+agent.ID+"/share", h.form(url.Values{"share": {"1"}, "member": {pip.ID}}), ip, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/agents/"+agent.ID+"?panel=agent" {
		t.Fatalf("same grant %d %s", code, hdr.Get("Location"))
	}
	code, body, _ = h.do(http.MethodGet, "/agents/"+agent.ID, "", ip, nil)
	if code != http.StatusOK || strings.Count(body, "can now use this chat.") != 1 || dmShowsAuthor(body, note) {
		t.Fatal("grant line or owner name changed")
	}
	if !strings.Contains(body, `id="chat-poll"`) || !strings.Contains(body, `id="attach"`) || !strings.Contains(body, `hx-swap="beforeend"`) {
		t.Fatal("shared owner chat lost the composer or the poll")
	}
	code, body, _ = h.do(http.MethodGet, "/agents/"+agent.ID+"?panel=agent", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, `name="member" value="`+pip.ID+`" checked`) || strings.Contains(body, `data-share-name="Pip Lane"`) {
		t.Fatal("checked person still asks to confirm")
	}
	before, err := h.st.GetAgent(ctx, owner.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}

	h.logout(ip)
	h.loginPassword("share-pip@example.com", password, ip)
	idle, err := h.st.ListSharedAgents(ctx, pip.ID)
	if err != nil || len(idle) != 1 || idle[0].LastUsedAt != "" {
		t.Fatalf("place stamp before open %#v %v", idle, err)
	}
	code, _, _ = h.do(http.MethodGet, "/agents/"+agent.ID+"?thread=not-the-dm", "", ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("other thread before open %d", code)
	}
	idle, err = h.st.ListSharedAgents(ctx, pip.ID)
	if err != nil || len(idle) != 1 || idle[0].LastUsedAt != "" {
		t.Fatal("bad thread moved the place stamp")
	}
	code, _, hdr = h.do(http.MethodGet, "/?notice=unshared", "", ip, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/agents/"+agent.ID+"?notice=unshared" {
		t.Fatalf("shared home %d %s", code, hdr.Get("Location"))
	}
	code, body, hdr = h.do(http.MethodGet, "/agents/"+agent.ID+"?notice=unshared", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, note) || !strings.Contains(body, `id="composer"`) || !strings.Contains(body, `id="chat-poll"`) || !strings.Contains(body, "No machine yet. The person who created this bot starts it.") || !strings.Contains(body, "That chat is no longer shared with you.") || !strings.Contains(body, `class="sysline"`) || !strings.Contains(body, "Pip Lane can now use this chat.") {
		t.Fatalf("grantee chat %d", code)
	}
	if strings.Contains(body, "You can read this chat.") || strings.Contains(body, `id="attach"`) || strings.Contains(body, "data-panel-toggle") || strings.Contains(body, "?panel=machine") || strings.Contains(body, "data-share-bot") {
		t.Fatal("grantee saw creator controls")
	}
	opened, err := h.st.ListSharedAgents(ctx, pip.ID)
	if err != nil || len(opened) != 1 || opened[0].LastUsedAt == "" {
		t.Fatal("open did not record a place stamp")
	}
	clockMu.Lock()
	clock = clock.Add(31 * time.Second)
	clockMu.Unlock()
	code, _, _ = h.do(http.MethodGet, "/agents/"+agent.ID+"?thread=not-the-dm", "", ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("other thread %d", code)
	}
	again, err := h.st.ListSharedAgents(ctx, pip.ID)
	if err != nil || len(again) != 1 || again[0].LastUsedAt != opened[0].LastUsedAt {
		t.Fatal("bad thread moved the place stamp")
	}
	code, body, _ = h.do(http.MethodGet, "/agents/"+agent.ID+"?thread="+thread.ID, "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, note) {
		t.Fatalf("dm thread %d", code)
	}
	code, list, _ := h.do(http.MethodGet, "/?list=1", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(list, "Atlas") || !strings.Contains(list, `id="ag-sub-`+agent.ID+`">Shared`) || strings.Contains(list, "No agents yet") {
		t.Fatal("shared card missing")
	}
	if !strings.Contains(list, "<title>Agents · castbot</title>") {
		t.Fatal("shared approvals folded into the title")
	}
	code, avatar, hdr := h.do(http.MethodGet, "/agents/"+agent.ID+"/avatar", "", ip, nil)
	if code != http.StatusOK || avatar != string(png) || !strings.Contains(hdr.Get("Content-Type"), "image/png") || !strings.Contains(hdr.Get("Cache-Control"), "private") {
		t.Fatalf("grantee avatar %d %s", code, hdr.Get("Content-Type"))
	}

	if _, err := h.st.CreateSharedMessage(ctx, pip.ID, agent.ID, "pip line share"); err != nil {
		t.Fatal(err)
	}
	code, body, _ = h.do(http.MethodGet, "/agents/"+agent.ID, "", ip, nil)
	if code != http.StatusOK || !dmShowsAuthor(body, note) || !dmShowsAuthor(body, "pip line share") || !strings.Contains(body, "Alex Rivera") || !strings.Contains(body, "Pip Lane") {
		t.Fatal("two speakers were not named")
	}

	after, err := h.st.GetAgent(ctx, owner.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.SectionID != before.SectionID || after.Position != before.Position || after.LastUsedAt != before.LastUsedAt {
		t.Fatalf("owner layout changed section %s/%s position %d/%d used %q/%q", before.SectionID, after.SectionID, before.Position, after.Position, before.LastUsedAt, after.LastUsedAt)
	}

	h.logout(ip)
	h.loginPassword("share-quinn@example.com", password, ip)
	code, body, _ = h.do(http.MethodGet, "/agents/"+agent.ID, "", ip, nil)
	if code != http.StatusNotFound || strings.Contains(body, note) || strings.Contains(body, "pip line share") {
		t.Fatalf("third member %d", code)
	}
	code, body, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/share", h.form(url.Values{"share": {"1"}, "member": {quinn.ID}}), ip, nil)
	if code != http.StatusNotFound || strings.Contains(body, note) {
		t.Fatalf("third share %d", code)
	}
	code, list, _ = h.do(http.MethodGet, "/?list=1", "", ip, nil)
	if code != http.StatusOK || strings.Contains(list, "Atlas") || strings.Contains(list, note) {
		t.Fatal("third member saw the bot")
	}
	code, _, _ = h.do(http.MethodGet, "/agents/"+agent.ID+"/avatar", "", ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("third avatar %d", code)
	}
	code, settings, _ = h.do(http.MethodGet, "/settings", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(settings, "People here can be added to a group chat, or to one bot and its chat.") || !strings.Contains(settings, "The owner invites people to this workspace.") || strings.Contains(settings, "Create invite") {
		t.Fatal("member settings")
	}

	h.logout(ip)
	signIn("share-owner@example.com", secret)
	code, body, _ = h.do(http.MethodGet, "/agents/"+agent.ID, "", ip, nil)
	if code != http.StatusOK || !dmShowsAuthor(body, note) || !strings.Contains(body, "Pip Lane") || strings.Contains(body, "You can read this chat.") {
		t.Fatal("owner chat lost the names")
	}
	code, _, hdr = h.do(http.MethodPost, "/agents/"+agent.ID+"/share", h.form(url.Values{"share": {"1"}}), ip, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/agents/"+agent.ID+"?panel=agent" {
		t.Fatalf("revoke %d %s", code, hdr.Get("Location"))
	}
	code, body, _ = h.do(http.MethodGet, "/agents/"+agent.ID, "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, "can no longer use this chat.") || !dmShowsAuthor(body, note) {
		t.Fatal("revoke line missing, or names dropped after the grant ended")
	}
	if strings.Contains(body, `id="chat-poll"`) {
		t.Fatal("poll stayed after the last share")
	}

	h.logout(ip)
	h.loginPassword("share-pip@example.com", password, ip)
	code, body, _ = h.do(http.MethodGet, "/agents/"+agent.ID, "", ip, nil)
	if code != http.StatusNotFound || strings.Contains(body, note) {
		t.Fatalf("revoked open %d", code)
	}
	code, body, _ = h.do(http.MethodGet, "/?notice=unshared", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, "That chat is no longer shared with you.") || !strings.Contains(body, "No bots here yet") || strings.Contains(body, note) {
		t.Fatalf("revoked home %d", code)
	}
	_ = other
	_ = quinn
}

func TestShareHomeOrder(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	ip := "203.0.113.47:9"
	const password = "correct-horse-1"
	owner, secret := h.account("order-owner@example.com", "Alex Rivera", password)
	h.login("order-owner@example.com", password, secret, ip, false)
	sec, err := h.st.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, _, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "Atlas", Title: "Helper", Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	pip := acceptMember(t, h, owner, "order-pip@example.com", "Pip Lane", password)
	code, _, hdr := h.do(http.MethodPost, "/agents/"+agent.ID+"/share", h.form(url.Values{"share": {"1"}, "member": {pip.ID}}), ip, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("grant %d %s", code, hdr.Get("Location"))
	}

	h.logout(ip)
	h.loginPassword("order-pip@example.com", password, ip)
	code, _, hdr = h.do(http.MethodGet, "/", "", ip, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/agents/"+agent.ID {
		t.Fatalf("only a share %d %s", code, hdr.Get("Location"))
	}
	own := homeAgent(t, h, pip.ID, "Faye", h.st.Now())
	code, _, hdr = h.do(http.MethodGet, "/", "", ip, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/agents/"+own.ID {
		t.Fatalf("unused own beats unused share %d %s", code, hdr.Get("Location"))
	}
	code, _, _ = h.do(http.MethodGet, "/agents/"+agent.ID, "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("open share %d", code)
	}
	code, _, hdr = h.do(http.MethodGet, "/", "", ip, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/agents/"+agent.ID {
		t.Fatalf("used share beats unused own %d %s", code, hdr.Get("Location"))
	}
	code, _, _ = h.do(http.MethodGet, "/agents/"+own.ID, "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("open own %d", code)
	}
	code, _, hdr = h.do(http.MethodGet, "/", "", ip, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/agents/"+own.ID {
		t.Fatalf("own stays after a tie or a newer use %d %s", code, hdr.Get("Location"))
	}
}

func TestStripCreatorCard(t *testing.T) {
	waiting := "Waiting for the person who created this bot."
	secret := stripCreatorCard(cardView{
		Secret: true, Pending: true, Extra: "The token is saved in your vault",
		SubmitURL: "/submit", DeclineURL: "/decline", SettingsURL: "/settings",
	})
	if secret.Pending || secret.Extra != "" || secret.SubmitURL != "" || secret.DeclineURL != "" || secret.Line != waiting {
		t.Fatalf("pending secret %+v", secret)
	}
	connect := stripCreatorCard(cardView{
		ApproveURL: "/agents/a/connect-approvals/1/approve",
		AlwaysURL:  "/agents/a/connect-approvals/1/always",
		Line:       "Approved by you", Approved: true,
	})
	if connect.Line != "Approved" {
		t.Fatalf("connect line %q", connect.Line)
	}
	grant := stripCreatorCard(cardView{
		ApproveURL: "/agents/a/connect-approvals/1/approve",
		Line:       store.GrantLine, Approved: true,
	})
	if grant.Line != store.GrantLine {
		t.Fatalf("grant line %q", grant.Line)
	}
	tool := stripCreatorCard(cardView{
		Pending: true, Extra: "keep", ApproveURL: "/runs/r/approvals/a/approve",
		DenyURL: "/runs/r/approvals/a/deny", AlwaysURL: "/runs/r/approvals/a/always",
	})
	if !tool.Pending || tool.Extra != "keep" || tool.ApproveURL == "" || tool.DenyURL == "" || tool.AlwaysURL != "" {
		t.Fatalf("tool card %+v", tool)
	}
}

func TestPresentApprovalNames(t *testing.T) {
	h := newHarness(t)
	owner, _ := h.account("name-owner@example.com", "Alex Rivera", "correct-horse-1")
	other, _ := h.account("name-other@example.com", "Blair Quinn", "correct-horse-1")
	row := store.Approval{Status: "approved", Tool: "bash", DecidedBy: other.ID}
	if got := h.srv.presentApproval(context.Background(), row, owner, "tok").Line; got != "Approved by Blair Quinn" {
		t.Fatalf("other approver %q", got)
	}
	if got := h.srv.presentApproval(context.Background(), row, other, "tok").Line; got != "Approved by you" {
		t.Fatalf("viewer approver %q", got)
	}
	row.DecidedBy = ""
	if got := h.srv.presentApproval(context.Background(), row, owner, "tok").Line; got != "Approved by you" {
		t.Fatalf("empty approver %q", got)
	}
	row.DecidedBy = "missing-person"
	if got := h.srv.presentApproval(context.Background(), row, owner, "tok").Line; got != "Approved" {
		t.Fatalf("missing approver %q", got)
	}
	row.Via = store.GrantVia
	if got := h.srv.presentApproval(context.Background(), row, owner, "tok").Line; got != store.GrantLine {
		t.Fatalf("grant %q", got)
	}
	row = store.Approval{Status: "denied", Tool: "bash", DecidedBy: other.ID}
	if got := h.srv.presentApproval(context.Background(), row, owner, "tok").Line; got != "Denied by Blair Quinn" {
		t.Fatalf("other denier %q", got)
	}
	row.DecidedBy = owner.ID
	if got := h.srv.presentApproval(context.Background(), row, owner, "tok").Line; got != "Denied by you" {
		t.Fatalf("viewer denier %q", got)
	}
	row.DecidedBy = ""
	if got := h.srv.presentApproval(context.Background(), row, owner, "tok").Line; got != "Denied" {
		t.Fatalf("empty denier %q", got)
	}
	row.DecidedBy = "routine"
	if got := h.srv.presentApproval(context.Background(), row, owner, "tok").Line; got != "Denied by the routine setting" {
		t.Fatalf("routine %q", got)
	}
	row.DecidedBy = "system:stop"
	row.Status = "approved"
	if got := h.srv.presentApproval(context.Background(), row, owner, "tok").Line; got != "Approved by you" {
		t.Fatalf("system %q", got)
	}
}

func acceptMember(t *testing.T, h *harness, owner store.User, email, name, password string) store.User {
	t.Helper()
	hash, err := auth.Hash(password, h.st.Argon())
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := h.st.CreateInvite(context.Background(), owner.ID, email, name)
	if err != nil {
		t.Fatal(err)
	}
	user, err := h.st.AcceptInvite(context.Background(), token, hash, "")
	if err != nil {
		t.Fatal(err)
	}
	return user
}

func shareClock(t *testing.T, h *harness) func() {
	t.Helper()
	var mu sync.Mutex
	clock := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	h.st.SetNow(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clock
	})
	return func() {
		t.Helper()
		mu.Lock()
		clock = clock.Add(31 * time.Second)
		mu.Unlock()
	}
}

func TestSharePost(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	ip := "203.0.113.60:9"
	const password = "correct-horse-1"
	owner, _ := h.account("post-owner@example.com", "Alex Rivera", password)
	sec, err := h.st.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, thread, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "Atlas", Title: "Helper", Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateMessage(ctx, owner.ID, thread.ID, "user", owner.ID, "owner note post"); err != nil {
		t.Fatal(err)
	}
	pip := acceptMember(t, h, owner, "post-pip@example.com", "Pip Lane", password)
	quinn := acceptMember(t, h, owner, "post-quinn@example.com", "Quinn Hale", password)
	if err := h.st.ShareAgent(ctx, owner.ID, agent.ID, pip.ID); err != nil {
		t.Fatal(err)
	}
	beforeUse, err := h.st.GetAgent(ctx, owner.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.loginPassword("post-pip@example.com", password, ip)

	one, err := h.st.CreateSharedMessage(ctx, pip.ID, agent.ID, "cursor alpha line")
	if err != nil {
		t.Fatal(err)
	}
	two, err := h.st.CreateSharedMessage(ctx, pip.ID, agent.ID, "cursor beta line")
	if err != nil {
		t.Fatal(err)
	}
	hx := map[string]string{"HX-Request": "true"}
	code, body, _ := h.do(http.MethodGet, "/agents/"+agent.ID+"/feed?since="+url.QueryEscape(one.ID), "", ip, hx)
	if code != http.StatusOK || strings.Count(body, `id="m-`+two.ID+`"`) != 1 || strings.Contains(body, `id="m-`+one.ID+`"`) || strings.Contains(body, `class="day"`) {
		t.Fatalf("cursor feed %d %s", code, body)
	}
	code, body, _ = h.do(http.MethodGet, "/agents/"+agent.ID+"/feed?since="+url.QueryEscape(two.ID), "", ip, hx)
	if code != http.StatusNoContent || body != "" {
		t.Fatalf("duplicate cursor %d %q", code, body)
	}
	code, body, _ = h.do(http.MethodGet, "/agents/"+agent.ID+"/feed?since=not-a-message", "", ip, hx)
	if code != http.StatusNoContent || body != "" {
		t.Fatalf("unknown cursor %d %q", code, body)
	}

	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/messages", h.form(url.Values{"body": {" "}}), ip, hx)
	if code != http.StatusBadRequest {
		t.Fatalf("empty %d", code)
	}
	before, err := h.st.ListMessages(ctx, owner.ID, thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/messages", h.form(url.Values{"body": {"nope"}, "thread": {"not-the-dm"}}), ip, hx)
	if code != http.StatusNotFound {
		t.Fatalf("wrong thread %d", code)
	}
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/messages?thread=not-the-dm", h.form(url.Values{"body": {"nope"}}), ip, hx)
	if code != http.StatusNotFound {
		t.Fatalf("wrong query thread %d", code)
	}
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/messages", h.form(url.Values{"body": {"nope"}, "file": {"notes.txt"}}), ip, hx)
	if code != http.StatusBadRequest {
		t.Fatalf("upload %d", code)
	}
	after, err := h.st.ListMessages(ctx, owner.ID, thread.ID)
	if err != nil || len(after) != len(before) {
		t.Fatalf("rejected posts stored a line %d %d", len(before), len(after))
	}

	code, body, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/messages", h.form(url.Values{"body": {"hello from pip"}}), ip, hx)
	if code != http.StatusOK || !strings.Contains(body, "hello from pip") {
		t.Fatalf("post %d", code)
	}
	runID := runIDFrom(t, body)
	msgs, err := h.st.ListMessages(ctx, owner.ID, thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	var posted store.Message
	humans := map[string]bool{}
	for _, m := range msgs {
		if m.ThreadID != thread.ID || m.UserID != owner.ID {
			t.Fatalf("message owner %#v", m)
		}
		if m.AuthorKind == "user" {
			humans[m.AuthorID] = true
		}
		if m.Body == "hello from pip" {
			posted = m
		}
	}
	if posted.ID == "" || posted.AuthorID != pip.ID {
		t.Fatalf("posted %#v", posted)
	}
	if !humans[owner.ID] || !humans[pip.ID] || len(humans) < 2 {
		t.Fatalf("humans %#v", humans)
	}
	row, err := h.st.GetRun(ctx, owner.ID, runID)
	if err != nil || row.UserID != owner.ID || row.ThreadID != thread.ID || row.AgentID != agent.ID {
		t.Fatalf("run %#v %v", row, err)
	}
	_, _, team, err := h.st.TeamRun(ctx, pip.ID, runID)
	if err != nil || team.ID != runID {
		t.Fatalf("team run %#v %v", team, err)
	}
	runs, err := h.st.ListThreadRuns(ctx, owner.ID, thread.ID)
	if err != nil || len(runs) != 1 || runs[0].ID != runID {
		t.Fatalf("runs %#v %v", runs, err)
	}
	used, err := h.st.GetAgent(ctx, owner.ID, agent.ID)
	if err != nil || used.LastUsedAt != beforeUse.LastUsedAt {
		t.Fatal("owner use stamp moved")
	}
	code, body, _ = h.do(http.MethodGet, "/agents/"+agent.ID+"/feed?since="+url.QueryEscape(posted.ID)+"&run="+url.QueryEscape(runID), "", ip, hx)
	if (code != http.StatusOK && code != http.StatusNoContent) || strings.Contains(body, `id="m-`+posted.ID+`"`) {
		t.Fatalf("sender line repeated %d %s", code, body)
	}

	h.logout(ip)
	h.loginPassword("post-quinn@example.com", password, ip)
	code, body, hdr := h.do(http.MethodGet, "/agents/"+agent.ID+"/feed", "", ip, hx)
	if code != http.StatusOK || hdr.Get("HX-Redirect") != "/?notice=unshared" || body != "" {
		t.Fatalf("htmx feed %d %s %q", code, hdr.Get("HX-Redirect"), body)
	}
	code, body, hdr = h.do(http.MethodGet, "/agents/"+agent.ID+"/feed", "", ip, nil)
	if code != http.StatusNotFound || body != "Not found\n" || hdr.Get("HX-Redirect") != "" {
		t.Fatalf("feed get %d %q %s", code, body, hdr.Get("HX-Redirect"))
	}
	_ = quinn
}

func TestShareRunControls(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	ip := "203.0.113.61:9"
	const password = "correct-horse-1"
	owner, _ := h.account("ctl-owner@example.com", "Alex Rivera", password)
	outsider, outsiderSecret := h.account("ctl-out@example.com", "Blair Quinn", password)
	sec, err := h.st.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, thread, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "Atlas", Title: "Helper", Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	pip := acceptMember(t, h, owner, "ctl-pip@example.com", "Pip Lane", password)
	if err := h.st.ShareAgent(ctx, owner.ID, agent.ID, pip.ID); err != nil {
		t.Fatal(err)
	}
	routine, err := h.st.CreateThread(ctx, owner.ID, "routine", agent.ID, "Nightly")
	if err != nil {
		t.Fatal(err)
	}
	routineRun, err := h.st.CreateRun(ctx, owner.ID, routine.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.loginPassword("ctl-pip@example.com", password, ip)
	hx := map[string]string{"HX-Request": "true"}
	code, body, hdr := h.do(http.MethodGet, "/runs/"+routineRun.ID+"/events", "", ip, nil)
	if code != http.StatusNotFound || strings.Contains(hdr.Get("Content-Type"), "event-stream") || strings.Contains(body, routineRun.ID) {
		t.Fatalf("routine sse %d %s", code, hdr.Get("Content-Type"))
	}
	for _, path := range []string{
		"/runs/" + routineRun.ID + "/stop",
		"/runs/" + routineRun.ID + "/retry",
		"/runs/" + routineRun.ID + "/approvals/missing/approve",
	} {
		code, _, _ = h.do(http.MethodPost, path, h.form(url.Values{}), ip, nil)
		if code != http.StatusNotFound {
			t.Fatalf("%s %d", path, code)
		}
	}

	queued, err := h.st.CreateRun(ctx, owner.ID, thread.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	code, _, hdr = h.do(http.MethodPost, "/runs/"+queued.ID+"/stop", h.form(url.Values{}), ip, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("stop %d %s", code, hdr.Get("Location"))
	}
	stopped, err := h.st.GetRun(ctx, owner.ID, queued.ID)
	if err != nil || stopped.Status != "stopped" || stopped.UserID != owner.ID {
		t.Fatalf("stopped %#v %v", stopped, err)
	}

	msg, err := h.st.CreateSharedMessage(ctx, pip.ID, agent.ID, "retry me")
	if err != nil {
		t.Fatal(err)
	}
	failed, err := h.st.CreateRun(ctx, owner.ID, thread.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetMessageRun(ctx, owner.ID, msg.ID, failed.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.FailRun(ctx, owner.ID, failed.ID, "boom", 0); err != nil {
		t.Fatal(err)
	}
	code, body, _ = h.do(http.MethodPost, "/runs/"+failed.ID+"/retry", h.form(url.Values{}), ip, hx)
	if code != http.StatusOK {
		t.Fatalf("retry %d %s", code, body)
	}
	nextID := runIDFrom(t, body)
	if nextID == failed.ID {
		t.Fatal("retry reused the run")
	}
	next, err := h.st.GetRun(ctx, owner.ID, nextID)
	if err != nil || next.UserID != owner.ID || next.ThreadID != thread.ID {
		t.Fatalf("retried %#v %v", next, err)
	}

	waiting, err := h.st.CreateRun(ctx, owner.ID, thread.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	ap, err := h.st.RecordPermission(ctx, owner.ID, waiting.ID, json.RawMessage(`{"id":"req-share","tool":"bash","arguments":{"command":"ls"}}`), h.st.Now().Add(time.Hour), 1)
	if err != nil {
		t.Fatal(err)
	}
	code, _, _ = h.do(http.MethodPost, "/runs/"+waiting.ID+"/approvals/"+ap.ID+"/always", h.form(url.Values{}), ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("always %d", code)
	}
	still, err := h.st.GetApproval(ctx, owner.ID, ap.ID)
	if err != nil || still.Status != "pending" || still.DecidedBy != "" {
		t.Fatalf("always touched %#v %v", still, err)
	}
	h.srv.SetClient(&scriptClient{})
	code, body, _ = h.do(http.MethodPost, "/runs/"+waiting.ID+"/approvals/"+ap.ID+"/approve", h.form(url.Values{}), ip, nil)
	if code != http.StatusOK {
		t.Fatalf("approve %d %s", code, body)
	}
	decided, err := h.st.GetApproval(ctx, owner.ID, ap.ID)
	if err != nil || decided.Status != "approved" || decided.DecidedBy != pip.ID || decided.UserID != owner.ID {
		t.Fatalf("decision %#v %v", decided, err)
	}

	h.logout(ip)
	h.login("ctl-out@example.com", password, outsiderSecret, ip, false)
	code, body, hdr = h.do(http.MethodGet, "/runs/"+waiting.ID+"/events", "", ip, nil)
	if code != http.StatusNotFound || strings.Contains(hdr.Get("Content-Type"), "event-stream") {
		t.Fatalf("outsider sse %d %s %s", code, hdr.Get("Content-Type"), body)
	}
	code, _, _ = h.do(http.MethodPost, "/runs/"+waiting.ID+"/approvals/"+ap.ID+"/deny", h.form(url.Values{}), ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("outsider deny %d", code)
	}
	_ = outsider
}

func TestShareQuietStream(t *testing.T) {
	h := newHarness(t)
	h.srv.SetKeepalive(time.Minute)
	advance := shareClock(t, h)
	ctx := context.Background()
	ip := "203.0.113.62:9"
	const password = "correct-horse-1"
	owner, secret := h.account("quiet-owner@example.com", "Alex Rivera", password)
	advance()
	h.login("quiet-owner@example.com", password, secret, ip, false)
	sec, err := h.st.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, thread, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "Atlas", Title: "Helper", Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	pip := acceptMember(t, h, owner, "quiet-pip@example.com", "Pip Lane", password)
	if err := h.st.ShareAgent(ctx, owner.ID, agent.ID, pip.ID); err != nil {
		t.Fatal(err)
	}
	h.logout(ip)
	h.loginPassword("quiet-pip@example.com", password, ip)
	runRow, err := h.st.CreateRun(ctx, owner.ID, thread.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.RecordPermission(ctx, owner.ID, runRow.ID, json.RawMessage(`{"id":"req-quiet","tool":"bash","arguments":{"command":"ls"}}`), h.st.Now().Add(time.Hour), 1); err != nil {
		t.Fatal(err)
	}
	live := httptest.NewServer(h.srv.Handler())
	t.Cleanup(live.Close)
	src := h.cookieList()
	cookies := make([]*http.Cookie, len(src))
	copy(cookies, src)

	reqCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	done := make(chan error, 1)
	started := make(chan struct{})
	go func() {
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, live.URL+"/runs/"+runRow.ID+"/events", nil)
		if err != nil {
			done <- err
			return
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- err
			return
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK || !strings.Contains(res.Header.Get("Content-Type"), "text/event-stream") {
			raw, _ := io.ReadAll(io.LimitReader(res.Body, 256))
			done <- &statusError{code: res.StatusCode, body: res.Header.Get("Content-Type") + " " + string(raw)}
			return
		}
		close(started)
		buf := make([]byte, 4096)
		for {
			if _, err := res.Body.Read(buf); err != nil {
				done <- err
				return
			}
		}
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatal(err)
	case <-time.After(2 * time.Second):
		t.Fatal("stream did not open")
	}
	select {
	case err := <-done:
		t.Fatalf("stream ended before revoke: %v", err)
	case <-time.After(400 * time.Millisecond):
	}

	h.logout(ip)
	advance()
	h.login("quiet-owner@example.com", password, secret, ip, false)
	code, _, hdr := h.do(http.MethodPost, "/agents/"+agent.ID+"/share", h.form(url.Values{"share": {"1"}}), ip, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/agents/"+agent.ID+"?panel=agent" {
		t.Fatalf("revoke %d %s", code, hdr.Get("Location"))
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("stream ended without an error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("quiet stream waited for keepalive")
	}
	_ = pip
}

func TestShareSidebarFlagStaysForOwner(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	const password = "correct-horse-1"
	owner, _ := h.account("side-owner@example.com", "Alex Rivera", password)
	sec, err := h.st.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, thread, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "Atlas", Title: "Helper", Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	pip := acceptMember(t, h, owner, "side-pip@example.com", "Pip Lane", password)
	if err := h.st.ShareAgent(ctx, owner.ID, agent.ID, pip.ID); err != nil {
		t.Fatal(err)
	}
	runRow, err := h.st.CreateRun(ctx, owner.ID, thread.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.srv.rememberSidebar(runRow.ID, agent.ID)
	h.srv.markSections(runRow.ID)
	var buf bytes.Buffer
	if err := h.srv.writeSidebar(ctx, &buf, pip, runRow, "csrf-token"); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Fatalf("grantee consumed the sidebar %s", buf.String())
	}
	if err := h.srv.writeSidebar(ctx, &buf, owner, runRow, "csrf-token"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `id="sb-kind-agents"`) || !strings.Contains(buf.String(), "Atlas") {
		t.Fatalf("owner frame %s", buf.String())
	}
}
