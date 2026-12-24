package web

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/scott/castbot/internal/castcfg"
)

const (
	maxSSELineBytes  = 256 << 10
	maxJSONBodyBytes = 2 << 20
	maxHeaderCostUSD = 10_000.0
)

// prepareModelBody rewrites the upstream model id and, for streaming
// OpenAI-compatible /chat/completions calls, asks the provider to emit a final
// usage chunk when stream_options.include_usage is not already configured.
// Uses json.RawMessage so large messages/tools payloads are not decoded or re-encoded.
func prepareModelBody(body []byte, cleanedPath, apiModel string) []byte {
	return prepareModelBodyForCandidate(body, cleanedPath, "", apiModel)
}

// prepareModelBodyForCandidate rewrites the model id, strips temperature when
// the candidate model matches omitTemperatureModels in the provider manifest,
// and injects stream_options.include_usage on streaming OpenAI calls.
func prepareModelBodyForCandidate(body []byte, cleanedPath, candidateModel, apiModel string) []byte {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil || doc == nil {
		return body
	}
	modelRaw, err := json.Marshal(apiModel)
	if err != nil {
		return body
	}
	doc["model"] = modelRaw
	if candidateModel != "" && castcfg.OmitTemperature(candidateModel) {
		delete(doc, "temperature")
	}
	if cleanedPath == "/chat/completions" {
		if rawStream, ok := doc["stream"]; ok {
			var stream bool
			if json.Unmarshal(rawStream, &stream) == nil && stream {
				rawOpts, hasOpts := doc["stream_options"]
				if !hasOpts || string(bytes.TrimSpace(rawOpts)) == "null" {
					doc["stream_options"] = json.RawMessage(`{"include_usage":true}`)
				} else {
					var opts map[string]json.RawMessage
					if json.Unmarshal(rawOpts, &opts) == nil && opts != nil {
						if _, exists := opts["include_usage"]; !exists {
							opts["include_usage"] = json.RawMessage(`true`)
							if enc, err := json.Marshal(opts); err == nil {
								doc["stream_options"] = enc
							}
						}
					}
				}
			}
		}
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return body
	}
	return raw
}

// modelUsageTracker incrementally extracts token usage and optional provider
// cost from already-redacted response chunks and upstream headers. It never
// stores prompt text or completion text beyond a bounded parse buffer.
type modelUsageTracker struct {
	provider string
	path     string
	headers  http.Header

	modeKnown bool
	isSSE     bool

	lineBuf  []byte
	dropLine bool

	jsonBuf      []byte
	jsonOverflow bool

	usage             castcfg.TokenUsage
	providerCostMicro int64
}

func newModelUsageTracker(provider, cleanedPath string, headers http.Header) *modelUsageTracker {
	t := &modelUsageTracker{
		provider: provider,
		path:     cleanedPath,
		headers:  headers,
	}
	if headers != nil {
		ct := strings.ToLower(headers.Get("Content-Type"))
		if strings.Contains(ct, "text/event-stream") {
			t.modeKnown = true
			t.isSSE = true
		} else if strings.Contains(ct, "application/json") {
			t.modeKnown = true
			t.isSSE = false
		}
	}
	return t
}

func (t *modelUsageTracker) Observe(chunk []byte) {
	if len(chunk) == 0 {
		return
	}
	if !t.modeKnown {
		trimmed := bytes.TrimLeft(chunk, " \t\r\n")
		if len(trimmed) == 0 {
			return
		}
		t.modeKnown = true
		t.isSSE = bytes.HasPrefix(trimmed, []byte("data:")) || bytes.HasPrefix(trimmed, []byte("event:")) || bytes.HasPrefix(trimmed, []byte(":"))
	}
	if t.isSSE {
		t.observeSSE(chunk)
		return
	}
	if t.jsonOverflow {
		return
	}
	if len(t.jsonBuf)+len(chunk) > maxJSONBodyBytes {
		t.jsonOverflow = true
		t.jsonBuf = nil
		return
	}
	t.jsonBuf = append(t.jsonBuf, chunk...)
}

func (t *modelUsageTracker) observeSSE(chunk []byte) {
	for len(chunk) > 0 {
		idx := bytes.IndexByte(chunk, '\n')
		if idx < 0 {
			t.appendSSELine(chunk)
			return
		}
		t.appendSSELine(chunk[:idx])
		t.flushSSELine()
		chunk = chunk[idx+1:]
	}
}

func (t *modelUsageTracker) appendSSELine(part []byte) {
	if t.dropLine {
		return
	}
	if len(t.lineBuf)+len(part) > maxSSELineBytes {
		t.dropLine = true
		t.lineBuf = t.lineBuf[:0]
		return
	}
	t.lineBuf = append(t.lineBuf, part...)
}

func (t *modelUsageTracker) flushSSELine() {
	if t.dropLine {
		t.dropLine = false
		t.lineBuf = t.lineBuf[:0]
		return
	}
	line := bytes.TrimSpace(t.lineBuf)
	t.lineBuf = t.lineBuf[:0]
	if !bytes.HasPrefix(line, []byte("data:")) {
		return
	}
	payload := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) || payload[0] != '{' {
		return
	}
	if !bytes.Contains(payload, []byte(`"usage"`)) {
		return
	}
	t.consumeJSON(payload)
}

func (t *modelUsageTracker) Finish(model string) (castcfg.TokenUsage, int64) {
	if t.isSSE {
		if len(t.lineBuf) > 0 {
			t.flushSSELine()
		}
	} else if !t.jsonOverflow && len(t.jsonBuf) > 0 {
		body := bytes.TrimSpace(t.jsonBuf)
		if len(body) > 0 && body[0] == '{' && bytes.Contains(body, []byte(`"usage"`)) {
			t.consumeJSON(body)
		}
		t.jsonBuf = nil
	}
	t.applyHeaders()
	cost := t.providerCostMicro
	if cost <= 0 {
		cost = castcfg.EstimateModelCostMicro(model, t.usage)
	}
	return t.usage, cost
}

type wireUsage struct {
	PromptTokens        int64    `json:"prompt_tokens"`
	CompletionTokens    int64    `json:"completion_tokens"`
	InputTokens         int64    `json:"input_tokens"`
	OutputTokens        int64    `json:"output_tokens"`
	CacheReadTokens     int64    `json:"cache_read_input_tokens"`
	CacheCreationTokens int64    `json:"cache_creation_input_tokens"`
	Cost                *float64 `json:"cost"`
	PromptDetails       *struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	InputDetails *struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"input_tokens_details"`
}

func (t *modelUsageTracker) consumeJSON(raw []byte) {
	var env struct {
		Usage   *wireUsage `json:"usage"`
		Message *struct {
			Usage *wireUsage `json:"usage"`
		} `json:"message"`
		Response *struct {
			Usage *wireUsage `json:"usage"`
		} `json:"response"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return
	}
	if env.Message != nil && env.Message.Usage != nil {
		t.mergeUsage(env.Message.Usage)
	}
	if env.Response != nil && env.Response.Usage != nil {
		t.mergeUsage(env.Response.Usage)
	}
	if env.Usage != nil {
		t.mergeUsage(env.Usage)
	}
}

func (t *modelUsageTracker) mergeUsage(u *wireUsage) {
	if u == nil {
		return
	}
	if u.Cost != nil {
		if micro, ok := usdToMicro(*u.Cost); ok {
			t.providerCostMicro = micro
		}
	}
	if t.provider == "anthropic-api" || t.path == "/messages" {
		// Anthropic reports non-overlapping input_tokens, cache_read_input_tokens,
		// cache_creation_input_tokens, and output_tokens across message_start
		// and message_delta events.
		if u.InputTokens > t.usage.InputTokens {
			t.usage.InputTokens = u.InputTokens
		}
		if u.CacheReadTokens > t.usage.CacheReadTokens {
			t.usage.CacheReadTokens = u.CacheReadTokens
		}
		if u.CacheCreationTokens > t.usage.CacheWriteTokens {
			t.usage.CacheWriteTokens = u.CacheCreationTokens
		}
		if u.OutputTokens > t.usage.OutputTokens {
			t.usage.OutputTokens = u.OutputTokens
		}
		return
	}

	// OpenAI-compatible (/chat/completions and /responses) includes cached_tokens
	// inside prompt_tokens / input_tokens. Subtract cached_tokens so stored
	// buckets stay non-overlapping across all providers.
	cached := u.CacheReadTokens
	if u.PromptDetails != nil && u.PromptDetails.CachedTokens > cached {
		cached = u.PromptDetails.CachedTokens
	}
	if u.InputDetails != nil && u.InputDetails.CachedTokens > cached {
		cached = u.InputDetails.CachedTokens
	}
	rawInput := u.PromptTokens
	if u.InputTokens > rawInput {
		rawInput = u.InputTokens
	}
	if rawInput > 0 {
		uncached := rawInput - cached
		if uncached < 0 {
			uncached = 0
		}
		t.usage.InputTokens = uncached
	}
	if cached > 0 {
		t.usage.CacheReadTokens = cached
	}
	if u.CacheCreationTokens > 0 {
		t.usage.CacheWriteTokens = u.CacheCreationTokens
	}
	out := u.CompletionTokens
	if u.OutputTokens > out {
		out = u.OutputTokens
	}
	if out > 0 {
		t.usage.OutputTokens = out
	}
}

func (t *modelUsageTracker) applyHeaders() {
	if t.headers == nil {
		return
	}
	if t.providerCostMicro <= 0 {
		for _, key := range []string{"X-OpenRouter-Cost", "X-Cost-Usd"} {
			if raw := strings.TrimSpace(t.headers.Get(key)); raw != "" {
				if usd, err := strconv.ParseFloat(raw, 64); err == nil {
					if micro, ok := usdToMicro(usd); ok {
						t.providerCostMicro = micro
						break
					}
				}
			}
		}
	}
	if !t.usage.HasAny() {
		if v := headerInt64(t.headers, "X-Usage-Input-Tokens", "X-Prompt-Tokens"); v > 0 {
			t.usage.InputTokens = v
		}
		if v := headerInt64(t.headers, "X-Usage-Output-Tokens", "X-Completion-Tokens"); v > 0 {
			t.usage.OutputTokens = v
		}
		if v := headerInt64(t.headers, "X-Usage-Cache-Read-Tokens"); v > 0 {
			t.usage.CacheReadTokens = v
		}
		if v := headerInt64(t.headers, "X-Usage-Cache-Write-Tokens"); v > 0 {
			t.usage.CacheWriteTokens = v
		}
	}
}

func headerInt64(h http.Header, keys ...string) int64 {
	for _, key := range keys {
		raw := strings.TrimSpace(h.Get(key))
		if raw == "" {
			continue
		}
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v > 0 {
			return v
		}
	}
	return 0
}

func usdToMicro(usd float64) (int64, bool) {
	if math.IsNaN(usd) || math.IsInf(usd, 0) || usd <= 0 || usd > maxHeaderCostUSD {
		return 0, false
	}
	micro := int64(math.Round(usd * 1_000_000))
	if micro <= 0 {
		return 0, false
	}
	return micro, true
}
