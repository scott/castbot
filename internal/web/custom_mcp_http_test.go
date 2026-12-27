package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/scott/castbot/internal/store"
)

func TestCustomMCPHTTPDiscoveryLifecycleAndAuthz(t *testing.T) {
	const demoBearer = "demo-mcp-value"
	_, dial := customMCPTestServer(t, "mcp.docs.example", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+demoBearer {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		var rpc struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(raw, &rpc)
		w.Header().Set("Content-Type", "application/json")
		switch rpc.Method {
		case "initialize":
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{"tools":{}}}}`))
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"search_docs","title":"Search docs","description":"Find documentation"},{"name":"publish_doc","title":"Publish doc","description":"Publish a doc"}]}}`))
		default:
			http.Error(w, "bad", http.StatusBadRequest)
		}
	}))

	h := newHarness(t)
	h.srv.SetConnectDial(dial)
	ctx := context.Background()
	ip := "203.0.113.106:9"

	owner, ownerSecret := h.account("ada-cmcp-ui@example.com", "Ada", "correct-horse-1")
	_, otherSecret := h.account("bea-cmcp-ui@example.com", "Bea", "correct-horse-1")
	sec, err := h.st.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, _, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "DocsBot", Title: "Helper", Status: "ready",
		Model: "digitalocean/deepseek-3.2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.PutBundle(ctx, owner.ID, agent.ID, "1", "name: DocsBot\nbrain:\n  model: digitalocean/deepseek-3.2\n", "Help."); err != nil {
		t.Fatal(err)
	}

	h.login("ada-cmcp-ui@example.com", "correct-horse-1", ownerSecret, ip, false)

	// Reject non-HTTPS / private IP endpoint.
	code, badBody, _ := h.do(http.MethodPost, "/settings/connections/custom", h.form(url.Values{
		"title":        {"Bad Local"},
		"endpoint_url": {"https://127.0.0.1/mcp"},
		"auth_mode":    {"none"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusBadRequest || !strings.Contains(badBody, "public HTTPS URL") {
		t.Fatalf("bad endpoint got %d %s", code, badBody)
	}

	// Create valid custom remote MCP server with bearer secret.
	code, createBody, _ := h.do(http.MethodPost, "/settings/connections/custom", h.form(url.Values{
		"title":         {"Acme Docs"},
		"endpoint_url":  {"https://mcp.docs.example/mcp"},
		"auth_mode":     {"bearer"},
		"token":         {demoBearer},
		"default_level": {"ask"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK || !strings.Contains(createBody, "Acme Docs") || strings.Contains(createBody, demoBearer) || !strings.Contains(createBody, "demo-xxxxxxx") {
		t.Fatalf("create got %d leaked=%v body=%s", code, strings.Contains(createBody, demoBearer), createBody)
	}

	// Discover tools through the host SSRF-checked proxy.
	code, discBody, _ := h.do(http.MethodPost, "/settings/connections/custom/custom_acme_docs/discover", h.form(url.Values{}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK || !strings.Contains(discBody, "Discovered 2 tools.") || !strings.Contains(discBody, "search_docs") || !strings.Contains(discBody, "publish_doc") {
		t.Fatalf("discover got %d %s", code, discBody)
	}

	// Connect and set per-tool levels.
	code, saveBody, _ := h.do(http.MethodPost, "/settings/connections/custom/custom_acme_docs/save", h.form(url.Values{
		"title":             {"Acme Docs"},
		"endpoint_url":      {"https://mcp.docs.example/mcp"},
		"auth_mode":         {"bearer"},
		"default_level":     {"ask"},
		"level_search_docs": {"always-allow"},
		"level_publish_doc": {"ask"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK || !strings.Contains(saveBody, "Connected.") || strings.Contains(saveBody, demoBearer) {
		t.Fatalf("save got %d %s", code, saveBody)
	}

	// Verify agent bundle was projected with custom_acme_docs.
	latest, err := h.st.LatestBundle(ctx, owner.ID, agent.ID)
	if err != nil || !strings.Contains(latest.YAML, "custom_acme_docs") || strings.Contains(latest.YAML, demoBearer) {
		t.Fatalf("bundle not projected or leaked secret: %v", err)
	}

	// Verify notice query parameter uses an allowlist and never reflects arbitrary text.
	code, showBad, _ := h.do(http.MethodGet, "/settings/connections/custom/custom_acme_docs?notice=Spoofed+admin+message", "", ip, nil)
	if code != http.StatusOK || strings.Contains(showBad, "Spoofed admin message") {
		t.Fatalf("spoofed notice reflected: code=%d", code)
	}
	code, showGood, _ := h.do(http.MethodGet, "/settings/connections/custom/custom_acme_docs?notice=custom-discovered", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(showGood, "Discovered 2 tools.") {
		t.Fatalf("allowed notice missing: code=%d", code)
	}

	// Cross-user authorization: another user cannot view, discover, save, disconnect, or delete owner's server.
	ownerJar := h.jar
	ownerCSRF := h.csrf
	h.jar = map[string]*http.Cookie{}
	h.login("bea-cmcp-ui@example.com", "correct-horse-1", otherSecret, ip, false)
	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodGet, "/settings/connections/custom/custom_acme_docs"},
		{http.MethodPost, "/settings/connections/custom/custom_acme_docs/save"},
		{http.MethodPost, "/settings/connections/custom/custom_acme_docs/discover"},
		{http.MethodPost, "/settings/connections/custom/custom_acme_docs/disconnect"},
		{http.MethodPost, "/settings/connections/custom/custom_acme_docs/delete"},
	} {
		var body string
		if tc.method == http.MethodPost {
			body = h.form(url.Values{"title": {"Hijack"}, "endpoint_url": {"https://mcp.docs.example/mcp"}})
		}
		code, _, _ := h.do(tc.method, tc.path, body, ip, nil)
		if code != http.StatusNotFound {
			t.Fatalf("cross-user %s %s got %d, want 404", tc.method, tc.path, code)
		}
	}

	// Owner disconnects and deletes cleanly.
	h.jar = ownerJar
	h.csrf = ownerCSRF
	code, disc, _ := h.do(http.MethodPost, "/settings/connections/custom/custom_acme_docs/disconnect", h.form(url.Values{}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK || !strings.Contains(disc, "Disconnected.") {
		t.Fatalf("disconnect got %d %s", code, disc)
	}
	code, del, _ := h.do(http.MethodPost, "/settings/connections/custom/custom_acme_docs/delete", h.form(url.Values{}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK || !strings.Contains(del, "Custom MCP server deleted.") {
		t.Fatalf("delete got %d %s", code, del)
	}
}
