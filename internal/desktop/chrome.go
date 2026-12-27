package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/chromedp/cdproto/browser"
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

// launchDriver starts a browser session. Tests replace it.
var launchDriver = launchForMode

func launchChrome(ctx context.Context, opt OpenOpt) (Driver, error) {
	d := &chromeDriver{}
	if err := d.Open(ctx, opt); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

type chromeDriver struct {
	mu            sync.Mutex
	allocCancel   context.CancelFunc
	browserCancel context.CancelFunc
	browser       context.Context
	booted        bool
	closed        bool
	display       string
	xauth         string
	opt           OpenOpt
	shell         *desk
	cmd           *exec.Cmd
	xvfb          *exec.Cmd
	wm            *exec.Cmd
	home          string
}

func (c *chromeDriver) Open(ctx context.Context, opt OpenOpt) error {
	bin := FindChrome()
	if bin == "" {
		return errNotInstalled
	}
	if _, err := exec.LookPath("Xvfb"); err != nil {
		return errNotInstalled
	}
	display, xauth, cmd, err := startXvfb()
	if err != nil {
		return errNotInstalled
	}
	c.display = display
	c.xauth = xauth
	c.xvfb = cmd
	c.opt = opt
	_ = os.Setenv("XAUTHORITY", xauth)
	root := filepath.Dir(opt.Downloads)
	session := false
	if wm, home := startDesktopWM(display, xauth, root, opt.LaunchToken); wm != nil {
		c.wm = wm
		c.home = home
		session = true
	} else if bin, err := exec.LookPath("openbox"); err == nil {
		w := exec.Command(bin)
		w.Env = append(os.Environ(), "DISPLAY="+display, "XAUTHORITY="+xauth)
		w.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := w.Start(); err == nil {
			c.wm = w
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	sh, err := startDesk(display, xauth, root, c.showBrowser, session)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.shell = sh
	c.mu.Unlock()
	return nil
}

// ShowBrowser opens the browser window from the desktop Browser icon.
func (c *chromeDriver) ShowBrowser() { c.showBrowser() }

// showBrowser opens the browser window from the Browser icon.
func (c *chromeDriver) showBrowser() {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	if err := c.ensureChrome(ctx); err != nil {
		return
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		sh := c.shell
		closed := c.closed
		c.mu.Unlock()
		if closed || sh == nil {
			return
		}
		if sh.raiseBrowser() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (c *chromeDriver) ensureChrome(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.display == "" {
		return errors.New("closed")
	}
	if c.browser != nil {
		return nil
	}
	return c.startChromeLocked(ctx)
}

func chromeAllocatorOptions(bin, display, xauth, profile string, modify func(*exec.Cmd)) []chromedp.ExecAllocatorOption {
	opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	opts = append(opts,
		chromedp.ExecPath(bin),
		chromedp.Flag("headless", false),
		chromedp.Flag("hide-scrollbars", false),
		chromedp.NoSandbox,
		chromedp.Flag("disable-gpu", true),
		chromedp.Flag("disable-dev-shm-usage", true),
		chromedp.Flag("window-position", "200,36"),
		chromedp.Flag("window-size", "1000,700"),
		chromedp.UserDataDir(profile),
		chromedp.Env("DISPLAY="+display, "XAUTHORITY="+xauth),
		chromedp.WSURLReadTimeout(45*time.Second),
	)
	if modify != nil {
		opts = append(opts, chromedp.ModifyCmdFunc(modify))
	}
	return opts
}

func (c *chromeDriver) startChromeLocked(ctx context.Context) error {
	bin := FindChrome()
	if bin == "" {
		return errNotInstalled
	}
	opts := chromeAllocatorOptions(bin, c.display, c.xauth, c.opt.Profile, func(cmd *exec.Cmd) {
		if cmd.SysProcAttr == nil {
			cmd.SysProcAttr = &syscall.SysProcAttr{}
		}
		// A death signal is delivered when the creating thread exits,
		// which can happen while this process is still running.
		cmd.SysProcAttr.Setpgid = true
		c.cmd = cmd
	})
	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	c.allocCancel = allocCancel
	quiet := func(string, ...interface{}) {}
	browserCtx, browserCancel := chromedp.NewContext(allocCtx, chromedp.WithLogf(quiet), chromedp.WithErrorf(quiet))
	c.browser = browserCtx
	c.browserCancel = browserCancel
	if err := c.run(ctx,
		chromedp.Navigate("about:blank"),
		browser.SetDownloadBehavior(browser.SetDownloadBehaviorBehaviorAllow).WithDownloadPath(c.opt.Downloads).WithEventsEnabled(true),
	); err != nil {
		if c.cmd != nil && c.cmd.Process != nil {
			_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
		}
		c.cancelBrowser()
		c.browser = nil
		c.browserCancel = nil
		c.allocCancel = nil
		c.cmd = nil
		return err
	}
	return nil
}

func (c *chromeDriver) Goto(ctx context.Context, rawURL string) error {
	if err := c.ensureChrome(ctx); err != nil {
		return err
	}
	return c.run(ctx, chromedp.Navigate(rawURL), chromedp.WaitReady("body", chromedp.ByQuery))
}

func (c *chromeDriver) Snapshot(ctx context.Context) (string, error) {
	if err := c.ensureChrome(ctx); err != nil {
		return "", err
	}
	var rows []control
	if err := c.run(ctx, chromedp.Evaluate(snapshotJS, &rows)); err != nil {
		return "", err
	}
	return formatControls(rows), nil
}

func (c *chromeDriver) Click(ctx context.Context, ref string) error {
	if err := c.ensureChrome(ctx); err != nil {
		return err
	}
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
	if err := c.ensureChrome(ctx); err != nil {
		return err
	}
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
	if err := c.ensureChrome(ctx); err != nil {
		return err
	}
	k := kbNamed(key)
	if k == "" {
		return errMissingRef
	}
	return c.run(ctx, chromedp.KeyEvent(k))
}

func (c *chromeDriver) Scroll(ctx context.Context, dy int) error {
	if err := c.ensureChrome(ctx); err != nil {
		return err
	}
	js := fmt.Sprintf("window.scrollBy(0, %d)", dy)
	return c.run(ctx, chromedp.Evaluate(js, nil))
}

func (c *chromeDriver) Frame(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	sh := c.shell
	c.mu.Unlock()
	if sh == nil {
		return nil, errors.New("desktop")
	}
	return sh.jpeg()
}

func (c *chromeDriver) Pointer(ctx context.Context, kind string, x, y int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	sh := c.shell
	c.mu.Unlock()
	if sh == nil {
		return nil
	}
	return sh.pointer(kind, x, y)
}

func (c *chromeDriver) Press(ctx context.Context, key string, down bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	sh := c.shell
	c.mu.Unlock()
	if sh == nil {
		return nil
	}
	return sh.press(key, down)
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
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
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
	if c.shell != nil {
		c.shell.Close()
		c.shell = nil
	}
	killGroup(c.wm)
	killGroup(c.xvfb)
	if c.home != "" {
		_ = os.RemoveAll(c.home)
		c.home = ""
	}
	if c.xauth != "" {
		_ = os.Remove(c.xauth)
		c.xauth = ""
	}
	c.cmd = nil
	c.wm = nil
	c.xvfb = nil
	c.browser = nil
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

func startXvfb() (string, string, *exec.Cmd, error) {
	bin, err := exec.LookPath("Xvfb")
	if err != nil {
		return "", "", nil, err
	}
	for n := 0; n < 20; n++ {
		d := 40 + (os.Getpid()+n)%200
		sock := fmt.Sprintf("/tmp/.X11-unix/X%d", d)
		if _, err := os.Stat(sock); err == nil {
			continue
		}
		xauth, err := createXAuth(d)
		if err != nil {
			return "", "", nil, err
		}
		cmd := exec.Command(bin, fmt.Sprintf(":%d", d), "-screen", "0", fmt.Sprintf("%dx%dx24", Width, Height), "-nolisten", "tcp", "-auth", xauth)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			_ = os.Remove(xauth)
			return "", "", nil, err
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
			return fmt.Sprintf(":%d", d), xauth, cmd, nil
		}
		killGroup(cmd)
		_ = os.Remove(xauth)
	}
	return "", "", nil, errors.New("xvfb")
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
    const ac = (el.getAttribute('autocomplete') || '').toLowerCase();
    const hints = [el.getAttribute('name'), el.getAttribute('id'), el.getAttribute('aria-label'), el.getAttribute('placeholder'), name].join(' ').toLowerCase();
    const sensitiveInput = (tag === 'input' || tag === 'textarea') && (
      el.type === 'password' ||
      el.type === 'hidden' ||
      ac.indexOf('one-time-code') >= 0 ||
      ac.indexOf('cc-') >= 0 ||
      /(?:^|[^a-z])(otp|totp|2fa|mfa|passcode|password|pin|cvv|cvc|ssn|secret|token|card|credit|security.?code|verification.?code)(?:$|[^a-z])/.test(hints)
    );
    if (!sensitiveInput && 'value' in el && el.value) value = String(el.value).replace(/\s+/g, ' ').trim().slice(0, 80);
    out.push({ref, role, name, value});
  }
  return out;
})()`
