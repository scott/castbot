package agentskill

import (
	"encoding/json"
	"strings"

	"github.com/scott/castbot/internal/fence"
)

// Request is the description or starter template a reply asked to save.
type Request struct {
	Description string
	Name        string
	Template    string
}

// Parse returns the reply without one usable fence. ok is false when the
// text has no usable fence. An invalid fence is left in place.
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
		Description string `json:"description"`
		Name        string `json:"name"`
		Template    string `json:"template"`
	}
	if err := json.Unmarshal([]byte(raw), &wire); err != nil {
		return Request{}, false
	}
	desc := strings.TrimSpace(wire.Description)
	tmpl := strings.ToLower(strings.TrimSpace(wire.Template))
	if tmpl == "" && !UsableDescription(desc) {
		return Request{}, false
	}
	if len(tmpl) > 64 {
		return Request{}, false
	}
	return Request{
		Description: desc,
		Name:        strings.TrimSpace(wire.Name),
		Template:    tmpl,
	}, true
}
