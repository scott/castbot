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

func TestShotsBudget(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	browser, cleanup := shotBrowser(t)
	defer cleanup()
	dir := filepath.Join("..", "..", "docs", "evidence", "budget")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, theme := range []string{"light", "dark"} {
		for _, vp := range []struct {
			w, h int
			name string
		}{{1280, 800, "1280"}, {390, 844, "390"}} {
			theme, vp := theme, vp
			t.Run("settings-"+theme+"-"+vp.name, func(t *testing.T) {
				shootBudgetSettings(t, browser, dir, vp.w, vp.h, theme, vp.name)
			})
		}
	}
}

func shootBudgetSettings(t *testing.T, browser context.Context, dir string, width, height int, theme, name string) {
	t.Helper()
	h, user, agent := s09Shot(t, theme, "budget-"+name)
	loc := denverAt(t)
	pin(h, time.Date(2026, 12, 15, 11, 30, 0, 0, loc))

	ctx := context.Background()
	if err := h.st.RecordModelUsage(ctx, user.ID, store.ModelUsageInput{
		AgentID: agent.ID, Provider: "openai-api", Model: "openai-api/gpt-4o",
		InputTokens: 320_000, OutputTokens: 85_000, CacheReadTokens: 45_000,
		CostMicro: 1_706_250, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetSpendCap(ctx, user.ID, store.CapScopeAccount, "", store.CapWindowDaily, 10_000_000); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetSpendCap(ctx, user.ID, store.CapScopeAccount, "", store.CapWindowMonthly, 50_000_000); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetSpendCap(ctx, user.ID, store.CapScopeAgent, agent.ID, store.CapWindowDaily, 1_500_000); err != nil {
		t.Fatal(err)
	}

	ready := `(function(){var t=document.body.innerText||"";return t.indexOf("450,000 tokens")>=0 && t.indexOf("Daily cap $1.50")>=0 && t.indexOf("Cap reached")>=0 && t.indexOf("\u2014")<0;})()`
	tabCtx := openS07(t, browser, h, user.ID, "/settings#usage", width, height, ready)
	if err := chromedp.Run(tabCtx, chromedp.Evaluate(`document.getElementById('usage').scrollIntoView({block:'start'})`, nil)); err != nil {
		t.Fatal(err)
	}
	shotPage(t, tabCtx, filepath.Join(dir, "budget-"+theme+"-"+name+".png"))
	assertShotClean(t, tabCtx)
}
