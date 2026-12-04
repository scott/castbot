package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// FindChrome returns the browser binary. CASTBOT_CHROME wins, then the
// image path, then a local Chrome used by the page test.
func FindChrome() string {
	if p := os.Getenv("CASTBOT_CHROME"); p != "" {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	for _, name := range []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

func launchChrome(ctx context.Context, opt OpenOpt) (Driver, error) {
	d := &chromeDriver{}
	if err := d.Open(ctx, opt); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

type chromeDriver struct {
	allocCancel   context.CancelFunc
	browserCancel context.CancelFunc
	browser       context.Context
	booted        bool
	display       string
	cmd           *exec.Cmd
	xvfb          *exec.Cmd
	wm            *exec.Cmd
}

func (c *chromeDriver) Open(ctx context.Context, opt OpenOpt) error {
	bin := FindChrome()
	if bin == "" {
		return errNotInstalled
	}
	if _, err := exec.LookPath("Xvfb"); err != nil {
		return errNotInstalled
	}
	display, cmd, err := startXvfb()
	if err != nil {
		return errNotInstalled
	}
	c.display = display
	c.xvfb = cmd
	if wm, err := exec.LookPath("openbox"); err == nil {
		w := exec.Command(wm)
		w.Env = append(os.Environ(), "DISPLAY="+display)
		w.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := w.Start(); err == nil {
			c.wm = w
		}
	}
	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts,
		chromedp.ExecPath(bin),
		chromedp.Flag("headless", false),
		chromedp.Flag("hide-scrollbars", false),
		chromedp.NoSandbox,
		chromedp.Flag("disable-gpu", true),
		chromedp.Flag("window-size", fmt.Sprintf("%d,%d", Width, Height)),
		chromedp.UserDataDir(opt.Profile),
		chromedp.Env("DISPLAY="+display),
		chromedp.WSURLReadTimeout(45*time.Second),
		chromedp.ModifyCmdFunc(func(cmd *exec.Cmd) {
			if cmd.SysProcAttr == nil {
				cmd.SysProcAttr = &syscall.SysProcAttr{}
			}
			// A death signal is delivered when the creating thread exits,
			// which can happen while this process is still running.
			cmd.SysProcAttr.Setpgid = true
			c.cmd = cmd
		}),
	)
	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	c.allocCancel = allocCancel
	quiet := func(string, ...interface{}) {}
	browserCtx, browserCancel := chromedp.NewContext(allocCtx, chromedp.WithLogf(quiet), chromedp.WithErrorf(quiet))
	c.browser = browserCtx
	c.browserCancel = browserCancel
	if err := c.run(ctx,
		chromedp.Navigate("about:blank"),
		browser.SetDownloadBehavior(browser.SetDownloadBehaviorBehaviorAllow).WithDownloadPath(opt.Downloads).WithEventsEnabled(true),
	); err != nil {
		return err
	}
	return nil
}

func (c *chromeDriver) Goto(ctx context.Context, rawURL string) error {
	return c.run(ctx, chromedp.Navigate(rawURL), chromedp.WaitReady("body", chromedp.ByQuery))
}

func (c *chromeDriver) Snapshot(ctx context.Context) (string, error) {
	var rows []control
	if err := c.run(ctx, chromedp.Evaluate(snapshotJS, &rows)); err != nil {
		return "", err
	}
	return formatControls(rows), nil
}

func (c *chromeDriver) Click(ctx context.Context, ref string) error {
	var ok bool
	js := `(() => !!document.querySelector('[data-cast-ref="` + ref + `"]'))()`
	if err := c.run(ctx, chromedp.Evaluate(js, &ok)); err != nil {
		return err
	}
	if !ok {
		return errMissingRef
	}
	sel := `[data-cast-ref="` + ref + `"]`
	return c.run(ctx, chromedp.Click(sel, chromedp.ByQuery))
}

func (c *chromeDriver) Type(ctx context.Context, ref, text string) error {
	var ok bool
	js := `(() => { const el = document.querySelector('[data-cast-ref="` + ref + `"]'); if (!el) return false; el.focus(); if (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA') el.value = ''; return true; })()`
	if err := c.run(ctx, chromedp.Evaluate(js, &ok)); err != nil {
		return err
	}
	if !ok {
		return errMissingRef
	}
	sel := `[data-cast-ref="` + ref + `"]`
	return c.run(ctx, chromedp.SendKeys(sel, text, chromedp.ByQuery))
}

func (c *chromeDriver) Key(ctx context.Context, key string) error {
	k := kbNamed(key)
	if k == "" {
		return errMissingRef
	}
	return c.run(ctx, chromedp.KeyEvent(k))
}

func (c *chromeDriver) Scroll(ctx context.Context, dy int) error {
	js := fmt.Sprintf("window.scrollBy(0, %d)", dy)
	return c.run(ctx, chromedp.Evaluate(js, nil))
}

func (c *chromeDriver) Frame(ctx context.Context) ([]byte, error) {
	var buf []byte
	err := c.run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		var err error
		buf, err = page.CaptureScreenshot().WithFormat(page.CaptureScreenshotFormatJpeg).WithQuality(60).Do(ctx)
		return err
	}))
	return buf, err
}

func (c *chromeDriver) Pointer(ctx context.Context, kind string, x, y int) error {
	var typ input.MouseType
	switch kind {
	case "move":
		typ = input.MouseMoved
	case "down":
		typ = input.MousePressed
	case "up":
		typ = input.MouseReleased
	default:
		return nil
	}
	return c.run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		p := input.DispatchMouseEvent(typ, float64(x), float64(y))
		if kind == "move" {
			p = p.WithButton(input.None)
		} else {
			p = p.WithButton(input.Left)
		}
		if kind == "down" {
			p = p.WithClickCount(1)
		}
		return p.Do(ctx)
	}))
}

func (c *chromeDriver) Press(ctx context.Context, key string, down bool) error {
	kind := input.KeyDown
	if !down {
		kind = input.KeyUp
	}
	return c.run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		return input.DispatchKeyEvent(kind).WithKey(key).Do(ctx)
	}))
}

func (c *chromeDriver) cancelBrowser() {
	if c.browserCancel != nil {
		c.browserCancel()
	}
	if c.allocCancel != nil {
		c.allocCancel()
	}
}

func (c *chromeDriver) Close() {
	if c.cmd != nil && c.cmd.Process != nil {
		_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
	}
	if c.browserCancel != nil {
		c.browserCancel()
		c.browserCancel = nil
	}
	if c.allocCancel != nil {
		c.allocCancel()
		c.allocCancel = nil
	}
	killGroup(c.wm)
	killGroup(c.xvfb)
	c.cmd = nil
	c.wm = nil
	c.xvfb = nil
}

func (c *chromeDriver) run(ctx context.Context, actions ...chromedp.Action) error {
	if c.browser == nil {
		return errNotInstalled
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The first run owns the browser tab. Cancelling that context closes
	// the tab, so later calls use a child context and this one does not.
	// The caller's deadline bounds startup. Returning before that run
	// finishes races with the process it is still creating.
	if !c.booted {
		c.booted = true
		errc := make(chan error, 1)
		go func() { errc <- chromedp.Run(c.browser, actions...) }()
		select {
		case <-ctx.Done():
			c.cancelBrowser()
			<-errc
			return ctx.Err()
		case err := <-errc:
			return err
		}
	}
	runCtx, cancel := context.WithTimeout(c.browser, 20*time.Second)
	defer cancel()
	return chromedp.Run(runCtx, actions...)
}

func startXvfb() (string, *exec.Cmd, error) {
	bin, err := exec.LookPath("Xvfb")
	if err != nil {
		return "", nil, err
	}
	for n := 0; n < 20; n++ {
		d := 40 + (os.Getpid()+n)%200
		sock := fmt.Sprintf("/tmp/.X11-unix/X%d", d)
		if _, err := os.Stat(sock); err == nil {
			continue
		}
		cmd := exec.Command(bin, fmt.Sprintf(":%d", d), "-screen", "0", fmt.Sprintf("%dx%dx24", Width, Height), "-nolisten", "tcp", "-ac")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			return "", nil, err
		}
		ready := false
		for i := 0; i < 50; i++ {
			if _, err := os.Stat(sock); err == nil {
				ready = true
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if ready {
			return fmt.Sprintf(":%d", d), cmd, nil
		}
		killGroup(cmd)
	}
	return "", nil, errors.New("xvfb")
}

func killGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_, _ = cmd.Process.Wait()
}

func kbNamed(key string) string {
	switch key {
	case "Enter":
		return kb.Enter
	case "Tab":
		return kb.Tab
	case "Escape":
		return kb.Escape
	case "Backspace":
		return kb.Backspace
	case "ArrowUp":
		return kb.ArrowUp
	case "ArrowDown":
		return kb.ArrowDown
	case "ArrowLeft":
		return kb.ArrowLeft
	case "ArrowRight":
		return kb.ArrowRight
	case "Home":
		return kb.Home
	case "End":
		return kb.End
	case "PageUp":
		return kb.PageUp
	case "PageDown":
		return kb.PageDown
	case "Delete":
		return kb.Delete
	default:
		return ""
	}
}

type control struct {
	Ref   string `json:"ref"`
	Role  string `json:"role"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

func formatControls(rows []control) string {
	var b []byte
	for i, row := range rows {
		if i > 0 {
			b = append(b, '\n')
		}
		name := strings.ReplaceAll(row.Name, `"`, `'`)
		line := "[" + row.Ref + "] " + row.Role + " \"" + name + "\""
		if row.Value != "" {
			line += " value=\"" + strings.ReplaceAll(row.Value, `"`, `'`) + "\""
		}
		b = append(b, line...)
	}
	return string(b)
}

const snapshotJS = `(() => {
  const sel = 'a,button,input,textarea,select,summary,[role="button"],[role="link"],[role="textbox"],[contenteditable="true"]';
  const nodes = Array.from(document.querySelectorAll(sel));
  const out = [];
  let n = 0;
  for (const el of nodes) {
    if (n >= 40) break;
    const r = el.getBoundingClientRect();
    if (r.width < 1 || r.height < 1) continue;
    const style = getComputedStyle(el);
    if (style.visibility === 'hidden' || style.display === 'none') continue;
    n++;
    const ref = 'e' + n;
    el.setAttribute('data-cast-ref', ref);
    const tag = el.tagName.toLowerCase();
    let role = el.getAttribute('role') || tag;
    if (tag === 'input' && el.type) role = el.type;
    let name = el.getAttribute('aria-label') || '';
    if (!name && el.labels && el.labels[0]) name = el.labels[0].innerText || '';
    if (!name) name = (el.innerText || el.getAttribute('placeholder') || el.getAttribute('name') || el.getAttribute('alt') || '');
    name = String(name).replace(/\s+/g, ' ').trim().slice(0, 80);
    let value = '';
    const secret = tag === 'input' && (el.type === 'password' || el.type === 'hidden');
    if (!secret && 'value' in el && el.value) value = String(el.value).replace(/\s+/g, ' ').trim().slice(0, 80);
    out.push({ref, role, name, value});
  }
  return out;
})()`
