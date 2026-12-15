// Package desktop is the on-demand computer inside one agent machine.
// Nothing starts at boot. The first desktop_open starts the display and
// the browser. The session stays on loopback. Frames and keystrokes are
// not written to the log.
package desktop

import (
	"errors"
	"net"
	"os"
	"strconv"
	"strings"
)

const (
	Width  = 1280
	Height = 800
	// MinBrowserMemoryMiB is the smallest machine that can run the lightweight
	// headless browser beside the runtime (Medium 4 GiB VM). A 2 GiB machine is refused.
	MinBrowserMemoryMiB = 3072
	// MinMemoryMiB is the smallest machine that can run the full X11 desktop
	// beside the runtime (Large 16 GiB VM).
	MinMemoryMiB = 8192

	// ModeBrowser runs headless Chromium without Xvfb or a window manager.
	ModeBrowser = "browser"
	// ModeDesktop runs Xvfb, window manager, and headed Chromium.
	ModeDesktop = "desktop"
	// DefaultAddr is the loopback session. Castlet reaches it on the guest.
	DefaultAddr = "127.0.0.1:8091"

	ToolOpen           = "desktop_open"
	ToolGoto           = "desktop_goto"
	ToolSnapshot       = "desktop_snapshot"
	ToolVisionSnapshot = "desktop_vision_snapshot"
	ToolClick          = "desktop_click"
	ToolType           = "desktop_type"
	ToolKey            = "desktop_key"
	ToolScroll         = "desktop_scroll"
	ToolHandback       = "desktop_handback"

	TooSmall       = "This machine is too small for a browser. A lightweight browser needs at least a medium machine, 2 vCPU and 4 GiB."
	Opening        = "Opening the computer."
	OpeningBrowser = "Opening the browser."
	NotOpen        = "The computer is not open."
	NotInstalled   = "The computer browser is not installed."
	PersonHas      = "The person has the computer."
	HandbackWait   = "The person has the computer. Wait until they give it back."
	NotOnPage      = "That control is not on the page. Take a new snapshot."
	BadURL         = "That address is not a web page."
	Opened         = "The computer is open."
	CouldNot       = "The computer could not do that."
	TextTooLong    = "That text is too long."
	TextEmpty      = "There is no text to type."
	KeyRefused     = "That key is not available."
)

var errNotInstalled = errors.New(NotInstalled)
var errMissingRef = errors.New(NotOnPage)

// Addr is the loopback address the session binds. A value that is not
// 127.0.0.1 is ignored so the computer cannot listen on another interface.
func Addr() string {
	raw := strings.TrimSpace(os.Getenv("CASTBOT_DESKTOP_ADDR"))
	if raw == "" {
		return DefaultAddr
	}
	host, port, err := net.SplitHostPort(raw)
	if err != nil || host != "127.0.0.1" {
		return DefaultAddr
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return DefaultAddr
	}
	return "127.0.0.1:" + strconv.Itoa(n)
}

// MemoryMiB reads MemTotal and the active cgroup memory limit, returning the
// smaller positive MiB value. A missing meminfo file reports 0 so a computer
// is refused.
func MemoryMiB() int {
	return memoryMiBFrom(
		"/proc/meminfo",
		"/sys/fs/cgroup/memory.max",
		"/sys/fs/cgroup/memory/memory.limit_in_bytes",
	)
}

func memoryMiBFrom(meminfoPath, cgroupV2Path, cgroupV1Path string) int {
	best := readMemTotalMiB(meminfoPath)
	if best <= 0 {
		return 0
	}
	for _, path := range []string{cgroupV2Path, cgroupV1Path} {
		if limitMiB := readCgroupMemoryMiB(path); limitMiB > 0 && limitMiB < best {
			best = limitMiB
		}
	}
	return best
}

func readMemTotalMiB(path string) int {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		kb, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || kb <= 0 {
			return 0
		}
		return int(kb / 1024)
	}
	return 0
}

func readCgroupMemoryMiB(path string) int {
	if path == "" {
		return 0
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "max" {
		return 0
	}
	bytes, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0
	}
	limitMiB := bytes / (1024 * 1024)
	const maxInt = uint64(^uint(0) >> 1)
	if limitMiB == 0 || limitMiB > maxInt {
		return 0
	}
	return int(limitMiB)
}
