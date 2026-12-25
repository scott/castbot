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

func TestShotsSaveThread(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	browser, cleanup := shotBrowser(t)
	defer cleanup()
	dir := filepath.Join("..", "..", "docs", "evidence", "save-thread")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, theme, route string
		w, h               int
		needle             string
	}{
		{
			name:   "routine-light-1280.png",
			theme:  "light",
			route:  "routine",
			w:      1280,
			h:      800,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Save as routine')>=0&&t.indexOf('Save as reusable skill')>=0&&t.indexOf('\u2014')<0;})()`,
		},
		{
			name:   "routine-dark-1280.png",
			theme:  "dark",
			route:  "routine",
			w:      1280,
			h:      800,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Save as routine')>=0&&t.indexOf('Save as reusable skill')>=0&&t.indexOf('\u2014')<0;})()`,
		},
		{
			name:   "skill-light-390.png",
			theme:  "light",
			route:  "skill",
			w:      390,
			h:      844,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Skill slug')>=0&&t.indexOf('Save skill')>=0&&t.indexOf('\u2014')<0;})()`,
		},
		{
			name:   "skill-dark-390.png",
			theme:  "dark",
			route:  "skill",
			w:      390,
			h:      844,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Skill slug')>=0&&t.indexOf('Save skill')>=0&&t.indexOf('\u2014')<0;})()`,
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			user, _ := h.account("st-shot-"+tc.name+"@example.com", "Alex Rivera", "correct-horse-1")
			if err := h.st.UpdateTheme(context.Background(), user.ID, tc.theme); err != nil {
				t.Fatal(err)
			}
			agent := seedAgent(t, h.st, user.ID, "Scout")
			th, err := h.st.DMThread(context.Background(), user.ID, agent.ID)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = h.st.CreateMessage(context.Background(), user.ID, th.ID, "user", user.ID, "Review docs for stale examples every Monday.")
			_, _ = h.st.CreateMessage(context.Background(), user.ID, th.ID, "agent", agent.ID, "Reviewed all docs and prepared a checklist of updates.")
			path := "/agents/" + agent.ID + "/threads/" + th.ID + "/save?mode=" + tc.route
			ts := httptest.NewTLSServer(h.srv.Handler())
			t.Cleanup(ts.Close)
			ctx := tab(t, browser)
			if err := chromedp.Run(ctx, cliOpen(t, ts.URL, sessionToken(t, h, user.ID), ts.URL+path, tc.w, tc.h)...); err != nil {
				t.Fatal(err)
			}
			if err := chromedp.Run(ctx, shotPoll(t, "save-thread "+tc.name, js(tc.needle))); err != nil {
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
