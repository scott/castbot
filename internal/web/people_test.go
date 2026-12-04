package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scott/castbot/internal/store"
)

func TestOwnerManagesPeople(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	ip := "203.0.113.77:9"
	const password = "correct-horse-1"
	owner, ownerSecret := h.account("alex-people@example.com", "Alex Rivera", password)
	blair, blairSecret := h.account("blair-people@example.com", "Blair Quinn", password)
	var clockMu sync.Mutex
	clock := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
	h.st.SetNow(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clock
	})
	signIn := func(email, secret string) {
		t.Helper()
		clockMu.Lock()
		clock = clock.Add(31 * time.Second)
		clockMu.Unlock()
		h.login(email, password, secret, ip, false)
	}
	signIn("alex-people@example.com", ownerSecret)
	pip := acceptMember(t, h, owner, "pip-people@example.com", "Pip Lane", password)

	sec, err := h.st.SystemSection(ctx, pip.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	notebook, thread, err := h.st.CreateAgent(ctx, pip.ID, store.AgentInput{SectionID: sec.ID, Name: "Notebook", Title: "Notes", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	ownerSec, err := h.st.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	atlas, _, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{SectionID: ownerSec.ID, Name: "Atlas", Title: "Helper", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}

	code, body, _ := h.do(http.MethodGet, "/settings", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, `href="/settings/people/`+pip.ID+`"`) || !strings.Contains(body, "An owner can change a person's role") {
		t.Fatalf("people list %d", code)
	}
	code, _, _ = h.do(http.MethodGet, "/settings/people/"+owner.ID, "", ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("self %d", code)
	}

	h.logout(ip)
	h.loginPassword("pip-people@example.com", password, ip)
	for _, path := range []string{
		"/settings/people/" + owner.ID + "/role",
		"/settings/people/" + owner.ID + "/access",
		"/settings/people/" + owner.ID + "/reinvite",
		"/settings/people/" + owner.ID + "/remove",
	} {
		code, _, _ = h.do(http.MethodPost, path, h.form(url.Values{"role": {"owner"}, "access": {"1"}, "confirm": {"yes"}}), ip, nil)
		if code != http.StatusNotFound {
			t.Fatalf("member %s %d", path, code)
		}
	}
	code, _, _ = h.do(http.MethodGet, "/settings/people/"+owner.ID, "", ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("member page %d", code)
	}
	code, _, _ = h.do(http.MethodGet, "/agents/"+atlas.ID, "", ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("private atlas %d", code)
	}

	h.logout(ip)
	signIn("blair-people@example.com", blairSecret)
	code, _, _ = h.do(http.MethodGet, "/settings/people/"+pip.ID, "", ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("other workspace %d", code)
	}
	code, _, _ = h.do(http.MethodPost, "/settings/people/"+pip.ID+"/role", h.form(url.Values{"role": {"owner"}}), ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("other role %d", code)
	}

	h.logout(ip)
	signIn("alex-people@example.com", ownerSecret)
	code, body, _ = h.do(http.MethodGet, "/agents/"+notebook.ID, "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, "?panel=machine") || strings.Contains(body, "?panel=share") || !strings.Contains(body, `data-name="Atlas"`) || strings.Contains(body, `data-name="Notebook"`) {
		t.Fatalf("steward chat %d", code)
	}
	code, body, _ = h.do(http.MethodGet, "/agents/"+notebook.ID+"?panel=agent", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, `class="ptabs"`) || !strings.Contains(body, "Created by Pip Lane.") || strings.Contains(body, "share-pane") || !strings.Contains(body, "<span>Machine</span>") {
		t.Fatalf("steward panel %d", code)
	}
	code, body, _ = h.do(http.MethodPost, "/agents/"+notebook.ID+"/messages", h.form(url.Values{"body": {"owner note on notebook"}, "thread": {thread.ID}}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK || !strings.Contains(body, "owner note on notebook") {
		t.Fatalf("steward post %d", code)
	}
	msgs, err := h.st.ListMessages(ctx, pip.ID, thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	var posted bool
	for _, msg := range msgs {
		if msg.Body == "owner note on notebook" {
			posted = true
			if msg.UserID != pip.ID || msg.AuthorID != owner.ID || msg.AuthorKind != "user" {
				t.Fatalf("author %#v", msg)
			}
		}
	}
	if !posted {
		t.Fatal("post was not stored")
	}

	code, body, _ = h.do(http.MethodGet, "/settings/people/"+pip.ID, "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, "Save role") || !strings.Contains(body, "Notebook") || !strings.Contains(body, atlas.ID) || !strings.Contains(body, "Send a new sign-in link") {
		t.Fatalf("person page %d", code)
	}
	code, body, _ = h.do(http.MethodPost, "/settings/people/"+pip.ID+"/role", h.form(url.Values{"role": {"admin"}}), ip, nil)
	if code != http.StatusBadRequest || !strings.Contains(body, "Choose member or owner.") {
		t.Fatalf("bad role %d", code)
	}
	code, _, hdr := h.do(http.MethodPost, "/settings/people/"+pip.ID+"/role", h.form(url.Values{"role": {"owner"}}), ip, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/settings/people/"+pip.ID {
		t.Fatalf("promote %d %s", code, hdr.Get("Location"))
	}
	code, body, _ = h.do(http.MethodGet, "/settings/people/"+pip.ID, "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, `value="owner" selected`) {
		t.Fatalf("owner role %d", code)
	}
	code, body, _ = h.do(http.MethodPost, "/settings/people/"+pip.ID+"/remove", h.form(url.Values{"confirm": {"yes"}}), ip, nil)
	if code != http.StatusConflict || !strings.Contains(body, "Make this person a member before removing them.") {
		t.Fatalf("remove owner %d", code)
	}
	code, _, hdr = h.do(http.MethodPost, "/settings/people/"+pip.ID+"/role", h.form(url.Values{"role": {"member"}}), ip, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("demote %d", code)
	}

	code, body, _ = h.do(http.MethodPost, "/settings/people/"+pip.ID+"/access", h.form(url.Values{"access": {"1"}, "agent": {notebook.ID}}), ip, nil)
	if code != http.StatusBadRequest || !strings.Contains(body, "Choose bots this person does not already own.") {
		t.Fatalf("own access %d", code)
	}
	code, _, _ = h.do(http.MethodPost, "/settings/people/"+pip.ID+"/access", h.form(url.Values{"access": {"1"}, "agent": {"missing-bot"}}), ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("unknown bot %d", code)
	}
	code, _, hdr = h.do(http.MethodPost, "/settings/people/"+pip.ID+"/access", h.form(url.Values{"access": {"1"}, "agent": {atlas.ID}}), ip, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("grant %d %s", code, hdr.Get("Location"))
	}
	code, body, _ = h.do(http.MethodGet, "/settings/people/"+pip.ID, "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, `value="`+atlas.ID+`" checked`) {
		t.Fatalf("checked %d", code)
	}

	h.logout(ip)
	h.loginPassword("pip-people@example.com", password, ip)
	code, body, _ = h.do(http.MethodGet, "/agents/"+atlas.ID, "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, "?panel=share") || strings.Contains(body, "?panel=machine") {
		t.Fatalf("shared atlas %d", code)
	}
	h.logout(ip)
	signIn("alex-people@example.com", ownerSecret)
	code, _, hdr = h.do(http.MethodPost, "/settings/people/"+pip.ID+"/access", h.form(url.Values{"access": {"1"}}), ip, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("clear %d", code)
	}
	h.logout(ip)
	h.loginPassword("pip-people@example.com", password, ip)
	code, _, _ = h.do(http.MethodGet, "/agents/"+atlas.ID, "", ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("revoked atlas %d", code)
	}

	h.logout(ip)
	signIn("alex-people@example.com", ownerSecret)
	code, body, _ = h.do(http.MethodPost, "/settings/people/"+pip.ID+"/reinvite", h.form(nil), ip, nil)
	if code != http.StatusOK || !strings.Contains(body, "Copy this sign-in link now. It is shown once.") {
		t.Fatalf("reinvite %d", code)
	}
	token := oneInviteToken(t, body)
	code, body, _ = h.do(http.MethodGet, "/settings", "", ip, nil)
	if code != http.StatusOK || strings.Contains(body, "Invite pending") || strings.Contains(body, token) {
		t.Fatal("reset showed as a new invite")
	}

	h.logout(ip)
	code, body, _ = h.do(http.MethodGet, "/invite/"+token, "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, "Set a new password") || !strings.Contains(body, "Save password") || strings.Contains(body, "Create account") {
		t.Fatalf("reset page %d", code)
	}
	const fresh = "fresh-password-1"
	code, _, hdr = h.do(http.MethodPost, "/invite/"+token, h.form(url.Values{"password": {fresh}, "again": {fresh}}), ip, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/" {
		t.Fatalf("accept reset %d %s", code, hdr.Get("Location"))
	}
	code, _, _ = h.do(http.MethodGet, "/?list=1", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("signed in after reset %d", code)
	}
	h.logout(ip)
	h.do(http.MethodGet, "/login", "", ip, nil)
	code, _, hdr = h.do(http.MethodPost, "/login", h.form(url.Values{"email": {"pip-people@example.com"}, "password": {password}}), ip, nil)
	if code == http.StatusSeeOther && (hdr.Get("Location") == "/" || hdr.Get("Location") == "/login/code") {
		t.Fatalf("old password still worked %s", hdr.Get("Location"))
	}
	h.loginPassword("pip-people@example.com", fresh, ip)

	h.logout(ip)
	signIn("alex-people@example.com", ownerSecret)
	code, body, _ = h.do(http.MethodGet, "/settings/people/"+pip.ID+"?remove=1", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, "s bots") || !strings.Contains(body, "loses access") {
		t.Fatalf("confirm %d", code)
	}
	code, _, hdr = h.do(http.MethodPost, "/settings/people/"+pip.ID+"/remove", h.form(url.Values{"confirm": {"yes"}}), ip, nil)
	if code != http.StatusSeeOther || hdr.Get("Location") != "/settings#people" {
		t.Fatalf("remove %d %s", code, hdr.Get("Location"))
	}
	code, body, _ = h.do(http.MethodGet, "/settings", "", ip, nil)
	if code != http.StatusOK || strings.Contains(body, "pip-people@example.com") || !strings.Contains(body, "s bots") || !strings.Contains(body, `data-name="Notebook"`) {
		t.Fatal("removed person still listed, or the bots section is missing")
	}
	code, body, _ = h.do(http.MethodGet, "/agents/"+notebook.ID+"?panel=agent", "", ip, nil)
	if code != http.StatusOK || strings.Contains(body, "Created by Pip Lane.") || !strings.Contains(body, `class="ptabs"`) {
		t.Fatalf("owned after move %d", code)
	}

	h.logout(ip)
	h.do(http.MethodGet, "/login", "", ip, nil)
	code, _, hdr = h.do(http.MethodPost, "/login", h.form(url.Values{"email": {"pip-people@example.com"}, "password": {fresh}}), ip, nil)
	if code == http.StatusSeeOther && hdr.Get("Location") == "/" {
		t.Fatal("removed person signed in")
	}
	if blair.ID == "" {
		t.Fatal("blair missing")
	}
}
