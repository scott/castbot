package desktop

import (
	"bytes"
	"context"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestModeForMemoryTiers(t *testing.T) {
	if got := ModeForMemory(0); got != "" {
		t.Fatalf("0 MiB got %q, want empty", got)
	}
	if got := ModeForMemory(2048); got != "" {
		t.Fatalf("2048 MiB got %q, want empty", got)
	}
	if got := ModeForMemory(3072); got != ModeBrowser {
		t.Fatalf("3072 MiB got %q, want %q", got, ModeBrowser)
	}
	if got := ModeForMemory(4096); got != ModeBrowser {
		t.Fatalf("4096 MiB got %q, want %q", got, ModeBrowser)
	}
	if got := ModeForMemory(8192); got != ModeDesktop {
		t.Fatalf("8192 MiB got %q, want %q", got, ModeDesktop)
	}
	if got := ModeForMemory(16384); got != ModeDesktop {
		t.Fatalf("16384 MiB got %q, want %q", got, ModeDesktop)
	}
}

func TestSessionSelectsBrowserModeOnMediumAndDesktopOnLarge(t *testing.T) {
	old := launchDriver
	defer func() { launchDriver = old }()

	var gotModes []string
	launchDriver = func(_ context.Context, opt OpenOpt) (Driver, error) {
		gotModes = append(gotModes, opt.Mode)
		d := &fakeDriver{}
		d.opens++
		return d, nil
	}

	med := NewSession()
	med.SetMemory(func() int { return 4096 })
	med.SetProfile(t.TempDir())
	med.SetDownloads(t.TempDir())
	if text, isErr := med.Call(context.Background(), ToolOpen, nil); isErr || text != Opened {
		t.Fatalf("medium open = %q err=%v", text, isErr)
	}
	if med.Mode() != ModeBrowser {
		t.Fatalf("medium mode = %q, want %q", med.Mode(), ModeBrowser)
	}

	large := NewSession()
	large.SetMemory(func() int { return 16384 })
	large.SetProfile(t.TempDir())
	large.SetDownloads(t.TempDir())
	if text, isErr := large.Call(context.Background(), ToolOpen, nil); isErr || text != Opened {
		t.Fatalf("large open = %q err=%v", text, isErr)
	}
	if large.Mode() != ModeDesktop {
		t.Fatalf("large mode = %q, want %q", large.Mode(), ModeDesktop)
	}

	if med.OpeningNote() != OpeningBrowser {
		t.Fatalf("medium opening note = %q, want %q", med.OpeningNote(), OpeningBrowser)
	}
	if large.OpeningNote() != Opening {
		t.Fatalf("large opening note = %q, want %q", large.OpeningNote(), Opening)
	}
	if !slices.Equal(gotModes, []string{ModeBrowser, ModeDesktop}) {
		t.Fatalf("launched modes = %v", gotModes)
	}
}

func TestHeadlessAllocatorFlags(t *testing.T) {
	dir := t.TempDir()
	fakeChrome := filepath.Join(dir, "fake-chrome")
	if err := os.WriteFile(fakeChrome, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	var gotArgs []string
	opts := headlessAllocatorOptions(fakeChrome, filepath.Join(dir, "profile"), func(cmd *exec.Cmd) {
		gotArgs = append([]string(nil), cmd.Args...)
	})
	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	defer allocCancel()
	browserCtx, browserCancel := chromedp.NewContext(allocCtx)
	defer browserCancel()
	runCtx, runCancel := context.WithTimeout(browserCtx, 5*time.Second)
	defer runCancel()
	_ = chromedp.Run(runCtx)

	for _, want := range []string{"--headless=new", "--disable-dev-shm-usage", "--renderer-process-limit=2"} {
		if !slices.Contains(gotArgs, want) {
			t.Fatalf("headless args missing %q: %v", want, gotArgs)
		}
	}
}

func TestHeadlessDriverEndToEndWithChrome(t *testing.T) {
	if FindChrome() == "" {
		t.Skip("chromium not installed")
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><body style="margin:0;padding:0">
<form id="f" onsubmit="event.preventDefault(); document.getElementById('out').textContent='submitted:' + document.getElementById('q').value;">
<input id="q" type="text" placeholder="Search" style="position:fixed;left:40px;top:40px;width:240px;height:40px;">
<button id="go" type="submit" style="position:fixed;left:40px;top:100px;">Run check</button>
</form>
<div id="out"></div>
</body></html>`))
	}))
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	d, err := launchHeadless(ctx, OpenOpt{
		Profile:   t.TempDir(),
		Downloads: t.TempDir(),
		Mode:      ModeBrowser,
	})
	if err != nil {
		t.Fatalf("launchHeadless: %v", err)
	}
	defer d.Close()

	// Initial start page must be exact 1280x800 and non-white (not a blank about:blank screen),
	// while exposing no interactive DOM controls.
	startFrame, err := d.Frame(ctx)
	if err != nil || len(startFrame) < 1000 {
		t.Fatalf("start Frame len=%d err=%v", len(startFrame), err)
	}
	img, err := jpeg.Decode(bytes.NewReader(startFrame))
	if err != nil {
		t.Fatalf("decode start JPEG: %v", err)
	}
	if img.Bounds().Dx() != Width || img.Bounds().Dy() != Height {
		t.Fatalf("start frame size = %dx%d, want %dx%d", img.Bounds().Dx(), img.Bounds().Dy(), Width, Height)
	}
	r0, g0, b0, _ := img.At(10, 10).RGBA()
	if r0>>8 > 80 || g0>>8 > 80 || b0>>8 > 80 {
		t.Fatalf("start page background looks blank/white: rgb(%d,%d,%d)", r0>>8, g0>>8, b0>>8)
	}
	if startSnap, err := d.Snapshot(ctx); err != nil || strings.TrimSpace(startSnap) != "" {
		t.Fatalf("start page snapshot = %q err=%v, want empty", startSnap, err)
	}

	if err := d.Goto(ctx, ts.URL); err != nil {
		t.Fatalf("Goto: %v", err)
	}
	snap, err := d.Snapshot(ctx)
	if err != nil || !strings.Contains(snap, "Run check") || !strings.Contains(snap, "Search") {
		t.Fatalf("Snapshot = %q, err = %v", snap, err)
	}
	frame, err := d.Frame(ctx)
	if err != nil || len(frame) < 100 {
		t.Fatalf("Frame len=%d err=%v", len(frame), err)
	}
	// Click inside the fixed input box at (100, 60), type "hix", press Backspace, then Enter to submit.
	for _, ev := range []string{"move", "down", "up"} {
		if err := d.Pointer(ctx, ev, 100, 60); err != nil {
			t.Fatalf("Pointer(%s): %v", ev, err)
		}
	}
	for _, k := range []string{"h", "i", "x", "Backspace", "Enter"} {
		if err := d.Press(ctx, k, true); err != nil {
			t.Fatalf("Press(%s down): %v", k, err)
		}
		if err := d.Press(ctx, k, false); err != nil {
			t.Fatalf("Press(%s up): %v", k, err)
		}
	}
	var outText string
	hd := d.(*headlessDriver)
	if err := hd.run(ctx, chromedp.Text("#out", &outText, chromedp.ByQuery)); err != nil {
		t.Fatalf("read #out: %v", err)
	}
	if outText != "submitted:hi" {
		t.Fatalf("handback pointer+keyboard submit got %q, want %q", outText, "submitted:hi")
	}
}
