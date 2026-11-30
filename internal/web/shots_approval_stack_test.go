//go:build shots

package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// TestShotsApprovalStack captures the chat accordion for consecutive settled approvals.
func TestShotsApprovalStack(t *testing.T) {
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
	dir := filepath.Join("..", "..", "docs", "evidence", "pr200")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, theme := range []string{"dark", "light"} {
		for _, vp := range []struct {
			w, h int
			name string
		}{{1280, 800, "1280"}, {390, 844, "390"}} {
			t.Run("stack-collapsed-"+theme+"-"+vp.name, func(t *testing.T) {
				shootApprovalStack(t, browserCtx, dir, vp.w, vp.h, theme, vp.name, false)
			})
			t.Run("stack-open-"+theme+"-"+vp.name, func(t *testing.T) {
				shootApprovalStack(t, browserCtx, dir, vp.w, vp.h, theme, vp.name, true)
			})
		}
	}
}

func shootApprovalStack(t *testing.T, browser context.Context, dir string, width, height int, theme, name string, open bool) {
	t.Helper()
	h := newPermitHarness(t)
	h.srv.pauseSweeps()
	ctx := context.Background()
	user, secret := h.account("stack-shot-"+theme+"-"+name+"@example.com", "Demo User", "correct-horse-1")
	if err := h.st.UpdateTheme(ctx, user.ID, theme); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetTimezone(ctx, user.ID, "America/New_York"); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 11, 10, 20, 0, 0, 0, time.UTC)
	cur := when
	h.st.SetNow(func() time.Time { return cur })
	agent := seedAgent(t, h.st, user.ID, "Atlas")
	threadID := agentThread(t, h, user.ID, agent.ID)
	if _, err := h.st.CreateMessage(ctx, user.ID, threadID, "user", user.ID, "Check the repo"); err != nil {
		t.Fatal(err)
	}
	tools := []struct {
		tool    string
		command string
	}{
		{"bash", "git status"},
		{"list_repos", ""},
		{"read", "notes.md"},
	}
	for i, item := range tools {
		cur = when.Add(time.Duration(i) * time.Minute)
		runRow, err := h.st.CreateRun(ctx, user.ID, threadID, agent.ID)
		if err != nil {
			t.Fatal(err)
		}
		args := map[string]string{"command": item.command}
		if item.command == "" {
			args = map[string]string{}
		} else if item.tool == "read" {
			args = map[string]string{"path": item.command}
		}
		raw, err := json.Marshal(map[string]any{
			"id": fmt.Sprintf("req-stack-%d", i), "tool": item.tool, "arguments": args,
		})
		if err != nil {
			t.Fatal(err)
		}
		ap, err := h.st.RecordPermission(ctx, user.ID, runRow.ID, raw, cur.Add(time.Hour), i+1)
		if err != nil {
			t.Fatal(err)
		}
		cur = cur.Add(30 * time.Second)
		if _, ok, err := h.st.ClaimDecision(ctx, user.ID, ap.ID, runRow.ID, "approved", user.ID); err != nil || !ok {
			t.Fatal(err)
		}
		if _, _, err := h.st.FinishRun(ctx, user.ID, runRow.ID, "PASS", 2); err != nil {
			t.Fatal(err)
		}
	}
	cur = when.Add(5 * time.Minute)
	if _, err := h.st.CreateMessage(ctx, user.ID, threadID, "user", user.ID, "One more"); err != nil {
		t.Fatal(err)
	}
	soloRun, err := h.st.CreateRun(ctx, user.ID, threadID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	soloRaw, err := json.Marshal(map[string]any{
		"id": "req-solo", "tool": "bash", "arguments": map[string]string{"command": "ls demo"},
	})
	if err != nil {
		t.Fatal(err)
	}
	solo, err := h.st.RecordPermission(ctx, user.ID, soloRun.ID, soloRaw, cur.Add(time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	cur = cur.Add(30 * time.Second)
	if _, ok, err := h.st.ClaimDecision(ctx, user.ID, solo.ID, soloRun.ID, "approved", user.ID); err != nil || !ok {
		t.Fatal(err)
	}
	if _, _, err := h.st.FinishRun(ctx, user.ID, soloRun.ID, "PASS", 2); err != nil {
		t.Fatal(err)
	}
	h.login("stack-shot-"+theme+"-"+name+"@example.com", "correct-horse-1", secret, "203.0.113.88:9", false)
	ts := httptest.NewTLSServer(h.srv.Handler())
	t.Cleanup(ts.Close)
	page := "/agents/" + agent.ID
	tabCtx := tab(t, browser)
	token := sessionToken(t, h, user.ID)
	if err := chromedp.Run(tabCtx, cliOpen(t, ts.URL, token, ts.URL+page, width, height)...); err != nil {
		t.Fatal(err)
	}
	collapsed := js(`(function(){
var t=document.body.innerText||"";
var stacks=document.querySelectorAll("details.appr-stack");
var folds=document.querySelectorAll("details.appr-stack .appr-fold");
var lone=0;
document.querySelectorAll(".msgs details.appr-fold").forEach(function(el){if(!el.closest(".appr-stack-more"))lone++;});
return stacks.length===1&&t.indexOf("3 approvals")>=0&&folds.length===3&&lone===1&&t.indexOf("One more")>=0&&document.querySelectorAll(".msgs details.appr-stack").length===1;
})()`)
	if err := chromedp.Run(tabCtx, shotPoll(t, "stack collapsed", collapsed)); err != nil {
		t.Fatal(err)
	}
	if open {
		if err := chromedp.Run(tabCtx, chromedp.Evaluate(js(`(function(){var s=document.querySelector("details.appr-stack");if(s)s.open=true;return !!s;})()`), nil)); err != nil {
			t.Fatal(err)
		}
		if err := chromedp.Run(tabCtx, shotPoll(t, "stack open", js(`(function(){var s=document.querySelector("details.appr-stack");return s&&s.open&&document.querySelectorAll("details.appr-stack details.appr-fold").length===3;})()`))); err != nil {
			t.Fatal(err)
		}
	}
	if err := chromedp.Run(tabCtx, chromedp.Evaluate(js(`(function(){var n=document.querySelector("details.appr-stack");if(n)n.scrollIntoView({block:"center"});return true;})()`), nil)); err != nil {
		t.Fatal(err)
	}
	kind := "collapsed"
	if open {
		kind = "open"
	}
	shotPage(t, tabCtx, filepath.Join(dir, "stack-"+kind+"-"+theme+"-"+name+".png"))
	assertShotClean(t, tabCtx)
}
