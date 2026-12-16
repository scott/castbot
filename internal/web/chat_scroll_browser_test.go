//go:build browsercheck

package web

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"

	"github.com/scott/castbot/internal/runtime"
)

func chatScrollGap(t *testing.T, ctx context.Context) (scrollTop, scrollHeight, clientHeight, gap float64) {
	t.Helper()
	var res struct {
		Top    float64 `json:"top"`
		Height float64 `json:"height"`
		Client float64 `json:"client"`
		Gap    float64 `json:"gap"`
	}
	err := chromedp.Run(ctx, chromedp.Evaluate(`(function(){
		var el = document.querySelector('.ch-body');
		if (!el) return {top: -1, height: -1, client: -1, gap: 99999};
		return {
			top: el.scrollTop,
			height: el.scrollHeight,
			client: el.clientHeight,
			gap: el.scrollHeight - el.scrollTop - el.clientHeight
		};
	})()`, &res))
	if err != nil {
		t.Fatal(err)
	}
	return res.Top, res.Height, res.Client, res.Gap
}

func TestChatAutoscrollBrowser(t *testing.T) {
	chrome := "/usr/bin/google-chrome"
	if p := os.Getenv("CASTBOT_CHROME"); p != "" {
		chrome = p
	}
	echo := runtime.NewEcho(runtime.EchoOptions{Name: "echo", WordDelay: 20 * time.Millisecond})
	up := httptest.NewServer(echo)
	t.Cleanup(func() {
		up.Close()
		echo.Close()
	})
	h := newHarnessWith(t, runtime.NewHTTP(up.URL))
	user, secret := h.account("autoscroll@example.com", "Alex Rivera", "correct-horse-1")
	ip := "203.0.113.91:9"
	h.login("autoscroll@example.com", "correct-horse-1", secret, ip, false)

	atlas := makeAgent(t, h.st, user.ID, "Atlas")
	atlasThreads, err := h.st.ListThreadsByAgent(context.Background(), user.ID, atlas.ID)
	if err != nil || len(atlasThreads) == 0 {
		t.Fatalf("atlas threads: %v %d", err, len(atlasThreads))
	}
	longReply := strings.Join([]string{
		"First paragraph with enough detail to wrap onto several lines in the chat column so each saved agent message is much taller than a placeholder height.",
		"Second paragraph covering another set of observations, step by step, so the rendered height reaches a few hundred pixels when laid out in the browser.",
		"Third paragraph concluding the summary with a short bullet list:\n\n- Alpha item with extra explanation\n- Beta item with extra explanation\n- Gamma item with extra explanation",
	}, "\n\n")
	for i := 0; i < 16; i++ {
		if _, err := h.st.CreateMessage(context.Background(), user.ID, atlasThreads[0].ID, "user", "", fmt.Sprintf("History question %d", i+1)); err != nil {
			t.Fatal(err)
		}
		if _, err := h.st.CreateMessage(context.Background(), user.ID, atlasThreads[0].ID, "agent", atlas.ID, fmt.Sprintf("Reply %d.\n\n%s", i+1, longReply)); err != nil {
			t.Fatal(err)
		}
	}

	beacon := makeAgent(t, h.st, user.ID, "Beacon")

	ts := httptest.NewTLSServer(h.srv.Handler())
	t.Cleanup(ts.Close)
	token := browserSession(t, h, user.ID)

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
	browser, browserCancel := chromedp.NewContext(allocCtx)
	t.Cleanup(browserCancel)
	if err := chromedp.Run(browser); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := chromedp.NewContext(browser)
	defer cancel()
	timeout, stop := context.WithTimeout(ctx, 2*time.Minute)
	defer stop()

	if err := chromedp.Run(timeout,
		network.Enable(),
		network.SetCookie("castbot_session", token).WithURL(ts.URL).WithSecure(true).WithHTTPOnly(true).WithSameSite(network.CookieSameSiteStrict),
		chromedp.EmulateViewport(1280, 800),
		chromedp.Navigate(ts.URL+"/agents/"+atlas.ID),
	); err != nil {
		t.Fatal(err)
	}
	browserWait(t, timeout, "atlas loaded", `!!document.querySelector('.ch-body') && !!document.getElementById('composer') && document.querySelectorAll('#msgs .m-agent').length >= 16`)
	time.Sleep(300 * time.Millisecond)

	top, height, client, gap := chatScrollGap(t, timeout)
	t.Logf("after initial load: top=%.0f height=%.0f client=%.0f gap=%.0f", top, height, client, gap)
	if gap > 4 {
		t.Errorf("initial load not scrolled to bottom: top=%.0f height=%.0f client=%.0f gap=%.0f", top, height, client, gap)
	}

	// Send a multi-paragraph message so SSE streams multiple tail/block frames and finishes with done.
	multiMsg := strings.Join([]string{
		"Paragraph one of the live streaming check with plenty of words so the reply wraps nicely.",
		"Paragraph two adds more vertical height during streaming to exercise autoscroll across frames.",
		"Paragraph three adds another block so block and tail events both arrive while streaming.",
		"Paragraph four finishes the reply with a final marker STREAM_DONE_ONE.",
	}, "\n\n")
	if err := chromedp.Run(timeout,
		chromedp.SetValue(`#composer textarea`, multiMsg, chromedp.ByQuery),
		chromedp.Click(`#send-btn`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	browserWait(t, timeout, "first live reply done", `document.querySelectorAll('#msgs .pending').length === 0 && (document.getElementById('msgs').innerText || '').indexOf('STREAM_DONE_ONE') >= 0 && document.querySelectorAll('#msgs .m-agent').length >= 17`)
	time.Sleep(250 * time.Millisecond)

	top, height, client, gap = chatScrollGap(t, timeout)
	t.Logf("after first streaming reply: top=%.0f height=%.0f client=%.0f gap=%.0f", top, height, client, gap)
	if gap > 4 {
		t.Errorf("after first streaming reply not at bottom: top=%.0f height=%.0f client=%.0f gap=%.0f", top, height, client, gap)
	}

	// Scroll up manually, then send a new message: sending should re-stick and scroll to the bottom.
	if err := chromedp.Run(timeout, chromedp.Evaluate(`(function(){var el=document.querySelector('.ch-body'); el.scrollTop = 0; return true;})()`, nil)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	secondMsg := "Second live prompt after scrolling up.\n\nAnother paragraph to make sure the reply pushes well past the bottom.\n\nFinal marker STREAM_DONE_TWO."
	if err := chromedp.Run(timeout,
		chromedp.SetValue(`#composer textarea`, secondMsg, chromedp.ByQuery),
		chromedp.Click(`#send-btn`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	browserWait(t, timeout, "second live reply done", `document.querySelectorAll('#msgs .pending').length === 0 && (document.getElementById('msgs').innerText || '').indexOf('STREAM_DONE_TWO') >= 0 && document.querySelectorAll('#msgs .m-agent').length >= 18`)
	time.Sleep(250 * time.Millisecond)

	top, height, client, gap = chatScrollGap(t, timeout)
	t.Logf("after sending while scrolled up: top=%.0f height=%.0f client=%.0f gap=%.0f", top, height, client, gap)
	if gap > 4 {
		t.Errorf("after sending while scrolled up not at bottom: top=%.0f height=%.0f client=%.0f gap=%.0f", top, height, client, gap)
	}

	// Scroll up in Atlas, then switch to Beacon (empty chat -> no scroll event on load) and send a long reply.
	if err := chromedp.Run(timeout, chromedp.Evaluate(`(function(){var el=document.querySelector('.ch-body'); el.scrollTop = 0; return true;})()`, nil)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if err := chromedp.Run(timeout, chromedp.Click(`a.ag[href="/agents/`+beacon.ID+`"]`, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	browserWait(t, timeout, "switched to beacon", `location.pathname === '/agents/`+beacon.ID+`' && document.querySelectorAll('#msgs .m-agent').length === 0`)

	var bigParts []string
	for i := 0; i < 12; i++ {
		bigParts = append(bigParts, fmt.Sprintf("Beacon paragraph %d with enough text to overflow the viewport height when echoed back to the user.", i+1))
	}
	bigParts = append(bigParts, "Final marker BEACON_DONE.")
	if err := chromedp.Run(timeout,
		chromedp.SetValue(`#composer textarea`, strings.Join(bigParts, "\n\n"), chromedp.ByQuery),
		chromedp.Click(`#send-btn`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	browserWait(t, timeout, "beacon reply done", `document.querySelectorAll('#msgs .pending').length === 0 && (document.getElementById('msgs').innerText || '').indexOf('BEACON_DONE') >= 0 && document.querySelectorAll('#msgs .m-agent').length >= 1`)
	time.Sleep(250 * time.Millisecond)

	top, height, client, gap = chatScrollGap(t, timeout)
	t.Logf("after switching to beacon and replying: top=%.0f height=%.0f client=%.0f gap=%.0f", top, height, client, gap)
	if gap > 4 {
		t.Errorf("after switching to beacon and replying not at bottom: top=%.0f height=%.0f client=%.0f gap=%.0f", top, height, client, gap)
	}

	// Scroll up while an agent is actively streaming: autoscroll must respect the user reading older messages.
	var streamUpParts []string
	for i := 0; i < 14; i++ {
		streamUpParts = append(streamUpParts, fmt.Sprintf("Respect scroll up paragraph %d with plenty of words so streaming stays active long enough to scroll upward.", i+1))
	}
	streamUpParts = append(streamUpParts, "Final marker RESPECT_SCROLL_UP.")
	if err := chromedp.Run(timeout,
		chromedp.SetValue(`#composer textarea`, strings.Join(streamUpParts, "\n\n"), chromedp.ByQuery),
		chromedp.Click(`#send-btn`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	browserWait(t, timeout, "streaming started for scroll-up check", `document.querySelectorAll('#msgs .pending').length === 1`)
	if err := chromedp.Run(timeout, chromedp.Evaluate(`(function(){var el=document.querySelector('.ch-body'); el.scrollTop = 0; return true;})()`, nil)); err != nil {
		t.Fatal(err)
	}
	browserWait(t, timeout, "scroll-up reply done", `document.querySelectorAll('#msgs .pending').length === 0 && (document.getElementById('msgs').innerText || '').indexOf('RESPECT_SCROLL_UP') >= 0 && document.querySelectorAll('#msgs .m-agent').length >= 2`)
	time.Sleep(250 * time.Millisecond)

	top, height, client, gap = chatScrollGap(t, timeout)
	t.Logf("after scrolling up during stream: top=%.0f height=%.0f client=%.0f gap=%.0f", top, height, client, gap)
	if top > 10 {
		t.Errorf("autoscroll yanked viewport away from top while user was scrolled up: top=%.0f height=%.0f client=%.0f gap=%.0f", top, height, client, gap)
	}

	// Scrolling back to the bottom re-sticks autoscroll.
	if err := chromedp.Run(timeout, chromedp.Evaluate(`(function(){var el=document.querySelector('.ch-body'); el.scrollTop = el.scrollHeight; return true;})()`, nil)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	browserNoScroll(t, timeout, "chat desktop 1280")
	if err := chromedp.Run(timeout, chromedp.EmulateViewport(390, 844)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	top, height, client, gap = chatScrollGap(t, timeout)
	t.Logf("after resizing to phone 390: top=%.0f height=%.0f client=%.0f gap=%.0f", top, height, client, gap)
	if gap > 4 {
		t.Errorf("phone viewport not kept at bottom after resize: top=%.0f height=%.0f client=%.0f gap=%.0f", top, height, client, gap)
	}
	browserNoScroll(t, timeout, "chat phone 390")
}
