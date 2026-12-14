//go:build shots

package web

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/scott/castbot/internal/store"
)

func TestShotsRoutineWebhooks(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	browser, cleanup := shotBrowser(t)
	defer cleanup()
	dir := filepath.Join("..", "..", "docs", "evidence", "webhooks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, theme := range []string{"light", "dark"} {
		for _, vp := range []struct {
			w, h int
			name string
		}{{1280, 800, "1280"}, {390, 844, "390"}} {
			theme, vp := theme, vp
			t.Run("detail-"+theme+"-"+vp.name, func(t *testing.T) {
				shootWebhookRoutine(t, browser, dir, vp.w, vp.h, theme, vp.name)
			})
		}
	}
}

func shootWebhookRoutine(t *testing.T, browser context.Context, dir string, width, height int, theme, name string) {
	t.Helper()
	h, user, agent := s09Shot(t, theme, "wh-"+name)
	h.srv.SetPublicURL("https://castbot.example")
	loc := denverAt(t)
	pin(h, time.Date(2026, 11, 12, 10, 15, 0, 0, loc))

	ctx := context.Background()
	routine, err := h.st.CreateRoutine(ctx, user.ID, agent.ID, store.RoutineInput{
		Name:           "Deploy triage webhook",
		TriggerKind:    store.TriggerWebhook,
		Timezone:       "America/Denver",
		Prompt:         "Inspect the incoming deploy alert payload and summarize any failing checks in this thread.",
		ApprovalPolicy: store.ApprovalDeny,
		MissedPolicy:   store.MissedOnce,
		Enabled:        true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.st.CreateRoutineWebhook(ctx, user.ID, routine.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.UpdateRoutineWebhook(ctx, user.ID, routine.ID, store.WebhookConfigInput{
		SigFormat:       store.WebhookSigHMACSHA256,
		SigHeader:       "X-Castbot-Signature-256",
		SigningSecret:   "demo-shot-signing-key",
		RateLimitPerMin: 15,
	}); err != nil {
		t.Fatal(err)
	}
	rr, _, err := h.st.ClaimWebhook(ctx, user.ID, routine.ID, "deliv-shot-1", `{"method":"POST","content_type":"application/json","event":"deploy.failed","payload":"{\"service\":\"api\",\"status\":\"error\",\"commit\":\"a1b2c3d\"}","bytes":56}`)
	if err != nil {
		t.Fatal(err)
	}
	rr, _, runRow, err := h.st.BeginRoutineExecution(ctx, user.ID, rr.ID)
	if err != nil {
		t.Fatal(err)
	}
	pin(h, time.Date(2026, 11, 12, 10, 16, 20, 0, loc))
	if err := h.st.FinishRoutineRun(ctx, user.ID, runRow.ID, store.RoutineDone, "Machine was running · 1 min 20 s"); err != nil {
		t.Fatal(err)
	}

	path := "/agents/" + agent.ID + "?panel=routines&routine=" + routine.ID
	ready := `(function(){var t=document.body.innerText||"";return t.indexOf("Deploy triage webhook")>=0 && t.indexOf("Standard HMAC-SHA256")>=0 && t.indexOf("Rotate URL")>=0 && t.indexOf("event: deploy.failed")>=0 && t.indexOf("\u2014")<0;})()`
	tabCtx := openS07(t, browser, h, user.ID, path, width, height, ready)

	// Click Rotate URL so the one-time copyable webhook URL banner is displayed.
	if err := chromedp.Run(tabCtx, chromedp.Click(`.wh-acts button[type="submit"]`, chromedp.ByQuery)); err != nil && !containsNav(err) {
		t.Fatal(err)
	}
	waitText(t, tabCtx, "Copy this webhook URL now. It is shown once.")
	waitText(t, tabCtx, "https://castbot.example/hooks/r/")

	assertNoSideScroll(t, tabCtx)
	assertShotClean(t, tabCtx)
	shotPage(t, tabCtx, filepath.Join(dir, "routine-webhook-"+theme+"-"+name+".png"))
}
