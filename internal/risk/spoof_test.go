package risk

import (
	"strings"
	"testing"
)

func TestDetectSpoofingAndReveal(t *testing.T) {
	t.Run("clean inputs", func(t *testing.T) {
		for _, tc := range []struct {
			tool string
			args string
		}{
			{"bash", `{"command":"go test ./..."}`},
			{"write_file", `{"file_path":"docs/readme.md","content":"Hello café and 日本語\nLine 2\tindented"}`},
			{"web_fetch", `{"url":"https://docs.python.org/3/"}`},
		} {
			rep := DetectSpoofing(tc.tool, tc.args)
			if rep.Detected {
				t.Errorf("false positive for %s %s: %+v", tc.tool, tc.args, rep)
			}
		}
	})

	t.Run("bidi overrides and isolates", func(t *testing.T) {
		for _, r := range []rune{0x202A, 0x202E, 0x2066, 0x2069, 0x200E, 0x200F, 0x061C} {
			cmd := "cat safe" + string(r) + "txt.sh"
			rep := DetectSpoofing("bash", `{"command":"`+cmd+`"}`)
			if !rep.Detected || !rep.Bidi {
				t.Errorf("missed bidi U+%04X: %+v", r, rep)
			}
			shown := RevealSpoofing(cmd)
			if !strings.Contains(shown, "<U+") {
				t.Errorf("RevealSpoofing did not mark U+%04X: %q", r, shown)
			}
		}
		// JSON-escaped \u202e inside arguments must also be detected.
		rep := DetectSpoofing("bash", `{"command":"echo \u202e evil"}`)
		if !rep.Detected || !rep.Bidi {
			t.Fatalf("missed JSON-escaped bidi: %+v", rep)
		}
	})

	t.Run("invisible and zero-width characters", func(t *testing.T) {
		for _, r := range []rune{0x200B, 0x200C, 0x200D, 0xFEFF, 0x00AD, 0x2060} {
			arg := "r" + string(r) + "m -rf /"
			rep := DetectSpoofing("bash", `{"command":"`+arg+`"}`)
			if !rep.Detected || !rep.Invisible {
				t.Errorf("missed invisible U+%04X: %+v", r, rep)
			}
			shown := RevealSpoofing(arg)
			if !strings.Contains(shown, "<U+") {
				t.Errorf("RevealSpoofing did not mark U+%04X: %q", r, shown)
			}
		}
	})

	t.Run("control characters CR and ANSI ESC", func(t *testing.T) {
		crCmd := "rm -rf /\rls -la"
		rep := DetectSpoofing("bash", crCmd)
		if !rep.Detected || !rep.Control {
			t.Fatalf("missed CR: %+v", rep)
		}
		if got := RevealSpoofing(crCmd); !strings.Contains(got, "<U+000D>") {
			t.Fatalf("RevealSpoofing CR: %q", got)
		}
		escJSON := `{"command":"ls \u001b[2Krm -rf /"}`
		rep = DetectSpoofing("bash", escJSON)
		if !rep.Detected || !rep.Control {
			t.Fatalf("missed JSON-escaped ESC: %+v", rep)
		}
		if got := RevealSpoofing("ls \x1b[31mhi"); !strings.Contains(got, "<U+001B>") {
			t.Fatalf("RevealSpoofing ESC: %q", got)
		}
	})

	t.Run("mixed-script and IDN homoglyphs", func(t *testing.T) {
		// Cyrillic small 'a' (U+0430) inside Latin token
		mixed := "c\u0430t README.md"
		rep := DetectSpoofing("bash", `{"command":"`+mixed+`"}`)
		if !rep.Detected || !rep.Confusable {
			t.Fatalf("missed mixed-script command: %+v", rep)
		}
		if got := RevealSpoofing(mixed); !strings.Contains(got, "<U+0430>") {
			t.Fatalf("RevealSpoofing mixed-script: %q", got)
		}

		// Non-ASCII URL host (Cyrillic 'i' U+0456 in github.com)
		idn := "https://g\u0456thub.com/owner/repo"
		rep = DetectSpoofing("web_fetch", `{"url":"`+idn+`"}`)
		if !rep.Detected || !rep.Confusable {
			t.Fatalf("missed IDN URL host: %+v", rep)
		}
		if got := RevealSpoofing(idn); !strings.Contains(got, "<U+0456>") {
			t.Fatalf("RevealSpoofing IDN: %q", got)
		}

		// Non-ASCII in tool name
		rep = DetectSpoofing("re\u0430d", `{}`)
		if !rep.Detected || !rep.Confusable {
			t.Fatalf("missed non-ASCII tool name: %+v", rep)
		}
	})

	t.Run("risk.Decide escalates spoofed calls to High", func(t *testing.T) {
		// Even normally Low tools like read, write_file, or ls must escalate to High!
		cases := []Call{
			{Tool: "read", Args: `{"file_path":"notes\u202etxt.md"}`},
			{Tool: "write_file", Args: `{"file_path":"src/a\u200bb.go","content":"ok"}`},
			{Tool: "bash", Args: `{"command":"ls \u001b[2Krm -rf /"}`},
			{Tool: "bash", Args: `{"command":"ls\rrm -rf /"}`},
			{Tool: "web_fetch", Args: `{"url":"https://g\u0456thub.com/"}`},
		}
		for _, c := range cases {
			res := Decide(c)
			if res.Verdict != High || res.Source != SourceRule {
				t.Errorf("Decide(%+v) = %+v, want High", c, res)
			}
		}
	})
}
