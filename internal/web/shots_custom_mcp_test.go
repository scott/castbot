//go:build shots

package web

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/store"
)

func TestShotsCustomMCP(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	browser, cleanup := shotBrowser(t)
	defer cleanup()
	dir := filepath.Join("..", "..", "docs", "evidence", "custom-mcp")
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
				shootCustomMCP(t, browser, dir, vp.w, vp.h, theme, vp.name)
			})
		}
	}
}

func shootCustomMCP(t *testing.T, browser context.Context, dir string, width, height int, theme, name string) {
	t.Helper()
	h, user, _ := s09Shot(t, theme, "cmcp-"+name)
	ctx := context.Background()
	srv, err := h.st.CreateCustomMCPServer(ctx, user.ID, store.CustomMCPInput{
		Slug:         "custom_acme_docs",
		Title:        "Acme Docs",
		EndpointURL:  "https://mcp.acme.example/mcp",
		AuthMode:     connect.AuthBearer,
		DefaultLevel: "ask",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.SaveCustomMCPSecret(ctx, user.ID, srv.Slug, "demo-shot-token-123456"); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SaveCustomMCPTools(ctx, user.ID, srv.Slug, []store.CustomMCPTool{
		{Name: "search_docs", Title: "Search docs"},
		{Name: "publish_doc", Title: "Publish doc"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SaveCustomMCPLevels(ctx, user.ID, srv.Slug, map[string]string{
		"search_docs": "always-allow",
		"publish_doc": "ask",
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetCustomMCPConnected(ctx, user.ID, srv.Slug, true); err != nil {
		t.Fatal(err)
	}

	ready := `(function(){var t=document.body.innerText||"";return t.indexOf("Acme Docs")>=0 && t.indexOf("search_docs")>=0 && t.indexOf("Test and discover tools")>=0 && t.indexOf("demo-shot-token")<0 && t.indexOf("\u2014")<0;})()`
	tabCtx := openS07(t, browser, h, user.ID, "/settings/connections/custom/"+srv.Slug, width, height, ready)
	if err := chromedp.Run(tabCtx, chromedp.Evaluate(`window.scrollTo(0, 0)`, nil)); err != nil {
		t.Fatal(err)
	}
	shotPage(t, tabCtx, filepath.Join(dir, "custom-mcp-"+theme+"-"+name+".png"))
	assertShotClean(t, tabCtx)
}
