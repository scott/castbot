package chattool

import "strings"

// EmojiChoice is one allowed emoji reply option shown in the UI and accepted
// by the react_message tool and emoji reply endpoints.
type EmojiChoice struct {
	Emoji string
	Code  string
	Label string
}

var emojiChoices = []EmojiChoice{
	{Emoji: "👍", Code: "thumbs_up", Label: "Thumbs up"},
	{Emoji: "👎", Code: "thumbs_down", Label: "Thumbs down"},
	{Emoji: "❤️", Code: "heart", Label: "Heart"},
	{Emoji: "🎉", Code: "celebrate", Label: "Celebrate"},
	{Emoji: "👀", Code: "eyes", Label: "Eyes"},
	{Emoji: "🤔", Code: "thinking", Label: "Thinking"},
}

var emojiAliases = map[string]string{
	"👍":           "👍",
	"thumbs_up":   "👍",
	"thumbsup":    "👍",
	"thumbs up":   "👍",
	"+1":          "👍",
	"ok":          "👍",
	"👎":           "👎",
	"thumbs_down": "👎",
	"thumbsdown":  "👎",
	"thumbs down": "👎",
	"-1":          "👎",
	"❤️":          "❤️",
	"❤":           "❤️",
	"heart":       "❤️",
	"love":        "❤️",
	"🎉":           "🎉",
	"celebrate":   "🎉",
	"tada":        "🎉",
	"party":       "🎉",
	"👀":           "👀",
	"eyes":        "👀",
	"look":        "👀",
	"looking":     "👀",
	"🤔":           "🤔",
	"thinking":    "🤔",
	"think":       "🤔",
	"hmm":         "🤔",
}

// EmojiChoices returns a copy of the curated emoji reply palette.
func EmojiChoices() []EmojiChoice {
	out := make([]EmojiChoice, len(emojiChoices))
	copy(out, emojiChoices)
	return out
}

// NormalizeEmoji validates an emoji glyph or short alias and returns the
// canonical emoji string.
func NormalizeEmoji(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	if canonical, ok := emojiAliases[trimmed]; ok {
		return canonical, true
	}
	lower := strings.ToLower(strings.Trim(trimmed, ":"))
	if canonical, ok := emojiAliases[lower]; ok {
		return canonical, true
	}
	return "", false
}

// EmojiLabel returns the accessible label for an allowed emoji, or an empty
// string if the emoji is not in the palette.
func EmojiLabel(raw string) string {
	canonical, ok := NormalizeEmoji(raw)
	if !ok {
		return ""
	}
	for _, choice := range emojiChoices {
		if choice.Emoji == canonical {
			return choice.Label
		}
	}
	return ""
}

// IsSingleEmoji reports whether text consists solely of one allowed emoji
// glyph (with optional surrounding whitespace).
func IsSingleEmoji(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	for _, choice := range emojiChoices {
		if trimmed == choice.Emoji || (choice.Emoji == "❤️" && trimmed == "❤") {
			return true
		}
	}
	return false
}
