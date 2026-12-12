// Package fence finds top-level CommonMark fenced code blocks matching a
// specific language tag. It ignores inline backticks, blockquotes, indented
// blocks, and fences nested inside outer backtick or tilde code blocks.
package fence

import "strings"

// Block is one matched top-level fenced block inside the source string.
// Start and End are byte offsets covering the full block including its
// opening and closing fence lines.
type Block struct {
	Start int
	End   int
	Body  string
}

// Find returns all top-level 3-backtick fenced blocks whose info string
// equals tag. Any block nested inside an outer backtick or tilde code fence,
// inside a blockquote, indented, or occurring mid-line is ignored.
func Find(src, tag string) []Block {
	var out []Block
	inFence := false
	var fenceChar byte
	fenceLen := 0
	matched := false
	blockStart := 0
	innerStart := 0

	pos := 0
	for pos < len(src) {
		lineStart := pos
		nl := strings.IndexByte(src[pos:], '\n')
		var lineEnd, nextPos int
		if nl < 0 {
			lineEnd = len(src)
			nextPos = len(src)
		} else {
			lineEnd = pos + nl
			nextPos = lineEnd + 1
		}
		line := strings.TrimSuffix(src[lineStart:lineEnd], "\r")

		if !inFence {
			ch, n, rest, ok := openFence(line)
			if ok {
				inFence = true
				fenceChar = ch
				fenceLen = n
				matched = ch == '`' && n == 3 && strings.TrimSpace(rest) == tag
				blockStart = lineStart
				innerStart = nextPos
			}
		} else {
			if closeFence(line, fenceChar, fenceLen) {
				if matched {
					innerEnd := lineStart
					if innerEnd < innerStart {
						innerEnd = innerStart
					}
					out = append(out, Block{
						Start: blockStart,
						End:   lineEnd,
						Body:  src[innerStart:innerEnd],
					})
				}
				inFence = false
				matched = false
			}
		}
		pos = nextPos
	}
	return out
}

func openFence(line string) (byte, int, string, bool) {
	if len(line) < 3 {
		return 0, 0, "", false
	}
	ch := line[0]
	if ch != '`' && ch != '~' {
		return 0, 0, "", false
	}
	n := 0
	for n < len(line) && line[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, "", false
	}
	rest := line[n:]
	// CommonMark forbids backticks in the info string of a backtick code fence.
	if ch == '`' && strings.IndexByte(rest, '`') >= 0 {
		return 0, 0, "", false
	}
	return ch, n, rest, true
}

func closeFence(line string, ch byte, minLen int) bool {
	if len(line) < minLen || line[0] != ch {
		return false
	}
	n := 0
	for n < len(line) && line[n] == ch {
		n++
	}
	if n < minLen {
		return false
	}
	return strings.TrimSpace(line[n:]) == ""
}
