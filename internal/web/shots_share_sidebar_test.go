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
	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/store"
)

func TestShotsShareSidebar(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	browser, cleanup := shotBrowser(t)
	defer cleanup()
	dir := filepath.Join("..", "..", "docs", "evidence", "share-sidebar")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, theme := range []string{"dark", "light"} {
		theme := theme
		for _, vp := range []struct {
			w, h int
			name string
		}{{1280, 800, "1280"}, {390, 844, "390"}} {
			vp := vp
			t.Run(theme+"-"+vp.name, func(t *testing.T) {
				shootShareSidebar(t, browser, dir, vp.w, vp.h, theme, vp.name)
			})
		}
	}
}

func shootShareSidebar(t *testing.T, browser context.Context, dir string, width, height int, theme, name string) {
	t.Helper()
	h := newHarness(t)
	h.srv.SetDevEcho(false)
	fake := host.NewFake()
	h.srv.SetHost(fake, "example.invalid/castbot-runtime:share", "https://castbot.example")
	ctx := context.Background()
	owner, _ := h.account("share-side-"+theme+"-"+name+"@example.com", "Alex Rivera", "correct-horse-1")
	if err := h.st.UpdateTheme(ctx, owner.ID, theme); err != nil {
		t.Fatal(err)
	}
	sec, err := h.st.CreateSection(ctx, owner.ID, "Work")
	if err != nil {
		t.Fatal(err)
	}
	agent, _, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "Travel Agent", Title: "Trip planner",
		Description: "Plans a Hawaii trip.", Model: "digitalocean/deepseek-v3.2", Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	readyMachine(t, h, fake, agent, "vm-share-"+theme+"-"+name, "running")
	dm, err := h.st.DMThread(ctx, owner.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateMessage(ctx, owner.ID, dm.ID, "agent", agent.ID, "Shall we continue planning your Hawaii trip?"); err != nil {
		t.Fatal(err)
	}
	miller := acceptMember(t, h, owner, "miller-"+theme+"-"+name+"@example.com", "Miller", "correct-horse-1")
	if err := h.st.UpdateTheme(ctx, miller.ID, theme); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateSection(ctx, miller.ID, "Trips"); err != nil {
		t.Fatal(err)
	}
	if err := h.st.ShareAgent(ctx, owner.ID, agent.ID, miller.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateMessage(ctx, owner.ID, dm.ID, "user", miller.ID, "Hi I am new in this chat, can you catch me up?"); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(h.srv.Handler())
	t.Cleanup(ts.Close)
	tabCtx := tab(t, browser)
	page := ts.URL + "/agents/" + agent.ID
	if err := chromedp.Run(tabCtx, cliOpen(t, ts.URL, sessionToken(t, h, miller.ID), page, width, height)...); err != nil {
		t.Fatal(err)
	}
	if name == "390" {
		// The composer label is a placeholder, so it is not in innerText.
		// Headings are uppercased by CSS, so the closed check uses the help
		// sentence and the pin form, which only exist in the sidebar.
		closed := `(function(){var t=document.body.innerText||'';var pane=document.querySelector('#agent-panel.s19pane');var pin=document.querySelector('form[action$="/pin"]');var area=document.querySelector('#composer textarea');var ph=area?(area.getAttribute('placeholder')||''):'';return ph.indexOf('Message Travel Agent')>=0&&t.indexOf('Hi I am new in this chat')>=0&&t.indexOf('This places the bot in your sidebar only.')<0&&!pane&&!pin&&t.indexOf('\u2014')<0;})()`
		if err := chromedp.Run(tabCtx, shotPoll(t, "closed share chat", js(closed))); err != nil {
			t.Fatal(err)
		}
		assertNoSideScroll(t, tabCtx)
		assertShotClean(t, tabCtx)
		saveShot(t, tabCtx, filepath.Join(dir, "chat-"+theme+"-390.png"))
		if err := chromedp.Run(tabCtx, chromedp.Click(`[data-panel-toggle]`, chromedp.ByQuery)); err != nil {
			t.Fatal(err)
		}
	}
	// h4 text is uppercased in innerText. Read the heading from textContent.
	open := `(function(){var t=document.body.innerText||'';var pane=document.querySelector('#agent-panel.s19pane');var pin=document.querySelector('#agent-panel form[action$="/pin"] button');var mainPin=document.querySelector('.main form[action$="/pin"]');var side=false;var heads=pane?pane.querySelectorAll('h4'):[];for(var i=0;i<heads.length;i++){if(heads[i].textContent.trim()==='Your sidebar')side=true;}return !!pane&&!!pin&&pin.textContent.trim()==='Pin'&&!mainPin&&side&&t.indexOf('Shared by')>=0&&t.indexOf('Alex Rivera')>=0&&t.indexOf('Trip planner')>=0&&t.indexOf('Plans a Hawaii trip.')>=0&&t.indexOf('This places the bot in your sidebar only.')>=0&&t.indexOf('\u2014')<0;})()`
	if err := chromedp.Run(tabCtx, shotPoll(t, "share sidebar", js(open))); err != nil {
		t.Fatal(err)
	}
	assertNoSideScroll(t, tabCtx)
	if name == "1280" {
		// Pin and Move are full form posts. The document navigates, so a
		// poll that started on the previous page dies with it.
		markDoc(t, tabCtx)
		var pinnedClick bool
		pinCtx, pinCancel := context.WithTimeout(tabCtx, 8*time.Second)
		err := chromedp.Run(pinCtx, chromedp.Evaluate(js(`(function(){var form=document.querySelector('#agent-panel form[action$="/pin"]');if(!form)return false;form.requestSubmit();return true;})()`), &pinnedClick))
		pinCancel()
		if err != nil && !containsNav(err) && pinCtx.Err() == nil {
			t.Fatalf("pin %v %v", pinnedClick, err)
		}
		if err == nil && !pinnedClick {
			t.Fatal("pin form missing")
		}
		pinned := `(function(){if(document.documentElement.dataset.shotmark==='1')return false;var btn=document.querySelector('#agent-panel form[action$="/pin"] button');var sub=document.querySelector('.ch-h .who-btn .sub');var mainPin=document.querySelector('.main form[action$="/pin"]');return !!btn&&btn.textContent.trim()==='Unpin'&&!!sub&&sub.textContent.indexOf('Pinned')===0&&!mainPin;})()`
		waitNavShot(t, tabCtx, "pinned", pinned)
		markDoc(t, tabCtx)
		var moved bool
		moveCtx, moveCancel := context.WithTimeout(tabCtx, 8*time.Second)
		err = chromedp.Run(moveCtx, chromedp.Evaluate(js(`(function(){var sel=document.querySelector('#agent-panel select[name="section"]');if(!sel)return false;for(var i=0;i<sel.options.length;i++){if(sel.options[i].text==='Trips'){sel.selectedIndex=i;var form=sel.closest('form');if(!form)return false;form.requestSubmit();return true;}}return false;})()`), &moved))
		moveCancel()
		if err != nil && !containsNav(err) && moveCtx.Err() == nil {
			t.Fatalf("move %v %v", moved, err)
		}
		if err == nil && !moved {
			t.Fatal("section was not submitted")
		}
		placed := `(function(){if(document.documentElement.dataset.shotmark==='1')return false;var sub=document.querySelector('.ch-h .who-btn .sub');var sel=document.querySelector('#agent-panel select[name="section"]');var opt=sel&&sel.options[sel.selectedIndex];return !!sub&&sub.textContent==='Pinned · Trips'&&!!opt&&opt.text==='Trips';})()`
		waitNavShot(t, tabCtx, "moved", placed)
		if err := chromedp.Run(tabCtx, pageReady(t)); err != nil {
			t.Fatal(err)
		}
	}
	assertNoSideScroll(t, tabCtx)
	assertShotClean(t, tabCtx)
	saveShot(t, tabCtx, filepath.Join(dir, "sidebar-"+theme+"-"+name+".png"))
}
