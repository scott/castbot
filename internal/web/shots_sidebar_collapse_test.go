//go:build shots

package web

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/store"
)

func TestShotsSidebarCollapse(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	browser, cleanup := shotBrowser(t)
	defer cleanup()
	dir := filepath.Join("..", "..", "docs", "evidence", "sidebar-collapse")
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
				shootSidebarCollapse(t, browser, dir, vp.w, vp.h, theme, vp.name)
			})
		}
	}
}

func shootSidebarCollapse(t *testing.T, browser context.Context, dir string, width, height int, theme, name string) {
	t.Helper()
	h := newHarness(t)
	h.srv.SetDevEcho(false)
	fake := host.NewFake()
	h.srv.SetHost(fake, "example.invalid/castbot-runtime:sb", "https://castbot.example")
	ctx := context.Background()
	user, _ := h.account("sb-shot-"+theme+"-"+name+"@example.com", "Alex Rivera", "correct-horse-1")
	if err := h.st.UpdateTheme(ctx, user.ID, theme); err != nil {
		t.Fatal(err)
	}
	secs, err := h.st.ListSections(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	var pinnedSec, agentSec string
	for _, s := range secs {
		if s.Kind == "pinned" {
			pinnedSec = s.ID
		}
		if s.Kind == "agents" {
			agentSec = s.ID
		}
	}
	if pinnedSec == "" {
		pinnedSec = agentSec
	}
	workSec, err := h.st.CreateSection(ctx, user.ID, "Work")
	if err != nil {
		t.Fatal(err)
	}
	atlas, _, err := h.st.CreateAgent(ctx, user.ID, store.AgentInput{
		SectionID: pinnedSec, Name: "Atlas", Title: "Ops helper", Color: "c1",
		Model: "digitalocean/deepseek-v3.2", Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	pip, _, err := h.st.CreateAgent(ctx, user.ID, store.AgentInput{
		SectionID: agentSec, Name: "Pip", Title: "Researcher", Color: "c2",
		Model: "digitalocean/deepseek-v3.2", Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	ledger, _, err := h.st.CreateAgent(ctx, user.ID, store.AgentInput{
		SectionID: workSec.ID, Name: "Ledger", Title: "Finance analyst", Color: "c3",
		Model: "digitalocean/deepseek-v3.2", Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	readyMachine(t, h, fake, atlas, "vm-atlas-"+theme+"-"+name, "running")
	readyMachine(t, h, fake, pip, "vm-pip-"+theme+"-"+name, "running")
	readyMachine(t, h, fake, ledger, "vm-ledger-"+theme+"-"+name, "paused")
	if _, err := h.st.CreateGroup(ctx, user.ID, "Standup", []string{atlas.ID, pip.ID}, nil); err != nil {
		t.Fatal(err)
	}
	dm, err := h.st.DMThread(ctx, user.ID, atlas.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateMessage(ctx, user.ID, dm.ID, "user", user.ID, "Check the deploy status."); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateMessage(ctx, user.ID, dm.ID, "agent", atlas.ID, "All services are healthy and responding within normal latency."); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewTLSServer(h.srv.Handler())
	t.Cleanup(ts.Close)
	tabCtx := tab(t, browser)
	tok := sessionToken(t, h, user.ID)

	if name == "390" {
		page := ts.URL + "/?list=1"
		if err := chromedp.Run(tabCtx, cliOpen(t, ts.URL, tok, page, width, height)...); err != nil {
			t.Fatal(err)
		}
		// Even if collapsed preference is set in localStorage from desktop,
		// phone view keeps the full agent list with bot names visible and hides the toggle.
		var ok bool
		if err := chromedp.Run(tabCtx,
			chromedp.Evaluate(`(function(){localStorage.setItem('castbot.sidebar','collapsed');document.documentElement.classList.add('sb-collapsed');return true;})()`, nil),
			chromedp.Evaluate(`(function(){var sb=document.querySelector('.sb');var tog=document.querySelector('[data-sb-toggle]');var who=document.querySelector('.sb a.ag[data-name="Atlas"] .who');var sr=sb&&sb.getBoundingClientRect();var wr=who&&who.getBoundingClientRect();return !!sr&&sr.width>=350&&(!tog||getComputedStyle(tog).display==='none')&&!!wr&&wr.width>50;})()`, &ok),
		); err != nil {
			t.Fatal(err)
		}
		if !ok {
			t.Fatal("phone sidebar should stay full width even when desktop collapsed preference is set")
		}
		assertNoSideScroll(t, tabCtx)
		assertShotClean(t, tabCtx)
		saveShot(t, tabCtx, filepath.Join(dir, "mobile-"+theme+"-390.png"))
		return
	}

	page := ts.URL + "/agents/" + atlas.ID
	if err := chromedp.Run(tabCtx, cliOpen(t, ts.URL, tok, page, width, height)...); err != nil {
		t.Fatal(err)
	}
	expandedCheck := `(function(){var sb=document.querySelector('.sb');var tog=document.querySelector('[data-sb-toggle]');var sr=sb&&sb.getBoundingClientRect();var who=document.querySelector('.sb a.ag[data-name="Atlas"] .who');var wr=who&&who.getBoundingClientRect();return !!sr&&Math.round(sr.width)===284&&!!tog&&tog.getAttribute('aria-expanded')==='true'&&!!wr&&wr.width>40&&!document.documentElement.classList.contains('sb-collapsed');})()`
	if err := chromedp.Run(tabCtx, shotPoll(t, "expanded sidebar", js(expandedCheck))); err != nil {
		t.Fatal(err)
	}
	assertNoSideScroll(t, tabCtx)
	assertShotClean(t, tabCtx)
	saveShot(t, tabCtx, filepath.Join(dir, "expanded-"+theme+"-1280.png"))

	// Click collapse button and verify icon-only 72px rail.
	if err := chromedp.Run(tabCtx, chromedp.Click(`[data-sb-toggle]`, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	collapsedCheck := `(function(){
		var sb=document.querySelector('.sb');
		var tog=document.querySelector('[data-sb-toggle]');
		var sr=sb&&sb.getBoundingClientRect();
		var search=document.querySelector('.sb .search');
		var who=document.querySelector('.sb a.ag[data-name="Atlas"] .who');
		var av=document.querySelector('.sb a.ag[data-name="Atlas"] .av');
		var head=document.querySelector('.sb .sec h4');
		var wr=who&&who.getBoundingClientRect();
		var ar=av&&av.getBoundingClientRect();
		return document.documentElement.classList.contains('sb-collapsed')
			&& localStorage.getItem('castbot.sidebar')==='collapsed'
			&& !!sr && Math.round(sr.width)===72
			&& !!tog && tog.getAttribute('aria-expanded')==='false'
			&& !!search && getComputedStyle(search).display==='none'
			&& !!head && getComputedStyle(head).display==='none'
			&& !!wr && wr.width<=1 && wr.height<=1
			&& !!ar && ar.width>=32 && ar.left>=sr.left && ar.right<=sr.right;
	})()`
	if err := chromedp.Run(tabCtx, shotPoll(t, "collapsed sidebar", js(collapsedCheck))); err != nil {
		t.Fatal(err)
	}
	assertNoSideScroll(t, tabCtx)
	assertShotClean(t, tabCtx)
	saveShot(t, tabCtx, filepath.Join(dir, "collapsed-"+theme+"-1280.png"))

	// Reload and confirm collapsed state persists without losing icon-rail layout.
	markDoc(t, tabCtx)
	if err := chromedp.Run(tabCtx, chromedp.Reload()); err != nil {
		t.Fatal(err)
	}
	waitNavShot(t, tabCtx, "persisted collapsed", fmt.Sprintf(`(function(){if(document.documentElement.dataset.shotmark==='1')return false;return (%s);})()`, collapsedCheck))

	// Click Pip's icon while collapsed and confirm navigation works and sidebar stays collapsed.
	// With the right pane open, sidebar switches swap #stage via HTMX without replacing the document.
	if err := chromedp.Run(tabCtx, chromedp.Click(`a.ag[data-name="Pip"]`, chromedp.ByQuery)); err != nil && !containsNav(err) {
		t.Fatal(err)
	}
	pipCheck := fmt.Sprintf(`(function(){var nm=document.querySelector('.who-btn .nm');return location.pathname.indexOf(%q)>=0 && !!nm && nm.textContent==='Pip' && document.documentElement.classList.contains('sb-collapsed') && Math.round(document.querySelector('.sb').getBoundingClientRect().width)===72;})()`, pip.ID)
	if err := chromedp.Run(tabCtx, shotPoll(t, "switched bot while collapsed", js(pipCheck))); err != nil {
		t.Fatal(err)
	}

	// Press '/' while collapsed -> auto-expands sidebar and focuses search input.
	var slashOK bool
	if err := chromedp.Run(tabCtx, chromedp.Evaluate(`(function(){document.body.focus();var ev=new KeyboardEvent('keydown',{key:'/',bubbles:true,cancelable:true});document.dispatchEvent(ev);return !document.documentElement.classList.contains('sb-collapsed') && document.activeElement===document.getElementById('search') && Math.round(document.querySelector('.sb').getBoundingClientRect().width)===284;})()`, &slashOK)); err != nil {
		t.Fatal(err)
	}
	if !slashOK {
		t.Fatal("pressing '/' while collapsed should expand sidebar and focus search")
	}

	// Collapse then expand via toggle button.
	if err := chromedp.Run(tabCtx, chromedp.Click(`[data-sb-toggle]`, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(tabCtx, shotPoll(t, "re-collapsed", js(collapsedCheck))); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(tabCtx, chromedp.Click(`[data-sb-toggle]`, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(tabCtx, shotPoll(t, "re-expanded", js(expandedCheck))); err != nil {
		t.Fatal(err)
	}

	// Drag the right border to widen to 340px, then drag left past the snap threshold to collapse,
	// verify clicking expand restores 340px, then drag from collapsed right to 240px and reload.
	var dragOK bool
	dragJS := `(function(){
		var r = document.getElementById('sb-resizer');
		var sb = document.querySelector('.sb');
		if (!r || !sb) return false;
		function drag(toX) {
			var rect = r.getBoundingClientRect();
			var startX = Math.round(rect.left + rect.width / 2);
			r.dispatchEvent(new MouseEvent('mousedown', { button: 0, clientX: startX, clientY: 200, bubbles: true, cancelable: true }));
			document.dispatchEvent(new MouseEvent('mousemove', { clientX: toX, clientY: 200, bubbles: true }));
			document.dispatchEvent(new MouseEvent('mouseup', { clientX: toX, clientY: 200, bubbles: true }));
		}
		drag(340);
		if (Math.round(sb.getBoundingClientRect().width) !== 340) return false;
		if (localStorage.getItem('castbot.sidebarWidth') !== '340') return false;
		if (document.documentElement.classList.contains('sb-collapsed')) return false;
		// Drag left past snap threshold -> collapses to 72px rail.
		drag(100);
		if (Math.round(sb.getBoundingClientRect().width) !== 72) return false;
		if (!document.documentElement.classList.contains('sb-collapsed')) return false;
		if (localStorage.getItem('castbot.sidebar') !== 'collapsed') return false;
		// Expanding via toggle restores pre-drag width (340px).
		document.querySelector('[data-sb-toggle]').click();
		if (Math.round(sb.getBoundingClientRect().width) !== 340) return false;
		// Drag left to collapse again, then drag right from collapsed to 240px.
		drag(100);
		if (Math.round(sb.getBoundingClientRect().width) !== 72) return false;
		drag(240);
		if (Math.round(sb.getBoundingClientRect().width) !== 240) return false;
		if (document.documentElement.classList.contains('sb-collapsed')) return false;
		if (localStorage.getItem('castbot.sidebar') !== 'expanded') return false;
		if (localStorage.getItem('castbot.sidebarWidth') !== '240') return false;
		return true;
	})()`
	if err := chromedp.Run(tabCtx, chromedp.Evaluate(dragJS, &dragOK)); err != nil {
		t.Fatal(err)
	}
	if !dragOK {
		t.Fatal("dragging #sb-resizer should resize, snap-collapse to 72px, restore width on expand, and drag-expand from collapsed")
	}
	assertNoSideScroll(t, tabCtx)

	// Reload and confirm dragged width (240px) persists.
	markDoc(t, tabCtx)
	if err := chromedp.Run(tabCtx, chromedp.Reload()); err != nil {
		t.Fatal(err)
	}
	waitNavShot(t, tabCtx, "persisted dragged width", `(function(){if(document.documentElement.dataset.shotmark==='1')return false;var sb=document.querySelector('.sb');return !!sb && Math.round(sb.getBoundingClientRect().width)===240 && !document.documentElement.classList.contains('sb-collapsed');})()`)
}
