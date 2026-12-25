//go:build shots

package web

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/store"
)

func TestShotsMixedHostUI(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	browser, cleanup := shotBrowser(t)
	defer cleanup()
	dir := filepath.Join("..", "..", "docs", "evidence", "mixed-host")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, theme := range []string{"dark", "light"} {
		for _, vp := range []struct {
			w, h int
			name string
		}{{1280, 800, "1280"}, {390, 844, "390"}} {
			theme, vp := theme, vp
			t.Run("advanced-"+theme+"-"+vp.name, func(t *testing.T) {
				shootMixedHostAdvanced(t, browser, dir, vp.w, vp.h, theme, vp.name)
			})
		}
	}
}

func shootMixedHostAdvanced(t *testing.T, browser context.Context, dir string, width, height int, theme, name string) {
	t.Helper()
	h := newHarness(t)
	h.srv.SetDevEcho(false)
	microFake := host.NewFake()
	dockerFake := newDockerMetaFake()
	h.srv.SetPublicURL("https://castbot.example")
	h.srv.AddHost(microFake, "example.invalid/castbot-runtime:v1", "https://castbot.example")
	h.srv.AddHost(dockerFake, "example.invalid/castbot-runtime:v1", "https://host.docker.internal:8443")
	h.srv.SetDefaultHostKind(store.HostKindMicroVM)

	when := time.Date(2026, 12, 10, 16, 0, 0, 0, time.UTC)
	h.st.SetNow(func() time.Time { return when })

	email := "mixed-shot-" + theme + "-" + name + "@example.com"
	user, _ := h.account(email, "Alex Rivera", "correct-horse-1")
	if err := h.st.UpdateTheme(context.Background(), user.ID, theme); err != nil {
		t.Fatal(err)
	}
	addModelKey(t, h, user.ID)

	ts := httptest.NewTLSServer(h.srv.Handler())
	t.Cleanup(ts.Close)
	ctx := tab(t, browser)
	if err := chromedp.Run(ctx, cliOpen(t, ts.URL, sessionToken(t, h, user.ID), ts.URL+"/new-agent?advanced=1", width, height)...); err != nil {
		t.Fatal(err)
	}
	needle := `(function(){var t=document.body.innerText||'';return t.indexOf('MicroVM (DigitalOcean)')>=0&&t.indexOf('Docker container (this server)')>=0&&t.indexOf('MicroVM size')>=0&&t.indexOf('\u2014')<0;})()`
	if err := chromedp.Run(ctx, shotPoll(t, "mixed-host advanced microvm", js(needle))); err != nil {
		t.Fatal(err)
	}
	assertNoSideScroll(t, ctx)
	assertShotClean(t, ctx)
	saveShot(t, ctx, filepath.Join(dir, "advanced-microvm-"+theme+"-"+name+".png"))

	// Toggle to Docker container and verify the JS switches panels cleanly with no sideways scroll.
	if err := chromedp.Run(ctx,
		chromedp.Click(`input[name="host_kind"][value="docker"]`, chromedp.ByQuery),
		shotPoll(t, "mixed-host advanced docker", js(`(function(){var p=document.querySelector('[data-host-panel="docker"]');var m=document.querySelector('[data-host-panel="microvm"]');var r=document.getElementById('review-host');return p&&!p.hidden&&getComputedStyle(p).display!=='none'&&m&&m.hidden&&getComputedStyle(m).display==='none'&&r&&r.textContent.indexOf('Docker container')>=0;})()`)),
	); err != nil {
		t.Fatal(err)
	}
	assertNoSideScroll(t, ctx)
	assertShotClean(t, ctx)
	saveShot(t, ctx, filepath.Join(dir, "advanced-docker-"+theme+"-"+name+".png"))
}
