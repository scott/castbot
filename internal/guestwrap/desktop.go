package guestwrap

import (
	"context"
	"encoding/json"
	"time"

	"github.com/scott/castbot/internal/desktop"
	"github.com/scott/castbot/internal/desktoptool"
	"github.com/scott/castbot/internal/egresscontract"
)

// callDesktop runs one computer tool against the loopback session.
// A password, a code, a captcha, or a passkey is handed back. The tool
// text does not include what was typed.
func callDesktop(base string, params json.RawMessage) (string, bool) {
	var call struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(params, &call); err != nil || !desktoptool.Known(call.Name) {
		return egresscontract.Rejected, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if call.Name == desktoptool.ToolOpen {
		if desktop.MemoryMiB() < desktop.MinMemoryMiB {
			return desktop.TooSmall, true
		}
		if err := desktop.Ensure(ctx); err != nil {
			return desktop.NotInstalled, true
		}
	} else if err := desktop.Ping(ctx); err != nil {
		return desktop.NotOpen, true
	}
	text, isErr, err := desktop.Call(ctx, call.Name, call.Arguments)
	if err != nil {
		return desktop.NotOpen, true
	}
	if call.Name == desktoptool.ToolHandback && !isErr && base != "" {
		_, _ = postJSON(base+"/desktop-handback", map[string]any{}, 5*time.Second)
	}
	return text, isErr
}
