package web

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scott/castbot/internal/store"
)

func TestModelProxySameProtocolFailoverOmitTempAndUsage(t *testing.T) {
	const doKey = "fixture-do-secret-key"
	const oaKey = "fixture-oa-secret-key"
	const promptSecret = "fixture-private-prompt-body"

	for _, status := range []int{408, 429, 500, 502, 503, 504, 529} {
		t.Run(http.StatusText(status)+"_"+itoa(status), func(t *testing.T) {
			var primaryHits, fallbackHits atomic.Int32
			var seenTemp atomic.Bool

			primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				primaryHits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":"upstream fail ` + doKey + `"}`))
			}))
			t.Cleanup(primarySrv.Close)

			fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fallbackHits.Add(1)
				if r.Header.Get("Authorization") != "Bearer "+oaKey {
					http.Error(w, "bad auth", http.StatusUnauthorized)
					return
				}
				raw, _ := readLimited(r)
				if strings.Contains(raw, `"temperature"`) {
					seenTemp.Store(true)
				}
				if !strings.Contains(raw, `"model":"gpt-5"`) {
					http.Error(w, "bad model", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"chatcmpl-fb","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok-from-fallback ` + oaKey + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000,"completion_tokens":500}}`))
			}))
			t.Cleanup(fallbackSrv.Close)

			var logs bytes.Buffer
			h := newHarness(t)
			h.srv.SetLogger(slog.New(slog.NewTextHandler(&logs, nil)))
			h.srv.setModelProviderUpstream("digitalocean", primarySrv.URL)
			h.srv.setModelProviderUpstream("openai-api", fallbackSrv.URL)
			t.Setenv("CASTBOT_PROVIDER_KEY_DIGITALOCEAN", doKey)
			t.Setenv("CASTBOT_PROVIDER_KEY_OPENAI_API", oaKey)

			ctx := context.Background()
			user, _ := h.account("fb-same@example.com", "Ada", "correct-horse-1")
			sec, _ := h.st.SystemSection(ctx, user.ID, "agents")
			agent, _, err := h.st.CreateAgent(ctx, user.ID, store.AgentInput{
				SectionID:      sec.ID,
				Name:           "Atlas",
				Model:          "digitalocean/deepseek-3.2",
				FallbackModels: []string{"openai-api/gpt-5"},
				Status:         "ready",
			})
			if err != nil {
				t.Fatal(err)
			}
			tok := proxyGuestToken(t, h, user.ID, agent.ID)

			reqBody := `{"model":"digitalocean/deepseek-3.2","temperature":0.7,"messages":[{"role":"user","content":"` + promptSecret + `"}]}`
			code, resp, _ := h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/v1/chat/completions", reqBody, "203.0.113.10:9", map[string]string{
				"Authorization": "Bearer " + tok,
				"Content-Type":  "application/json",
			})
			if code != http.StatusOK {
				t.Fatalf("status=%d resp=%s", code, resp)
			}
			if primaryHits.Load() != 1 || fallbackHits.Load() != 1 {
				t.Fatalf("hits primary=%d fallback=%d", primaryHits.Load(), fallbackHits.Load())
			}
			if seenTemp.Load() {
				t.Fatal("temperature was not stripped for gpt-5 omitTemperatureModels")
			}
			if !strings.Contains(resp, "ok-from-fallback [redacted]") || strings.Contains(resp, oaKey) || strings.Contains(resp, doKey) {
				t.Fatalf("redaction failed: %s", resp)
			}
			if strings.Contains(logs.String(), doKey) || strings.Contains(logs.String(), oaKey) || strings.Contains(logs.String(), promptSecret) {
				t.Fatalf("logs leaked secret or prompt: %s", logs.String())
			}

			// Usage must be recorded against the actual served fallback provider & model.
			rows, err := h.st.ModelUsageIn(ctx, user.ID, agent.ID, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
			if err != nil || len(rows) != 1 || rows[0].InputTokens != 1000 || rows[0].OutputTokens != 500 || rows[0].CostMicro <= 0 {
				t.Fatalf("usage rows %+v err=%v", rows, err)
			}
		})
	}
}

func TestModelProxyHeaderTimeoutAndNonRetryableAndBudget(t *testing.T) {
	const doKey = "fixture-do-timeout"
	const oaKey = "fixture-oa-timeout"

	hangCh := make(chan struct{})
	hangingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-hangCh:
		case <-r.Context().Done():
		}
	}))
	// Register Close before close(hangCh) because t.Cleanup runs in LIFO order.
	t.Cleanup(hangingSrv.Close)
	t.Cleanup(func() {
		close(hangCh)
		hangingSrv.CloseClientConnections()
	})

	badReqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"bad request"}`))
	}))
	t.Cleanup(badReqSrv.Close)

	var fallbackHits atomic.Int32
	healthySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"recovered"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":50}}`))
	}))
	t.Cleanup(healthySrv.Close)

	h := newHarness(t)
	h.srv.setModelHeaderTimeout(150 * time.Millisecond)
	h.srv.setModelProviderUpstream("digitalocean", hangingSrv.URL)
	h.srv.setModelProviderUpstream("openai-api", healthySrv.URL)
	t.Setenv("CASTBOT_PROVIDER_KEY_DIGITALOCEAN", doKey)
	t.Setenv("CASTBOT_PROVIDER_KEY_OPENAI_API", oaKey)

	ctx := context.Background()
	user, _ := h.account("fb-timeout@example.com", "Ada", "correct-horse-1")
	sec, _ := h.st.SystemSection(ctx, user.ID, "agents")
	agent, _, err := h.st.CreateAgent(ctx, user.ID, store.AgentInput{
		SectionID: sec.ID, Name: "Atlas", Model: "digitalocean/deepseek-3.2", Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Configure fallback via account default chain!
	if err := h.st.SetDefaultFallbackModels(ctx, user.ID, []string{"openai-api/gpt-4o"}); err != nil {
		t.Fatal(err)
	}
	tok := proxyGuestToken(t, h, user.ID, agent.ID)

	start := time.Now()
	code, resp, _ := h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/v1/chat/completions", `{"model":"deepseek-3.2","messages":[{"role":"user","content":"hi"}]}`, "203.0.113.11:9", map[string]string{
		"Authorization": "Bearer " + tok,
		"Content-Type":  "application/json",
	})
	if code != http.StatusOK || !strings.Contains(resp, "recovered") {
		t.Fatalf("timeout failover code=%d resp=%s", code, resp)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("header timeout took too long: %v", time.Since(start))
	}

	// Non-retryable 400 must NOT trigger failover.
	h.srv.setModelProviderUpstream("digitalocean", badReqSrv.URL)
	beforeHits := fallbackHits.Load()
	code, resp, _ = h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/v1/chat/completions", `{"model":"deepseek-3.2","messages":[{"role":"user","content":"hi"}]}`, "203.0.113.11:9", map[string]string{
		"Authorization": "Bearer " + tok,
		"Content-Type":  "application/json",
	})
	if code != http.StatusBadRequest || fallbackHits.Load() != beforeHits {
		t.Fatalf("400 triggered failover: code=%d hits=%d->%d resp=%s", code, beforeHits, fallbackHits.Load(), resp)
	}

	// Spend cap must remain fail-closed and block before attempting primary or fallback.
	if err := h.st.SetSpendCap(ctx, user.ID, store.CapScopeAccount, "", store.CapWindowDaily, 1); err != nil {
		t.Fatal(err)
	}
	h.srv.setModelProviderUpstream("digitalocean", hangingSrv.URL)
	beforeHits = fallbackHits.Load()
	code, resp, _ = h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/v1/chat/completions", `{"model":"deepseek-3.2","messages":[{"role":"user","content":"hi"}]}`, "203.0.113.11:9", map[string]string{
		"Authorization": "Bearer " + tok,
		"Content-Type":  "application/json",
	})
	if code != http.StatusTooManyRequests || !strings.Contains(resp, "budget_exceeded") || fallbackHits.Load() != beforeHits {
		t.Fatalf("budget cap bypassed: code=%d resp=%s", code, resp)
	}
}

func TestModelProxyCrossProtocolOpenAIToAnthropicJSONAndSSE(t *testing.T) {
	const doKey = "fixture-do-xproto"
	const anthKey = "fixture-anth-xproto"

	failPrimary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "overloaded", http.StatusServiceUnavailable)
	}))
	t.Cleanup(failPrimary.Close)

	anthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/messages" {
			http.Error(w, "wrong path "+r.URL.Path, http.StatusNotFound)
			return
		}
		if r.Header.Get("x-api-key") != anthKey || r.Header.Get("anthropic-version") == "" {
			http.Error(w, "bad anth auth", http.StatusUnauthorized)
			return
		}
		raw, _ := readLimited(r)
		var doc map[string]any
		if err := json.Unmarshal([]byte(raw), &doc); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if doc["model"] != "claude-sonnet-5-5" || doc["system"] != "You are helpful." {
			http.Error(w, "bad translated req: "+raw, http.StatusBadRequest)
			return
		}
		// claude-sonnet-5-5 matches omitTemperatureModels, so temperature must be stripped.
		if _, hasTemp := doc["temperature"]; hasTemp {
			http.Error(w, "temperature should be omitted", http.StatusBadRequest)
			return
		}
		if stream, _ := doc["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-sonnet-5-5\",\"usage\":{\"input_tokens\":200,\"cache_read_input_tokens\":50}}}\n\n"))
			_, _ = w.Write([]byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"))
			_, _ = w.Write([]byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello \"}}\n\n"))
			_, _ = w.Write([]byte("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"call_1\",\"name\":\"read\"}}\n\n"))
			_, _ = w.Write([]byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"file_path\\\":\\\"README.md\\\"}\"}}\n\n"))
			_, _ = w.Write([]byte("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":80}}\n\n"))
			_, _ = w.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_json","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[{"type":"text","text":"Hi from Claude ` + anthKey + `"},{"type":"tool_use","id":"tu_1","name":"read","input":{"file_path":"a.txt"}}],"stop_reason":"tool_use","usage":{"input_tokens":300,"output_tokens":90}}`))
	}))
	t.Cleanup(anthSrv.Close)

	h := newHarness(t)
	h.srv.setModelProviderUpstream("digitalocean", failPrimary.URL)
	h.srv.setModelProviderUpstream("anthropic-api", anthSrv.URL)
	t.Setenv("CASTBOT_PROVIDER_KEY_DIGITALOCEAN", doKey)
	t.Setenv("CASTBOT_PROVIDER_KEY_ANTHROPIC_API", anthKey)

	ctx := context.Background()
	user, _ := h.account("fb-oai-anth@example.com", "Ada", "correct-horse-1")
	sec, _ := h.st.SystemSection(ctx, user.ID, "agents")
	agent, _, err := h.st.CreateAgent(ctx, user.ID, store.AgentInput{
		SectionID:      sec.ID,
		Name:           "Atlas",
		Model:          "digitalocean/deepseek-3.2",
		FallbackModels: []string{"anthropic-api/claude-sonnet-5-5"},
		Status:         "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	tok := proxyGuestToken(t, h, user.ID, agent.ID)

	// 1. Non-streaming JSON
	reqJSON := `{"model":"deepseek-3.2","temperature":0.7,"messages":[{"role":"system","content":"You are helpful."},{"role":"user","content":"read a.txt"}],"tools":[{"type":"function","function":{"name":"read","description":"Read file","parameters":{"type":"object"}}}]}`
	code, resp, _ := h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/v1/chat/completions", reqJSON, "203.0.113.12:9", map[string]string{
		"Authorization": "Bearer " + tok,
		"Content-Type":  "application/json",
	})
	if code != http.StatusOK {
		t.Fatalf("json status=%d resp=%s", code, resp)
	}
	if strings.Contains(resp, anthKey) || !strings.Contains(resp, "Hi from Claude [redacted]") || !strings.Contains(resp, `"finish_reason":"tool_calls"`) || !strings.Contains(resp, `"name":"read"`) {
		t.Fatalf("unexpected translated JSON: %s", resp)
	}

	// 2. Streaming SSE
	reqSSE := `{"model":"deepseek-3.2","stream":true,"temperature":0.7,"messages":[{"role":"system","content":"You are helpful."},{"role":"user","content":"hi"}]}`
	code, sse, hdr := h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/v1/chat/completions", reqSSE, "203.0.113.12:9", map[string]string{
		"Authorization": "Bearer " + tok,
		"Content-Type":  "application/json",
	})
	if code != http.StatusOK || !strings.Contains(hdr.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("sse status=%d ct=%s body=%s", code, hdr.Get("Content-Type"), sse)
	}
	if !strings.Contains(sse, `"content":"Hello "`) || !strings.Contains(sse, `"name":"read"`) || !strings.Contains(sse, `"finish_reason":"tool_calls"`) || !strings.Contains(sse, "data: [DONE]") {
		t.Fatalf("unexpected translated SSE:\n%s", sse)
	}
}

func TestModelProxyCrossProtocolAnthropicToOpenAIJSONAndSSE(t *testing.T) {
	const anthKey = "fixture-anth-primary"
	const oaKey = "fixture-oa-fallback"

	failPrimary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(529)
		_, _ = w.Write([]byte(`{"error":"overloaded"}`))
	}))
	t.Cleanup(failPrimary.Close)

	oaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.Error(w, "wrong path "+r.URL.Path, http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+oaKey {
			http.Error(w, "bad auth", http.StatusUnauthorized)
			return
		}
		raw, _ := readLimited(r)
		var doc map[string]any
		if err := json.Unmarshal([]byte(raw), &doc); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if doc["model"] != "gpt-4o" {
			http.Error(w, "bad model", http.StatusBadRequest)
			return
		}
		if stream, _ := doc["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"id\":\"cmpl-1\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"World\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"id\":\"cmpl-1\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_9\",\"type\":\"function\",\"function\":{\"name\":\"glob\",\"arguments\":\"{\\\"pattern\\\":\\\"*.go\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"id\":\"cmpl-1\",\"choices\":[],\"usage\":{\"prompt_tokens\":120,\"completion_tokens\":40}}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"cmpl-json","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"Hi from GPT ` + oaKey + `","tool_calls":[{"id":"c1","type":"function","function":{"name":"glob","arguments":"{\"pattern\":\"*.md\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":250,"completion_tokens":75}}`))
	}))
	t.Cleanup(oaSrv.Close)

	h := newHarness(t)
	h.srv.setModelProviderUpstream("anthropic-api", failPrimary.URL)
	h.srv.setModelProviderUpstream("openai-api", oaSrv.URL)
	t.Setenv("CASTBOT_PROVIDER_KEY_ANTHROPIC_API", anthKey)
	t.Setenv("CASTBOT_PROVIDER_KEY_OPENAI_API", oaKey)

	ctx := context.Background()
	user, _ := h.account("fb-anth-oai@example.com", "Ada", "correct-horse-1")
	sec, _ := h.st.SystemSection(ctx, user.ID, "agents")
	agent, _, err := h.st.CreateAgent(ctx, user.ID, store.AgentInput{
		SectionID:      sec.ID,
		Name:           "Nova",
		Model:          "anthropic-api/claude-sonnet-5-5",
		FallbackModels: []string{"openai-api/gpt-4o"},
		Status:         "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	tok := proxyGuestToken(t, h, user.ID, agent.ID)

	// 1. Non-streaming JSON
	reqJSON := `{"model":"claude-sonnet-5-5","max_tokens":1024,"system":"Be brief.","messages":[{"role":"user","content":"find md"}]}`
	code, resp, _ := h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/v1/messages", reqJSON, "203.0.113.13:9", map[string]string{
		"Authorization": "Bearer " + tok,
		"Content-Type":  "application/json",
	})
	if code != http.StatusOK {
		t.Fatalf("anth json status=%d resp=%s", code, resp)
	}
	if strings.Contains(resp, oaKey) || !strings.Contains(resp, "Hi from GPT [redacted]") || !strings.Contains(resp, `"stop_reason":"tool_use"`) || !strings.Contains(resp, `"type":"tool_use"`) {
		t.Fatalf("unexpected anthropic JSON: %s", resp)
	}

	// 2. Streaming SSE
	reqSSE := `{"model":"claude-sonnet-5-5","max_tokens":1024,"stream":true,"messages":[{"role":"user","content":"find go"}]}`
	code, sse, hdr := h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/v1/messages", reqSSE, "203.0.113.13:9", map[string]string{
		"Authorization": "Bearer " + tok,
		"Content-Type":  "application/json",
	})
	if code != http.StatusOK || !strings.Contains(hdr.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("anth sse status=%d ct=%s body=%s", code, hdr.Get("Content-Type"), sse)
	}
	if !strings.Contains(sse, "event: message_start") || !strings.Contains(sse, `"text":"World"`) || !strings.Contains(sse, `"name":"glob"`) || !strings.Contains(sse, `"stop_reason":"tool_use"`) || !strings.Contains(sse, "event: message_stop") {
		t.Fatalf("unexpected anthropic SSE:\n%s", sse)
	}
}

func TestFallbackChainUIAndCrossUserAuthz(t *testing.T) {
	t.Setenv("CASTBOT_PROVIDER_KEY_DIGITALOCEAN", "fixture-ui-do")
	t.Setenv("CASTBOT_PROVIDER_KEY_OPENAI_API", "fixture-ui-oa")

	h := newHarness(t)
	adaIP := "203.0.113.21:9"
	beaIP := "203.0.113.22:9"
	ada, adaSecret := h.account("ada-fbui@example.com", "Ada", "correct-horse-1")
	bea, beaSecret := h.account("bea-fbui@example.com", "Bea", "correct-horse-2")
	h.login("ada-fbui@example.com", "correct-horse-1", adaSecret, adaIP, false)

	ctx := context.Background()
	sec, _ := h.st.SystemSection(ctx, ada.ID, "agents")
	agent, _, err := h.st.CreateAgent(ctx, ada.ID, store.AgentInput{
		SectionID: sec.ID, Name: "Atlas", Title: "Helper", Model: "digitalocean/deepseek-3.2", Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Save valid account default fallbacks.
	code, _, _ := h.do(http.MethodPost, "/settings/model-fallbacks", h.form(url.Values{
		"fallback_model": {"openai-api/gpt-4o"},
	}), adaIP, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("save account fallbacks status=%d", code)
	}
	defs, _ := h.st.GetDefaultFallbackModels(ctx, ada.ID)
	if len(defs) != 1 || defs[0] != "openai-api/gpt-4o" {
		t.Fatalf("saved defaults %v", defs)
	}

	// Unconfigured provider fallback is rejected.
	code, body, _ := h.do(http.MethodPost, "/settings/model-fallbacks", h.form(url.Values{
		"fallback_model": {"xai/grok-4.7"},
	}), adaIP, nil)
	if code != http.StatusBadRequest || !strings.Contains(body, "configured providers") {
		t.Fatalf("unconfigured fallback should fail: %d", code)
	}

	// Edit agent form saves per-agent fallbacks and renders in Agent panel.
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/edit", h.form(url.Values{
		"name":           {"Atlas"},
		"title":          {"Helper"},
		"section":        {sec.ID},
		"model":          {"digitalocean/deepseek-3.2"},
		"instructions":   {"Be helpful."},
		"fallback_model": {"openai-api/gpt-4o-mini", ""},
	}), adaIP, nil)
	if code != http.StatusSeeOther {
		t.Fatalf("edit agent status=%d", code)
	}
	fresh, _ := h.st.GetAgent(ctx, ada.ID, agent.ID)
	if len(fresh.FallbackModels) != 1 || fresh.FallbackModels[0] != "openai-api/gpt-4o-mini" {
		t.Fatalf("agent fallbacks %v", fresh.FallbackModels)
	}
	code, panelBody, _ := h.do(http.MethodGet, "/agents/"+agent.ID+"?panel=agent", "", adaIP, nil)
	if code != http.StatusOK || !strings.Contains(panelBody, "agent-fallback-line") || !strings.Contains(panelBody, "gpt-4o-mini") {
		t.Fatalf("panel missing fallbacks: %d", code)
	}

	// Cross-user Bea cannot edit Ada's agent fallbacks and cannot see or alter Ada's account defaults.
	h.login("bea-fbui@example.com", "correct-horse-2", beaSecret, beaIP, false)
	code, _, _ = h.do(http.MethodPost, "/agents/"+agent.ID+"/edit", h.form(url.Values{
		"name":           {"Pwn"},
		"section":        {sec.ID},
		"model":          {"digitalocean/deepseek-3.2"},
		"instructions":   {"No"},
		"fallback_model": {"openai-api/gpt-4o"},
	}), beaIP, nil)
	if code != http.StatusNotFound {
		t.Fatalf("cross-user agent edit got %d, want 404", code)
	}
	beaDefs, _ := h.st.GetDefaultFallbackModels(ctx, bea.ID)
	if len(beaDefs) != 0 {
		t.Fatalf("bea leaked ada defaults: %v", beaDefs)
	}
}
