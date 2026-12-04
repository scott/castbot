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
	// MinMemoryMiB is the smallest machine that can run the browser beside
	// the runtime. A 2 GiB machine is refused and the browser is not started.
	MinMemoryMiB = 3072
	// DefaultAddr is the loopback session. Castlet reaches it on the guest.
	DefaultAddr = "127.0.0.1:8091"

	ToolOpen     = "desktop_open"
	ToolGoto     = "desktop_goto"
	ToolSnapshot = "desktop_snapshot"
	ToolClick    = "desktop_click"
	ToolType     = "desktop_type"
	ToolKey      = "desktop_key"
	ToolScroll   = "desktop_scroll"
	ToolHandback = "desktop_handback"

	TooSmall     = "This machine is too small for a computer. A computer needs a medium machine, 2 vCPU and 4 GiB, or a larger one."
	Opening      = "Opening the computer."
	NotOpen      = "The computer is not open."
	NotInstalled = "The computer browser is not installed."
	PersonHas    = "The person has the computer."
	HandbackWait = "The person has the computer. Wait until they give it back."
	NotOnPage    = "That control is not on the page. Take a new snapshot."
	BadURL       = "That address is not a web page."
	Opened       = "The computer is open."
	CouldNot     = "The computer could not do that."
	TextTooLong  = "That text is too long."
	TextEmpty    = "There is no text to type."
	KeyRefused   = "That key is not available."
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

// MemoryMiB reads MemTotal. A missing file reports 0 so a computer is refused.
func MemoryMiB() int {
	raw, err := os.ReadFile("/proc/meminfo")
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
		kb, err := strconv.Atoi(fields[1])
		if err != nil {
			return 0
		}
		return kb / 1024
	}
	return 0
}
