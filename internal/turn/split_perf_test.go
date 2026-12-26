package turn

import (
	"strings"
	"testing"
)

func TestSplitterHasTextBeatCountAndLongBacktickLine(t *testing.T) {
	var s Splitter
	if s.HasText() || s.BeatCount() != 0 {
		t.Fatalf("empty splitter: hasText=%v beats=%d", s.HasText(), s.BeatCount())
	}
	s.Add("   \n\t ")
	if s.HasText() {
		t.Fatal("whitespace-only splitter reported HasText")
	}
	s.Add("Checking files.")
	if !s.HasText() {
		t.Fatal("expected HasText after text")
	}
	s.Add("Done with check.")
	s.Flush()
	if s.BeatCount() != len(s.Beats()) || s.BeatCount() != 1 {
		t.Fatalf("beatCount=%d beats=%v", s.BeatCount(), s.Beats())
	}

	// Verify O(1) backtick parity tracking matches inline code and resets across newlines.
	var code Splitter
	longLine := "`" + strings.Repeat("a", 8000) + ". Still inside code.` "
	code.Add(longLine)
	code.Add("Outside code now.")
	code.Flush()
	if code.BeatCount() != 0 {
		t.Fatalf("expected inline code not to split: beats=%v", code.Beats())
	}
	if !strings.Contains(code.Answer(), "Still inside code.") {
		t.Fatalf("unexpected answer: %q", code.Answer())
	}
}
