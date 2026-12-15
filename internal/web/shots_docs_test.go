//go:build shots

package web

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/chromedp/chromedp"
)

func TestShotsDocs(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	browser, cleanup := shotBrowser(t)
	defer cleanup()
	dir := filepath.Join("..", "..", "docs", "evidence", "docs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, theme := range []string{"light", "dark"} {
		for _, vp := range []struct {
			w, h int
			name string
		}{{1280, 800, "1280"}, {390, 844, "390"}} {
			theme, vp := theme, vp
			t.Run("overview-"+theme+"-"+vp.name, func(t *testing.T) {
				shootDocs(t, browser, dir, "/docs", "overview-"+theme+"-"+vp.name+".png", vp.w, vp.h, theme,
					`(function(){var t=document.body.innerText||"";return t.indexOf("Core concepts")>=0 && t.indexOf("Capability map")>=0 && t.indexOf("\u2014")<0;})()`)
			})
		}
	}
	for _, vp := range []struct {
		w, h int
		name string
	}{{1280, 800, "1280"}, {390, 844, "390"}} {
		vp := vp
		t.Run("search-dark-"+vp.name, func(t *testing.T) {
			shootDocs(t, browser, dir, "/docs?q=custom+remote+mcp", "search-dark-"+vp.name+".png", vp.w, vp.h, "dark",
				`(function(){var t=document.body.innerText||"";return t.indexOf("matching page")>=0 && t.indexOf("Connections and custom MCP")>=0 && t.indexOf("\u2014")<0;})()`)
		})
		t.Run("install-dark-"+vp.name, func(t *testing.T) {
			shootDocs(t, browser, dir, "/docs/install", "install-dark-"+vp.name+".png", vp.w, vp.h, "dark",
				`(function(){var t=document.body.innerText||"";return t.indexOf("Local / laptop Docker quickstart")>=0 && t.indexOf("CASTBOT_SESSION_KEY")>=0 && t.indexOf("\u2014")<0;})()`)
		})
	}
}

func shootDocs(t *testing.T, browser context.Context, dir, path, file string, width, height int, theme, ready string) {
	t.Helper()
	h, user, _ := s09Shot(t, theme, "docs-"+file)
	tabCtx := openS07(t, browser, h, user.ID, path, width, height, ready)
	if err := chromedp.Run(tabCtx, chromedp.Evaluate(`window.scrollTo(0, 0)`, nil)); err != nil {
		t.Fatal(err)
	}
	shotPage(t, tabCtx, filepath.Join(dir, file))
	assertShotClean(t, tabCtx)
}
