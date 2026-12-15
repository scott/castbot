package guestwrap

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/scott/castbot/internal/desktop"
	"github.com/scott/castbot/internal/desktoptool"
	"github.com/scott/castbot/internal/egresscontract"
)

// callDesktop runs one computer tool. When castlet egress is available it
// proxies through castlet's authenticated /desktop-call route so agent tools
// do not need direct access to the desktop daemon.
// A password, a code, a captcha, or a passkey is handed back. The tool
// text does not include what was typed.
func callDesktop(base string, params json.RawMessage) map[string]any {
	var call struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(params, &call); err != nil || !desktoptool.Known(call.Name) {
		return toolResult(egresscontract.Rejected, true)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if base != "" {
		res, handled := callDesktopViaCastlet(ctx, base, call.Name, call.Arguments)
		if handled {
			if call.Name == desktoptool.ToolHandback && !res.Error {
				_, _ = postJSON(base+"/desktop-handback", map[string]any{}, 5*time.Second)
			}
			return desktopToolResult(res)
		}
	}

	if call.Name == desktoptool.ToolOpen {
		if desktop.MemoryMiB() < desktop.MinBrowserMemoryMiB {
			return toolResult(desktop.TooSmall, true)
		}
		if err := desktop.Ensure(ctx); err != nil {
			return toolResult(desktop.NotInstalled, true)
		}
	} else if err := desktop.Ping(ctx); err != nil {
		return toolResult(desktop.NotOpen, true)
	}
	if call.Name == desktoptool.ToolVisionSnapshot {
		res, err := desktop.CallVision(ctx)
		if err != nil {
			return toolResult(desktop.NotOpen, true)
		}
		return desktopToolResult(res)
	}
	text, isErr, err := desktop.Call(ctx, call.Name, call.Arguments)
	if err != nil {
		return toolResult(desktop.NotOpen, true)
	}
	if call.Name == desktoptool.ToolHandback && !isErr && base != "" {
		_, _ = postJSON(base+"/desktop-handback", map[string]any{}, 5*time.Second)
	}
	return toolResult(text, isErr)
}

func desktopToolResult(res desktop.VisionResult) map[string]any {
	if res.Error || res.ImageB64 == "" {
		return toolResult(res.Text, res.Error)
	}
	mime := res.MimeType
	if mime == "" {
		mime = "image/jpeg"
	}
	return map[string]any{
		"content": []any{
			map[string]any{"type": "image", "data": res.ImageB64, "mimeType": mime},
			map[string]any{"type": "text", "text": res.Text},
		},
		"isError": false,
	}
}

func callDesktopViaCastlet(ctx context.Context, base, name string, args map[string]any) (desktop.VisionResult, bool) {
	if args == nil {
		args = map[string]any{}
	}
	raw, err := json.Marshal(map[string]any{"name": name, "arguments": args})
	if err != nil {
		return desktop.VisionResult{Text: desktop.CouldNot, Error: true}, true
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/desktop-call", bytes.NewReader(raw))
	if err != nil {
		return desktop.VisionResult{Text: desktop.NotOpen, Error: true}, true
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 30 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		return desktop.VisionResult{}, false
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return desktop.VisionResult{}, false
	}
	limit := int64(64 << 10)
	if name == desktoptool.ToolVisionSnapshot {
		limit = desktop.VisionResponseCap
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit))
	if err != nil || res.StatusCode != http.StatusOK {
		return desktop.VisionResult{Text: desktop.NotOpen, Error: true}, true
	}
	var out desktop.VisionResult
	if json.Unmarshal(body, &out) != nil || out.Text == "" {
		return desktop.VisionResult{Text: desktop.NotOpen, Error: true}, true
	}
	return out, true
}
