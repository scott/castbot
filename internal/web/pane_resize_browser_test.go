//go:build browsercheck

package web

import (
	"context"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// TestPaneResizeBrowser verifies that the right-hand agent panel can be resized
// by dragging #pane-resizer and via keyboard across desktop viewports, wide
// panels, agent switches, reloads, and alongside left sidebar resizing.
func TestPaneResizeBrowser(t *testing.T) {
	chrome := os.Getenv("CASTBOT_CHROME")
	if chrome == "" {
		chrome = "/usr/bin/google-chrome"
	}
	h, user, _ := panelSession(t, "pane-resize-browser@example.com", "Alex Rivera")
	atlas := makeAgent(t, h.st, user.ID, "Atlas")
	pip := makeAgent(t, h.st, user.ID, "Pip")
	ts := httptest.NewTLSServer(h.srv.Handler())
	t.Cleanup(ts.Close)
	token := browserSession(t, h, user.ID)

	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(chrome),
		chromedp.Flag("headless", "new"),
		chromedp.Flag("no-sandbox", true),
		chromedp.Flag("disable-dev-shm-usage", true),
		chromedp.Flag("disable-gpu", true),
		chromedp.Flag("ignore-certificate-errors", true),
	)
	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	t.Cleanup(allocCancel)
	browser, browserCancel := chromedp.NewContext(allocCtx)
	t.Cleanup(browserCancel)
	if err := chromedp.Run(browser); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := chromedp.NewContext(browser)
	defer cancel()
	ctx, timeout := context.WithTimeout(ctx, 2*time.Minute)
	defer timeout()

	// 1. Standard desktop (1280x800): default 400px, drag wider to 560px,
	//    drag narrower to 340px, keyboard resize, persist across reload & agent switch.
	page := ts.URL + "/agents/" + atlas.ID + "?panel=agent"
	if err := chromedp.Run(ctx,
		network.Enable(),
		network.SetCookie("castbot_session", token).WithURL(ts.URL).WithSecure(true).WithHTTPOnly(true).WithSameSite(network.CookieSameSiteStrict),
		chromedp.EmulateViewport(1280, 800),
		chromedp.Navigate(page),
	); err != nil {
		t.Fatal(err)
	}
	browserWait(t, ctx, "atlas agent panel at 1280", `!!document.getElementById('pane-resizer') && !document.getElementById('pane-resizer').hidden && !!document.querySelector('#agent-panel.s19pane')`)

	var msg string
	if err := chromedp.Run(ctx, chromedp.Evaluate(`(function(){
		var r = document.getElementById('pane-resizer');
		var p = document.getElementById('agent-panel');
		if (!r || !p) return 'missing elements';
		var rr = r.getBoundingClientRect();
		if (rr.width < 4 || rr.height < 400) return 'bad resizer rect: ' + JSON.stringify(rr);
		var elAt = document.elementFromPoint(Math.round(rr.left + rr.width / 2), 200);
		if (elAt !== r) return 'resizer obscured by: ' + (elAt ? (elAt.tagName + '#' + elAt.id + '.' + elAt.className) : 'null');
		var w0 = Math.round(p.getBoundingClientRect().width);
		if (w0 !== 400) return 'initial 1280 width=' + w0 + ' want 400';

		function dragToWidth(wantW) {
			var rect = r.getBoundingClientRect();
			var startX = Math.round(rect.left + rect.width / 2);
			var targetX = window.innerWidth - wantW;
			r.dispatchEvent(new MouseEvent('mousedown', { button: 0, clientX: startX, clientY: 200, bubbles: true, cancelable: true }));
			document.dispatchEvent(new MouseEvent('mousemove', { clientX: targetX, clientY: 200, bubbles: true }));
			document.dispatchEvent(new MouseEvent('mouseup', { clientX: targetX, clientY: 200, bubbles: true }));
		}

		dragToWidth(560);
		var w1 = Math.round(p.getBoundingClientRect().width);
		if (w1 !== 560) return 'after drag to 560 width=' + w1;
		if (localStorage.getItem('castbot.paneWidth') !== '560') return 'stored=' + localStorage.getItem('castbot.paneWidth');

		dragToWidth(340);
		var w2 = Math.round(p.getBoundingClientRect().width);
		if (w2 !== 340) return 'after drag to 340 width=' + w2;
		if (localStorage.getItem('castbot.paneWidth') !== '340') return 'stored2=' + localStorage.getItem('castbot.paneWidth');

		r.focus();
		r.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowLeft', bubbles: true, cancelable: true }));
		var w3 = Math.round(p.getBoundingClientRect().width);
		if (w3 !== 360) return 'after ArrowLeft width=' + w3 + ' want 360';
		r.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowLeft', shiftKey: true, bubbles: true, cancelable: true }));
		var w4 = Math.round(p.getBoundingClientRect().width);
		if (w4 !== 400) return 'after Shift+ArrowLeft width=' + w4 + ' want 400';

		dragToWidth(520);
		if (Math.round(p.getBoundingClientRect().width) !== 520) return 'after drag to 520 width=' + Math.round(p.getBoundingClientRect().width);

		// Double-clicking resets to default width (400px at 1280) and clears stored width.
		r.dispatchEvent(new MouseEvent('dblclick', { bubbles: true, cancelable: true }));
		if (Math.round(p.getBoundingClientRect().width) !== 400) return 'after dblclick width=' + Math.round(p.getBoundingClientRect().width);
		if (localStorage.getItem('castbot.paneWidth') !== null) return 'after dblclick stored=' + localStorage.getItem('castbot.paneWidth');

		// Drag back to 520px to verify reload persistence next.
		dragToWidth(520);
		if (Math.round(p.getBoundingClientRect().width) !== 520) return 'after second drag to 520 width=' + Math.round(p.getBoundingClientRect().width);
		return 'ok';
	})()`, &msg)); err != nil {
		t.Fatal(err)
	}
	if msg != "ok" {
		t.Fatalf("1280px pane resize failed: %s", msg)
	}
	browserNoScroll(t, ctx, "1280 pane resize")

	// 2. Reload and verify persisted width (520px) is restored.
	if err := chromedp.Run(ctx, chromedp.Reload()); err != nil {
		t.Fatal(err)
	}
	browserWait(t, ctx, "persisted 520px after reload", `!!document.getElementById('agent-panel') && Math.round(document.getElementById('agent-panel').getBoundingClientRect().width) === 520`)

	// 3. Switch to Pip via HTMX stage swap and verify width persists and dragging still works.
	if err := chromedp.Run(ctx, chromedp.Click(`a.ag[data-name="Pip"]`, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	browserWait(t, ctx, "pip stage swap preserves 520px", `location.pathname.indexOf('`+pip.ID+`')>=0 && !!document.getElementById('agent-panel') && Math.round(document.getElementById('agent-panel').getBoundingClientRect().width) === 520`)
	if err := chromedp.Run(ctx, chromedp.Evaluate(`(function(){
		var r = document.getElementById('pane-resizer');
		var p = document.getElementById('agent-panel');
		var rect = r.getBoundingClientRect();
		var startX = Math.round(rect.left + rect.width / 2);
		var targetX = window.innerWidth - 460;
		r.dispatchEvent(new MouseEvent('mousedown', { button: 0, clientX: startX, clientY: 200, bubbles: true, cancelable: true }));
		document.dispatchEvent(new MouseEvent('mousemove', { clientX: targetX, clientY: 200, bubbles: true }));
		document.dispatchEvent(new MouseEvent('mouseup', { clientX: targetX, clientY: 200, bubbles: true }));
		var w = Math.round(p.getBoundingClientRect().width);
		return w === 460 ? 'ok' : 'after agent switch drag width=' + w;
	})()`, &msg)); err != nil {
		t.Fatal(err)
	}
	if msg != "ok" {
		t.Fatalf("pane resize after agent switch failed: %s", msg)
	}

	// 3b. Widening both left sidebar (420px) and right panel (760px) at 1280px
	//     must keep chat column visible with zero horizontal overflow.
	if err := chromedp.Run(ctx, chromedp.Evaluate(`(function(){
		var sr = document.getElementById('sb-resizer');
		var pr = document.getElementById('pane-resizer');
		var main = document.querySelector('.main');
		if (!sr || !pr || !main) return 'missing elements';
		var srect = sr.getBoundingClientRect();
		sr.dispatchEvent(new MouseEvent('mousedown', { button: 0, clientX: Math.round(srect.left + srect.width / 2), clientY: 200, bubbles: true, cancelable: true }));
		document.dispatchEvent(new MouseEvent('mousemove', { clientX: 420, clientY: 200, bubbles: true }));
		document.dispatchEvent(new MouseEvent('mouseup', { clientX: 420, clientY: 200, bubbles: true }));
		var prect = pr.getBoundingClientRect();
		pr.dispatchEvent(new MouseEvent('mousedown', { button: 0, clientX: Math.round(prect.left + prect.width / 2), clientY: 200, bubbles: true, cancelable: true }));
		document.dispatchEvent(new MouseEvent('mousemove', { clientX: window.innerWidth - 760, clientY: 200, bubbles: true }));
		document.dispatchEvent(new MouseEvent('mouseup', { clientX: window.innerWidth - 760, clientY: 200, bubbles: true }));
		var mainW = Math.round(main.getBoundingClientRect().width);
		if (mainW < 235) return 'main column crushed to ' + mainW;
		localStorage.removeItem('castbot.sidebarWidth');
		localStorage.removeItem('castbot.sidebar');
		return 'ok';
	})()`, &msg)); err != nil {
		t.Fatal(err)
	}
	if msg != "ok" {
		t.Fatalf("simultaneous left+right max resize failed: %s", msg)
	}
	browserNoScroll(t, ctx, "1280 max left+right resize")

	// 4. Wide pane (routines editor) can be resized too, and defaults to 540px when no width is stored.
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`localStorage.removeItem('castbot.paneWidth'); true;`, nil),
		chromedp.Navigate(ts.URL+"/agents/"+atlas.ID+"?panel=routines&routine=new"),
	); err != nil {
		t.Fatal(err)
	}
	browserWait(t, ctx, "wide routines pane", `!!document.querySelector('.app.with-pane.wide-pane') && !!document.getElementById('agent-panel')`)
	if err := chromedp.Run(ctx, chromedp.Evaluate(`(function(){
		var r = document.getElementById('pane-resizer');
		var p = document.getElementById('agent-panel');
		var w0 = Math.round(p.getBoundingClientRect().width);
		if (w0 !== 540) return 'wide pane initial width=' + w0 + ' want 540';
		var rect = r.getBoundingClientRect();
		var startX = Math.round(rect.left + rect.width / 2);
		var targetX = window.innerWidth - 620;
		r.dispatchEvent(new MouseEvent('mousedown', { button: 0, clientX: startX, clientY: 200, bubbles: true, cancelable: true }));
		document.dispatchEvent(new MouseEvent('mousemove', { clientX: targetX, clientY: 200, bubbles: true }));
		document.dispatchEvent(new MouseEvent('mouseup', { clientX: targetX, clientY: 200, bubbles: true }));
		var w1 = Math.round(p.getBoundingClientRect().width);
		return w1 === 620 ? 'ok' : 'wide pane dragged width=' + w1 + ' want 620';
	})()`, &msg)); err != nil {
		t.Fatal(err)
	}
	if msg != "ok" {
		t.Fatalf("wide pane resize failed: %s", msg)
	}
	browserNoScroll(t, ctx, "wide pane resize")

	// 5. Wide viewport (1700x900): default 480px without stored width, and resizable.
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(1700, 900),
		chromedp.Evaluate(`localStorage.removeItem('castbot.paneWidth'); true;`, nil),
		chromedp.Navigate(ts.URL+"/agents/"+atlas.ID+"?panel=agent"),
	); err != nil {
		t.Fatal(err)
	}
	browserWait(t, ctx, "agent panel at 1700", `!!document.querySelector('.app.with-pane') && !!document.getElementById('agent-panel')`)
	if err := chromedp.Run(ctx, chromedp.Evaluate(`(function(){
		var r = document.getElementById('pane-resizer');
		var p = document.getElementById('agent-panel');
		var w0 = Math.round(p.getBoundingClientRect().width);
		if (w0 !== 480) return '1700 initial width=' + w0 + ' want 480';
		var rect = r.getBoundingClientRect();
		var startX = Math.round(rect.left + rect.width / 2);
		var targetX = window.innerWidth - 680;
		r.dispatchEvent(new MouseEvent('mousedown', { button: 0, clientX: startX, clientY: 200, bubbles: true, cancelable: true }));
		document.dispatchEvent(new MouseEvent('mousemove', { clientX: targetX, clientY: 200, bubbles: true }));
		document.dispatchEvent(new MouseEvent('mouseup', { clientX: targetX, clientY: 200, bubbles: true }));
		var w1 = Math.round(p.getBoundingClientRect().width);
		return w1 === 680 ? 'ok' : '1700 dragged width=' + w1 + ' want 680';
	})()`, &msg)); err != nil {
		t.Fatal(err)
	}
	if msg != "ok" {
		t.Fatalf("1700px pane resize failed: %s", msg)
	}
	browserNoScroll(t, ctx, "1700 pane resize")

	// 6. Compact desktop (1000x800): auto-collapsed left rail + resizable right pane, no side scroll.
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(1000, 800),
		chromedp.Evaluate(`localStorage.removeItem('castbot.paneWidth'); true;`, nil),
		chromedp.Navigate(ts.URL+"/agents/"+atlas.ID+"?panel=agent"),
	); err != nil {
		t.Fatal(err)
	}
	browserWait(t, ctx, "agent panel at 1000", `!!document.querySelector('.app.with-pane') && !!document.getElementById('agent-panel')`)
	if err := chromedp.Run(ctx, chromedp.Evaluate(`(function(){
		var r = document.getElementById('pane-resizer');
		var p = document.getElementById('agent-panel');
		var rect = r.getBoundingClientRect();
		var startX = Math.round(rect.left + rect.width / 2);
		var targetX = window.innerWidth - 480;
		r.dispatchEvent(new MouseEvent('mousedown', { button: 0, clientX: startX, clientY: 200, bubbles: true, cancelable: true }));
		document.dispatchEvent(new MouseEvent('mousemove', { clientX: targetX, clientY: 200, bubbles: true }));
		document.dispatchEvent(new MouseEvent('mouseup', { clientX: targetX, clientY: 200, bubbles: true }));
		var w1 = Math.round(p.getBoundingClientRect().width);
		return w1 === 480 ? 'ok' : '1000 dragged width=' + w1 + ' want 480';
	})()`, &msg)); err != nil {
		t.Fatal(err)
	}
	if msg != "ok" {
		t.Fatalf("1000px pane resize failed: %s", msg)
	}
	browserNoScroll(t, ctx, "1000 pane resize")

	// 7. Phone viewport (390x844): pane resizer must stay hidden and no side scroll.
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(ts.URL+"/agents/"+atlas.ID+"?panel=agent"),
	); err != nil {
		t.Fatal(err)
	}
	browserWait(t, ctx, "agent panel on phone", `!!document.getElementById('agent-panel')`)
	if err := chromedp.Run(ctx, chromedp.Evaluate(`(function(){
		var r = document.getElementById('pane-resizer');
		if (!r) return 'missing resizer';
		var cs = getComputedStyle(r);
		return cs.display === 'none' ? 'ok' : 'phone resizer display=' + cs.display;
	})()`, &msg)); err != nil {
		t.Fatal(err)
	}
	if msg != "ok" {
		t.Fatalf("phone viewport resizer check failed: %s", msg)
	}
	browserNoScroll(t, ctx, "phone panel")
}
