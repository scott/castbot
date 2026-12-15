//go:build shots

package web

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/scott/castbot/internal/host"
)

func TestShotsBrowserTier(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	browser, cleanup := shotBrowser(t)
	defer cleanup()
	dir := filepath.Join("..", "..", "docs", "evidence", "browser-tier")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, theme, route string
		w, h               int
		needle             string
	}{
		{
			name:   "browser-panel-light-1280.png",
			theme:  "light",
			route:  "panel",
			w:      1280,
			h:      800,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Browser')>=0&&t.indexOf('Take control')>=0&&t.indexOf('Allow vision snapshots')>=0&&t.indexOf('\u2014')<0;})()`,
		},
		{
			name:   "browser-panel-dark-1280.png",
			theme:  "dark",
			route:  "panel",
			w:      1280,
			h:      800,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Browser')>=0&&t.indexOf('Take control')>=0&&t.indexOf('Allow vision snapshots')>=0&&t.indexOf('\u2014')<0;})()`,
		},
		{
			name:   "browser-panel-light-390.png",
			theme:  "light",
			route:  "panel",
			w:      390,
			h:      844,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Browser')>=0&&t.indexOf('Take control')>=0&&t.indexOf('Allow vision snapshots')>=0&&t.indexOf('\u2014')<0;})()`,
		},
		{
			name:   "browser-panel-dark-390.png",
			theme:  "dark",
			route:  "panel",
			w:      390,
			h:      844,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Browser')>=0&&t.indexOf('Take control')>=0&&t.indexOf('Allow vision snapshots')>=0&&t.indexOf('\u2014')<0;})()`,
		},
		{
			name:   "vision-edit-light-1280.png",
			theme:  "light",
			route:  "edit",
			w:      1280,
			h:      800,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Edit agent')>=0&&t.indexOf('Allow redacted vision snapshots')>=0&&t.indexOf('\u2014')<0;})()`,
		},
		{
			name:   "vision-edit-dark-390.png",
			theme:  "dark",
			route:  "edit",
			w:      390,
			h:      844,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Edit agent')>=0&&t.indexOf('Allow redacted vision snapshots')>=0&&t.indexOf('\u2014')<0;})()`,
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.srv.SetDevEcho(false)
			fake := host.NewFake()
			h.srv.SetHost(fake, "example.invalid/castbot-runtime:browser", "https://castbot.example")
			user, _ := h.account("browser-shot-"+tc.name+"@example.com", "Alex Rivera", "correct-horse-1")
			if err := h.st.UpdateTheme(context.Background(), user.ID, tc.theme); err != nil {
				t.Fatal(err)
			}
			agent := seedAgent(t, h.st, user.ID, "Scout")
			if err := h.st.SetAgentSize(context.Background(), user.ID, agent.ID, host.MediumSize); err != nil {
				t.Fatal(err)
			}
			_ = readyMachine(t, h, fake, agent, "vm-med", "running")
			path := "/agents/" + agent.ID + "?panel=computer"
			if tc.route == "edit" {
				path = "/agents/" + agent.ID + "/edit"
			}
			ts := httptest.NewTLSServer(h.srv.Handler())
			t.Cleanup(ts.Close)
			ctx := tab(t, browser)
			if err := chromedp.Run(ctx, cliOpen(t, ts.URL, sessionToken(t, h, user.ID), ts.URL+path, tc.w, tc.h)...); err != nil {
				t.Fatal(err)
			}
			if err := chromedp.Run(ctx, shotPoll(t, "browser-tier "+tc.name, js(tc.needle))); err != nil {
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
