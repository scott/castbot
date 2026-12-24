package connect

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestGoogleDriveDocsSheetsAllowlistSSRFAndRedirect(t *testing.T) {
	// Allowlist checks for Drive, Docs, and Sheets.
	for _, good := range []string{
		"https://www.googleapis.com/drive/v3/files",
		"https://sheets.googleapis.com/v4/spreadsheets/abc/values/Sheet1!A1:B2",
		"https://docs.googleapis.com/v1/documents",
	} {
		if _, err := CheckURL(Google, good); err != nil {
			t.Fatalf("CheckURL rejected valid %s: %v", good, err)
		}
	}
	for _, bad := range []string{
		"http://sheets.googleapis.com/v4/spreadsheets/abc",
		"https://docs.googleapis.com:8443/v1/documents",
		"https://evil.example/v1/documents",
		"https://127.0.0.1/drive/v3/files",
		"https://169.254.169.254/latest/meta-data",
		"https://[::1]/v1/documents",
		"https://sheets.googleapis.com.evil.example/v4/spreadsheets",
	} {
		if _, err := CheckURL(Google, bad); err == nil {
			t.Fatalf("CheckURL accepted disallowed URL %s", bad)
		}
	}
	if !googleEndpoint(googleSheetsAPI, "443") || !googleEndpoint(googleDocsAPI, "443") || !googleEndpoint(googleDriveAPI, "443") {
		t.Fatal("googleEndpoint rejected valid host:443")
	}
	if googleEndpoint(googleSheetsAPI, "80") || googleEndpoint(googleDocsAPI, "8080") || googleEndpoint("127.0.0.1", "443") {
		t.Fatal("googleEndpoint accepted bad port or private IP")
	}

	// Redirect refusal on Google API calls.
	const tok = "ya29.office-redirect-secret"
	ServeGoogleAPIForTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example/steal", http.StatusFound)
	}))
	ctx := WithOAuthGrant(WithVault(context.Background(), tok, ""))
	if _, err := googleAPI(ctx, http.MethodGet, "https://sheets.googleapis.com/v4/spreadsheets/abc/values/A1", "", nil); !errors.Is(err, ErrRedirect) {
		t.Fatalf("expected ErrRedirect, got %v", err)
	}
}

func TestGoogleDriveDocsSheetsScopeMissingReconnect(t *testing.T) {
	const tok = "ya29.old-scope-secret-value"
	ServeGoogleAPIForTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":403,"message":"Request had insufficient authentication scopes. secret=` + tok + `","status":"PERMISSION_DENIED","errors":[{"reason":"insufficientPermissions"}]}}`))
	}))

	// OAuth token missing new scopes returns reconnect without leaking raw upstream errors or token.
	oauthCtx := WithOAuthGrant(WithVault(context.Background(), tok, ""))
	for _, call := range []RPC{
		rpcCall("google_drive_list", map[string]any{}),
		rpcCall("google_drive_read", map[string]any{"file_id": "doc123"}),
		rpcCall("google_sheets_read", map[string]any{"spreadsheet_id": "sheet123", "range": "Sheet1!A1:B2"}),
	} {
		out, err := HandleRPC(oauthCtx, Google, call, false, nil)
		if err != nil {
			t.Fatalf("HandleRPC error: %v", err)
		}
		text := string(out)
		if !strings.Contains(text, `"isError":true`) || !strings.Contains(text, `"text":"reconnect"`) {
			t.Fatalf("expected reconnect error, got %s", text)
		}
		if strings.Contains(text, tok) || strings.Contains(text, "PERMISSION_DENIED") {
			t.Fatalf("leaked token or raw upstream error: %s", text)
		}
	}

	// Legacy App Password grant also returns reconnect for Drive/Docs/Sheets without hitting upstream.
	appPassCtx := WithVault(context.Background(), "app-pass-1234", "ada@gmail.com")
	out, err := HandleRPC(appPassCtx, Google, rpcCall("google_drive_list", map[string]any{}), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"text":"reconnect"`) {
		t.Fatalf("app password expected reconnect, got %s", string(out))
	}
}

func TestGoogleDriveDocsSheetsToolsAndCaps(t *testing.T) {
	const tok = "ya29.office-full-token-999"
	var mu sync.Mutex
	var hits []string
	var docInserted string
	var appendedBody, updatedBody string

	ServeGoogleAPIForTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		mu.Lock()
		hits = append(hits, r.Host+" "+r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+tok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Host == googleDriveAPI && r.Method == http.MethodGet && r.URL.Path == "/drive/v3/files":
			_, _ = w.Write([]byte(`{"files":[{"id":"doc-1","name":"Q4 Plan","mimeType":"application/vnd.google-apps.document","modifiedTime":"2026-12-01T10:00:00Z"},{"id":"bin-1","name":"logo.png","mimeType":"image/png","size":"2048"}]}`))
		case r.Host == googleDriveAPI && r.Method == http.MethodGet && r.URL.Path == "/drive/v3/files/doc-1":
			_, _ = w.Write([]byte(`{"id":"doc-1","name":"Q4 Plan","mimeType":"application/vnd.google-apps.document","modifiedTime":"2026-12-01T10:00:00Z","webViewLink":"https://docs.google.com/document/d/doc-1/edit"}`))
		case r.Host == googleDriveAPI && r.Method == http.MethodGet && r.URL.Path == "/drive/v3/files/doc-1/export":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("Q4 roadmap summary with secret " + tok + " redacted"))
		case r.Host == googleDriveAPI && r.Method == http.MethodGet && r.URL.Path == "/drive/v3/files/bin-1":
			_, _ = w.Write([]byte(`{"id":"bin-1","name":"logo.png","mimeType":"image/png","size":"2048"}`))
		case r.Host == googleDocsAPI && r.Method == http.MethodPost && r.URL.Path == "/v1/documents":
			_, _ = w.Write([]byte(`{"documentId":"new-doc-42","title":"Meeting Notes"}`))
		case r.Host == googleDocsAPI && r.Method == http.MethodPost && r.URL.Path == "/v1/documents/new-doc-42:batchUpdate":
			mu.Lock()
			docInserted = string(raw)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"documentId":"new-doc-42"}`))
		case r.Host == googleSheetsAPI && r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v4/spreadsheets/sheet-1/values/"):
			rows := make([][]any, 210)
			for i := range rows {
				rows[i] = []any{"row", i}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"range": "Sheet1!A1:B210", "values": rows})
		case r.Host == googleSheetsAPI && r.Method == http.MethodPost && strings.Contains(r.URL.Path, ":append"):
			mu.Lock()
			appendedBody = string(raw)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"spreadsheetId":"sheet-1","updates":{"updatedRange":"Sheet1!A2:B2","updatedRows":1,"updatedCells":2}}`))
		case r.Host == googleSheetsAPI && r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v4/spreadsheets/sheet-1/values/"):
			mu.Lock()
			updatedBody = string(raw)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"spreadsheetId":"sheet-1","updatedRange":"Sheet1!A1:B1","updatedRows":1,"updatedCells":2}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	ctx := WithOAuthGrant(WithVault(context.Background(), tok, ""))

	// 1. List Drive files (read, no approval required).
	out, err := HandleRPC(ctx, Google, rpcCall("google_drive_list", map[string]any{"query": "Q4", "limit": "10"}), false, nil)
	if err != nil || !strings.Contains(string(out), "Q4 Plan") || strings.Contains(string(out), tok) {
		t.Fatalf("drive list: %v %s", err, string(out))
	}

	// 2. Read Google Doc exports text and redacts token.
	out, err = HandleRPC(ctx, Google, rpcCall("google_drive_read", map[string]any{"file_id": "doc-1"}), false, nil)
	if err != nil || !strings.Contains(string(out), "Q4 roadmap summary") || strings.Contains(string(out), tok) {
		t.Fatalf("drive read doc: %v %s", err, string(out))
	}

	// 3. Binary file returns metadata only.
	out, err = HandleRPC(ctx, Google, rpcCall("google_drive_read", map[string]any{"file_id": "bin-1"}), false, nil)
	if err != nil || !strings.Contains(string(out), "metadata only") {
		t.Fatalf("drive read binary: %v %s", err, string(out))
	}

	// 4. Sheets read caps rows at 200 and flags truncated: true.
	out, err = HandleRPC(ctx, Google, rpcCall("google_sheets_read", map[string]any{"spreadsheet_id": "sheet-1", "range": "Sheet1!A1:B210"}), false, nil)
	if err != nil || !strings.Contains(string(out), `\"row_count\":200`) || !strings.Contains(string(out), `\"truncated\":true`) {
		t.Fatalf("sheets read cap: %v %s", err, string(out))
	}

	// 5. Write tools require approval (refused when approved=false).
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"google_drive_create_doc", map[string]any{"title": "Meeting Notes", "content": "Action items"}},
		{"google_sheets_append", map[string]any{"spreadsheet_id": "sheet-1", "range": "Sheet1!A:B", "rows": [][]any{{"Alice", 42}}}},
		{"google_sheets_update", map[string]any{"spreadsheet_id": "sheet-1", "range": "Sheet1!A1:B1", "rows": [][]any{{"Header", "Value"}}}},
	} {
		out, err = HandleRPC(ctx, Google, rpcCall(tc.tool, tc.args), false, nil)
		if !errors.Is(err, ErrDenied) {
			t.Fatalf("%s without approval: err=%v out=%s", tc.tool, err, string(out))
		}
		// Hash binding changes when arguments change.
		raw1, _ := json.Marshal(tc.args)
		hash1, err := MCPHash(tc.tool, raw1)
		if err != nil || len(hash1) != 64 {
			t.Fatalf("MCPHash %s: %q %v", tc.tool, hash1, err)
		}
		mutated := map[string]any{}
		for k, v := range tc.args {
			mutated[k] = v
		}
		mutated["range"] = "Sheet2!Z99"
		mutated["title"] = "Tampered Title"
		raw2, _ := json.Marshal(mutated)
		hash2, err := MCPHash(tc.tool, raw2)
		if err != nil || SameHash(hash1, hash2) {
			t.Fatalf("approval hash did not bind arguments for %s", tc.tool)
		}
	}

	// 6. Approved write tools succeed.
	out, err = HandleRPC(ctx, Google, rpcCall("google_drive_create_doc", map[string]any{"title": "Meeting Notes", "content": "Action items"}), true, nil)
	if err != nil || !strings.Contains(string(out), "new-doc-42") || !strings.Contains(docInserted, "Action items") {
		t.Fatalf("create doc: %v %s inserted=%s", err, string(out), docInserted)
	}
	out, err = HandleRPC(ctx, Google, rpcCall("google_sheets_append", map[string]any{"spreadsheet_id": "sheet-1", "range": "Sheet1!A:B", "rows": [][]any{{"Alice", 42}}}), true, nil)
	if err != nil || !strings.Contains(string(out), `\"appended\":true`) || !strings.Contains(appendedBody, "Alice") {
		t.Fatalf("sheets append: %v %s body=%s", err, string(out), appendedBody)
	}
	out, err = HandleRPC(ctx, Google, rpcCall("google_sheets_update", map[string]any{"spreadsheet_id": "sheet-1", "range": "Sheet1!A1:B1", "rows": [][]any{{"Header", "Value"}}}), true, nil)
	if err != nil || !strings.Contains(string(out), `\"updated\":true`) || !strings.Contains(updatedBody, "Header") {
		t.Fatalf("sheets update: %v %s body=%s", err, string(out), updatedBody)
	}

	// Verify no delete or permission mutation tools exist.
	for _, tool := range Tools(Google) {
		lower := strings.ToLower(tool.Name)
		if strings.Contains(lower, "delete") || strings.Contains(lower, "share") || strings.Contains(lower, "permission") {
			t.Fatalf("disallowed destructive or sharing tool exposed: %s", tool.Name)
		}
	}

	// Verify JoinOAuth works smoothly with timestamps.
	packed, ok := JoinOAuth(tok, "1//refresh-demo", time.Now().Add(time.Hour), "")
	if !ok || !OAuthVault(packed) {
		t.Fatal("JoinOAuth failed")
	}
}
