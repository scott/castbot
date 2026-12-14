package web

import (
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/scott/castbot/internal/store"
)

func TestOllamaEndToEndCreateProxyAndSecrets(t *testing.T) {
	quietModelEnvs(t)

	var modelHits atomic.Int32
	var chatHits atomic.Int32
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" {
			http.Error(w, "ollama must stay keyless", http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			modelHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"qwen3"},{"id":"llama3.1"},{"id":"bge-m3"}]}`))
		case "/v1/chat/completions":
			chatHits.Add(1)
			raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			var req struct {
				Model  string `json:"model"`
				Stream bool   `json:"stream"`
			}
			if err := json.Unmarshal(raw, &req); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			if req.Model != "qwen3" || strings.Contains(string(raw), "ollama/") {
				http.Error(w, "model prefix was not stripped", http.StatusBadRequest)
				return
			}
			if req.Stream {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"))
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"chatcmpl-local","choices":[{"message":{"role":"assistant","content":"hello from local ollama"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ollamaSrv.Close)

	// Set OLLAMA_BASE_URL without /v1 to verify automatic /v1 normalization.
	t.Setenv("OLLAMA_BASE_URL", ollamaSrv.URL)

	h := newHarness(t)
	ctx := context.Background()
	ip := "203.0.113.94:9"
	owner, secret := h.account("ollama-owner@example.com", "Ada", "correct-horse-1")
	other, _ := h.account("ollama-other@example.com", "Bea", "correct-horse-1")
	h.login("ollama-owner@example.com", "correct-horse-1", secret, ip, false)

	sec, err := h.st.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	otherSec, err := h.st.SystemSection(ctx, other.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Live models endpoint discovers local models without a vault key.
	code, modelsBody, _ := h.do(http.MethodGet, "/models/ollama", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(modelsBody, `"ollama/qwen3"`) || !strings.Contains(modelsBody, `"ollama/llama3.1"`) || strings.Contains(modelsBody, "bge-m3") {
		t.Fatalf("models endpoint: %d %s", code, modelsBody)
	}
	if modelHits.Load() != 1 {
		t.Fatalf("expected 1 /v1/models hit, got %d", modelHits.Load())
	}

	// 2. Creating an agent with ollama/qwen3 succeeds with zero vault keys.
	fields := map[string][]string{
		"form":         {"agent"},
		"confirm":      {"advanced"},
		"name":         {"LocalBot"},
		"title":        {"Local Helper"},
		"section":      {sec.ID},
		"model":        {"ollama/qwen3"},
		"instructions": {"Answer locally."},
	}
	code, body, _ := h.send(http.MethodPost, "/new-agent", ip, fields, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("create ollama agent: %d %s", code, body)
	}
	agents, err := h.st.ListAgents(ctx, owner.ID)
	if err != nil || len(agents) != 1 || agents[0].Model != "ollama/qwen3" {
		t.Fatalf("agents = %+v, err = %v", agents, err)
	}
	agent := agents[0]

	// Verify effectiveModelSecret and userModelKey allow runs without vault keys.
	if envName, val, missing := h.srv.effectiveModelSecret(ctx, owner.ID, agent.Model); envName != "" || val != "" || missing != "" {
		t.Fatalf("effectiveModelSecret = (%q, %q, %q), want empty", envName, val, missing)
	}
	if label, ok := h.srv.userModelKey(ctx, owner.ID, agent.Model); !ok || label != localOllamaShort {
		t.Fatalf("userModelKey = (%q, %v), want (%q, true)", label, ok, localOllamaShort)
	}

	otherAgent, _, err := h.st.CreateAgent(ctx, other.ID, store.AgentInput{
		SectionID: otherSec.ID, Name: "OtherBot", Title: "Other", Status: "ready",
		Model: "ollama/qwen3",
	})
	if err != nil {
		t.Fatal(err)
	}

	token := proxyGuestToken(t, h, owner.ID, agent.ID)
	otherToken := proxyGuestToken(t, h, other.ID, otherAgent.ID)

	// 3. Proxy /api/castlet/agents/{id}/model/ollama/chat/completions (JSON + SSE)
	//    and /model/v1/chat/completions cleanly without a vault key.
	jsonReq := `{"model":"ollama/qwen3","messages":[{"role":"user","content":"hi"}]}`
	code, respBody, hdr := h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/ollama/chat/completions", jsonReq, ip, map[string]string{
		"Authorization": "Bearer " + token,
		"Content-Type":  "application/json",
	})
	if code != http.StatusOK || !strings.Contains(respBody, "hello from local ollama") {
		t.Fatalf("json proxy: %d %s", code, respBody)
	}
	if ct := hdr.Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("json content-type = %q", ct)
	}

	streamReq := `{"model":"qwen3","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	code, respBody, hdr = h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/ollama/chat/completions", streamReq, ip, map[string]string{
		"Authorization": "Bearer " + token,
		"Content-Type":  "application/json",
	})
	if code != http.StatusOK || !strings.Contains(respBody, "data: [DONE]") {
		t.Fatalf("stream proxy: %d %s", code, respBody)
	}
	if ct := hdr.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("stream content-type = %q", ct)
	}

	// Verify OLLAMA_BASE_URL with explicit /v1 suffix and castlet's /model/v1 path.
	t.Setenv("OLLAMA_BASE_URL", ollamaSrv.URL+"/v1")
	code, respBody, _ = h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/v1/chat/completions", jsonReq, ip, map[string]string{
		"Authorization": "Bearer " + token,
		"Content-Type":  "application/json",
	})
	if code != http.StatusOK || !strings.Contains(respBody, "hello from local ollama") {
		t.Fatalf("v1 proxy: %d %s", code, respBody)
	}

	code, modelsProxyBody, _ := h.do(http.MethodGet, "/api/castlet/agents/"+agent.ID+"/model/ollama/models", "", ip, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if code != http.StatusOK || !strings.Contains(modelsProxyBody, `"qwen3"`) {
		t.Fatalf("models proxy: %d %s", code, modelsProxyBody)
	}

	// 4. Cross-agent, unauthenticated, wrong-model, and traversal requests are rejected.
	beforeHits := chatHits.Load()

	// Unauthenticated
	code, _, _ = h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/ollama/chat/completions", jsonReq, ip, map[string]string{
		"Content-Type": "application/json",
	})
	if code == http.StatusOK {
		t.Fatalf("unauthenticated request succeeded: %d", code)
	}

	// Wrong token
	code, _, _ = h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/ollama/chat/completions", jsonReq, ip, map[string]string{
		"Authorization": "Bearer not-a-valid-token",
		"Content-Type":  "application/json",
	})
	if code == http.StatusOK {
		t.Fatalf("wrong token succeeded: %d", code)
	}

	// Cross-agent token (other user's agent)
	code, _, _ = h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/ollama/chat/completions", jsonReq, ip, map[string]string{
		"Authorization": "Bearer " + otherToken,
		"Content-Type":  "application/json",
	})
	if code == http.StatusOK {
		t.Fatalf("cross-agent token succeeded: %d", code)
	}

	// Disallowed model
	code, _, _ = h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/ollama/chat/completions", `{"model":"ollama/llama3.1"}`, ip, map[string]string{
		"Authorization": "Bearer " + token,
		"Content-Type":  "application/json",
	})
	if code != http.StatusForbidden {
		t.Fatalf("other ollama model got %d, want 403", code)
	}

	// Path traversal
	code, _, _ = h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/ollama/..%2fchat/completions", jsonReq, ip, map[string]string{
		"Authorization": "Bearer " + token,
		"Content-Type":  "application/json",
	})
	if code != http.StatusBadRequest {
		t.Fatalf("traversal got %d, want 400", code)
	}

	if chatHits.Load() != beforeHits {
		t.Fatalf("rejected requests reached upstream: before=%d after=%d", beforeHits, chatHits.Load())
	}

	// 5. Settings -> Secrets displays the Local Ollama status row with safe host:port
	//    and discovered models, never credentials.
	u, err := url.Parse(ollamaSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	code, secretsPage, _ := h.do(http.MethodGet, "/settings/secrets", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("settings/secrets: %d", code)
	}
	shown := html.UnescapeString(secretsPage)
	for _, want := range []string{"Local Ollama", u.Host, "No key", "qwen3", "llama3.1", "Used by LocalBot"} {
		if !strings.Contains(shown, want) {
			t.Fatalf("settings/secrets missing %q", want)
		}
	}

	// Credentials in OLLAMA_BASE_URL must never render in UI and must be refused by proxy.
	t.Setenv("OLLAMA_BASE_URL", "http://demo-user:demo-pass@"+u.Host)
	code, secretsPage, _ = h.do(http.MethodGet, "/settings/secrets", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("settings/secrets with userinfo: %d", code)
	}
	if strings.Contains(secretsPage, "demo-user") || strings.Contains(secretsPage, "demo-pass") {
		t.Fatal("settings/secrets leaked URL credentials")
	}
	code, _, _ = h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/ollama/chat/completions", jsonReq, ip, map[string]string{
		"Authorization": "Bearer " + token,
		"Content-Type":  "application/json",
	})
	if code != http.StatusBadGateway {
		t.Fatalf("userinfo upstream got %d, want 502", code)
	}
}

func TestOllamaUnsetRejectsCreateAndProxyAndHidesSettings(t *testing.T) {
	quietModelEnvs(t)
	t.Setenv("OLLAMA_BASE_URL", "")

	h := newHarness(t)
	ctx := context.Background()
	ip := "203.0.113.95:9"
	user, secret := h.account("no-ollama@example.com", "Ada", "correct-horse-1")
	h.login("no-ollama@example.com", "correct-horse-1", secret, ip, false)

	sec, err := h.st.SystemSection(ctx, user.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}

	// Creating an ollama agent when OLLAMA_BASE_URL is unset must be rejected.
	fields := map[string][]string{
		"form":         {"agent"},
		"confirm":      {"advanced"},
		"name":         {"BlockedBot"},
		"title":        {"Helper"},
		"section":      {sec.ID},
		"model":        {"ollama/qwen3"},
		"instructions": {"Answer locally."},
	}
	code, _, _ := h.send(http.MethodPost, "/new-agent", ip, fields, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("create without OLLAMA_BASE_URL got %d, want 400", code)
	}
	agents, err := h.st.ListAgents(ctx, user.ID)
	if err != nil || len(agents) != 0 {
		t.Fatalf("agent should not have been created: %+v %v", agents, err)
	}

	// Pre-existing ollama agent cannot call proxy or open runs when OLLAMA_BASE_URL is unset.
	agent, _, err := h.st.CreateAgent(ctx, user.ID, store.AgentInput{
		SectionID: sec.ID, Name: "SavedLocal", Title: "Helper", Status: "ready",
		Model: "ollama/qwen3",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, missing := h.srv.effectiveModelSecret(ctx, user.ID, agent.Model); missing == "" {
		t.Fatal("expected missing notice when OLLAMA_BASE_URL is unset")
	}
	token := proxyGuestToken(t, h, user.ID, agent.ID)
	code, _, _ = h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/ollama/chat/completions", `{"model":"qwen3","messages":[]}`, ip, map[string]string{
		"Authorization": "Bearer " + token,
		"Content-Type":  "application/json",
	})
	if code != http.StatusServiceUnavailable && code != http.StatusNotFound {
		t.Fatalf("proxy without OLLAMA_BASE_URL got %d, want 404 or 503", code)
	}

	// Settings -> Secrets hides Local Ollama when OLLAMA_BASE_URL is unset.
	code, secretsPage, _ := h.do(http.MethodGet, "/settings/secrets", "", ip, nil)
	if code != http.StatusOK {
		t.Fatalf("settings/secrets: %d", code)
	}
	if strings.Contains(secretsPage, "Local Ollama") {
		t.Fatal("settings/secrets showed Local Ollama when OLLAMA_BASE_URL is unset")
	}
}
