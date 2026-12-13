package desktop

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestMemoryMiBContainerLimits(t *testing.T) {
	writeFile := func(dir, name, content string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	const host32GiB = "MemTotal:       33554432 kB\nMemFree:        16777216 kB\n"
	const host16GiB = "MemTotal:       16777216 kB\nMemFree:         8388608 kB\n"

	t.Run("cgroup v2 numeric limit below host", func(t *testing.T) {
		dir := t.TempDir()
		meminfo := writeFile(dir, "meminfo", host32GiB)
		v2 := writeFile(dir, "memory.max", "2147483648\n") // 2048 MiB
		got := memoryMiBFrom(meminfo, v2, filepath.Join(dir, "missing-v1"))
		if got != 2048 {
			t.Fatalf("got %d MiB, want 2048", got)
		}
	})

	t.Run("cgroup v2 numeric limit above host uses host", func(t *testing.T) {
		dir := t.TempDir()
		meminfo := writeFile(dir, "meminfo", host16GiB)
		v2 := writeFile(dir, "memory.max", "34359738368\n") // 32768 MiB
		got := memoryMiBFrom(meminfo, v2, filepath.Join(dir, "missing-v1"))
		if got != 16384 {
			t.Fatalf("got %d MiB, want 16384", got)
		}
	})

	t.Run("cgroup v2 max uses host meminfo", func(t *testing.T) {
		dir := t.TempDir()
		meminfo := writeFile(dir, "meminfo", host16GiB)
		v2 := writeFile(dir, "memory.max", "max\n")
		got := memoryMiBFrom(meminfo, v2, filepath.Join(dir, "missing-v1"))
		if got != 16384 {
			t.Fatalf("got %d MiB, want 16384", got)
		}
	})

	t.Run("cgroup v1 numeric limit below host", func(t *testing.T) {
		dir := t.TempDir()
		meminfo := writeFile(dir, "meminfo", host32GiB)
		v1 := writeFile(dir, "memory.limit_in_bytes", "4294967296\n") // 4096 MiB
		got := memoryMiBFrom(meminfo, filepath.Join(dir, "missing-v2"), v1)
		if got != 4096 {
			t.Fatalf("got %d MiB, want 4096", got)
		}
	})

	t.Run("cgroup v1 unlimited sentinel ignored", func(t *testing.T) {
		dir := t.TempDir()
		meminfo := writeFile(dir, "meminfo", host16GiB)
		v1 := writeFile(dir, "memory.limit_in_bytes", "9223372036854771712\n")
		got := memoryMiBFrom(meminfo, filepath.Join(dir, "missing-v2"), v1)
		if got != 16384 {
			t.Fatalf("got %d MiB, want 16384", got)
		}
	})

	t.Run("fallback to meminfo when no cgroup files", func(t *testing.T) {
		dir := t.TempDir()
		meminfo := writeFile(dir, "meminfo", host16GiB)
		got := memoryMiBFrom(meminfo, filepath.Join(dir, "no-v2"), filepath.Join(dir, "no-v1"))
		if got != 16384 {
			t.Fatalf("got %d MiB, want 16384", got)
		}
	})

	t.Run("missing meminfo returns zero", func(t *testing.T) {
		dir := t.TempDir()
		v2 := writeFile(dir, "memory.max", "17179869184\n")
		got := memoryMiBFrom(filepath.Join(dir, "no-meminfo"), v2, filepath.Join(dir, "no-v1"))
		if got != 0 {
			t.Fatalf("got %d MiB, want 0", got)
		}
	})
}

func TestChromeAllocatorDisablesDevShmUsage(t *testing.T) {
	dir := t.TempDir()
	fakeChrome := filepath.Join(dir, "fake-chrome")
	if err := os.WriteFile(fakeChrome, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	var gotArgs []string
	opts := chromeAllocatorOptions(fakeChrome, ":99", filepath.Join(dir, "xauth"), filepath.Join(dir, "profile"), func(cmd *exec.Cmd) {
		gotArgs = append([]string(nil), cmd.Args...)
	})
	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	defer allocCancel()
	browserCtx, browserCancel := chromedp.NewContext(allocCtx)
	defer browserCancel()
	runCtx, runCancel := context.WithTimeout(browserCtx, 5*time.Second)
	defer runCancel()
	_ = chromedp.Run(runCtx)

	if !slices.Contains(gotArgs, "--disable-dev-shm-usage") {
		t.Fatalf("chrome args missing --disable-dev-shm-usage: %v", gotArgs)
	}
}
