package skillapply

import (
	"strings"
	"testing"
)

func TestApplyAddsSkillAndPermissions(t *testing.T) {
	s := Skill{
		Name:    "demo",
		Summary: "Demo skill",
		Dir:     "/workspace/skills/demo",
		Tools:   []string{"demo_read", "demo_write"},
	}

	out := Apply("name: Bot\n", s)
	for _, want := range []string{
		"name: demo",
		"description: Demo skill",
		"path: /workspace/skills/demo",
		"demo_read: always-allow",
		"demo_write: always-allow",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}

	// Idempotent when applied twice and replaces scalar skill entries.
	scalarInput := "name: Bot\nskills:\n  - other\n  - demo\n"
	out2 := Apply(scalarInput, s)
	if strings.Count(out2, "name: demo") != 1 || !strings.Contains(out2, "- other") {
		t.Fatalf("unexpected scalar replacement:\n%s", out2)
	}

	// Converts mapping skills block to sequence.
	mapInput := "name: Bot\nskills:\n  other: true\n  demo: true\n"
	out3 := Apply(mapInput, s)
	if strings.Count(out3, "name: demo") != 1 || !strings.Contains(out3, "- other") {
		t.Fatalf("unexpected map conversion:\n%s", out3)
	}

	// Rejects invalid YAML, aliases, and non-mapping roots unchanged.
	for _, raw := range []string{
		"",
		"   ",
		"a: &a\n  x: 1\nb: *a\n",
		"- item1\n- item2\n",
		"not: [valid: yaml",
	} {
		if got := Apply(raw, s); got != raw {
			t.Fatalf("Apply(%q) mutated output to %q", raw, got)
		}
	}
}
