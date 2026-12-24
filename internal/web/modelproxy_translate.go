package web

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/scott/castbot/internal/castcfg"
)

// openAIToAnthropicRequest translates an OpenAI /chat/completions JSON request
// body into an Anthropic /messages JSON request body.
func openAIToAnthropicRequest(body []byte, candidateModel, apiModel string) ([]byte, bool, error) {
	var req struct {
		Messages            []json.RawMessage `json:"messages"`
		MaxTokens           *int              `json:"max_tokens"`
		MaxCompletionTokens *int              `json:"max_completion_tokens"`
		Temperature         *float64          `json:"temperature"`
		TopP                *float64          `json:"top_p"`
		Stop                json.RawMessage   `json:"stop"`
		Stream              bool              `json:"stream"`
		Tools               []json.RawMessage `json:"tools"`
		ToolChoice          json.RawMessage   `json:"tool_choice"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, false, err
	}

	var sysParts []string
	type anthMsg struct {
		Role    string `json:"role"`
		Content []any  `json:"content"`
	}
	var outMsgs []anthMsg
	appendMsg := func(role string, blocks []any) {
		if len(blocks) == 0 {
			return
		}
		if len(outMsgs) > 0 && outMsgs[len(outMsgs)-1].Role == role {
			outMsgs[len(outMsgs)-1].Content = append(outMsgs[len(outMsgs)-1].Content, blocks...)
			return
		}
		outMsgs = append(outMsgs, anthMsg{Role: role, Content: blocks})
	}

	for _, rawMsg := range req.Messages {
		var m struct {
			Role       string          `json:"role"`
			Content    json.RawMessage `json:"content"`
			ToolCallID string          `json:"tool_call_id"`
			ToolCalls  []struct {
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		}
		if err := json.Unmarshal(rawMsg, &m); err != nil {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(m.Role))
		switch role {
		case "system", "developer":
			if txt := extractOpenAIText(m.Content); txt != "" {
				sysParts = append(sysParts, txt)
			}
		case "tool":
			txt := extractOpenAIText(m.Content)
			appendMsg("user", []any{
				map[string]any{
					"type":        "tool_result",
					"tool_use_id": m.ToolCallID,
					"content":     txt,
				},
			})
		case "assistant":
			var blocks []any
			if txt := extractOpenAIText(m.Content); txt != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": txt})
			}
			for _, tc := range m.ToolCalls {
				var input any = map[string]any{}
				if strings.TrimSpace(tc.Function.Arguments) != "" {
					var parsed any
					if json.Unmarshal([]byte(tc.Function.Arguments), &parsed) == nil && parsed != nil {
						input = parsed
					}
				}
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  tc.Function.Name,
					"input": input,
				})
			}
			appendMsg("assistant", blocks)
		default:
			blocks := openAIContentToAnthropicBlocks(m.Content)
			if len(blocks) == 0 {
				blocks = []any{map[string]any{"type": "text", "text": ""}}
			}
			appendMsg("user", blocks)
		}
	}

	maxTok := 4096
	if req.MaxCompletionTokens != nil && *req.MaxCompletionTokens > 0 {
		maxTok = *req.MaxCompletionTokens
	} else if req.MaxTokens != nil && *req.MaxTokens > 0 {
		maxTok = *req.MaxTokens
	}

	out := map[string]any{
		"model":      apiModel,
		"max_tokens": maxTok,
		"messages":   outMsgs,
	}
	if len(sysParts) > 0 {
		out["system"] = strings.Join(sysParts, "\n\n")
	}
	if req.Temperature != nil && !castcfg.OmitTemperature(candidateModel) {
		out["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		out["top_p"] = *req.TopP
	}
	if req.Stream {
		out["stream"] = true
	}
	if stops := parseStringOrSlice(req.Stop); len(stops) > 0 {
		out["stop_sequences"] = stops
	}
	if len(req.Tools) > 0 {
		var anthTools []any
		for _, rawTool := range req.Tools {
			var t struct {
				Type     string `json:"type"`
				Function struct {
					Name        string          `json:"name"`
					Description string          `json:"description"`
					Parameters  json.RawMessage `json:"parameters"`
				} `json:"function"`
			}
			if err := json.Unmarshal(rawTool, &t); err != nil || t.Function.Name == "" {
				continue
			}
			var schema any = map[string]any{"type": "object", "properties": map[string]any{}}
			if len(t.Function.Parameters) > 0 && string(bytes.TrimSpace(t.Function.Parameters)) != "null" {
				var parsed any
				if json.Unmarshal(t.Function.Parameters, &parsed) == nil && parsed != nil {
					schema = parsed
				}
			}
			entry := map[string]any{
				"name":         t.Function.Name,
				"input_schema": schema,
			}
			if t.Function.Description != "" {
				entry["description"] = t.Function.Description
			}
			anthTools = append(anthTools, entry)
		}
		if len(anthTools) > 0 {
			out["tools"] = anthTools
		}
	}
	if len(req.ToolChoice) > 0 {
		if tc := translateOpenAIToolChoice(req.ToolChoice); tc != nil {
			out["tool_choice"] = tc
		}
	}
	encoded, err := json.Marshal(out)
	return encoded, req.Stream, err
}

func extractOpenAIText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var texts []string
		for _, p := range parts {
			if p.Text != "" {
				texts = append(texts, p.Text)
			}
		}
		return strings.Join(texts, "\n")
	}
	return ""
}

func openAIContentToAnthropicBlocks(raw json.RawMessage) []any {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []any{map[string]any{"type": "text", "text": s}}
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL *struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return nil
	}
	var out []any
	for _, p := range parts {
		switch p.Type {
		case "text":
			out = append(out, map[string]any{"type": "text", "text": p.Text})
		case "image_url":
			if p.ImageURL != nil && strings.HasPrefix(p.ImageURL.URL, "data:") {
				rest := strings.TrimPrefix(p.ImageURL.URL, "data:")
				meta, b64, ok := strings.Cut(rest, ",")
				if ok && strings.HasSuffix(meta, ";base64") {
					mediaType := strings.TrimSuffix(meta, ";base64")
					out = append(out, map[string]any{
						"type": "image",
						"source": map[string]any{
							"type":       "base64",
							"media_type": mediaType,
							"data":       b64,
						},
					})
				}
			}
		}
	}
	return out
}

func translateOpenAIToolChoice(raw json.RawMessage) any {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch s {
		case "auto":
			return map[string]any{"type": "auto"}
		case "required":
			return map[string]any{"type": "any"}
		case "none":
			return map[string]any{"type": "none"}
		}
		return nil
	}
	var obj struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if json.Unmarshal(raw, &obj) == nil && obj.Function.Name != "" {
		return map[string]any{"type": "tool", "name": obj.Function.Name}
	}
	return nil
}

func parseStringOrSlice(raw json.RawMessage) []string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		if one == "" {
			return nil
		}
		return []string{one}
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		return many
	}
	return nil
}

// anthropicToOpenAIResponse translates a non-streaming Anthropic /messages
// response into an OpenAI /chat/completions JSON response.
func anthropicToOpenAIResponse(raw []byte, clientModel string) ([]byte, error) {
	var resp struct {
		ID         string `json:"id"`
		Model      string `json:"model"`
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
		Usage struct {
			InputTokens              int64 `json:"input_tokens"`
			OutputTokens             int64 `json:"output_tokens"`
			CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
			CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}

	var texts []string
	var toolCalls []map[string]any
	for _, blk := range resp.Content {
		switch blk.Type {
		case "text":
			texts = append(texts, blk.Text)
		case "tool_use":
			args := "{}"
			if len(blk.Input) > 0 && !bytes.Equal(bytes.TrimSpace(blk.Input), []byte("null")) {
				args = string(blk.Input)
			}
			toolCalls = append(toolCalls, map[string]any{
				"id":   blk.ID,
				"type": "function",
				"function": map[string]any{
					"name":      blk.Name,
					"arguments": args,
				},
			})
		}
	}

	msg := map[string]any{"role": "assistant"}
	if len(texts) > 0 {
		msg["content"] = strings.Join(texts, "")
	} else if len(toolCalls) > 0 {
		msg["content"] = nil
	} else {
		msg["content"] = ""
	}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}

	id := resp.ID
	if id == "" {
		id = fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	}
	model := clientModel
	if model == "" {
		model = resp.Model
	}
	promptToks := resp.Usage.InputTokens + resp.Usage.CacheReadInputTokens + resp.Usage.CacheCreationInputTokens
	usageObj := map[string]any{
		"prompt_tokens":     promptToks,
		"completion_tokens": resp.Usage.OutputTokens,
		"total_tokens":      promptToks + resp.Usage.OutputTokens,
	}
	if resp.Usage.CacheReadInputTokens > 0 {
		usageObj["prompt_tokens_details"] = map[string]any{
			"cached_tokens": resp.Usage.CacheReadInputTokens,
		}
	}

	out := map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []any{
			map[string]any{
				"index":         0,
				"message":       msg,
				"finish_reason": mapAnthropicStopReason(resp.StopReason),
			},
		},
		"usage": usageObj,
	}
	return json.Marshal(out)
}

func mapAnthropicStopReason(reason string) string {
	switch reason {
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	case "end_turn", "stop_sequence", "":
		return "stop"
	default:
		return "stop"
	}
}

// anthropicToOpenAIRequest translates an Anthropic /messages JSON request
// body into an OpenAI /chat/completions JSON request body.
func anthropicToOpenAIRequest(body []byte, candidateModel, apiModel string) ([]byte, bool, error) {
	var req struct {
		System        json.RawMessage   `json:"system"`
		Messages      []json.RawMessage `json:"messages"`
		MaxTokens     *int              `json:"max_tokens"`
		Temperature   *float64          `json:"temperature"`
		TopP          *float64          `json:"top_p"`
		StopSequences []string          `json:"stop_sequences"`
		Stream        bool              `json:"stream"`
		Tools         []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"input_schema"`
		} `json:"tools"`
		ToolChoice json.RawMessage `json:"tool_choice"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, false, err
	}

	var outMsgs []any
	if sys := extractAnthropicSystem(req.System); sys != "" {
		outMsgs = append(outMsgs, map[string]any{"role": "system", "content": sys})
	}

	for _, rawMsg := range req.Messages {
		var m struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(rawMsg, &m); err != nil {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(m.Role))
		rawContent := bytes.TrimSpace(m.Content)
		var plain string
		if json.Unmarshal(rawContent, &plain) == nil {
			outMsgs = append(outMsgs, map[string]any{"role": role, "content": plain})
			continue
		}
		var blocks []struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     json.RawMessage `json:"input"`
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"`
			Source    *struct {
				Type      string `json:"type"`
				MediaType string `json:"media_type"`
				Data      string `json:"data"`
			} `json:"source"`
		}
		if json.Unmarshal(rawContent, &blocks) != nil {
			continue
		}
		if role == "assistant" {
			var texts []string
			var toolCalls []any
			for _, b := range blocks {
				switch b.Type {
				case "text":
					texts = append(texts, b.Text)
				case "tool_use":
					args := "{}"
					if len(b.Input) > 0 && !bytes.Equal(bytes.TrimSpace(b.Input), []byte("null")) {
						args = string(b.Input)
					}
					toolCalls = append(toolCalls, map[string]any{
						"id":   b.ID,
						"type": "function",
						"function": map[string]any{
							"name":      b.Name,
							"arguments": args,
						},
					})
				}
			}
			msg := map[string]any{"role": "assistant"}
			if len(texts) > 0 {
				msg["content"] = strings.Join(texts, "")
			} else if len(toolCalls) > 0 {
				msg["content"] = nil
			} else {
				msg["content"] = ""
			}
			if len(toolCalls) > 0 {
				msg["tool_calls"] = toolCalls
			}
			outMsgs = append(outMsgs, msg)
			continue
		}

		// User message may carry tool_result blocks plus text/image blocks.
		var userParts []any
		var onlyText []string
		hasNonText := false
		for _, b := range blocks {
			switch b.Type {
			case "tool_result":
				outMsgs = append(outMsgs, map[string]any{
					"role":         "tool",
					"tool_call_id": b.ToolUseID,
					"content":      extractAnthropicBlockText(b.Content),
				})
			case "text":
				onlyText = append(onlyText, b.Text)
				userParts = append(userParts, map[string]any{"type": "text", "text": b.Text})
			case "image":
				if b.Source != nil && b.Source.Type == "base64" {
					hasNonText = true
					userParts = append(userParts, map[string]any{
						"type": "image_url",
						"image_url": map[string]any{
							"url": "data:" + b.Source.MediaType + ";base64," + b.Source.Data,
						},
					})
				}
			}
		}
		if len(userParts) > 0 {
			if !hasNonText {
				outMsgs = append(outMsgs, map[string]any{"role": "user", "content": strings.Join(onlyText, "\n")})
			} else {
				outMsgs = append(outMsgs, map[string]any{"role": "user", "content": userParts})
			}
		}
	}

	out := map[string]any{
		"model":    apiModel,
		"messages": outMsgs,
	}
	if req.MaxTokens != nil && *req.MaxTokens > 0 {
		out["max_tokens"] = *req.MaxTokens
	}
	if req.Temperature != nil && !castcfg.OmitTemperature(candidateModel) {
		out["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		out["top_p"] = *req.TopP
	}
	if len(req.StopSequences) > 0 {
		out["stop"] = req.StopSequences
	}
	if req.Stream {
		out["stream"] = true
		out["stream_options"] = map[string]any{"include_usage": true}
	}
	if len(req.Tools) > 0 {
		var oaiTools []any
		for _, t := range req.Tools {
			if t.Name == "" {
				continue
			}
			var params any = map[string]any{"type": "object", "properties": map[string]any{}}
			if len(t.InputSchema) > 0 && !bytes.Equal(bytes.TrimSpace(t.InputSchema), []byte("null")) {
				var parsed any
				if json.Unmarshal(t.InputSchema, &parsed) == nil && parsed != nil {
					params = parsed
				}
			}
			fn := map[string]any{
				"name":       t.Name,
				"parameters": params,
			}
			if t.Description != "" {
				fn["description"] = t.Description
			}
			oaiTools = append(oaiTools, map[string]any{
				"type":     "function",
				"function": fn,
			})
		}
		if len(oaiTools) > 0 {
			out["tools"] = oaiTools
		}
	}
	if len(req.ToolChoice) > 0 {
		if tc := translateAnthropicToolChoice(req.ToolChoice); tc != nil {
			out["tool_choice"] = tc
		}
	}
	encoded, err := json.Marshal(out)
	return encoded, req.Stream, err
}

func extractAnthropicSystem(raw json.RawMessage) string {
	return extractAnthropicBlockText(raw)
}

func extractAnthropicBlockText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		var parts []string
		for _, b := range blocks {
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func translateAnthropicToolChoice(raw json.RawMessage) any {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var obj struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return nil
	}
	switch obj.Type {
	case "auto":
		return "auto"
	case "any":
		return "required"
	case "none":
		return "none"
	case "tool":
		if obj.Name != "" {
			return map[string]any{
				"type":     "function",
				"function": map[string]any{"name": obj.Name},
			}
		}
	}
	return nil
}

// openAIToAnthropicResponse translates a non-streaming OpenAI /chat/completions
// response into an Anthropic /messages JSON response.
func openAIToAnthropicResponse(raw []byte, clientModel string) ([]byte, error) {
	var resp struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens        int64 `json:"prompt_tokens"`
			CompletionTokens    int64 `json:"completion_tokens"`
			PromptTokensDetails *struct {
				CachedTokens int64 `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}

	var content []any
	stopReason := "end_turn"
	if len(resp.Choices) > 0 {
		ch := resp.Choices[0]
		stopReason = mapOpenAIFinishReason(ch.FinishReason)
		if ch.Message.Content != "" {
			content = append(content, map[string]any{"type": "text", "text": ch.Message.Content})
		}
		for _, tc := range ch.Message.ToolCalls {
			var input any = map[string]any{}
			if strings.TrimSpace(tc.Function.Arguments) != "" {
				var parsed any
				if json.Unmarshal([]byte(tc.Function.Arguments), &parsed) == nil && parsed != nil {
					input = parsed
				}
			}
			content = append(content, map[string]any{
				"type":  "tool_use",
				"id":    tc.ID,
				"name":  tc.Function.Name,
				"input": input,
			})
		}
	}
	if content == nil {
		content = []any{}
	}
	id := resp.ID
	if id == "" {
		id = fmt.Sprintf("msg_%d", time.Now().UnixNano())
	}
	model := clientModel
	if model == "" {
		model = resp.Model
	}
	cached := int64(0)
	if resp.Usage.PromptTokensDetails != nil && resp.Usage.PromptTokensDetails.CachedTokens > 0 {
		cached = resp.Usage.PromptTokensDetails.CachedTokens
	}
	uncached := resp.Usage.PromptTokens - cached
	if uncached < 0 {
		uncached = 0
	}
	usageObj := map[string]any{
		"input_tokens":  uncached,
		"output_tokens": resp.Usage.CompletionTokens,
	}
	if cached > 0 {
		usageObj["cache_read_input_tokens"] = cached
	}
	out := map[string]any{
		"id":            id,
		"type":          "message",
		"role":          "assistant",
		"model":         model,
		"content":       content,
		"stop_reason":   stopReason,
		"stop_sequence": nil,
		"usage":         usageObj,
	}
	return json.Marshal(out)
}

func mapOpenAIFinishReason(reason string) string {
	switch reason {
	case "length":
		return "max_tokens"
	case "tool_calls", "function_call":
		return "tool_use"
	case "stop", "":
		return "end_turn"
	default:
		return "end_turn"
	}
}

func redactSecretBytes(b []byte, secret string) []byte {
	if secret == "" || len(b) == 0 {
		return b
	}
	sb := []byte(secret)
	if !bytes.Contains(b, sb) {
		return b
	}
	return bytes.ReplaceAll(b, sb, []byte("[redacted]"))
}

// streamAnthropicSSEAsOpenAI reads Anthropic SSE events from src, redacts
// secret, feeds redacted upstream bytes to observeUpstream for usage tracking,
// and writes translated OpenAI /chat/completions SSE chunks to w.
func streamAnthropicSSEAsOpenAI(w http.ResponseWriter, src io.Reader, secret, clientModel string, observeUpstream func([]byte)) int64 {
	flusher, _ := w.(http.Flusher)
	var written int64
	emit := func(payload any) {
		raw, err := json.Marshal(payload)
		if err != nil {
			return
		}
		line := append([]byte("data: "), raw...)
		line = append(line, '\n', '\n')
		n, _ := w.Write(line)
		written += int64(n)
		if flusher != nil {
			flusher.Flush()
		}
	}

	msgID := fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	created := time.Now().Unix()
	model := clientModel
	toolIdx := -1
	blockToTool := map[int]int{}
	var inTok, outTok, cacheRead, cacheWrite int64
	sentDone := false

	scanner := bufio.NewScanner(src)
	scanner.Buffer(make([]byte, 0, 64*1024), maxSSELineBytes)
	for scanner.Scan() {
		rawLine := redactSecretBytes(scanner.Bytes(), secret)
		if observeUpstream != nil {
			withNL := make([]byte, len(rawLine)+1)
			copy(withNL, rawLine)
			withNL[len(rawLine)] = '\n'
			observeUpstream(withNL)
		}
		line := bytes.TrimSpace(rawLine)
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
		if len(data) == 0 || data[0] != '{' {
			continue
		}
		var ev struct {
			Type    string `json:"type"`
			Index   int    `json:"index"`
			Message *struct {
				ID    string `json:"id"`
				Model string `json:"model"`
				Usage *struct {
					InputTokens              int64 `json:"input_tokens"`
					CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
					CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
				} `json:"usage"`
			} `json:"message"`
			ContentBlock *struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"content_block"`
			Delta *struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			} `json:"delta"`
			Usage *struct {
				OutputTokens int64 `json:"output_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(data, &ev) != nil {
			continue
		}
		switch ev.Type {
		case "message_start":
			if ev.Message != nil {
				if ev.Message.ID != "" {
					msgID = ev.Message.ID
				}
				if model == "" && ev.Message.Model != "" {
					model = ev.Message.Model
				}
				if ev.Message.Usage != nil {
					inTok = ev.Message.Usage.InputTokens
					cacheRead = ev.Message.Usage.CacheReadInputTokens
					cacheWrite = ev.Message.Usage.CacheCreationInputTokens
				}
			}
			emit(map[string]any{
				"id":      msgID,
				"object":  "chat.completion.chunk",
				"created": created,
				"model":   model,
				"choices": []any{
					map[string]any{
						"index":         0,
						"delta":         map[string]any{"role": "assistant", "content": ""},
						"finish_reason": nil,
					},
				},
			})
		case "content_block_start":
			if ev.ContentBlock != nil && ev.ContentBlock.Type == "tool_use" {
				toolIdx++
				blockToTool[ev.Index] = toolIdx
				emit(map[string]any{
					"id":      msgID,
					"object":  "chat.completion.chunk",
					"created": created,
					"model":   model,
					"choices": []any{
						map[string]any{
							"index": 0,
							"delta": map[string]any{
								"tool_calls": []any{
									map[string]any{
										"index": toolIdx,
										"id":    ev.ContentBlock.ID,
										"type":  "function",
										"function": map[string]any{
											"name":      ev.ContentBlock.Name,
											"arguments": "",
										},
									},
								},
							},
							"finish_reason": nil,
						},
					},
				})
			}
		case "content_block_delta":
			if ev.Delta == nil {
				continue
			}
			switch ev.Delta.Type {
			case "text_delta":
				if ev.Delta.Text != "" {
					emit(map[string]any{
						"id":      msgID,
						"object":  "chat.completion.chunk",
						"created": created,
						"model":   model,
						"choices": []any{
							map[string]any{
								"index":         0,
								"delta":         map[string]any{"content": ev.Delta.Text},
								"finish_reason": nil,
							},
						},
					})
				}
			case "input_json_delta":
				ti, ok := blockToTool[ev.Index]
				if !ok {
					ti = toolIdx
				}
				if ti >= 0 && ev.Delta.PartialJSON != "" {
					emit(map[string]any{
						"id":      msgID,
						"object":  "chat.completion.chunk",
						"created": created,
						"model":   model,
						"choices": []any{
							map[string]any{
								"index": 0,
								"delta": map[string]any{
									"tool_calls": []any{
										map[string]any{
											"index": ti,
											"function": map[string]any{
												"arguments": ev.Delta.PartialJSON,
											},
										},
									},
								},
								"finish_reason": nil,
							},
						},
					})
				}
			}
		case "message_delta":
			if ev.Usage != nil && ev.Usage.OutputTokens > outTok {
				outTok = ev.Usage.OutputTokens
			}
			stopReason := ""
			if ev.Delta != nil {
				stopReason = ev.Delta.StopReason
			}
			emit(map[string]any{
				"id":      msgID,
				"object":  "chat.completion.chunk",
				"created": created,
				"model":   model,
				"choices": []any{
					map[string]any{
						"index":         0,
						"delta":         map[string]any{},
						"finish_reason": mapAnthropicStopReason(stopReason),
					},
				},
			})
		case "message_stop":
			promptTok := inTok + cacheRead + cacheWrite
			if promptTok > 0 || outTok > 0 {
				emit(map[string]any{
					"id":      msgID,
					"object":  "chat.completion.chunk",
					"created": created,
					"model":   model,
					"choices": []any{},
					"usage": map[string]any{
						"prompt_tokens":     promptTok,
						"completion_tokens": outTok,
						"total_tokens":      promptTok + outTok,
					},
				})
			}
			n, _ := w.Write([]byte("data: [DONE]\n\n"))
			written += int64(n)
			if flusher != nil {
				flusher.Flush()
			}
			sentDone = true
		}
	}
	if !sentDone {
		n, _ := w.Write([]byte("data: [DONE]\n\n"))
		written += int64(n)
		if flusher != nil {
			flusher.Flush()
		}
	}
	return written
}

// streamOpenAISSEAsAnthropic reads OpenAI /chat/completions SSE chunks from
// src, redacts secret, feeds redacted upstream bytes to observeUpstream, and
// writes translated Anthropic /messages SSE events to w.
func streamOpenAISSEAsAnthropic(w http.ResponseWriter, src io.Reader, secret, clientModel string, observeUpstream func([]byte)) int64 {
	flusher, _ := w.(http.Flusher)
	var written int64
	emitEvent := func(event string, payload any) {
		raw, err := json.Marshal(payload)
		if err != nil {
			return
		}
		var buf bytes.Buffer
		buf.WriteString("event: ")
		buf.WriteString(event)
		buf.WriteString("\ndata: ")
		buf.Write(raw)
		buf.WriteString("\n\n")
		n, _ := w.Write(buf.Bytes())
		written += int64(n)
		if flusher != nil {
			flusher.Flush()
		}
	}

	msgID := fmt.Sprintf("msg_%d", time.Now().UnixNano())
	model := clientModel
	started := false
	finished := false
	nextBlockIdx := 0
	textBlockIdx := -1
	openToolBlocks := map[int]int{} // openai tool_call index -> anthropic content block index
	openBlock := -1
	finishReason := "end_turn"
	var inTok, outTok, cachedTok int64

	ensureStarted := func() {
		if started {
			return
		}
		started = true
		emitEvent("message_start", map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"id":            msgID,
				"type":          "message",
				"role":          "assistant",
				"model":         model,
				"content":       []any{},
				"stop_reason":   nil,
				"stop_sequence": nil,
				"usage": map[string]any{
					"input_tokens":  0,
					"output_tokens": 0,
				},
			},
		})
	}

	closeOpenBlock := func() {
		if openBlock < 0 {
			return
		}
		emitEvent("content_block_stop", map[string]any{
			"type":  "content_block_stop",
			"index": openBlock,
		})
		if openBlock == textBlockIdx {
			textBlockIdx = -1
		}
		openBlock = -1
	}

	finishStream := func() {
		if finished {
			return
		}
		finished = true
		ensureStarted()
		closeOpenBlock()
		usageObj := map[string]any{
			"output_tokens": outTok,
		}
		if inTok > 0 {
			uncached := inTok - cachedTok
			if uncached < 0 {
				uncached = 0
			}
			usageObj["input_tokens"] = uncached
		}
		if cachedTok > 0 {
			usageObj["cache_read_input_tokens"] = cachedTok
		}
		emitEvent("message_delta", map[string]any{
			"type": "message_delta",
			"delta": map[string]any{
				"stop_reason":   finishReason,
				"stop_sequence": nil,
			},
			"usage": usageObj,
		})
		emitEvent("message_stop", map[string]any{
			"type": "message_stop",
		})
	}

	scanner := bufio.NewScanner(src)
	scanner.Buffer(make([]byte, 0, 64*1024), maxSSELineBytes)
	for scanner.Scan() {
		rawLine := redactSecretBytes(scanner.Bytes(), secret)
		if observeUpstream != nil {
			withNL := make([]byte, len(rawLine)+1)
			copy(withNL, rawLine)
			withNL[len(rawLine)] = '\n'
			observeUpstream(withNL)
		}
		line := bytes.TrimSpace(rawLine)
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
		if len(data) == 0 {
			continue
		}
		if bytes.Equal(data, []byte("[DONE]")) {
			finishStream()
			break
		}
		if data[0] != '{' {
			continue
		}
		var chunk struct {
			ID      string `json:"id"`
			Model   string `json:"model"`
			Choices []struct {
				FinishReason *string `json:"finish_reason"`
				Delta        struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens        int64 `json:"prompt_tokens"`
				CompletionTokens    int64 `json:"completion_tokens"`
				PromptTokensDetails *struct {
					CachedTokens int64 `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			} `json:"usage"`
		}
		if json.Unmarshal(data, &chunk) != nil {
			continue
		}
		if chunk.ID != "" && !started {
			msgID = chunk.ID
		}
		if model == "" && chunk.Model != "" {
			model = chunk.Model
		}
		if chunk.Usage != nil {
			if chunk.Usage.PromptTokens > 0 {
				inTok = chunk.Usage.PromptTokens
			}
			if chunk.Usage.CompletionTokens > 0 {
				outTok = chunk.Usage.CompletionTokens
			}
			if chunk.Usage.PromptTokensDetails != nil && chunk.Usage.PromptTokensDetails.CachedTokens > 0 {
				cachedTok = chunk.Usage.PromptTokensDetails.CachedTokens
			}
		}
		ensureStarted()
		if len(chunk.Choices) == 0 {
			continue
		}
		ch := chunk.Choices[0]
		if ch.Delta.Content != "" {
			if textBlockIdx < 0 {
				closeOpenBlock()
				textBlockIdx = nextBlockIdx
				nextBlockIdx++
				openBlock = textBlockIdx
				emitEvent("content_block_start", map[string]any{
					"type":          "content_block_start",
					"index":         textBlockIdx,
					"content_block": map[string]any{"type": "text", "text": ""},
				})
			}
			emitEvent("content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": textBlockIdx,
				"delta": map[string]any{"type": "text_delta", "text": ch.Delta.Content},
			})
		}
		for _, tc := range ch.Delta.ToolCalls {
			blkIdx, exists := openToolBlocks[tc.Index]
			if !exists {
				closeOpenBlock()
				blkIdx = nextBlockIdx
				nextBlockIdx++
				openToolBlocks[tc.Index] = blkIdx
				openBlock = blkIdx
				tcID := tc.ID
				if tcID == "" {
					tcID = fmt.Sprintf("toolu_%d", blkIdx)
				}
				emitEvent("content_block_start", map[string]any{
					"type":  "content_block_start",
					"index": blkIdx,
					"content_block": map[string]any{
						"type":  "tool_use",
						"id":    tcID,
						"name":  tc.Function.Name,
						"input": map[string]any{},
					},
				})
			}
			if tc.Function.Arguments != "" {
				emitEvent("content_block_delta", map[string]any{
					"type":  "content_block_delta",
					"index": blkIdx,
					"delta": map[string]any{
						"type":         "input_json_delta",
						"partial_json": tc.Function.Arguments,
					},
				})
			}
		}
		if ch.FinishReason != nil && *ch.FinishReason != "" {
			finishReason = mapOpenAIFinishReason(*ch.FinishReason)
		}
	}
	finishStream()
	return written
}
