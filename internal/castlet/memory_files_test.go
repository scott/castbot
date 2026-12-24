package castlet

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMemoryFilesCRUDAndSafety(t *testing.T) {
	dir := t.TempDir()
	agentDir := filepath.Join(dir, "agent")
	if err := os.MkdirAll(filepath.Join(agentDir, "memory"), 0o755); err != nil {
		t.Fatal(err)
	}
	sup, err := New(Config{
		AgentDir: agentDir,
		Token:    "test-agent-token",
	})
	if err != nil {
		t.Fatal(err)
	}
	authReq := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer test-agent-token")
		rec := httptest.NewRecorder()
		sup.ServeHTTP(rec, req)
		return rec
	}

	// Put a memory note.
	if rec := authReq(http.MethodPut, "/castlet/memory/files/notes.md", "# Notes\nRemember Friday freeze."); rec.Code != http.StatusNoContent {
		t.Fatalf("put status = %d body=%s", rec.Code, rec.Body.String())
	}
	// Put a nested topic note.
	if rec := authReq(http.MethodPut, "/castlet/memory/files/topics/deploy.md", "Run migrations first."); rec.Code != http.StatusNoContent {
		t.Fatalf("put nested status = %d body=%s", rec.Code, rec.Body.String())
	}

	// List memory files.
	rec := authReq(http.MethodGet, "/castlet/memory/files", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d", rec.Code)
	}
	var listed []struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listed) != 2 {
		t.Fatalf("got %d files, want 2: %+v", len(listed), listed)
	}

	// Read back note.
	rec = authReq(http.MethodGet, "/castlet/memory/files/notes.md", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Friday freeze") {
		t.Fatalf("get notes.md = %d %q", rec.Code, rec.Body.String())
	}

	// Traversal refused.
	if rec := authReq(http.MethodGet, "/castlet/memory/files/../agent.yaml", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("traversal get = %d, want 400", rec.Code)
	}
	if rec := authReq(http.MethodDelete, "/castlet/memory/files/../agent.yaml", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("traversal delete = %d, want 400", rec.Code)
	}

	// Delete nested note.
	if rec := authReq(http.MethodDelete, "/castlet/memory/files/topics/deploy.md", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d", rec.Code)
	}
	if rec := authReq(http.MethodGet, "/castlet/memory/files/topics/deploy.md", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("get after delete = %d, want 404", rec.Code)
	}
}
