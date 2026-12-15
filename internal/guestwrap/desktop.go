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

	var text string
	var isErr bool
	if base != "" {
		resText, resErr, handled := callDesktopViaCastlet(ctx, base, call.Name, call.Arguments)
		if handled {
			text, isErr = resText, resErr
			if call.Name == desktoptool.ToolHandback && !isErr {
				_, _ = postJSON(base+"/desktop-handback", map[string]any{}, 5*time.Second)
			}
			return text, isErr
		}
	}

	if call.Name == desktoptool.ToolOpen {
		if desktop.MemoryMiB() < desktop.MinBrowserMemoryMiB {
			return desktop.TooSmall, true
		}
		if err := desktop.Ensure(ctx); err != nil {
			return desktop.NotInstalled, true
		}
	} else if err := desktop.Ping(ctx); err != nil {
		return desktop.NotOpen, true
	}
	var err error
	text, isErr, err = desktop.Call(ctx, call.Name, call.Arguments)
	if err != nil {
		return desktop.NotOpen, true
	}
	if call.Name == desktoptool.ToolHandback && !isErr && base != "" {
		_, _ = postJSON(base+"/desktop-handback", map[string]any{}, 5*time.Second)
	}
	return text, isErr
}

func callDesktopViaCastlet(ctx context.Context, base, name string, args map[string]any) (string, bool, bool) {
	if args == nil {
		args = map[string]any{}
	}
	raw, err := json.Marshal(map[string]any{"name": name, "arguments": args})
	if err != nil {
		return desktop.CouldNot, true, true
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/desktop-call", bytes.NewReader(raw))
	if err != nil {
		return desktop.NotOpen, true, true
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 30 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		return "", true, false
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return "", true, false
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil || res.StatusCode != http.StatusOK {
		return desktop.NotOpen, true, true
	}
	var out struct {
		Text  string `json:"text"`
		Error bool   `json:"error"`
	}
	if json.Unmarshal(body, &out) != nil || out.Text == "" {
		return desktop.NotOpen, true, true
	}
	return out.Text, out.Error, true
}
