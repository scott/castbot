//go:build browsercheck

package web

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

func TestSettingsUXBrowser(t *testing.T) {
	chrome := "/usr/bin/google-chrome"
	if p := os.Getenv("CASTBOT_CHROME"); p != "" {
		chrome = p
	}
	h := newHarness(t)
	cache := t.TempDir() + "/update.json"
	h.srv.SetUpdate("0.20261124.1", "abcdef1234567890", "", cache)
	h.srv.SetUpdateCheck(func(context.Context) error {
		time.Sleep(700 * time.Millisecond)
		return nil
	})
	h.srv.SetUpdateApply(func(context.Context) error {
		h.srv.SetUpdate("0.20261124.2", "abcdef1234567890", "", cache)
		return nil
	})
	user, secret := h.account("settings-ux@example.com", "Ada Lovelace", "correct-horse-1")
	ip := "203.0.113.81:9"
	h.login("settings-ux@example.com", "correct-horse-1", secret, ip, false)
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
	t.Cleanup(cancel)
	timeout, stop := context.WithTimeout(ctx, 55*time.Second)
	t.Cleanup(stop)
	if err := chromedp.Run(timeout,
		network.Enable(),
		network.SetCookie("castbot_session", token).WithURL(ts.URL).WithSecure(true).WithHTTPOnly(true).WithSameSite(network.CookieSameSiteStrict),
		chromedp.EmulateViewport(1280, 800),
		chromedp.Navigate(ts.URL+"/settings"),
	); err != nil {
		t.Fatal(err)
	}
	browserWait(t, timeout, "settings", `!!document.querySelector('#theme-form') && !!document.querySelector('#chat-col')`)
	browserWait(t, timeout, "no document scroll", `(function(){var sb=document.querySelector('.sb'); var main=document.getElementById('chat-col'); var top=sb.getBoundingClientRect().top; window.scrollTo(0,800); main.scrollTop=0; var before=main.scrollTop; main.scrollTop=400; var ok=window.scrollY===0 && sb.getBoundingClientRect().top===top && main.scrollTop>before; main.scrollTop=0; return ok;})()`)
	if err := chromedp.Run(timeout, chromedp.ActionFunc(func(ctx context.Context) error {
		return input.DispatchMouseEvent(input.MouseWheel, 700, 300).WithDeltaY(500).Do(ctx)
	})); err != nil {
		t.Fatal(err)
	}
	browserWait(t, timeout, "column scrolls", `(function(){var main=document.getElementById('chat-col'); return window.scrollY===0 && main.scrollTop>0;})()`)
	if err := chromedp.Run(timeout, chromedp.Evaluate(`window.__stay=1`, nil)); err != nil {
		t.Fatal(err)
	}
	browserClick(t, timeout, `a[href="/settings?edit=name"]`)
	browserWait(t, timeout, "name editor", `!!document.querySelector('form[action="/settings/account"] input[name="name"]') && location.pathname==='/settings'`)
	if err := chromedp.Run(timeout, chromedp.SetValue(`form[action="/settings/account"] input[name="name"]`, "Nia Lane", chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	browserClick(t, timeout, `form[action="/settings/account"] button`)
	browserWait(t, timeout, "name saved", `window.__stay===1 && location.pathname==='/settings' && location.search==='' && (document.getElementById('acct-name')||{}).textContent==='Nia Lane' && (document.body.innerText||'').indexOf('Name saved.')>=0 && !document.querySelector('form[action="/settings/account"]')`)

	browserClick(t, timeout, `form[action="/settings/update/check"] button`)
	browserWait(t, timeout, "check busy", `(function(){var b=document.querySelector('form[action="/settings/update/check"] button'); return !!b && (b.getAttribute('aria-busy')==='true' || b.textContent==='Checking');})()`)
	browserWait(t, timeout, "check done", `window.__stay===1 && (document.body.innerText||'').indexOf("You're up to date.")>=0 && (document.body.innerText||'').indexOf('Up to date.')>=0`)

	writeUpdateCache(t, cache, true, false)
	browserClick(t, timeout, `a[href="/settings#s-acc"]`)
	browserWait(t, timeout, "update offered", `(document.body.innerText||'').indexOf('Update now')>=0`)
	browserClick(t, timeout, `form[action="/settings/update/apply"] button`)
	browserWait(t, timeout, "update installing", `window.__stay===1 && (document.body.innerText||'').indexOf('Installing the update.')>=0`)
	browserWait(t, timeout, "update finished", `window.__stay===1 && location.pathname==='/settings' && (document.body.innerText||'').indexOf('Updated to v0.20261124.2.')>=0 && (document.body.innerText||'').indexOf('Update now')<0`)

	if err := chromedp.Run(timeout, chromedp.EmulateViewport(390, 844)); err != nil {
		t.Fatal(err)
	}
	browserWait(t, timeout, "phone does not scroll the page", `(function(){window.scrollTo(0,800); var main=document.getElementById('chat-col'); var doc=document.documentElement; return window.scrollY===0 && main.scrollHeight>main.clientHeight+20 && doc.scrollHeight<=doc.clientHeight+1;})()`)
}

func TestSettingsFlashMessagesBrowser(t *testing.T) {
	chrome := "/usr/bin/google-chrome"
	if p := os.Getenv("CASTBOT_CHROME"); p != "" {
		chrome = p
	}
	h := newHarness(t)
	user, secret := h.account("settings-flash@example.com", "Ada Lovelace", "correct-horse-1")
	ip := "203.0.113.82:9"
	h.login("settings-flash@example.com", "correct-horse-1", secret, ip, false)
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
	t.Cleanup(cancel)
	timeout, stop := context.WithTimeout(ctx, 60*time.Second)
	t.Cleanup(stop)

	shotDir := os.Getenv("CASTBOT_FLASH_SHOT_DIR")
	saveIfSet := func(name string) {
		if shotDir == "" {
			return
		}
		var buf []byte
		if err := chromedp.Run(timeout, chromedp.CaptureScreenshot(&buf)); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(shotDir, name), buf, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if err := chromedp.Run(timeout,
		network.Enable(),
		network.SetCookie("castbot_session", token).WithURL(ts.URL).WithSecure(true).WithHTTPOnly(true).WithSameSite(network.CookieSameSiteStrict),
		chromedp.EmulateViewport(1280, 800),
		chromedp.Navigate(ts.URL+"/settings"),
	); err != nil {
		t.Fatal(err)
	}
	browserWait(t, timeout, "settings loaded", `!!document.querySelector('#theme-form') && getComputedStyle(document.getElementById('toasts')).display==='none'`)

	// Save #1: Name
	browserClick(t, timeout, `a[href="/settings?edit=name"]`)
	browserWait(t, timeout, "name form", `!!document.querySelector('form[action="/settings/account"] input[name="name"]')`)
	if err := chromedp.Run(timeout, chromedp.SetValue(`form[action="/settings/account"] input[name="name"]`, "Nia Lane", chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	browserClick(t, timeout, `form[action="/settings/account"] button[type="submit"]`)
	browserWait(t, timeout, "first flash toast styled", `(function(){
		var box = document.getElementById('toasts');
		if (!box || box.children.length !== 1) return false;
		var toast = box.children[0];
		if (!toast.classList.contains('toast') || !toast.classList.contains('flash')) return false;
		if (toast.getAttribute('data-armed') !== '1') return false;
		if (toast.textContent.trim() !== 'Name saved.') return false;
		var cs = getComputedStyle(toast);
		return cs.display === 'flex' &&
			cs.pointerEvents === 'auto' &&
			cs.backgroundColor !== 'rgba(0, 0, 0, 0)' &&
			parseFloat(cs.borderTopWidth) >= 1 &&
			parseFloat(cs.borderRadius) >= 8;
	})()`)

	// Save #2: Budget cap (adds a second distinct flash toast stacked cleanly)
	if err := chromedp.Run(timeout, chromedp.SetValue(`#acct-daily-cap`, "10", chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	browserClick(t, timeout, `#budget-account-form button[type="submit"]`)
	browserWait(t, timeout, "two stacked non-overlapping flash toasts", `(function(){
		var box = document.getElementById('toasts');
		var toasts = box ? box.querySelectorAll(':scope > .toast.flash') : [];
		if (toasts.length !== 2 || box.children.length !== 2) return false;
		var r0 = toasts[0].getBoundingClientRect();
		var r1 = toasts[1].getBoundingClientRect();
		return r0.bottom + 4 <= r1.top && r0.width > 80 && r1.width > 80;
	})()`)

	// Save #3: Duplicate save deduplicates instead of piling up identical toasts
	browserClick(t, timeout, `#budget-account-form button[type="submit"]`)
	browserWait(t, timeout, "duplicate toast deduplicated", `(function(){
		var toasts = document.querySelectorAll('#toasts > .toast.flash');
		if (toasts.length !== 2) return false;
		return toasts[0].textContent.trim() === 'Name saved.' && toasts[1].textContent.trim() === 'Account spend caps saved.';
	})()`)

	// Save #4: Validation error (HTTP 400) renders styled error flash toast
	if err := chromedp.Run(timeout, chromedp.SetValue(`#acct-daily-cap`, "-5", chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	browserClick(t, timeout, `#budget-account-form button[type="submit"]`)
	browserWait(t, timeout, "error flash toast rendered on 400", `(function(){
		var toasts = document.querySelectorAll('#toasts > .toast.flash');
		if (toasts.length !== 3) return false;
		var err = toasts[2];
		if (!err.classList.contains('err') || err.getAttribute('role') !== 'alert') return false;
		var r1 = toasts[1].getBoundingClientRect();
		var r2 = err.getBoundingClientRect();
		return r1.bottom + 4 <= r2.top && document.documentElement.scrollWidth <= window.innerWidth;
	})()`)
	saveIfSet("after-flash-1280.png")

	// Save #5: 4th distinct flash caps at 3 so toasts cannot overrun the screen
	browserClick(t, timeout, `#theme-form input[value="light"]`)
	browserWait(t, timeout, "flash toast stack capped at 3", `(function(){
		var toasts = document.querySelectorAll('#toasts > .toast.flash');
		if (toasts.length !== 3) return false;
		return toasts[2].textContent.trim() === 'Theme saved.';
	})()`)

	// Dismissing each toast with its close button removes it immediately
	for want := 2; want >= 0; want-- {
		browserClick(t, timeout, `#toasts .toast.flash [data-dismiss-toast]`)
		browserWait(t, timeout, "toast dismissed", `(function(){
			var toasts = document.querySelectorAll('#toasts > .toast.flash');
			return toasts.length === `+string(rune('0'+want))+`;
		})()`)
	}
	browserWait(t, timeout, "empty toasts container hidden", `document.getElementById('toasts').children.length===0 && getComputedStyle(document.getElementById('toasts')).display==='none'`)

	// Phone viewport (390x844): stacked notice + error fit cleanly with 44px dismiss tap targets and no sideways scroll
	if err := chromedp.Run(timeout, chromedp.EmulateViewport(390, 844)); err != nil {
		t.Fatal(err)
	}
	browserClick(t, timeout, `#theme-form input[value="dark"]`)
	browserWait(t, timeout, "phone theme toast", `document.querySelectorAll('#toasts > .toast.flash').length===1`)
	if err := chromedp.Run(timeout, chromedp.SetValue(`#acct-daily-cap`, "-5", chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	browserClick(t, timeout, `#budget-account-form button[type="submit"]`)
	browserWait(t, timeout, "phone stacked toasts clean", `(function(){
		var toasts = document.querySelectorAll('#toasts > .toast.flash');
		if (toasts.length !== 2) return false;
		var r0 = toasts[0].getBoundingClientRect();
		var r1 = toasts[1].getBoundingClientRect();
		var b0 = toasts[0].querySelector('[data-dismiss-toast]').getBoundingClientRect();
		var b1 = toasts[1].querySelector('[data-dismiss-toast]').getBoundingClientRect();
		return r0.left >= 0 && r0.right <= 390 &&
			r1.left >= 0 && r1.right <= 390 &&
			r0.bottom + 4 <= r1.top &&
			b0.width >= 44 && b0.height >= 44 &&
			b1.width >= 44 && b1.height >= 44 &&
			document.documentElement.scrollWidth <= window.innerWidth;
	})()`)
	saveIfSet("after-flash-390.png")

	// Dismiss both on phone
	browserClick(t, timeout, `#toasts .toast.flash [data-dismiss-toast]`)
	browserWait(t, timeout, "phone dismiss 1", `document.querySelectorAll('#toasts > .toast.flash').length===1`)
	browserClick(t, timeout, `#toasts .toast.flash [data-dismiss-toast]`)
	browserWait(t, timeout, "phone dismiss 2", `document.querySelectorAll('#toasts > .toast.flash').length===0`)

	// Auto-dismiss after 8s removes an unclicked toast
	browserClick(t, timeout, `#theme-form input[value="light"]`)
	browserWait(t, timeout, "auto-dismiss toast appears", `document.querySelectorAll('#toasts > .toast.flash').length===1`)
	browserWait(t, timeout, "auto-dismiss toast clears", `document.querySelectorAll('#toasts > .toast.flash').length===0`)
}
