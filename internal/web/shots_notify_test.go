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
	"github.com/scott/castbot/internal/notify"
	"github.com/scott/castbot/internal/store"
)

func TestNotificationsShots(t *testing.T) {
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

	dir := filepath.Join("..", "..", "docs", "evidence", "notifications")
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
				h.srv.SetSMTP(notify.SMTPConfig{
					Host:    "smtp.example.invalid",
					Port:    587,
					From:    "castbot@example.invalid",
					TLSMode: notify.SMTPStartTLS,
				})
				user, _ := h.account("notify-shot-"+theme+"-"+vp.name+"@example.com", "Alex Rivera", "correct-horse-1")
				ctxBg := context.Background()
				if err := h.st.UpdateTheme(ctxBg, user.ID, theme); err != nil {
					t.Fatal(err)
				}
				if _, err := h.st.UpsertNotificationPrefs(ctxBg, user.ID, store.NotificationPrefs{
					OnApproval:       true,
					OnSecretRequest:  true,
					OnRoutineFailure: true,
					OnRoutineSuccess: false,
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := h.st.UpsertPushSubscription(ctxBg, user.ID, store.PushSubscriptionInput{
					Endpoint:  "https://fcm.googleapis.com/fcm/send/demo-shot-device",
					KeysJSON:  `{"p256dh":"a","auth":"b"}`,
					Label:     "Work Laptop Chrome",
					UserAgent: "Chrome/125.0",
				}); err != nil {
					t.Fatal(err)
				}
				if err := h.st.SetConnectionSwitch(ctxBg, user.ID, connect.Slack, true); err != nil {
					t.Fatal(err)
				}
				if err := h.st.SetConnectionSwitch(ctxBg, user.ID, connect.Telegram, true); err != nil {
					t.Fatal(err)
				}
				if _, err := h.st.CreateNotificationChannel(ctxBg, user.ID, store.NotificationChannelInput{
					Kind:       store.NotifyKindSlack,
					Enabled:    true,
					ConfigJSON: `{"mode":"connection","channel_id":"C0123ALERTS"}`,
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := h.st.CreateNotificationChannel(ctxBg, user.ID, store.NotificationChannelInput{
					Kind:       store.NotifyKindTelegram,
					Enabled:    true,
					ConfigJSON: `{"chat_id":"-1002468135"}`,
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := h.st.CreateNotificationChannel(ctxBg, user.ID, store.NotificationChannelInput{
					Kind:       store.NotifyKindEmail,
					Enabled:    true,
					ConfigJSON: `{}`,
				}); err != nil {
					t.Fatal(err)
				}

				ts := httptest.NewTLSServer(h.srv.Handler())
				t.Cleanup(ts.Close)
				ctx := tab(t, browserCtx)
				if err := chromedp.Run(ctx, cliOpen(t, ts.URL, sessionToken(t, h, user.ID), ts.URL+"/settings/notifications", vp.w, vp.h)...); err != nil {
					t.Fatal(err)
				}
				s20Wait(t, ctx, `(function(){var t=document.body.innerText||"";return t.indexOf("Browser push")>=0&&t.indexOf("Work Laptop Chrome")>=0&&t.indexOf("Slack")>=0&&t.indexOf("Telegram")>=0&&t.indexOf("Email")>=0;})()`)

				var html string
				if err := chromedp.Run(ctx, chromedp.Evaluate(js(`document.documentElement.outerHTML`), &html)); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(html, `style="`) {
					t.Fatal("rendered notifications page contains inline style")
				}
				var dashes string
				if err := chromedp.Run(ctx, chromedp.Evaluate(js(`(document.body.innerText||'').indexOf('\u2014')<0 && (document.body.innerText||'').indexOf('\u2013')<0 ? 'ok' : 'dash'`), &dashes)); err != nil {
					t.Fatal(err)
				}
				if dashes != "ok" {
					t.Fatal("notifications page copy contains em or en dash")
				}

				assertShotClean(t, ctx)
				assertNoSideScroll(t, ctx)
				saveNotifyShot(t, ctx, filepath.Join(dir, "notifications-"+theme+"-"+vp.name+".png"), vp.w)
			})
		}
	}
}

func saveNotifyShot(t *testing.T, ctx context.Context, path string, width int) {
	t.Helper()
	var tall int
	if err := chromedp.Run(ctx, chromedp.Evaluate(js(`(() => {
		const el = document.getElementById('notify-page');
		if (!el) return 0;
		const bottom = el.getBoundingClientRect().bottom + window.scrollY;
		if (!(bottom > 200 && bottom < 4000)) return 0;
		return Math.ceil(bottom + 32);
	})()`), &tall)); err != nil {
		t.Fatal(err)
	}
	if tall > 400 && tall < 4000 {
		if err := chromedp.Run(ctx, chromedp.EmulateViewport(int64(width), int64(tall))); err != nil {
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
