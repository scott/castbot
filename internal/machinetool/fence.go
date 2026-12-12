package machinetool

import (
	"encoding/json"
	"strings"

	"github.com/scott/castbot/internal/fence"
)

// Request is one machine change asked for in a reply.
type Request struct {
	Action string
}

// Parse returns the reply without one usable fence. ok is false when the
// text has no usable fence. An invalid fence, or a fence that still has
// ACTION, is left in place.
func Parse(body string) (visible string, req Request, ok bool) {
	for _, blk := range fence.Find(body, Fence) {
		raw := strings.TrimSpace(blk.Body)
		parsed, good := decodeFence(raw)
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
		Action string `json:"action"`
	}
	if err := json.Unmarshal([]byte(raw), &wire); err != nil {
		return Request{}, false
	}
	req := Request{Action: strings.TrimSpace(wire.Action)}
	if req.Action == "" || req.Action == PlaceholderAction || !Known(req.Action) {
		return Request{}, false
	}
	return req, true
}
