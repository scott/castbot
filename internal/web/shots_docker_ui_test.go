//go:build shots

package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestShotsDockerUI(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	browser, cleanup := shotBrowser(t)
	defer cleanup()
	dir := filepath.Join("..", "..", "docs", "evidence", "docker-ui")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, theme := range []string{"dark", "light"} {
		for _, vp := range []struct {
			w, h int
			name string
		}{{1280, 800, "1280"}, {390, 844, "390"}} {
			theme, vp := theme, vp
			for _, kind := range []string{"create", "create-edit", "machine"} {
				kind := kind
				t.Run(kind+"-"+theme+"-"+vp.name, func(t *testing.T) {
					shootDockerUI(t, browser, dir, vp.w, vp.h, theme, vp.name, kind)
				})
			}
		}
	}
}

func shootDockerUI(t *testing.T, browser context.Context, dir string, width, height int, theme, name, kind string) {
	t.Helper()
	h := newHarness(t)
	h.srv.SetDevEcho(false)
	df := newDockerMetaFake()
	h.srv.SetPublicURL("")
	h.srv.SetHost(df, "castbot-runtime:local", "https://host.docker.internal:8443")
	h.srv.SetDescribe(&countDescribe{})

	when := time.Date(2026, 12, 10, 16, 0, 0, 0, time.UTC)
	h.st.SetNow(func() time.Time { return when })

	email := "docker-shot-" + kind + "-" + theme + "-" + name + "@example.com"
	user, sess := h.account(email, "Alex Rivera", "correct-horse-1")
	if err := h.st.UpdateTheme(context.Background(), user.ID, theme); err != nil {
		t.Fatal(err)
	}
	addModelKey(t, h, user.ID)

	var targetPath string
	var needle string

	switch kind {
	case "create", "create-edit":
		ip := "203.0.113.88:9"
		h.login(email, "correct-horse-1", sess, ip, false)
		code, _, _ := h.do(http.MethodPost, "/new-agent/describe", h.form(urlValues("Make an agent called Scout that checks docs for broken links.")), ip, nil)
		if code != http.StatusSeeOther {
			t.Fatalf("describe status %d", code)
		}
		if kind == "create-edit" {
			code, _, _ = h.do(http.MethodPost, "/new-agent/edit", h.form(nil), ip, nil)
			if code != http.StatusSeeOther {
				t.Fatalf("edit status %d", code)
			}
			needle = `(function(){var t=document.body.innerText||'';return t.indexOf('Machine resources')>=0&&t.indexOf('Docker host: 4 vCPU / 8 GiB.')>=0&&t.indexOf('$0.')<0&&t.indexOf('mkc1')<0&&t.indexOf('\u2014')<0;})()`
		} else {
			needle = `(function(){var t=document.body.innerText||'';return t.indexOf('Scout')>=0&&t.indexOf('Shared host (no limit)')>=0&&t.indexOf('$0.')<0&&t.indexOf('an hour while running')<0&&t.indexOf('mkc1')<0&&t.indexOf('\u2014')<0;})()`
		}
		targetPath = "/new-agent"
	case "machine":
		agent := seedAgent(t, h.st, user.ID, "Atlas")
		readyMachine(t, h, df.Fake, agent, "ctr-docker-ui", "running")
		h.st.SetNow(func() time.Time { return when.Add(time.Hour) })
		targetPath = "/agents/" + agent.ID + "?panel=machine"
		needle = `(function(){var t=document.body.innerText||'';return t.indexOf('Docker (4 vCPU / 8 GiB)')>=0&&t.indexOf('Resource limits')>=0&&t.indexOf('State from Docker.')>=0&&t.indexOf('Checks the container with Docker.')>=0&&t.indexOf('Upgrade to Large')<0&&t.indexOf('A machine cannot change size in place')<0&&t.indexOf('mkc1')<0&&t.indexOf('cloud API')<0&&t.indexOf('$0.')<0&&t.indexOf('An estimate, not a bill.')<0&&t.indexOf('\u2014')<0;})()`
	}

	ts := httptest.NewTLSServer(h.srv.Handler())
	t.Cleanup(ts.Close)
	ctx := tab(t, browser)
	if err := chromedp.Run(ctx, cliOpen(t, ts.URL, sessionToken(t, h, user.ID), ts.URL+targetPath, width, height)...); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(ctx, shotPoll(t, "docker-ui "+kind, js(needle))); err != nil {
		var text string
		_ = chromedp.Run(ctx, chromedp.Evaluate(js(`document.body?document.body.innerText:''`), &text))
		t.Fatalf("needle: %v\n%s", err, text)
	}
	assertNoSideScroll(t, ctx)
	assertShotClean(t, ctx)
	saveShot(t, ctx, filepath.Join(dir, kind+"-"+theme+"-"+name+".png"))
}
