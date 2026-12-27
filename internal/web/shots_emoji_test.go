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
	"github.com/scott/castbot/internal/store"
)

func TestShotsEmojiReplies(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	browser, cleanup := shotBrowser(t)
	defer cleanup()
	dir := filepath.Join("..", "..", "docs", "evidence", "emoji-replies")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, theme string
		w, h        int
	}{
		{"emoji-light-1280.png", "light", 1280, 800},
		{"emoji-dark-1280.png", "dark", 1280, 800},
		{"emoji-light-390.png", "light", 390, 844},
		{"emoji-dark-390.png", "dark", 390, 844},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			ctxBg := context.Background()
			user, _ := h.account("emoji-shot-"+tc.name+"@example.com", "Alex Rivera", "correct-horse-1")
			if err := h.st.UpdateTheme(ctxBg, user.ID, tc.theme); err != nil {
				t.Fatal(err)
			}
			sec, err := h.st.SystemSection(ctxBg, user.ID, "agents")
			if err != nil {
				t.Fatal(err)
			}
			agent, thread, err := h.st.CreateAgent(ctxBg, user.ID, store.AgentInput{
				SectionID: sec.ID, Name: "Atlas", Title: "Ops helper", Status: "ready", Color: "c1",
			})
			if err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 12, 15, 14, 20, 0, 0, time.UTC)
			h.st.SetNow(func() time.Time { return now })
			u1, err := h.st.CreateMessage(ctxBg, user.ID, thread.ID, "user", user.ID, "Go ahead and roll out the docs update when CI is green.")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.st.AddReaction(ctxBg, user.ID, thread.ID, u1.ID, "agent", agent.ID, "👍"); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Minute)
			if _, err := h.st.CreateMessage(ctxBg, user.ID, thread.ID, "agent", agent.ID, "CI passed and the docs update is now live."); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Minute)
			if _, err := h.st.CreateMessage(ctxBg, user.ID, thread.ID, "user", user.ID, "👍"); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Minute)
			if _, err := h.st.CreateMessage(ctxBg, user.ID, thread.ID, "agent", agent.ID, "I also queued the nightly check so everything stays in sync."); err != nil {
				t.Fatal(err)
			}

			ts := httptest.NewTLSServer(h.srv.Handler())
			t.Cleanup(ts.Close)
			ctx := tab(t, browser)
			if err := chromedp.Run(ctx, cliOpen(t, ts.URL, sessionToken(t, h, user.ID), ts.URL+"/agents/"+agent.ID, tc.w, tc.h)...); err != nil {
				t.Fatal(err)
			}
			// Open the emoji picker on the latest bot message and verify layout and tap targets.
			var check string
			if err := chromedp.Run(ctx, chromedp.Evaluate(js(`(function(){
				var toggles = document.querySelectorAll("[data-emoji-toggle]");
				if (!toggles.length) return "NO_TOGGLE";
				var last = toggles[toggles.length - 1];
				last.click();
				var pop = last.closest(".emoji-wrap").querySelector(".emoji-pop");
				if (!pop || pop.hidden) return "NOT_OPEN";
				var pr = pop.getBoundingClientRect();
				if (pr.left < 0 || pr.right > window.innerWidth) return "CLIPPED:" + Math.round(pr.left) + ":" + Math.round(pr.right) + ":" + window.innerWidth;
				var react = document.querySelector(".msg-react");
				if (!react) return "NO_REACT";
				return "OK";
			})()`), &check)); err != nil {
				t.Fatal(err)
			}
			if check != "OK" {
				t.Fatalf("emoji UI check failed: %s", check)
			}
			if tc.w <= 400 {
				var bad string
				if err := chromedp.Run(ctx, chromedp.Evaluate(js(`(function(){
					var notes = [];
					[".msg-acts .ibtn", ".emoji-opt"].forEach(function(s){
						document.querySelectorAll(s).forEach(function(el){
							if (el.offsetParent === null) return;
							var r = el.getBoundingClientRect();
							if (r.width < 44 || r.height < 44) notes.push(s + " " + Math.round(r.width) + "x" + Math.round(r.height));
						});
					});
					return notes.join("; ");
				})()`), &bad)); err != nil {
					t.Fatal(err)
				}
				if bad != "" {
					t.Fatalf("mobile tap target too small: %s", bad)
				}
			}
			assertNoSideScroll(t, ctx)
			assertShotClean(t, ctx)
			saveShot(t, ctx, filepath.Join(dir, tc.name))
		})
	}
}
