//go:build shots

package web

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/chromedp/chromedp"
)

func TestShotsStarterTemplates(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	browser, cleanup := shotBrowser(t)
	defer cleanup()
	dir := filepath.Join("..", "..", "docs", "evidence", "starter-templates")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, theme, route string
		w, h               int
		needle             string
	}{
		{
			name:   "gallery-light-1280.png",
			theme:  "light",
			route:  "gallery",
			w:      1280,
			h:      800,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Starter templates')>=0&&t.indexOf('PR Reviewer')>=0&&t.indexOf('Ops Watchdog')>=0&&t.indexOf('\u2014')<0;})()`,
		},
		{
			name:   "gallery-dark-1280.png",
			theme:  "dark",
			route:  "gallery",
			w:      1280,
			h:      800,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Starter templates')>=0&&t.indexOf('PR Reviewer')>=0&&t.indexOf('Ops Watchdog')>=0&&t.indexOf('\u2014')<0;})()`,
		},
		{
			name:   "gallery-light-390.png",
			theme:  "light",
			route:  "gallery",
			w:      390,
			h:      844,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Starter templates')>=0&&t.indexOf('PR Reviewer')>=0&&t.indexOf('\u2014')<0;})()`,
		},
		{
			name:   "gallery-dark-390.png",
			theme:  "dark",
			route:  "gallery",
			w:      390,
			h:      844,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Starter templates')>=0&&t.indexOf('PR Reviewer')>=0&&t.indexOf('\u2014')<0;})()`,
		},
		{
			name:   "routines-templates-light-1280.png",
			theme:  "light",
			route:  "routines",
			w:      1280,
			h:      800,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Starter routine templates')>=0&&t.indexOf('Alert webhook triage')>=0&&t.indexOf('\u2014')<0;})()`,
		},
		{
			name:   "routines-templates-dark-390.png",
			theme:  "dark",
			route:  "routines",
			w:      390,
			h:      844,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Starter routine templates')>=0&&t.indexOf('Alert webhook triage')>=0&&t.indexOf('\u2014')<0;})()`,
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			user, _ := h.account("tpl-shot-"+tc.name+"@example.com", "Alex Rivera", "correct-horse-1")
			if err := h.st.UpdateTheme(context.Background(), user.ID, tc.theme); err != nil {
				t.Fatal(err)
			}
			path := "/new-agent?tab=templates"
			if tc.route == "routines" {
				agent := seedAgent(t, h.st, user.ID, "Scout")
				path = "/agents/" + agent.ID + "?panel=routines"
			}
			ts := httptest.NewTLSServer(h.srv.Handler())
			t.Cleanup(ts.Close)
			ctx := tab(t, browser)
			if err := chromedp.Run(ctx, cliOpen(t, ts.URL, sessionToken(t, h, user.ID), ts.URL+path, tc.w, tc.h)...); err != nil {
				t.Fatal(err)
			}
			if err := chromedp.Run(ctx, shotPoll(t, "starter-templates "+tc.name, js(tc.needle))); err != nil {
				var text string
				_ = chromedp.Run(ctx, chromedp.Evaluate(js(`document.body?document.body.innerText:''`), &text))
				t.Fatalf("needle: %v\n%s", err, text)
			}
			assertNoSideScroll(t, ctx)
			assertShotClean(t, ctx)
			saveShot(t, ctx, filepath.Join(dir, tc.name))
		})
	}
}
