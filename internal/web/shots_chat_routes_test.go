//go:build shots

package web

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/store"
)

func TestShotsChatRoutes(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	chrome := "/usr/bin/google-chrome"
	if p := os.Getenv("CASTBOT_CHROME"); p != "" {
		chrome = p
	}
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
	browserCtx, browserCancel := chromedp.NewContext(allocCtx, chromedp.WithLogf(quietLog), chromedp.WithErrorf(quietLog))
	t.Cleanup(browserCancel)
	if err := chromedp.Run(browserCtx); err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join("..", "..", "docs", "evidence", "chat-routes")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	for _, theme := range []string{"dark", "light"} {
		for _, vp := range []struct {
			w, h int
			name string
		}{{1280, 800, "1280"}, {390, 844, "390"}} {
			t.Run(theme+"-"+vp.name, func(t *testing.T) {
				h := newHarness(t)
				h.srv.SetPublicURL("https://castbot.example")
				user, _ := h.account("routes-shot-"+theme+"-"+vp.name+"@example.com", "Alex Rivera", "correct-horse-1")
				ctxBg := context.Background()
				if err := h.st.UpdateTheme(ctxBg, user.ID, theme); err != nil {
					t.Fatal(err)
				}
				opsAgent := vaultAgent(t, h.st, user.ID, "Ops Assistant")
				researchAgent := vaultAgent(t, h.st, user.ID, "Research")

				if err := h.st.SetConnectionSwitch(ctxBg, user.ID, connect.Slack, true); err != nil {
					t.Fatal(err)
				}
				if err := h.st.SetConnectionSwitch(ctxBg, user.ID, connect.Telegram, true); err != nil {
					t.Fatal(err)
				}
				if _, err := h.st.CreateChatRoute(ctxBg, user.ID, store.ChatRouteInput{
					Provider:        store.ChatProviderSlack,
					RouteKey:        "demo-slack-ops-route",
					AgentID:         opsAgent.ID,
					ExternalScopeID: "T01DEMO:C01OPS",
					AllowedSenders:  []string{"U01ALEX", "U02SAM"},
					ReplyMode:       store.ChatReplyModeThread,
					ApprovalPolicy:  store.ApprovalWait,
					Enabled:         true,
					SigningSecret:   "demo_shot_slack_signing_secret",
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := h.st.CreateChatRoute(ctxBg, user.ID, store.ChatRouteInput{
					Provider:        store.ChatProviderTelegram,
					RouteKey:        "demo-tg-research-route",
					AgentID:         researchAgent.ID,
					ExternalScopeID: "-1002468135",
					AllowedSenders:  []string{"987654321"},
					ReplyMode:       store.ChatReplyModeThread,
					ApprovalPolicy:  store.ApprovalDeny,
					Enabled:         true,
					WebhookSecret:   "demo_shot_tg_webhook_secret",
				}); err != nil {
					t.Fatal(err)
				}

				ts := httptest.NewTLSServer(h.srv.Handler())
				t.Cleanup(ts.Close)
				ctx := tab(t, browserCtx)
				if err := chromedp.Run(ctx, cliOpen(t, ts.URL, sessionToken(t, h, user.ID), ts.URL+"/settings/connections", vp.w, vp.h)...); err != nil {
					t.Fatal(err)
				}
				s20Wait(t, ctx, `(function(){var t=document.body.innerText||"";return t.indexOf("Inbound chat routing")>=0&&t.indexOf("Ops Assistant")>=0&&t.indexOf("Research")>=0&&t.indexOf("Register webhook")>=0;})()`)

				var html string
				if err := chromedp.Run(ctx, chromedp.Evaluate(js(`document.documentElement.outerHTML`), &html)); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(html, `style="`) {
					t.Fatal("rendered connections page contains inline style")
				}
				if strings.Contains(html, "demo_shot_slack_signing_secret") || strings.Contains(html, "demo_shot_tg_webhook_secret") {
					t.Fatal("rendered connections page leaked a route secret")
				}
				var dashes string
				if err := chromedp.Run(ctx, chromedp.Evaluate(js(`(document.body.innerText||'').indexOf('\u2014')<0 && (document.body.innerText||'').indexOf('\u2013')<0 ? 'ok' : 'dash'`), &dashes)); err != nil {
					t.Fatal(err)
				}
				if dashes != "ok" {
					t.Fatal("connections page copy contains em or en dash")
				}

				assertShotClean(t, ctx)
				assertNoSideScroll(t, ctx)
				saveChatRoutesShot(t, ctx, filepath.Join(dir, "chat-routes-"+theme+"-"+vp.name+".png"), vp.w)
			})
		}
	}
}

func saveChatRoutesShot(t *testing.T, ctx context.Context, path string, width int) {
	t.Helper()
	// Scroll the Inbound chat routing card into view and capture it cleanly.
	if err := chromedp.Run(ctx, chromedp.Evaluate(js(`(() => {
		const card = document.getElementById('chat-routes-card');
		if (card) card.scrollIntoView({block: 'start'});
	})()`), nil)); err != nil {
		t.Fatal(err)
	}
	var tall int
	if err := chromedp.Run(ctx, chromedp.Evaluate(js(`(() => {
		const card = document.getElementById('chat-routes-card');
		if (!card) return 0;
		const r = card.getBoundingClientRect();
		const h = Math.ceil(r.height + 96);
		if (h > 400 && h < 4000) return h;
		return 0;
	})()`), &tall)); err != nil {
		t.Fatal(err)
	}
	if tall > 400 && tall < 4000 {
		if err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), int64(tall))); err != nil {
			t.Fatal(err)
		}
		if err := chromedp.Run(ctx, chromedp.Evaluate(js(`(() => {
			const card = document.getElementById('chat-routes-card');
			if (card) card.scrollIntoView({block: 'start'});
		})()`), nil)); err != nil {
			t.Fatal(err)
		}
	}
	assertNoSideScroll(t, ctx)
	var buf []byte
	if err := chromedp.Run(ctx, chromedp.CaptureScreenshot(&buf)); err != nil {
		t.Fatal(err)
	}
	if len(buf) < 1000 || string(buf[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatalf("screenshot %s is not a png (%d bytes)", path, len(buf))
	}
	wide := int(buf[16])<<24 | int(buf[17])<<16 | int(buf[18])<<8 | int(buf[19])
	if wide != width {
		t.Fatalf("screenshot %s is %d px wide", path, wide)
	}
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}
}
