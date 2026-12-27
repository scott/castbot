package chattool

import (
	"encoding/json"
	"strings"

	"github.com/scott/castbot/internal/fence"
)

// Fields is one chat action. Thread empty means the only match.
type Fields struct {
	Action string
	Thread string
	Emoji  string
}

// Parse returns the reply without one usable fence. ok is false when the
// text has no usable fence. An invalid fence, or a fence that still has the
// sample thread, is left in place.
func Parse(body string) (visible string, fields Fields, ok bool) {
	for _, blk := range fence.Find(body, Fence) {
		raw := strings.TrimSpace(blk.Body)
		parsed, good := decodeFence(raw)
		if !good {
			continue
		}
		visible = strings.TrimSpace(body[:blk.Start] + body[blk.End:])
		return visible, parsed, true
	}
	return body, Fields{}, false
}

func decodeFence(raw string) (Fields, bool) {
	var wire struct {
		Action string  `json:"action"`
		Thread *string `json:"thread"`
		Emoji  *string `json:"emoji"`
	}
	if err := json.Unmarshal([]byte(raw), &wire); err != nil {
		return Fields{}, false
	}
	action := strings.TrimSpace(wire.Action)
	if !Known(action) {
		return Fields{}, false
	}
	thread := ""
	if wire.Thread != nil {
		thread = strings.TrimSpace(*wire.Thread)
		if thread == PlaceholderThread {
			return Fields{}, false
		}
	}
	if action == ToolOpen && thread == "" {
		return Fields{}, false
	}
	emoji := ""
	if wire.Emoji != nil {
		trimmed := strings.TrimSpace(*wire.Emoji)
		if trimmed == PlaceholderEmoji {
			return Fields{}, false
		}
		if trimmed != "" {
			norm, ok := NormalizeEmoji(trimmed)
			if !ok {
				return Fields{}, false
			}
			emoji = norm
		}
	}
	if action == ToolReact && emoji == "" {
		return Fields{}, false
	}
	return Fields{Action: action, Thread: thread, Emoji: emoji}, true
}
