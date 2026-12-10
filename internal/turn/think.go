package turn

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	headingJammed = regexp.MustCompile(`([.!?:])\s+(#{1,6}\s+\S)`)
	listJammed    = regexp.MustCompile(`([.!?])\s+([-*+]\s+\S)`)
	inlineCode    = regexp.MustCompile("`[^`]+`")
	inlineLink    = regexp.MustCompile(`!\[[^\]]*\]\([^)]+\)|\[[^\]]+\]\([^)]+\)`)
	inlineStrong  = regexp.MustCompile(`\*\*[^*\n]+\*\*|__[^_\n]+__`)
	inlineEm      = regexp.MustCompile(`(?:^|[^*])\*[^*\s][^*\n]*\*(?:[^*]|$)|(?:^|[^_])_[^_\s][^_\n]*_(?:[^_]|$)`)
	inlineStrike  = regexp.MustCompile(`~~[^~\n]+~~`)
)

// Thinking reports short progress mutterings that can stay collapsed.
// A line with markdown is never thinking. Useful narration stays visible too.
func Thinking(line string) bool {
	s := strings.TrimSpace(line)
	if s == "" {
		return true
	}
	// Definite rule: markdown is never hidden.
	if HasMarkup(s) {
		return false
	}
	if len(s) > 120 || sentenceCount(s) >= 2 {
		return false
	}
	lower := strings.ToLower(s)
	for _, prefix := range []string{
		"let me ", "let's ", "lets ", "looking at ", "looking for ", "checking ",
		"okay", "ok.", "ok!", "one sec", "one moment", "hang on",
		"working on", "i'll check", "i will check", "searching ",
		"give me a ",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// HasMarkup reports block or inline markdown. Any hit means the line stays shown.
func HasMarkup(s string) bool {
	if strings.Contains(s, "```") || strings.Contains(s, "~~~") || strings.Contains(s, "\n\n") {
		return true
	}
	if headingJammed.MatchString(s) {
		return true
	}
	if inlineCode.MatchString(s) || inlineLink.MatchString(s) || inlineStrong.MatchString(s) || inlineStrike.MatchString(s) || inlineEm.MatchString(s) {
		return true
	}
	for _, line := range strings.Split(s, "\n") {
		trim := strings.TrimLeft(line, " \t")
		if trim == "" {
			continue
		}
		if strings.HasPrefix(trim, "#") || strings.HasPrefix(trim, "> ") || trim == ">" {
			return true
		}
		if strings.HasPrefix(trim, "- ") || strings.HasPrefix(trim, "* ") || strings.HasPrefix(trim, "+ ") {
			return true
		}
		if len(trim) >= 3 && unicode.IsDigit(rune(trim[0])) {
			i := 1
			for i < len(trim) && unicode.IsDigit(rune(trim[i])) {
				i++
			}
			if i < len(trim) && (trim[i] == '.' || trim[i] == ')') && i+1 < len(trim) && trim[i+1] == ' ' {
				return true
			}
		}
	}
	return false
}

// RestoreMarkup inserts breaks before headings or lists jammed after punctuation.
func RestoreMarkup(s string) string {
	s = headingJammed.ReplaceAllString(s, "$1\n\n$2")
	s = listJammed.ReplaceAllString(s, "$1\n\n$2")
	return s
}

func sentenceCount(s string) int {
	n := 0
	for _, r := range s {
		if r == '.' || r == '!' || r == '?' {
			n++
		}
	}
	return n
}
