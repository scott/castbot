package docstool

import (
	"encoding/json"
	"strings"

	"github.com/scott/castbot/internal/fence"
)

// Request is one documentation lookup asked for via a castbot-docs fence.
type Request struct {
	Tool     string
	Category string
	Query    string
	Slug     string
	Section  string
	Limit    int
}

// Parse extracts the first usable castbot-docs fence from body.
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
		Tool     string `json:"tool"`
		Category string `json:"category"`
		Query    string `json:"query"`
		Slug     string `json:"slug"`
		Section  string `json:"section"`
		Limit    int    `json:"limit"`
	}
	if err := json.Unmarshal([]byte(raw), &wire); err != nil {
		return Request{}, false
	}
	req := Request{
		Tool:     strings.TrimSpace(wire.Tool),
		Category: strings.TrimSpace(wire.Category),
		Query:    strings.TrimSpace(wire.Query),
		Slug:     strings.TrimSpace(wire.Slug),
		Section:  strings.TrimSpace(wire.Section),
		Limit:    wire.Limit,
	}
	if req.Tool == "" || req.Tool == PlaceholderTool || !Known(req.Tool) {
		return Request{}, false
	}
	switch req.Tool {
	case ToolList:
		req.Query = ""
		req.Slug = ""
		req.Section = ""
		req.Limit = 0
	case ToolSearch:
		if req.Query == "" || req.Query == PlaceholderQuery {
			return Request{}, false
		}
		req.Category = ""
		req.Slug = ""
		req.Section = ""
	case ToolRead:
		if req.Slug == "" || req.Slug == PlaceholderSlug {
			return Request{}, false
		}
		req.Category = ""
		req.Query = ""
		req.Limit = 0
	}
	return req, true
}
