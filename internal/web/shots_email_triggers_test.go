//go:build shots

package web

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/scott/castbot/internal/store"
)

func TestShotsEmailTriggers(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	browser, cleanup := shotBrowser(t)
	defer cleanup()
	dir := filepath.Join("..", "..", "docs", "evidence", "email-triggers")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, theme string
		w, h        int
	}{
		{"email-trigger-light-1280.png", "light", 1280, 800},
		{"email-trigger-dark-1280.png", "dark", 1280, 800},
		{"email-trigger-light-390.png", "light", 390, 844},
		{"email-trigger-dark-390.png", "dark", 390, 844},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			user, _ := h.account("em-shot-"+tc.name+"@example.com", "Alex Rivera", "correct-horse-1")
			if err := h.st.UpdateTheme(context.Background(), user.ID, tc.theme); err != nil {
				t.Fatal(err)
			}
			agent := seedAgent(t, h.st, user.ID, "Scout")
			routine, err := h.st.CreateRoutine(context.Background(), user.ID, agent.ID, store.RoutineInput{
				Name:           "Inbound ops email",
				Prompt:         "Summarize incoming operational alert emails.",
				TriggerKind:    store.TriggerEmail,
				MissedPolicy:   store.MissedOnce,
				ApprovalPolicy: store.ApprovalDeny,
				Enabled:        true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := h.st.CreateRoutineEmailTrigger(context.Background(), user.ID, routine.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := h.st.UpdateRoutineEmailTrigger(context.Background(), user.ID, routine.ID, store.EmailTriggerInput{
				Mode:            store.EmailModeWebhook,
				SenderAllowlist: []string{"alerts@example.com", "@ops.example.com"},
				SubjectPrefix:   "[Alert]",
				RateLimitPerMin: 20,
			}); err != nil {
				t.Fatal(err)
			}
			path := "/agents/" + agent.ID + "?panel=routines&routine=" + routine.ID
			ts := httptest.NewTLSServer(h.srv.Handler())
			t.Cleanup(ts.Close)
			ctx := tab(t, browser)
			if err := chromedp.Run(ctx, cliOpen(t, ts.URL, sessionToken(t, h, user.ID), ts.URL+path, tc.w, tc.h)...); err != nil {
				t.Fatal(err)
			}
			needle := `(function(){var t=(document.body.innerText||'');return t.toLowerCase().indexOf('inbound email trigger')>=0&&t.indexOf('Sender allowlist')>=0&&t.indexOf('Save email trigger')>=0&&t.indexOf('\u2014')<0;})()`
			if err := chromedp.Run(ctx, shotPoll(t, "email-triggers "+tc.name, js(needle))); err != nil {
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
