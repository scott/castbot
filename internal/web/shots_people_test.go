//go:build shots

package web

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/scott/castbot/internal/store"
)

func TestShotsPeople(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	browser, cleanup := shotBrowser(t)
	defer cleanup()
	dir := filepath.Join("..", "..", "docs", "evidence", "people")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	base, session, pipID, notebookID, invitePath := seedPeopleShot(t)
	for _, vp := range []struct {
		w, h int
		name string
	}{{1280, 800, "1280"}, {390, 844, "390"}} {
		for _, kind := range []string{"person", "panel", "confirm", "reset"} {
			t.Run(kind+"-"+vp.name, func(t *testing.T) {
				shootPeople(t, browser, dir, base, session, pipID, notebookID, invitePath, vp.w, vp.h, vp.name, kind)
			})
		}
	}
}

func seedPeopleShot(t *testing.T) (base, session, pipID, notebookID, invitePath string) {
	t.Helper()
	h := newHarness(t)
	h.srv.SetDevEcho(false)
	h.st.SetNow(func() time.Time { return time.Date(2026, 12, 3, 16, 0, 0, 0, time.UTC) })
	ctx := context.Background()
	owner, _ := h.account("alex-people-shot@example.com", "Alex Rivera", "correct-horse-1")
	pip := acceptMember(t, h, owner, "pip-people-shot@example.com", "Pip Lane", "correct-horse-1")
	sec, err := h.st.SystemSection(ctx, pip.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	notebook, _, err := h.st.CreateAgent(ctx, pip.ID, store.AgentInput{SectionID: sec.ID, Name: "Notebook", Title: "Notes", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	ownerSec, err := h.st.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{SectionID: ownerSec.ID, Name: "Atlas", Title: "Helper", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	_, token, err := h.st.CreateResetInvite(ctx, owner.ID, pip.ID)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(h.srv.Handler())
	t.Cleanup(ts.Close)
	return ts.URL, sessionToken(t, h, owner.ID), pip.ID, notebook.ID, "/invite/" + token
}

func shootPeople(t *testing.T, browser context.Context, dir, base, session, pipID, notebookID, invitePath string, width, height int, name, kind string) {
	t.Helper()
	page := base + "/settings/people/" + pipID
	needle := `(function(){var t=document.body.innerText||'';return t.indexOf('Save role')>=0&&t.indexOf('Bots they can open')>=0&&t.indexOf('Atlas')>=0&&t.indexOf('Notebook')>=0&&t.indexOf('Send a new sign-in link')>=0&&t.indexOf('Remove Pip Lane')>=0&&t.indexOf('\u2014')<0&&t.indexOf('\u2013')<0;})()`
	openSession := session
	switch kind {
	case "panel":
		page = base + "/agents/" + notebookID + "?panel=agent"
		needle = `(function(){var t=document.body.innerText||'';return t.indexOf('Created by Pip Lane.')>=0&&t.indexOf('Machine')>=0&&t.indexOf('Secrets')>=0&&t.indexOf('Notebook')>=0&&t.indexOf('Shared by')<0&&t.indexOf('\u2014')<0;})()`
	case "confirm":
		page = base + "/settings/people/" + pipID + "?remove=1"
		needle = `(function(){var t=document.body.innerText||'';return t.indexOf('loses access')>=0&&t.indexOf('Pip Lane')>=0&&t.indexOf('bots')>=0&&t.indexOf('\u2014')<0;})()`
	case "reset":
		page = base + invitePath
		openSession = ""
		needle = `(function(){var t=document.body.innerText||'';return t.indexOf('Set a new password')>=0&&t.indexOf('Save password')>=0&&t.indexOf('Create account')<0&&t.indexOf('cbi_')<0&&t.indexOf('\u2014')<0;})()`
	}
	ctx := tab(t, browser)
	if err := chromedp.Run(ctx, cliOpen(t, base, openSession, page, width, height)...); err != nil {
		t.Fatalf("open %s: %s", kind, redactInvite(err.Error(), invitePath))
	}
	if err := chromedp.Run(ctx, shotPoll(t, "people "+kind, js(needle))); err != nil {
		var text string
		_ = chromedp.Run(ctx, chromedp.Evaluate(js(`document.body?document.body.innerText:''`), &text))
		t.Fatalf("needle %s: %s\n%s", kind, redactInvite(err.Error(), invitePath), redactInvite(text, invitePath))
	}
	assertNoSideScroll(t, ctx)
	assertShotClean(t, ctx)
	saveShot(t, ctx, filepath.Join(dir, kind+"-dark-"+name+".png"))
}
