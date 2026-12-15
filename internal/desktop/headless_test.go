package desktop

import (
	"context"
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
		_, _ = w.Write([]byte(`<!doctype html><html><body><button id="go">Run check</button><input type="text" placeholder="Search"></body></html>`))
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
	if err := d.Pointer(ctx, "move", 20, 20); err != nil {
		t.Fatalf("Pointer: %v", err)
	}
	if err := d.Press(ctx, "a", true); err != nil {
		t.Fatalf("Press: %v", err)
	}
}
