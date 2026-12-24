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

func TestShotsPageActions(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	browser, cleanup := shotBrowser(t)
	defer cleanup()
	dir := filepath.Join("..", "..", "docs", "evidence", "page-actions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	doc := `{
  "v": 1,
  "blocks": [
    {"type": "markdown", "text": "## Operations status\n\nLive service checks and follow-up actions."},
    {"type": "stats", "items": [{"label": "Uptime", "value": "99.98%", "note": "Last 30 days"}, {"label": "Open alerts", "value": "2"}]},
    {
      "type": "action",
      "id": "investigate",
      "title": "Request investigation",
      "description": "Send a structured request to Scout without leaving this page.",
      "submit": "Run investigation",
      "target": "agent",
      "prompt": "Investigate {{service}} (priority: {{priority}}, notify: {{notify}}).",
      "fields": [
        {"id": "service", "label": "Service name", "kind": "text", "required": true, "placeholder": "checkout-api", "max_length": 80},
        {"id": "priority", "label": "Priority", "kind": "select", "required": true, "options": ["Normal", "High", "Urgent"]},
        {"id": "notify", "label": "Send summary alert when finished", "kind": "checkbox"}
      ]
    }
  ]
}`
	for _, tc := range []struct {
		name, theme, query string
		w, h               int
		needle             string
	}{
		{
			name:   "actions-light-1280.png",
			theme:  "light",
			w:      1280,
			h:      800,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Request investigation')>=0&&t.indexOf('Run investigation')>=0&&t.indexOf('\u2014')<0;})()`,
		},
		{
			name:   "actions-dark-1280.png",
			theme:  "dark",
			w:      1280,
			h:      800,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Request investigation')>=0&&t.indexOf('Run investigation')>=0&&t.indexOf('\u2014')<0;})()`,
		},
		{
			name:   "actions-light-390.png",
			theme:  "light",
			w:      390,
			h:      844,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Request investigation')>=0&&t.indexOf('Run investigation')>=0&&t.indexOf('\u2014')<0;})()`,
		},
		{
			name:   "actions-dark-390.png",
			theme:  "dark",
			w:      390,
			h:      844,
			needle: `(function(){var t=document.body.innerText||'';return t.indexOf('Request investigation')>=0&&t.indexOf('Run investigation')>=0&&t.indexOf('\u2014')<0;})()`,
		},
		{
			name:   "actions-drawer-light-1280.png",
			theme:  "light",
			query:  "?edit=1",
			w:      1280,
			h:      800,
			needle: `(function(){var t=(document.body.innerText||'').toLowerCase();return t.indexOf('interactive actions on this page')>=0&&t.indexOf('allow permitted workspace members')>=0&&t.indexOf('\u2014')<0;})()`,
		},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			user, _ := h.account("pa-shot-"+tc.name+"@example.com", "Alex Rivera", "correct-horse-1")
			if err := h.st.UpdateTheme(context.Background(), user.ID, tc.theme); err != nil {
				t.Fatal(err)
			}
			agent := seedAgent(t, h.st, user.ID, "Scout")
			pg, err := h.st.CreatePage(context.Background(), user.ID, agent.ID, "Operations Status", doc)
			if err != nil {
				t.Fatal(err)
			}
			path := "/pages/" + pg.Token + tc.query
			ts := httptest.NewTLSServer(h.srv.Handler())
			t.Cleanup(ts.Close)
			ctx := tab(t, browser)
			if err := chromedp.Run(ctx, cliOpen(t, ts.URL, sessionToken(t, h, user.ID), ts.URL+path, tc.w, tc.h)...); err != nil {
				t.Fatal(err)
			}
			if err := chromedp.Run(ctx, shotPoll(t, "page-actions "+tc.name, js(tc.needle))); err != nil {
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
