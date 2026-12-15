package web

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scott/castbot/internal/bundle"
	"github.com/scott/castbot/internal/docstool"
	"github.com/scott/castbot/internal/run"
)

func TestDocsRoutesAuthAndRendering(t *testing.T) {
	h := newHarness(t)
	ip := "203.0.113.180:4000"
	const password = "correct-horse-1"

	// 1. Unauthenticated requests must be redirected (or 401 for HX).
	for _, p := range []string{"/docs", "/docs/install", "/docs/search?q=docker"} {
		code, _, hdr := h.do(http.MethodGet, p, "", ip, nil)
		if code != http.StatusSeeOther || hdr.Get("Location") != "/login" {
			t.Fatalf("unauthenticated GET %s: got %d loc=%q", p, code, hdr.Get("Location"))
		}
		code, _, hdr = h.do(http.MethodGet, p, "", ip, map[string]string{"HX-Request": "true"})
		if code != http.StatusUnauthorized || hdr.Get("HX-Redirect") != "/login" {
			t.Fatalf("unauthenticated HX GET %s: got %d hx=%q", p, code, hdr.Get("HX-Redirect"))
		}
	}

	// 2. Two users: verify isolation and full rendering.
	userA, secretA := h.account("docs-a@example.com", "Alice Docs", password)
	userB, secretB := h.account("docs-b@example.com", "Bob Docs", password)
	_ = seedCaller(t, h, userA, "AlphaPrivate")
	_ = seedCaller(t, h, userB, "BetaPrivate")

	h.login("docs-a@example.com", password, secretA, ip, false)

	// Landing page shows Overview and sidebar link.
	code, body, _ := h.do(http.MethodGet, "/docs", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /docs: %d", code)
	}
	for _, want := range []string{"Documentation", "Core concepts", `href="/docs/install"`, `class="sb-docs on"`, "AlphaPrivate"} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /docs missing %q", want)
		}
	}
	if strings.Contains(body, "BetaPrivate") || strings.Contains(body, "Bob Docs") {
		t.Fatal("GET /docs leaked another user's sidebar data")
	}

	// Specific nested doc page renders resolved internal links and heading anchors.
	code, body, _ = h.do(http.MethodGet, "/docs/connections/slack", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /docs/connections/slack: %d", code)
	}
	if !strings.Contains(body, "Inbound Events API routing") || !strings.Contains(body, `id="inbound-events-api-routing"`) {
		t.Fatalf("slack doc missing expected heading/anchor")
	}

	// Live htmx search returns ranked fragment without full HTML shell.
	code, frag, _ := h.do(http.MethodGet, "/docs/search?q=custom+remote+mcp", "", ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK {
		t.Fatalf("HX GET /docs/search: %d", code)
	}
	if strings.Contains(frag, "<!doctype") || !strings.Contains(frag, `id="docs-results"`) || !strings.Contains(frag, `/docs/connections`) {
		t.Fatalf("unexpected HX search fragment: %s", frag)
	}

	// Global sidebar /search includes matching Documentation hits while isolating user agents.
	code, sbody, _ := h.do(http.MethodGet, "/search?q=ollama", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /search?q=ollama: %d", code)
	}
	if !strings.Contains(sbody, "Documentation") || !strings.Contains(sbody, `/docs/install`) {
		t.Fatalf("global search missing documentation hits: %s", sbody)
	}
	if strings.Contains(sbody, "BetaPrivate") {
		t.Fatal("global search leaked user B agent")
	}

	// Missing doc and path traversal return 404 (or non-200 mux clean redirect).
	for _, bad := range []string{"/docs/no-such-page", "/docs/..%2f..%2fetc%2fpasswd"} {
		code, _, _ = h.do(http.MethodGet, bad, "", ip, nil)
		if code != http.StatusNotFound {
			t.Errorf("GET %s: got %d want 404", bad, code)
		}
	}
	code, _, _ = h.do(http.MethodGet, "/docs/../../etc/passwd", "", ip, nil)
	if code == http.StatusOK {
		t.Fatalf("GET /docs/../../etc/passwd unexpectedly returned 200")
	}

	// User B sees their own sidebar and never User A's agents.
	h.jar = map[string]*http.Cookie{}
	h.csrf = ""
	h.login("docs-b@example.com", password, secretB, ip, false)
	code, bodyB, _ := h.do(http.MethodGet, "/docs/providers", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(bodyB, "Spend budget caps") || !strings.Contains(bodyB, "BetaPrivate") {
		t.Fatalf("User B GET /docs/providers failed: %d", code)
	}
	if strings.Contains(bodyB, "AlphaPrivate") || strings.Contains(bodyB, "Alice Docs") {
		t.Fatal("User B /docs leaked User A data")
	}
}

func TestDocsAgentToolsBundleAndFence(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	ip := "203.0.113.181:9"
	const password = "correct-horse-1"

	owner, _ := h.account("docstool-owner@example.com", "Owner One", password)
	member := acceptMember(t, h, owner, "docstool-member@example.com", "Member Two", password)
	caller := seedCaller(t, h, owner, "HelperBot")
	if err := h.st.ShareAgent(ctx, owner.ID, caller.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.PutSecret(ctx, owner.ID, "PRIVATE_DEMO_KEY", "demo-secret-value"); err != nil {
		t.Fatal(err)
	}
	token := guestToken(t, h, caller)

	// 1. Served bundle includes skills/docs/SKILL.md, instructions heading, and permissions.
	code, packed, _ := h.do(http.MethodGet, "/api/castlet/agents/"+caller.ID+"/bundle", "", ip, map[string]string{"Authorization": "Bearer " + token})
	if code != http.StatusOK {
		t.Fatalf("bundle %d", code)
	}
	dir := t.TempDir()
	if err := bundle.Install(dir, []byte(packed)); err != nil {
		t.Fatal(err)
	}
	skillRaw, err := os.ReadFile(filepath.Join(dir, docstool.SkillFile))
	if err != nil || !strings.Contains(string(skillRaw), docstool.ToolSearch) || !strings.Contains(string(skillRaw), docstool.Fence) {
		t.Fatalf("docs skill missing in bundle: %v", err)
	}
	notesRaw, err := os.ReadFile(filepath.Join(dir, "instructions.md"))
	if err != nil || !strings.Contains(string(notesRaw), docstool.Heading) {
		t.Fatalf("docs guide missing in instructions.md: %v", err)
	}
	tr := tar.NewReader(bytes.NewReader([]byte(packed)))
	sawYAML := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Name == "agent.yaml" {
			rawYAML, _ := io.ReadAll(tr)
			text := string(rawYAML)
			for _, spec := range docstool.Specs() {
				if !strings.Contains(text, spec.Name+": always-allow") {
					t.Fatalf("agent.yaml missing %s: always-allow:\n%s", spec.Name, text)
				}
			}
			sawYAML = true
		}
	}
	if !sawYAML {
		t.Fatal("agent.yaml not found in bundle")
	}

	// 2. MCP /agents endpoint serves list_docs, search_docs, and section-scoped read_doc
	// even on a shared bot (static docs carry zero user data).
	code, body := machinePost(t, h, ip, token, caller.ID, "/agents", routinePayload(docstool.ToolList, map[string]any{"category": "Setup"}))
	if code != http.StatusOK || strings.Contains(body, `"error":true`) || !strings.Contains(body, "install |") {
		t.Fatalf("list_docs failed: %d %s", code, body)
	}
	code, body = machinePost(t, h, ip, token, caller.ID, "/agents", routinePayload(docstool.ToolSearch, map[string]any{"query": "spend budget caps"}))
	if code != http.StatusOK || strings.Contains(body, `"error":true`) || !strings.Contains(body, "providers") {
		t.Fatalf("search_docs failed: %d %s", code, body)
	}
	code, body = machinePost(t, h, ip, token, caller.ID, "/agents", routinePayload(docstool.ToolRead, map[string]any{"slug": "connections", "section": "Custom remote MCP servers"}))
	if code != http.StatusOK || strings.Contains(body, `"error":true`) || !strings.Contains(body, "Test and discover tools") {
		t.Fatalf("read_doc section failed: %d %s", code, body)
	}
	if strings.Contains(body, "PRIVATE_DEMO_KEY") || strings.Contains(body, "demo-secret-value") {
		t.Fatal("docstool response leaked private vault data")
	}

	// Unknown slug returns helpful error.
	code, body = machinePost(t, h, ip, token, caller.ID, "/agents", routinePayload(docstool.ToolRead, map[string]any{"slug": "does-not-exist"}))
	if code != http.StatusOK || !strings.Contains(body, `"error":true`) {
		t.Fatalf("missing doc should return error: %d %s", code, body)
	}

	// 3. Fallback castbot-docs fence resolves via settleReplyFences.
	dm, err := h.st.DMThread(ctx, owner.ID, caller.ID)
	if err != nil {
		t.Fatal(err)
	}
	runRow, err := h.st.CreateRun(ctx, owner.ID, dm.ID, caller.ID)
	if err != nil {
		t.Fatal(err)
	}
	fenceReply := "Let me check the docs.\n\n```castbot-docs\n{\"tool\":\"read_doc\",\"slug\":\"computer\",\"section\":\"Redacted vision snapshots\"}\n```\n"
	if _, _, err := h.st.FinishRun(ctx, owner.ID, runRow.ID, fenceReply, 0); err != nil {
		t.Fatal(err)
	}
	h.srv.settleReplyFences(run.Job{UserID: owner.ID, ThreadID: dm.ID, AgentID: caller.ID, RunID: runRow.ID})
	settled, err := h.st.LatestAgentReply(ctx, owner.ID, runRow.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(settled.Body, "castbot-docs") || !strings.Contains(settled.Body, "desktop_vision_snapshot") {
		t.Fatalf("castbot-docs fence did not settle: %s", settled.Body)
	}
}
