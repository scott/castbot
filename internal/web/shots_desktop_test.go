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

func TestShotsDesktop(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	browser, cleanup := shotBrowser(t)
	defer cleanup()
	dir := filepath.Join("..", "..", "docs", "evidence", "desktop")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, vp := range []struct {
		w, h int
		name string
	}{{1280, 800, "1280"}, {390, 844, "390"}} {
		vp := vp
		t.Run("panel-"+vp.name, func(t *testing.T) {
			shootDesktop(t, browser, dir, vp.w, vp.h, vp.name, false)
		})
		t.Run("card-"+vp.name, func(t *testing.T) {
			shootDesktop(t, browser, dir, vp.w, vp.h, vp.name, true)
		})
	}
}

func shootDesktop(t *testing.T, browser context.Context, dir string, width, height int, name string, card bool) {
	t.Helper()
	h := newHarness(t)
	h.srv.SetDevEcho(false)
	fake := host.NewFake()
	h.srv.SetHost(fake, "example.invalid/castbot-runtime:desk", "https://castbot.example")
	user, _ := h.account("desk-shot-"+name+"@example.com", "Alex Rivera", "correct-horse-1")
	if err := h.st.UpdateTheme(context.Background(), user.ID, "dark"); err != nil {
		t.Fatal(err)
	}
	agent := seedAgent(t, h.st, user.ID, "Atlas")
	if err := h.st.SetAgentSize(context.Background(), user.ID, agent.ID, "8:16384"); err != nil {
		t.Fatal(err)
	}
	token := readyMachine(t, h, fake, agent, "vm-desk", "running")
	page := "/agents/" + agent.ID + "?panel=computer"
	needle := `(function(){var t=document.body.innerText||'';return t.indexOf('Take control')>=0&&t.indexOf('Give back')>=0&&t.indexOf('The screen stays on this agent.')>=0&&t.indexOf('\u2014')<0;})()`
	file := "panel-dark-" + name + ".png"
	if card {
		code, body := machinePost(t, h, "203.0.113.77:9", token, agent.ID, "/desktop/handback", `{"url":"https://secret.example/x"}`)
		if code != 200 {
			t.Fatalf("handback %d %s", code, body)
		}
		page = "/agents/" + agent.ID
		needle = `(function(){var t=document.body.innerText||'';return t.indexOf('The computer is yours')>=0&&t.indexOf('Open the computer')>=0&&t.indexOf('Do not paste a password into the chat.')>=0&&t.indexOf('secret.example')<0&&t.indexOf('\u2014')<0;})()`
		file = "card-dark-" + name + ".png"
	}
	ts := httptest.NewTLSServer(h.srv.Handler())
	t.Cleanup(ts.Close)
	ctx := tab(t, browser)
	if err := chromedp.Run(ctx, cliOpen(t, ts.URL, sessionToken(t, h, user.ID), ts.URL+page, width, height)...); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(ctx, shotPoll(t, "desktop "+file, js(needle))); err != nil {
		var text string
		_ = chromedp.Run(ctx, chromedp.Evaluate(js(`document.body?document.body.innerText:''`), &text))
		t.Fatalf("needle: %v\n%s", err, text)
	}
	assertNoSideScroll(t, ctx)
	assertShotClean(t, ctx)
	saveShot(t, ctx, filepath.Join(dir, file))
}
