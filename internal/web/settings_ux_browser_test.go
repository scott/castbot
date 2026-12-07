//go:build browsercheck

package web

import (
	"context"
	"net/http/httptest"
	"os"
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
