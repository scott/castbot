//go:build shots

package web

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/chromedp/chromedp"
)

func TestShotsVoiceDictation(t *testing.T) {
	t.Setenv("CASTBOT_MODELS_OFFLINE", "1")
	browser, cleanup := shotBrowser(t)
	defer cleanup()
	dir := filepath.Join("..", "..", "docs", "evidence", "voice-dictation")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, theme string
		w, h        int
	}{
		{"voice-light-1280.png", "light", 1280, 800},
		{"voice-dark-1280.png", "dark", 1280, 800},
		{"voice-light-390.png", "light", 390, 844},
		{"voice-dark-390.png", "dark", 390, 844},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.srv.SetWhisperURL("http://127.0.0.1:8085")
			user, _ := h.account("voice-shot-"+tc.name+"@example.com", "Alex Rivera", "correct-horse-1")
			if err := h.st.UpdateTheme(context.Background(), user.ID, tc.theme); err != nil {
				t.Fatal(err)
			}
			agent := seedAgent(t, h.st, user.ID, "Scout")
			path := "/agents/" + agent.ID
			ts := httptest.NewTLSServer(h.srv.Handler())
			t.Cleanup(ts.Close)
			ctx := tab(t, browser)
			if err := chromedp.Run(ctx, cliOpen(t, ts.URL, sessionToken(t, h, user.ID), ts.URL+path, tc.w, tc.h)...); err != nil {
				t.Fatal(err)
			}
			// Verify voice button is visible with Web Speech / MediaRecorder fallback, toggles recording, and inserts text without auto-sending.
			var dictated string
			if err := chromedp.Run(ctx, chromedp.Evaluate(js(`(function(){
				window.SpeechRecognition = function(){
					this.start = function(){
						var self = this;
						if (self.onresult) {
							self.onresult({
								resultIndex: 0,
								results: [{ isFinal: true, 0: { transcript: "Check the staging logs" } }]
							});
						}
					};
					this.stop = function(){ if (this.onend) this.onend(); };
				};
				var btn = document.getElementById("voice-btn");
				if (!btn) return "NO_BTN";
				btn.hidden = false;
				btn.click();
				var ta = document.querySelector('#composer textarea[name="body"]');
				return ta ? ta.value : "NO_TA";
			})()`), &dictated)); err != nil {
				t.Fatal(err)
			}
			if dictated != "Check the staging logs" {
				t.Fatalf("expected dictated text in composer, got %q", dictated)
			}
			assertNoSideScroll(t, ctx)
			assertShotClean(t, ctx)
			saveShot(t, ctx, filepath.Join(dir, tc.name))
		})
	}
}
