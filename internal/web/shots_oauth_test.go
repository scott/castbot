//go:build shots

package web

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/scott/castbot/internal/connect"
)

func TestOAuthShots(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	t.Setenv("CASTBOT_OAUTH_OAUTHTEST_CLIENT_ID", "client-test-id")
	t.Setenv("CASTBOT_OAUTH_OAUTHTEST_CLIENT_SECRET", "client-test-secret")
	spec := &connect.OAuthSpec{
		AuthorizeURL: "https://auth.example/authorize",
		TokenURL:     "https://auth.example/token",
		Scopes:       []string{"read"},
		PKCE:         true,
	}
	registerOAuthTest(t, spec)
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
	dir := filepath.Join("..", "..", "docs", "evidence", "oauth")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	connectReady := `(function(){var t=document.body.innerText||"";var oauth=document.getElementById("conn-oauth");var token=document.getElementById("conn-token");return t.indexOf("Sample")>=0&&!!oauth&&!token&&t.indexOf("Connect")>=0&&t.indexOf("\u2014")<0&&t.indexOf("\u2013")<0;})()`
	pasteReady := `(function(){var t=document.body.innerText||"";var token=document.getElementById("conn-token");var oauth=document.getElementById("conn-oauth");return t.indexOf("GitHub token")>=0&&!!token&&!oauth&&t.indexOf("\u2014")<0&&t.indexOf("\u2013")<0;})()`
	shots := []struct {
		name, path, ready string
	}{
		{"connect", "/settings/connections/oauthtest", connectReady},
		{"paste", "/settings/connections/github", pasteReady},
	}
	for _, shot := range shots {
		for _, vp := range []struct {
			w, h int
			name string
		}{{1280, 800, "1280"}, {390, 844, "390"}} {
			t.Run(shot.name+"-"+vp.name, func(t *testing.T) {
				h := newHarness(t)
				h.srv.SetHost(nil, "", "https://castbot.example")
				user, _ := h.account("ada@example.com", "Ada", "correct-horse-1")
				ctx := openS07(t, browserCtx, h, user.ID, shot.path, vp.w, vp.h, shot.ready)
				assertShotClean(t, ctx)
				assertNoSideScroll(t, ctx)
				saveConnectionShot(t, ctx, filepath.Join(dir, shot.name+"-"+vp.name+".png"), vp.w)
			})
		}
	}
}
