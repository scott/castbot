package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

var loopClient = &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 30 * time.Second}

// CallVision posts desktop_vision_snapshot to the loopback session.
func CallVision(ctx context.Context) (VisionResult, error) {
	raw, err := json.Marshal(map[string]any{"name": ToolVisionSnapshot, "arguments": map[string]any{}})
	if err != nil {
		return VisionResult{Text: CouldNot, Error: true}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+Addr()+"/call", bytes.NewReader(raw))
	if err != nil {
		return VisionResult{Text: NotOpen, Error: true}, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := loopClient.Do(req)
	if err != nil {
		return VisionResult{Text: NotOpen, Error: true}, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, VisionResponseCap))
	if err != nil || res.StatusCode != http.StatusOK {
		return VisionResult{Text: NotOpen, Error: true}, errNotInstalled
	}
	var out VisionResult
	if json.Unmarshal(body, &out) != nil || out.Text == "" {
		return VisionResult{Text: NotOpen, Error: true}, errNotInstalled
	}
	return out, nil
}

// Call posts one tool to the loopback session.
// A transport error is returned to the caller. Tool failures stay in the text.
func Call(ctx context.Context, name string, args map[string]any) (string, bool, error) {
	if args == nil {
		args = map[string]any{}
	}
	raw, err := json.Marshal(map[string]any{"name": name, "arguments": args})
	if err != nil {
		return "", true, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+Addr()+"/call", bytes.NewReader(raw))
	if err != nil {
		return "", true, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := loopClient.Do(req)
	if err != nil {
		return "", true, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil || res.StatusCode != http.StatusOK {
		return "", true, errNotInstalled
	}
	var out struct {
		Text  string `json:"text"`
		Error bool   `json:"error"`
	}
	if json.Unmarshal(body, &out) != nil || out.Text == "" {
		return "", true, errNotInstalled
	}
	return out.Text, out.Error, nil
}
