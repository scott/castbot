package guestwrap

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/scott/castbot/internal/desktoptool"
)

func TestDesktopMCPVisionReturnsImageContentBlock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/desktop-call" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"Redacted vision snapshot (640x400 JPEG).","image_b64":"aW1hZ2UtZGF0YQ==","mime_type":"image/jpeg","error":false}`))
	}))
	defer srv.Close()

	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + desktoptool.ToolVisionSnapshot + `","arguments":{}}}` + "\n")
	var out bytes.Buffer
	if err := ServeMCP(desktoptool.ServerName, srv.URL, in, &out); err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type     string `json:"type"`
				Data     string `json:"data"`
				MimeType string `json:"mimeType"`
				Text     string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &resp); err != nil {
		t.Fatalf("unmarshal: %v raw=%s", err, out.String())
	}
	if resp.Result.IsError || len(resp.Result.Content) != 2 {
		t.Fatalf("unexpected result: %+v", resp.Result)
	}
	if resp.Result.Content[0].Type != "image" || resp.Result.Content[0].Data != "aW1hZ2UtZGF0YQ==" || resp.Result.Content[0].MimeType != "image/jpeg" {
		t.Fatalf("unexpected image block: %+v", resp.Result.Content[0])
	}
	if resp.Result.Content[1].Type != "text" || !strings.Contains(resp.Result.Content[1].Text, "Redacted vision snapshot") {
		t.Fatalf("unexpected text block: %+v", resp.Result.Content[1])
	}
}
