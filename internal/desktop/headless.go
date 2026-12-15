package desktop

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

const browserStartHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>castbot browser</title>
<style>
  *{box-sizing:border-box;margin:0;padding:0}
  html,body{width:100%;height:100%;background:#11151c;color:#e6edf3;font-family:system-ui,-apple-system,Segoe UI,Roboto,Liberation Sans,sans-serif}
  body{display:flex;align-items:center;justify-content:center;padding:48px}
  .card{max-width:560px;width:100%;background:#181e28;border:1px solid #2b3445;border-radius:16px;padding:36px 40px;box-shadow:0 20px 48px rgba(0,0,0,.35)}
  .badge{display:inline-flex;align-items:center;gap:8px;font-size:13px;font-weight:600;letter-spacing:.04em;text-transform:uppercase;color:#3fb950;background:rgba(63,185,80,.12);border:1px solid rgba(63,185,80,.3);border-radius:999px;padding:6px 12px;margin-bottom:20px}
  .dot{width:8px;height:8px;border-radius:50%;background:#3fb950}
  h1{font-size:26px;font-weight:600;line-height:1.25;margin-bottom:12px;color:#f0f6fc}
  p{font-size:16px;line-height:1.55;color:#9da7b3;margin-bottom:12px}
  p:last-child{margin-bottom:0;font-size:14px;color:#7d8590}
</style>
</head>
<body>
  <main class="card">
    <div class="badge"><span class="dot"></span>Browser ready</div>
    <h1>Lightweight browser session is open</h1>
    <p>Ask your agent in chat to open a site or inspect a page. Live frames appear here as it browses.</p>
    <p>When a site needs sign-in, a one-time code, or a captcha, click Take control to finish the step without pasting passwords into chat.</p>
  </main>
</body>
</html>`

func browserStartURL() string {
	return "data:text/html;charset=utf-8," + url.PathEscape(browserStartHTML)
}

// ModeForMemory returns ModeDesktop for >= MinMemoryMiB (Large VM),
// ModeBrowser for >= MinBrowserMemoryMiB (Medium VM), or "" when too small.
func ModeForMemory(memMiB int) string {
	switch {
	case memMiB >= MinMemoryMiB:
		return ModeDesktop
	case memMiB >= MinBrowserMemoryMiB:
		return ModeBrowser
	default:
		return ""
	}
}

func launchForMode(ctx context.Context, opt OpenOpt) (Driver, error) {
	if opt.Mode == ModeBrowser {
		return launchHeadless(ctx, opt)
	}
	return launchChrome(ctx, opt)
}

func launchHeadless(ctx context.Context, opt OpenOpt) (Driver, error) {
	d := &headlessDriver{}
	if err := d.Open(ctx, opt); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

// headlessDriver runs lightweight Chromium (--headless=new) without Xvfb or a
// desktop window manager so browser workflows fit on a 2 vCPU / 4 GiB machine.
type headlessDriver struct {
	mu            sync.Mutex
	allocCancel   context.CancelFunc
	browserCancel context.CancelFunc
	browser       context.Context
	booted        bool
	closed        bool
	opt           OpenOpt
	cmd           *exec.Cmd
}

func headlessAllocatorOptions(bin, profile string, modify func(*exec.Cmd)) []chromedp.ExecAllocatorOption {
	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts,
		chromedp.ExecPath(bin),
		chromedp.Flag("headless", "new"),
		chromedp.NoSandbox,
		chromedp.Flag("disable-gpu", true),
		chromedp.Flag("disable-dev-shm-usage", true),
		chromedp.Flag("disable-extensions", true),
		chromedp.Flag("disable-background-networking", true),
		chromedp.Flag("renderer-process-limit", "2"),
		chromedp.Flag("window-size", fmt.Sprintf("%d,%d", Width, Height)),
		chromedp.UserDataDir(profile),
		chromedp.WSURLReadTimeout(45*time.Second),
		chromedp.ModifyCmdFunc(func(cmd *exec.Cmd) {
			if cmd.SysProcAttr == nil {
				cmd.SysProcAttr = &syscall.SysProcAttr{}
			}
			cmd.SysProcAttr.Setpgid = true
			if modify != nil {
				modify(cmd)
			}
		}),
	)
	return opts
}

func (h *headlessDriver) Open(ctx context.Context, opt OpenOpt) error {
	bin := FindChrome()
	if bin == "" {
		return errNotInstalled
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return errors.New("closed")
	}
	h.opt = opt
	if h.browser != nil {
		return nil
	}
	opts := headlessAllocatorOptions(bin, opt.Profile, func(cmd *exec.Cmd) {
		h.cmd = cmd
	})
	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	h.allocCancel = allocCancel
	quiet := func(string, ...interface{}) {}
	browserCtx, browserCancel := chromedp.NewContext(allocCtx, chromedp.WithLogf(quiet), chromedp.WithErrorf(quiet))
	h.browser = browserCtx
	h.browserCancel = browserCancel
	if err := h.run(ctx,
		emulation.SetDeviceMetricsOverride(Width, Height, 1, false),
		chromedp.Navigate(browserStartURL()),
		chromedp.WaitReady("body", chromedp.ByQuery),
		browser.SetDownloadBehavior(browser.SetDownloadBehaviorBehaviorAllow).WithDownloadPath(opt.Downloads).WithEventsEnabled(true),
	); err != nil {
		if h.cmd != nil && h.cmd.Process != nil {
			_ = syscall.Kill(-h.cmd.Process.Pid, syscall.SIGKILL)
		}
		h.cancelBrowser()
		h.browser = nil
		h.browserCancel = nil
		h.allocCancel = nil
		h.cmd = nil
		return err
	}
	return nil
}

func (h *headlessDriver) Goto(ctx context.Context, rawURL string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.run(ctx, chromedp.Navigate(rawURL), chromedp.WaitReady("body", chromedp.ByQuery))
}

func (h *headlessDriver) Snapshot(ctx context.Context) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var rows []control
	if err := h.run(ctx, chromedp.Evaluate(snapshotJS, &rows)); err != nil {
		return "", err
	}
	return formatControls(rows), nil
}

func (h *headlessDriver) Click(ctx context.Context, ref string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	var ok bool
	js := `(() => !!document.querySelector('[data-cast-ref="` + ref + `"]'))()`
	if err := h.run(ctx, chromedp.Evaluate(js, &ok)); err != nil {
		return err
	}
	if !ok {
		return errMissingRef
	}
	return h.run(ctx, chromedp.Click(`[data-cast-ref="`+ref+`"]`, chromedp.ByQuery))
}

func (h *headlessDriver) Type(ctx context.Context, ref, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	var ok bool
	js := `(() => { const el = document.querySelector('[data-cast-ref="` + ref + `"]'); if (!el) return false; el.focus(); if (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA') el.value = ''; return true; })()`
	if err := h.run(ctx, chromedp.Evaluate(js, &ok)); err != nil {
		return err
	}
	if !ok {
		return errMissingRef
	}
	return h.run(ctx, chromedp.SendKeys(`[data-cast-ref="`+ref+`"]`, text, chromedp.ByQuery))
}

func (h *headlessDriver) Key(ctx context.Context, key string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	k := kbNamed(key)
	if k == "" {
		return errMissingRef
	}
	return h.run(ctx, chromedp.KeyEvent(k))
}

func (h *headlessDriver) Scroll(ctx context.Context, dy int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	js := fmt.Sprintf("window.scrollBy(0, %d)", dy)
	return h.run(ctx, chromedp.Evaluate(js, nil))
}

// Frame returns a viewport JPEG via CDP Page.captureScreenshot for live view
// and human handback on Medium VMs without Xvfb.
func (h *headlessDriver) Frame(ctx context.Context) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.browser == nil {
		return nil, errors.New("browser")
	}
	var buf []byte
	err := h.run(ctx, chromedp.ActionFunc(func(c context.Context) error {
		var cerr error
		buf, cerr = page.CaptureScreenshot().
			WithFormat(page.CaptureScreenshotFormatJpeg).
			WithQuality(70).
			Do(c)
		return cerr
	}))
	if err != nil {
		return nil, err
	}
	return buf, nil
}

// Pointer dispatches CDP mouse events when the owner holds control on Medium VMs.
func (h *headlessDriver) Pointer(ctx context.Context, kind string, x, y int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.browser == nil {
		return nil
	}
	var evType input.MouseType
	var btn input.MouseButton
	clickCount := int64(0)
	switch kind {
	case "move":
		evType = input.MouseMoved
		btn = input.None
	case "down":
		evType = input.MousePressed
		btn = input.Left
		clickCount = 1
	case "up":
		evType = input.MouseReleased
		btn = input.Left
		clickCount = 1
	default:
		return nil
	}
	return h.run(ctx, chromedp.ActionFunc(func(c context.Context) error {
		p := input.DispatchMouseEvent(evType, float64(x), float64(y)).WithButton(btn)
		if clickCount > 0 {
			p = p.WithClickCount(clickCount)
		}
		return p.Do(c)
	}))
}

// Press dispatches CDP keyboard events when the owner holds control on Medium VMs.
func (h *headlessDriver) Press(ctx context.Context, key string, down bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.browser == nil {
		return nil
	}
	evType := input.KeyUp
	if down {
		evType = input.KeyDown
	}
	code, vk, text := headlessKeyInfo(key)
	return h.run(ctx, chromedp.ActionFunc(func(c context.Context) error {
		p := input.DispatchKeyEvent(evType).WithKey(key)
		if code != "" {
			p = p.WithCode(code)
		}
		if vk != 0 {
			p = p.WithWindowsVirtualKeyCode(vk).WithNativeVirtualKeyCode(vk)
		}
		if down && text != "" {
			p = p.WithText(text).WithUnmodifiedText(text)
		}
		return p.Do(c)
	}))
}

func headlessKeyInfo(key string) (code string, vk int64, text string) {
	switch key {
	case "Enter":
		return "Enter", 13, "\r"
	case "Tab":
		return "Tab", 9, ""
	case "Escape":
		return "Escape", 27, ""
	case "Backspace":
		return "Backspace", 8, ""
	case "Delete":
		return "Delete", 46, ""
	case "Home":
		return "Home", 36, ""
	case "End":
		return "End", 35, ""
	case "PageUp":
		return "PageUp", 33, ""
	case "PageDown":
		return "PageDown", 34, ""
	case "ArrowLeft":
		return "ArrowLeft", 37, ""
	case "ArrowUp":
		return "ArrowUp", 38, ""
	case "ArrowRight":
		return "ArrowRight", 39, ""
	case "ArrowDown":
		return "ArrowDown", 40, ""
	case "Shift":
		return "ShiftLeft", 16, ""
	}
	runes := []rune(key)
	if len(runes) == 1 {
		r := runes[0]
		if r >= 'a' && r <= 'z' {
			return "Key" + string(r-'a'+'A'), int64(r - 'a' + 'A'), key
		}
		if r >= 'A' && r <= 'Z' {
			return "Key" + string(r), int64(r), key
		}
		if r >= '0' && r <= '9' {
			return "Digit" + string(r), int64(r), key
		}
		if r == ' ' {
			return "Space", 32, key
		}
		return "", 0, key
	}
	return "", 0, ""
}

func (h *headlessDriver) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	if h.cmd != nil && h.cmd.Process != nil {
		_ = syscall.Kill(-h.cmd.Process.Pid, syscall.SIGKILL)
	}
	h.cancelBrowser()
	h.browserCancel = nil
	h.allocCancel = nil
	h.browser = nil
	h.cmd = nil
}

func (h *headlessDriver) cancelBrowser() {
	if h.browserCancel != nil {
		h.browserCancel()
	}
	if h.allocCancel != nil {
		h.allocCancel()
	}
}

func (h *headlessDriver) run(ctx context.Context, actions ...chromedp.Action) error {
	if h.browser == nil {
		return errNotInstalled
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !h.booted {
		h.booted = true
		errc := make(chan error, 1)
		go func() { errc <- chromedp.Run(h.browser, actions...) }()
		select {
		case <-ctx.Done():
			h.cancelBrowser()
			<-errc
			return ctx.Err()
		case err := <-errc:
			return err
		}
	}
	runCtx, cancel := context.WithTimeout(h.browser, 20*time.Second)
	defer cancel()
	return chromedp.Run(runCtx, actions...)
}
