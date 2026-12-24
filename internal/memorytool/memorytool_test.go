package memorytool

import (
	"strings"
	"testing"
)

func TestApplyAndInstructions(t *testing.T) {
	in := "name: alpha\nharness:\n  permissions:\n    bash: ask\n"
	out := Apply(in)
	if !strings.Contains(out, "name: "+SkillName) {
		t.Fatalf("missing skill entry:\n%s", out)
	}
	for _, spec := range Specs() {
		if !strings.Contains(out, spec.Name+": always-allow") {
			t.Fatalf("missing permission for %s:\n%s", spec.Name, out)
		}
	}
	// Idempotent second call.
	out2 := Apply(out)
	if strings.Count(out2, "path: "+SkillDir) != 1 {
		t.Fatalf("duplicate skill entry:\n%s", out2)
	}
	inst := Instructions("Base instructions.")
	if !strings.Contains(inst, Heading) {
		t.Fatalf("missing heading")
	}
	if Instructions(inst) != inst {
		t.Fatalf("Instructions not idempotent")
	}
}

func TestParseFence(t *testing.T) {
	body := "Looking that up.\n\n```castbot-memory\n{\"tool\":\"search_memory\",\"query\":\"deploy checklist\",\"limit\":5}\n```\n"
	visible, req, ok := Parse(body)
	if !ok {
		t.Fatalf("expected fence match")
	}
	if visible != "Looking that up." {
		t.Fatalf("visible = %q", visible)
	}
	if req.Tool != ToolSearchMemory || req.Query != "deploy checklist" || req.Limit != 5 {
		t.Fatalf("unexpected req: %+v", req)
	}

	placeholder := "```castbot-memory\n{\"tool\":\"search_memory\",\"query\":\"QUERY\"}\n```"
	if _, _, ok := Parse(placeholder); ok {
		t.Fatalf("placeholder query should be rejected")
	}
}
