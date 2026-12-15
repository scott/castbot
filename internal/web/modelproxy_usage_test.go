package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/scott/castbot/internal/store"
)

func TestModelProxyMetersOpenAIAndAnthropicUsage(t *testing.T) {
	const key = "fixture-meter-secret-key"
	const prompt = "fixture-secret-prompt-text"

	var sawStreamIncludeUsage bool
	var sawNonStreamOptions bool

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o"}]}`))
		case "/v1/chat/completions":
			var req struct {
				Stream        bool           `json:"stream"`
				StreamOptions map[string]any `json:"stream_options"`
			}
			_ = json.Unmarshal(raw, &req)
			if req.Stream {
				if v, ok := req.StreamOptions["include_usage"].(bool); ok && v {
					sawStreamIncludeUsage = true
				}
				w.Header().Set("Content-Type", "text/event-stream")
				// Split an SSE usage event across writes to test chunk reassembly.
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"))
				w.(http.Flusher).Flush()
				_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1000,"))
				w.(http.Flusher).Flush()
				_, _ = w.Write([]byte("\"completion_tokens\":200,\"prompt_tokens_details\":{\"cached_tokens\":400}}}\n\ndata: [DONE]\n\n"))
				return
			}
			if len(req.StreamOptions) > 0 {
				sawNonStreamOptions = true
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"chatcmpl-1","usage":{"prompt_tokens":500,"completion_tokens":100,"prompt_tokens_details":{"cached_tokens":100}}}`))
		case "/v1/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":600,\"output_tokens\":150,\"input_tokens_details\":{\"cached_tokens\":200}}}}\n\n"))
		case "/v1/messages":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1000,\"cache_creation_input_tokens\":200,\"cache_read_input_tokens\":500,\"output_tokens\":1}}}\n\n"))
			w.(http.Flusher).Flush()
			_, _ = w.Write([]byte("event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":300}}\n\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(up.Close)

	var logs bytes.Buffer
	h := newHarness(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	h.st.SetNow(func() time.Time { return now })
	h.srv.SetLogger(slog.New(slog.NewTextHandler(&logs, nil)))
	h.srv.setModelUpstream(up.URL + "/v1")
	t.Setenv("CASTBOT_PROVIDER_KEY_OPENAI_API", key)
	t.Setenv("CASTBOT_PROVIDER_KEY_ANTHROPIC_API", key)

	ctx := context.Background()
	owner, _ := h.account("ada-meter@example.com", "Ada", "correct-horse-1")
	other, _ := h.account("bea-meter@example.com", "Bea", "correct-horse-1")
	sec, err := h.st.CreateSection(ctx, owner.ID, "Work")
	if err != nil {
		t.Fatal(err)
	}
	oaAgent, _, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "OpenAIBot", Title: "Helper", Status: "ready",
		Model: "openai-api/gpt-4o",
	})
	if err != nil {
		t.Fatal(err)
	}
	anthAgent, _, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "ClaudeBot", Title: "Helper", Status: "ready",
		Model: "anthropic-api/claude-sonnet-5-5",
	})
	if err != nil {
		t.Fatal(err)
	}

	oaTok := proxyGuestToken(t, h, owner.ID, oaAgent.ID)
	anthTok := proxyGuestToken(t, h, owner.ID, anthAgent.ID)
	ip := "203.0.113.99:9"

	// GET /models must not create a model_usage row.
	code, _, _ := h.do(http.MethodGet, "/api/castlet/agents/"+oaAgent.ID+"/model/v1/models", "", ip, map[string]string{
		"Authorization": "Bearer " + oaTok,
	})
	if code != http.StatusOK {
		t.Fatalf("GET /models got %d", code)
	}

	// 1. OpenAI streaming chat/completions: 600 uncached in, 400 cache read, 200 out.
	//    Cost for gpt-4o ($2.50/1M in, $1.25/1M cache read, $10/1M out):
	//    1500 + 500 + 2000 = 4000 micro.
	code, _, _ = h.do(http.MethodPost, "/api/castlet/agents/"+oaAgent.ID+"/model/v1/chat/completions",
		`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"`+prompt+`"}]}`, ip,
		map[string]string{"Authorization": "Bearer " + oaTok, "Content-Type": "application/json"})
	if code != http.StatusOK {
		t.Fatalf("openai stream got %d", code)
	}
	if !sawStreamIncludeUsage {
		t.Fatal("expected stream_options.include_usage=true on streaming /chat/completions")
	}

	// 2. OpenAI non-streaming chat/completions: 400 uncached in, 100 cache read, 100 out.
	//    Cost: 1000 + 125 + 1000 = 2125 micro.
	code, _, _ = h.do(http.MethodPost, "/api/castlet/agents/"+oaAgent.ID+"/model/v1/chat/completions",
		`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`, ip,
		map[string]string{"Authorization": "Bearer " + oaTok, "Content-Type": "application/json"})
	if code != http.StatusOK {
		t.Fatalf("openai non-stream got %d", code)
	}
	if sawNonStreamOptions {
		t.Fatal("stream_options must not be injected on non-streaming requests")
	}

	// 3. OpenAI /responses SSE: 400 uncached in, 200 cache read, 150 out.
	//    Cost: 1000 + 250 + 1500 = 2750 micro.
	code, _, _ = h.do(http.MethodPost, "/api/castlet/agents/"+oaAgent.ID+"/model/v1/responses",
		`{"model":"gpt-4o","stream":true,"input":"hi"}`, ip,
		map[string]string{"Authorization": "Bearer " + oaTok, "Content-Type": "application/json"})
	if code != http.StatusOK {
		t.Fatalf("openai responses got %d", code)
	}

	// 4. Anthropic /messages SSE: 1000 uncached in, 500 cache read, 200 cache write, 300 out.
	//    Cost for claude-sonnet-5-5 ($3/1M in, $0.30/1M read, $3.75/1M write, $15/1M out):
	//    3000 + 150 + 750 + 4500 = 8400 micro.
	code, _, _ = h.do(http.MethodPost, "/api/castlet/agents/"+anthAgent.ID+"/model/v1/messages",
		`{"model":"claude-sonnet-5-5","stream":true,"messages":[{"role":"user","content":"`+prompt+`"}]}`, ip,
		map[string]string{"Authorization": "Bearer " + anthTok, "Content-Type": "application/json"})
	if code != http.StatusOK {
		t.Fatalf("anthropic stream got %d", code)
	}

	dayStart := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)

	oaRows, err := h.st.ModelUsageIn(ctx, owner.ID, oaAgent.ID, dayStart, dayEnd)
	if err != nil || len(oaRows) != 1 {
		t.Fatalf("oaRows = %+v, err = %v", oaRows, err)
	}
	oa := oaRows[0]
	if oa.Calls != 3 || oa.InputTokens != 1400 || oa.CacheReadTokens != 700 || oa.OutputTokens != 450 || oa.CostMicro != 8875 {
		t.Fatalf("openai summary = %+v, want calls=3 in=1400 cache_read=700 out=450 cost=8875", oa)
	}

	anthRows, err := h.st.ModelUsageIn(ctx, owner.ID, anthAgent.ID, dayStart, dayEnd)
	if err != nil || len(anthRows) != 1 {
		t.Fatalf("anthRows = %+v, err = %v", anthRows, err)
	}
	an := anthRows[0]
	if an.Calls != 1 || an.InputTokens != 1000 || an.CacheReadTokens != 500 || an.CacheWriteTokens != 200 || an.OutputTokens != 300 || an.CostMicro != 8400 {
		t.Fatalf("anthropic summary = %+v, want calls=1 in=1000 cache_read=500 cache_write=200 out=300 cost=8400", an)
	}

	// Cross-user read is blocked.
	if _, err := h.st.ModelUsageIn(ctx, other.ID, oaAgent.ID, dayStart, dayEnd); err != store.ErrNotFound {
		t.Fatalf("cross-user ModelUsageIn got %v, want ErrNotFound", err)
	}
	if spend, err := h.st.ModelSpendIn(ctx, other.ID, "", dayStart, dayEnd); err != nil || spend != 0 {
		t.Fatalf("cross-user ModelSpendIn = %d, err = %v", spend, err)
	}

	// Logs must never include the key or prompt text.
	if strings.Contains(logs.String(), key) || strings.Contains(logs.String(), prompt) {
		t.Fatal("model_proxy log leaked secret key or prompt text")
	}
}

func TestModelProxyUsageProviderCostHeaderAndUnpricedModel(t *testing.T) {
	const key = "fixture-or-key"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Accept") {
		case "header-cost":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-OpenRouter-Cost", "0.0125")
			w.Header().Set("X-Usage-Input-Tokens", "250")
			w.Header().Set("X-Usage-Output-Tokens", "50")
			_, _ = w.Write([]byte(`{"id":"chatcmpl-hdr","choices":[]}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"chatcmpl-unpriced","usage":{"prompt_tokens":1000,"completion_tokens":500}}`))
		}
	}))
	t.Cleanup(up.Close)

	h := newHarness(t)
	now := time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)
	h.st.SetNow(func() time.Time { return now })
	h.srv.setModelUpstream(up.URL + "/v1")
	t.Setenv("CASTBOT_PROVIDER_KEY_OPENAI_API", key)

	ctx := context.Background()
	owner, _ := h.account("ada-unpriced@example.com", "Ada", "correct-horse-1")
	sec, err := h.st.CreateSection(ctx, owner.ID, "Work")
	if err != nil {
		t.Fatal(err)
	}
	agent, _, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "CustomModelBot", Title: "Helper", Status: "ready",
		Model: "openai-api/custom-unpriced-model",
	})
	if err != nil {
		t.Fatal(err)
	}
	tok := proxyGuestToken(t, h, owner.ID, agent.ID)
	ip := "203.0.113.100:9"

	// 1. Unpriced model without provider cost header meters tokens at $0 cost.
	code, _, _ := h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/v1/chat/completions",
		`{"model":"custom-unpriced-model","messages":[{"role":"user","content":"hi"}]}`, ip,
		map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json"})
	if code != http.StatusOK {
		t.Fatalf("unpriced call got %d", code)
	}

	dayStart := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)
	rows, err := h.st.ModelUsageIn(ctx, owner.ID, agent.ID, dayStart, dayEnd)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %+v, err = %v", rows, err)
	}
	if rows[0].InputTokens != 1000 || rows[0].OutputTokens != 500 || rows[0].CostMicro != 0 {
		t.Fatalf("unpriced summary = %+v, want in=1000 out=500 cost=0", rows[0])
	}

	// 2. Provider cost and token headers are parsed when present.
	code, _, _ = h.do(http.MethodPost, "/api/castlet/agents/"+agent.ID+"/model/v1/chat/completions",
		`{"model":"custom-unpriced-model","messages":[{"role":"user","content":"hi"}]}`, ip,
		map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json", "Accept": "header-cost"})
	if code != http.StatusOK {
		t.Fatalf("header-cost call got %d", code)
	}
	rows, err = h.st.ModelUsageIn(ctx, owner.ID, agent.ID, dayStart, dayEnd)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows after header call = %+v, err = %v", rows, err)
	}
	if rows[0].Calls != 2 || rows[0].InputTokens != 1250 || rows[0].OutputTokens != 550 || rows[0].CostMicro != 12500 {
		t.Fatalf("header summary = %+v, want calls=2 in=1250 out=550 cost=12500", rows[0])
	}
}
