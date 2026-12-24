package memorytool

import (
	"encoding/json"
	"strings"

	"github.com/scott/castbot/internal/fence"
)

// Request is one memory or workspace knowledge lookup asked for via a
// castbot-memory fence.
type Request struct {
	Tool  string
	Query string
	Slug  string
	Limit int
}

// Parse extracts the first usable castbot-memory fence from body.
func Parse(body string) (visible string, req Request, ok bool) {
	for _, blk := range fence.Find(body, Fence) {
		parsed, good := decodeFence(strings.TrimSpace(blk.Body))
		if !good {
			continue
		}
		visible = strings.TrimSpace(body[:blk.Start] + body[blk.End:])
		return visible, parsed, true
	}
	return body, Request{}, false
}

func decodeFence(raw string) (Request, bool) {
	var wire struct {
		Tool  string `json:"tool"`
		Query string `json:"query"`
		Slug  string `json:"slug"`
		Limit int    `json:"limit"`
	}
	if err := json.Unmarshal([]byte(raw), &wire); err != nil {
		return Request{}, false
	}
	req := Request{
		Tool:  strings.TrimSpace(wire.Tool),
		Query: strings.TrimSpace(wire.Query),
		Slug:  strings.TrimSpace(wire.Slug),
		Limit: wire.Limit,
	}
	if req.Tool == "" || req.Tool == PlaceholderTool || !Known(req.Tool) {
		return Request{}, false
	}
	switch req.Tool {
	case ToolListKnowledge:
		req.Query = ""
		req.Slug = ""
		req.Limit = 0
	case ToolSearchMemory, ToolSearchKnowledge:
		if req.Query == "" || req.Query == PlaceholderQuery {
			return Request{}, false
		}
		req.Slug = ""
	case ToolReadKnowledge:
		if req.Slug == "" || req.Slug == PlaceholderSlug {
			return Request{}, false
		}
		req.Query = ""
		req.Limit = 0
	}
	return req, true
}
