package web

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scott/castbot/internal/host"
	"github.com/scott/castbot/internal/memorytool"
	"github.com/scott/castbot/internal/run"
)

type fakeMemoryHost struct {
	*host.Fake
	mu      sync.Mutex
	files   map[string][]byte
	perFile bool
}

func newFakeMemoryHost(perFile bool) *fakeMemoryHost {
	return &fakeMemoryHost{
		Fake:    host.NewFake(),
		files:   map[string][]byte{},
		perFile: perFile,
	}
}

func (f *fakeMemoryHost) ExportMemory(ctx context.Context, endpoint, token string) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, data := range f.files {
		_ = tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(data)),
			ModTime:  time.Unix(0, 0).UTC(),
			Typeflag: tar.TypeReg,
			Format:   tar.FormatUSTAR,
		})
		_, _ = tw.Write(data)
	}
	_ = tw.Close()
	return io.NopCloser(bytes.NewReader(buf.Bytes())), nil
}

func (f *fakeMemoryHost) ImportMemory(ctx context.Context, endpoint, token string, body io.Reader) error {
	tr := tar.NewReader(body)
	f.mu.Lock()
	defer f.mu.Unlock()
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		raw, err := io.ReadAll(tr)
		if err != nil {
			return err
		}
		f.files[hdr.Name] = raw
	}
}

func (f *fakeMemoryHost) ListMemoryFiles(ctx context.Context, endpoint, token string) ([]host.WorkspaceFile, error) {
	if !f.perFile {
		return nil, host.ErrNoMemoryFiles
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]host.WorkspaceFile, 0, len(f.files))
	for name, data := range f.files {
		out = append(out, host.WorkspaceFile{Name: name, Size: int64(len(data))})
	}
	return out, nil
}

func (f *fakeMemoryHost) ReadMemoryFile(ctx context.Context, endpoint, token, name string) (io.ReadCloser, error) {
	if !f.perFile {
		return nil, host.ErrNoMemoryFiles
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.files[name]
	if !ok {
		return nil, host.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (f *fakeMemoryHost) WriteMemoryFile(ctx context.Context, endpoint, token, name string, body io.Reader) error {
	if !f.perFile {
		return host.ErrNoMemoryFiles
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[name] = raw
	return nil
}

func (f *fakeMemoryHost) DeleteMemoryFile(ctx context.Context, endpoint, token, name string) error {
	if !f.perFile {
		return host.ErrNoMemoryFiles
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.files, name)
	return nil
}

func TestMemoryPanelNotesSearchKnowledgeAndAuthz(t *testing.T) {
	fh := newFakeMemoryHost(true)
	fh.files["notes.md"] = []byte("# Durable Notes\nRelease window is Tuesday.")
	fh.files["context/deadbeef.json"] = []byte(`{"messages":[]}`)
	fh.files["memory.db"] = []byte("sqlite-internal")

	h := newHarness(t)
	h.srv.SetHost(fh, "example.invalid/castbot-runtime:test", "https://castbot.example")
	ip := "203.0.113.181:4000"
	const password = "correct-horse-1"

	alice, secretA := h.account("mem-alice@example.com", "Alice Mem", password)
	bob, secretB := h.account("mem-bob@example.com", "Bob Mem", password)
	agentA := seedCaller(t, h, alice, "AtlasMem")
	agentB := seedCaller(t, h, bob, "BetaMem")

	// Mark Alice's VM running so memory/ files are inspected.
	ctx := context.Background()
	tokenA := readyMachine(t, h, fh.Fake, agentA, "vm-mem-a", "running")
	// Seed a cross-thread message for FTS5 search.
	dmA, err := h.st.DMThread(ctx, alice.ID, agentA.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateMessage(ctx, alice.ID, dmA.ID, "user", alice.ID, "Remember our Postgres failover playbook uses primary-standby."); err != nil {
		t.Fatal(err)
	}

	h.login("mem-alice@example.com", password, secretA, ip, false)
	csrf := h.csrf

	// 1. Notes tab lists notes.md and hides internal files behind read-only disclosure.
	code, body, _ := h.do(http.MethodGet, "/agents/"+agentA.ID+"?panel=memory&view=notes", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("GET memory notes: %d", code)
	}
	if !strings.Contains(body, "notes.md") || !strings.Contains(body, "Runtime state (2 read-only)") {
		t.Fatalf("unexpected memory notes view:\n%s", body)
	}

	// 2. Edit and save a new durable note.
	form := url.Values{"csrf": {csrf}, "path": {"topics/deploy.md"}, "body": {"Always run go test -race before merge."}}
	code, _, hdr := h.do(http.MethodPost, "/agents/"+agentA.ID+"/memory/files", form.Encode(), ip, map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "mnotice=saved") {
		t.Fatalf("POST save memory file: %d loc=%q", code, hdr.Get("Location"))
	}
	if string(fh.files["topics/deploy.md"]) != "Always run go test -race before merge." {
		t.Fatalf("saved file mismatch: %q", string(fh.files["topics/deploy.md"]))
	}

	// Internal runtime paths are refused on write/delete.
	badForm := url.Values{"csrf": {csrf}, "path": {"memory.db"}, "body": {"corrupt"}}
	code, _, hdr = h.do(http.MethodPost, "/agents/"+agentA.ID+"/memory/files", badForm.Encode(), ip, map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "merr=bad_path") {
		t.Fatalf("expected bad_path for memory.db, got %d loc=%q", code, hdr.Get("Location"))
	}

	// Delete the note we added.
	delForm := url.Values{"csrf": {csrf}, "path": {"topics/deploy.md"}}
	code, _, hdr = h.do(http.MethodPost, "/agents/"+agentA.ID+"/memory/files/delete", delForm.Encode(), ip, map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "mnotice=deleted") {
		t.Fatalf("POST delete memory file: %d loc=%q", code, hdr.Get("Location"))
	}
	if _, exists := fh.files["topics/deploy.md"]; exists {
		t.Fatal("expected topics/deploy.md to be deleted")
	}

	// 3. Cross-thread FTS5 search view finds Alice's message.
	code, body, _ = h.do(http.MethodGet, "/agents/"+agentA.ID+"?panel=memory&view=search&q=Postgres+failover", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, "failover playbook") {
		t.Fatalf("GET memory search: %d body=%s", code, body)
	}

	// 4. Shared workspace knowledge CRUD.
	kform := url.Values{
		"csrf":  {csrf},
		"title": {"Release Checklist"},
		"slug":  {"release-checklist"},
		"tags":  {"ops, release"},
		"body":  {"Tag release and verify minisign signature."},
	}
	code, _, hdr = h.do(http.MethodPost, "/agents/"+agentA.ID+"/memory/knowledge", kform.Encode(), ip, map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "mnotice=ksaved") {
		t.Fatalf("POST save knowledge: %d loc=%q", code, hdr.Get("Location"))
	}
	code, body, _ = h.do(http.MethodGet, "/agents/"+agentA.ID+"?panel=memory&view=shared", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, "Release Checklist") || !strings.Contains(body, "release-checklist") {
		t.Fatalf("GET shared knowledge: %d", code)
	}

	// 5. Agent MCP memory tools: search_memory, list_knowledge, read_knowledge.
	callMCP := func(name string, args map[string]any) (string, bool) {
		raw, _ := json.Marshal(map[string]any{"name": name, "arguments": args})
		code, respBody, _ := h.do(http.MethodPost, "/api/castlet/agents/"+agentA.ID+"/agents", string(raw), ip, map[string]string{
			"Authorization": "Bearer " + tokenA,
			"Content-Type":  "application/json",
		})
		if code != http.StatusOK {
			t.Fatalf("MCP %s status %d: %s", name, code, respBody)
		}
		var out struct {
			Text  string `json:"text"`
			Error bool   `json:"error"`
		}
		if err := json.Unmarshal([]byte(respBody), &out); err != nil {
			t.Fatalf("decode MCP %s: %v", name, err)
		}
		return out.Text, out.Error
	}
	txt, failed := callMCP(memorytool.ToolSearchMemory, map[string]any{"query": "Postgres failover"})
	if failed || !strings.Contains(txt, "failover playbook") {
		t.Fatalf("search_memory failed=%v text=%q", failed, txt)
	}
	txt, failed = callMCP(memorytool.ToolListKnowledge, map[string]any{})
	if failed || !strings.Contains(txt, "release-checklist") {
		t.Fatalf("list_knowledge failed=%v text=%q", failed, txt)
	}
	txt, failed = callMCP(memorytool.ToolReadKnowledge, map[string]any{"slug": "release-checklist"})
	if failed || !strings.Contains(txt, "minisign signature") {
		t.Fatalf("read_knowledge failed=%v text=%q", failed, txt)
	}

	// 6. Tar fallback works when guest predates per-file memory endpoints.
	fh.perFile = false
	code, body, _ = h.do(http.MethodGet, "/agents/"+agentA.ID+"?panel=memory&view=notes&edit=notes.md", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(body, "Release window is Tuesday.") {
		t.Fatalf("tar fallback read failed: %d", code)
	}
	code, _, hdr = h.do(http.MethodPost, "/agents/"+agentA.ID+"/memory/files", url.Values{"csrf": {csrf}, "path": {"notes.md"}, "body": {"Updated via tar fallback."}}.Encode(), ip, map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if code != http.StatusSeeOther || !strings.Contains(hdr.Get("Location"), "mnotice=saved") {
		t.Fatalf("tar fallback save failed: %d loc=%q", code, hdr.Get("Location"))
	}
	if string(fh.files["notes.md"]) != "Updated via tar fallback." {
		t.Fatalf("tar fallback content = %q", string(fh.files["notes.md"]))
	}

	// 7. Authorization: Bob (different user/workspace) cannot read/edit/delete Alice's agent memory or workspace knowledge.
	h.login("mem-bob@example.com", password, secretB, ip, false)
	csrfB := h.csrf

	code, _, _ = h.do(http.MethodGet, "/agents/"+agentA.ID+"?panel=memory&view=notes", "", ip, nil)
	if code != http.StatusNotFound {
		t.Fatalf("bob GET alice memory panel = %d, want 404", code)
	}
	code, _, _ = h.do(http.MethodPost, "/agents/"+agentA.ID+"/memory/files", url.Values{"csrf": {csrfB}, "path": {"notes.md"}, "body": {"hack"}}.Encode(), ip, map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if code != http.StatusNotFound {
		t.Fatalf("bob POST alice memory file = %d, want 404", code)
	}
	// Bob's own agent shared knowledge view must NOT contain Alice's workspace knowledge.
	code, bodyB, _ := h.do(http.MethodGet, "/agents/"+agentB.ID+"?panel=memory&view=shared", "", ip, nil)
	if code != http.StatusOK || strings.Contains(bodyB, "Release Checklist") {
		t.Fatalf("bob saw alice's workspace knowledge! code=%d", code)
	}
	// Bob cannot delete Alice's workspace knowledge note using his own agent route.
	notesA, err := h.st.ListWorkspaceKnowledge(ctx, alice.ID)
	if err != nil || len(notesA) != 1 {
		t.Fatalf("expected 1 alice note, got %d %v", len(notesA), err)
	}
	code, _, _ = h.do(http.MethodPost, "/agents/"+agentB.ID+"/memory/knowledge/delete", url.Values{"csrf": {csrfB}, "note_id": {notesA[0].ID}}.Encode(), ip, map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if code != http.StatusNotFound {
		t.Fatalf("bob delete alice knowledge = %d, want 404", code)
	}
	_ = run.Job{}
}
