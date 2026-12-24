package risk

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"unicode"
)

// SpoofReport describes suspicious Unicode, bidirectional, invisible, control,
// or mixed-script confusable characters found in an approval request.
type SpoofReport struct {
	Detected   bool
	Bidi       bool
	Invisible  bool
	Control    bool
	Confusable bool
	Categories []string
	Summary    string
}

// DetectSpoofing scans a tool name and one or more argument/path/URL inputs
// (including decoded JSON string values) for bidi overrides/isolates/marks,
// invisible zero-width characters, dangerous control characters, and
// mixed-script or confusable non-ASCII characters.
func DetectSpoofing(tool string, inputs ...string) SpoofReport {
	var r SpoofReport
	if tool != "" {
		scanSpoofText(&r, tool, true)
	}
	for _, raw := range inputs {
		if raw == "" {
			continue
		}
		scanSpoofText(&r, raw, false)
		// Also decode JSON strings so escaped sequences like \u202e, \u200b,
		// \u001b, or \r inside JSON arguments are detected.
		var parsed any
		if json.Unmarshal([]byte(raw), &parsed) == nil {
			scanSpoofJSON(&r, parsed)
		}
	}
	r.Detected = r.Bidi || r.Invisible || r.Control || r.Confusable
	if !r.Detected {
		return r
	}
	if r.Bidi {
		r.Categories = append(r.Categories, "bidirectional control characters")
	}
	if r.Invisible {
		r.Categories = append(r.Categories, "invisible zero-width characters")
	}
	if r.Control {
		r.Categories = append(r.Categories, "non-printable control characters")
	}
	if r.Confusable {
		r.Categories = append(r.Categories, "mixed-script or confusable characters")
	}
	r.Summary = "Contains " + joinList(r.Categories) + ". Inspect the escaped markers below before approving."
	return r
}

func scanSpoofJSON(r *SpoofReport, v any) {
	switch x := v.(type) {
	case string:
		scanSpoofText(r, x, false)
	case []any:
		for _, item := range x {
			scanSpoofJSON(r, item)
		}
	case map[string]any:
		for k, val := range x {
			scanSpoofText(r, k, true)
			scanSpoofJSON(r, val)
		}
	}
}

func scanSpoofText(r *SpoofReport, s string, strictASCII bool) {
	for _, ch := range s {
		if isBidiRune(ch) {
			r.Bidi = true
		} else if isInvisibleRune(ch) {
			r.Invisible = true
		} else if isDangerousControlRune(ch) {
			r.Control = true
		} else if strictASCII && ch > 0x7F {
			r.Confusable = true
		} else if isConfusableNonASCII(ch) {
			r.Confusable = true
		}
	}
	if hasMixedScriptToken(s) || hasNonASCIIURLHost(s) {
		r.Confusable = true
	}
}

// isBidiRune matches Unicode bidirectional override, isolate, and mark runes.
func isBidiRune(r rune) bool {
	return (r >= 0x202A && r <= 0x202E) || // LRE, RLE, PDF, LRO, RLO
		(r >= 0x2066 && r <= 0x2069) || // LRI, RLI, FSI, PDI
		r == 0x200E || r == 0x200F || // LRM, RLM
		r == 0x061C // ALM
}

// isInvisibleRune matches zero-width, soft hyphen, BOM, tag, filler, and
// invisible separator/operator characters.
func isInvisibleRune(r rune) bool {
	switch {
	case r >= 0x200B && r <= 0x200D: // ZWSP, ZWNJ, ZWJ
		return true
	case r == 0xFEFF || r == 0x00AD || r == 0x034F || r == 0x180E:
		return true
	case r >= 0x2060 && r <= 0x2064: // Word Joiner, invisible operators
		return true
	case r == 0x2028 || r == 0x2029: // Line / paragraph separator
		return true
	case r == 0x115F || r == 0x1160 || r == 0x3164 || r == 0xFFA0: // Hangul fillers
		return true
	case r >= 0xFE00 && r <= 0xFE0F: // Variation selectors
		return true
	case r >= 0xE0000 && r <= 0xE007F: // Unicode tag characters
		return true
	case r >= 0xE0100 && r <= 0xE01EF: // Variation selectors supplement
		return true
	default:
		return false
	}
}

// isDangerousControlRune matches C0 controls (except tab and LF), DEL, and C1 controls.
func isDangerousControlRune(r rune) bool {
	if r >= 0x00 && r <= 0x1F {
		return r != '\t' && r != '\n'
	}
	return r == 0x7F || (r >= 0x80 && r <= 0x9F)
}

// isConfusableNonASCII matches fullwidth ASCII variants, mathematical
// alphanumeric lookalikes, and non-ASCII space lookalikes.
func isConfusableNonASCII(r rune) bool {
	switch {
	case r >= 0xFF01 && r <= 0xFF5E: // Fullwidth ASCII
		return true
	case r == 0x3000 || r == 0x00A0 || (r >= 0x2000 && r <= 0x200A) || r == 0x202F || r == 0x205F:
		return true
	case r >= 0x1D400 && r <= 0x1D7FF: // Mathematical alphanumeric symbols
		return true
	default:
		return false
	}
}

func isTokenDelim(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '/', '\\', ':', '@', '?', '#', '&', '=', ';', '|',
		'\'', '"', '`', '(', ')', '[', ']', '{', '}', ',', '<', '>':
		return true
	}
	return false
}

func hasMixedScriptToken(s string) bool {
	for _, tok := range strings.FieldsFunc(s, isTokenDelim) {
		if tokenIsMixedScript(tok) {
			return true
		}
	}
	return false
}

func tokenIsMixedScript(tok string) bool {
	hasLatin := false
	hasCyrillic := false
	hasGreek := false
	for _, r := range tok {
		switch {
		case unicode.Is(unicode.Latin, r):
			hasLatin = true
		case unicode.Is(unicode.Cyrillic, r):
			hasCyrillic = true
		case unicode.Is(unicode.Greek, r):
			hasGreek = true
		}
	}
	return (hasLatin && (hasCyrillic || hasGreek)) || (hasCyrillic && hasGreek)
}

func hasNonASCIIURLHost(s string) bool {
	for _, field := range strings.Fields(s) {
		trimmed := strings.Trim(field, `"'<>()[]{},;`)
		low := strings.ToLower(trimmed)
		if !strings.HasPrefix(low, "http://") && !strings.HasPrefix(low, "https://") {
			continue
		}
		u, err := url.Parse(trimmed)
		if err != nil || u == nil {
			continue
		}
		host := u.Hostname()
		for _, r := range host {
			if r > 0x7F {
				return true
			}
		}
	}
	return false
}

// RevealSpoofing replaces bidi, invisible, and non-printable control characters
// with explicit <U+XXXX> markers and annotates mixed-script or confusable
// non-ASCII characters so hidden spoofing is immediately visible to reviewers.
func RevealSpoofing(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s) + 16)

	// Identify token ranges that are mixed-script or non-ASCII URL hosts so we
	// annotate Cyrillic/Greek homoglyphs inside them without cluttering normal
	// single-script text.
	runes := []rune(s)
	mixedMask := make([]bool, len(runes))
	markToken := func(start, end int) {
		if start >= end {
			return
		}
		tok := string(runes[start:end])
		if tokenIsMixedScript(tok) {
			for i := start; i < end; i++ {
				if runes[i] > 0x7F {
					mixedMask[i] = true
				}
			}
		}
	}
	tokStart := 0
	for i, r := range runes {
		if isTokenDelim(r) {
			markToken(tokStart, i)
			tokStart = i + 1
		}
	}
	markToken(tokStart, len(runes))

	// Also mark non-ASCII runes inside URL hostnames.
	lower := strings.ToLower(s)
	for _, scheme := range []string{"http://", "https://"} {
		off := 0
		for {
			idx := strings.Index(lower[off:], scheme)
			if idx < 0 {
				break
			}
			hostByteStart := off + idx + len(scheme)
			hostByteEnd := hostByteStart
			for hostByteEnd < len(s) {
				c := s[hostByteEnd]
				if c == '/' || c == '?' || c == '#' || c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '"' || c == '\'' || c == ')' || c == '>' {
					break
				}
				hostByteEnd++
			}
			// Map byte range to rune indices.
			rStart := len([]rune(s[:hostByteStart]))
			rEnd := len([]rune(s[:hostByteEnd]))
			for i := rStart; i < rEnd && i < len(mixedMask); i++ {
				if runes[i] > 0x7F {
					mixedMask[i] = true
				}
			}
			off = hostByteEnd
		}
	}

	for i, r := range runes {
		switch {
		case isBidiRune(r) || isInvisibleRune(r) || isDangerousControlRune(r):
			fmt.Fprintf(&b, "<U+%04X>", r)
		case isConfusableNonASCII(r) || mixedMask[i]:
			b.WriteRune(r)
			fmt.Fprintf(&b, "<U+%04X>", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func joinList(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	case 2:
		return items[0] + " and " + items[1]
	default:
		return strings.Join(items[:len(items)-1], ", ") + ", and " + items[len(items)-1]
	}
}
