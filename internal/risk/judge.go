package risk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"
)

const (
	// SourceModel is a decision from the host judge.
	SourceModel = "model"
	// JudgeTimeout is how long the host waits for one judge call.
	JudgeTimeout  = 3 * time.Second
	judgeArgLimit = 2000
)

var errJudge = errors.New("judge")

// Judge classifies one ambiguous call. An error leaves the Ask card.
type Judge interface {
	Judge(ctx context.Context, call Call) (verdict, reason string, err error)
}

// DecideWith uses the rules first. The judge runs only when the rules
// return ambiguous. A judge error, timeout, or unusable reply stays ambiguous.
func DecideWith(ctx context.Context, call Call, judge Judge) Result {
	result := Decide(call)
	if result.Verdict != Ambiguous || judge == nil || ctx == nil || ctx.Err() != nil {
		return result
	}
	verdict, reason, err := judge.Judge(ctx, call)
	if err != nil || (verdict != Low && verdict != High) || reason == "" {
		return result
	}
	return Result{Verdict: verdict, Reason: reason, Source: SourceModel}
}

// ModelJudge calls an OpenAI-compatible chat endpoint with no tools.
// The key is sent only as a bearer token. Bodies are not logged.
type ModelJudge struct {
	Endpoint string
	APIModel string
	Key      string
	Client   *http.Client
}

type judgeRequest struct {
	Model          string         `json:"model"`
	Messages       []judgeMessage `json:"messages"`
	ResponseFormat judgeFormat    `json:"response_format"`
	Temperature    float64        `json:"temperature"`
	MaxTokens      int            `json:"max_tokens"`
}

type judgeMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type judgeFormat struct {
	Type string `json:"type"`
}

const judgeSystem = "Classify one tool call for CastBot. Return JSON only, with risk set to low or high, and a short reason. low means the call can run. high means a person must approve it. Spending money, deleting data, or changing production is high. Do not repeat the arguments."

func (j ModelJudge) Judge(ctx context.Context, call Call) (string, string, error) {
	endpoint := strings.TrimSpace(j.Endpoint)
	model := strings.TrimSpace(j.APIModel)
	key := strings.TrimSpace(j.Key)
	if endpoint == "" || model == "" || strings.ContainsAny(endpoint, " \t\r\n") {
		return "", "", errJudge
	}
	args := strings.TrimSpace(call.Args)
	if len(args) > judgeArgLimit {
		return "", "", errJudge
	}
	if key != "" && (strings.Contains(endpoint, key) || strings.Contains(args, key) || strings.Contains(call.Tool, key)) {
		return "", "", errJudge
	}
	if args == "" {
		args = "none"
	}
	connection := strings.TrimSpace(call.Connection)
	if connection == "" {
		connection = "none"
	}
	payload, err := json.Marshal(judgeRequest{
		Model: model,
		Messages: []judgeMessage{
			{Role: "system", Content: judgeSystem},
			{Role: "user", Content: "tool: " + strings.TrimSpace(call.Tool) + "\nconnection: " + connection + "\narguments:\n" + args},
		},
		ResponseFormat: judgeFormat{Type: "json_object"},
		MaxTokens:      80,
	})
	if err != nil {
		return "", "", errJudge
	}
	if ctx == nil {
		return "", "", errJudge
	}
	ctx, cancel := context.WithTimeout(ctx, JudgeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", "", errJudge
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	client := j.Client
	if client == nil {
		client = &http.Client{
			Timeout: JudgeTimeout + time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	res, err := client.Do(req)
	if err != nil {
		return "", "", errJudge
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 32<<10))
	if err != nil || res.StatusCode < 200 || res.StatusCode >= 300 {
		return "", "", errJudge
	}
	if key != "" && bytes.Contains(raw, []byte(key)) {
		return "", "", errJudge
	}
	verdict, reason, ok := parseJudge(raw)
	if !ok {
		return "", "", errJudge
	}
	return verdict, reason, nil
}

func parseJudge(raw []byte) (string, string, bool) {
	var wrap struct {
		Choices []struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(raw, &wrap) != nil || len(wrap.Choices) == 0 {
		return "", "", false
	}
	text := judgeContent(wrap.Choices[0].Message.Content)
	var body struct {
		Risk   string `json:"risk"`
		Reason string `json:"reason"`
	}
	if json.Unmarshal([]byte(text), &body) != nil {
		start := strings.Index(text, "{")
		end := strings.LastIndex(text, "}")
		if start < 0 || end <= start || json.Unmarshal([]byte(text[start:end+1]), &body) != nil {
			return "", "", false
		}
	}
	verdict := strings.ToLower(strings.TrimSpace(body.Risk))
	if verdict != Low && verdict != High {
		return "", "", false
	}
	reason, ok := cleanJudgeReason(body.Reason)
	if !ok {
		return "", "", false
	}
	return verdict, reason, true
}

func judgeContent(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	if raw[0] == '"' {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			return strings.TrimSpace(text)
		}
	}
	return strings.TrimSpace(string(raw))
}

func cleanJudgeReason(reason string) (string, bool) {
	reason = strings.Join(strings.Fields(reason), " ")
	if reason == "" || len(reason) > 160 {
		return "", false
	}
	for _, r := range reason {
		if r > 127 {
			return "", false
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ' || r == ',' || r == '-' || r == '\'' {
			continue
		}
		return "", false
	}
	return reason, true
}
