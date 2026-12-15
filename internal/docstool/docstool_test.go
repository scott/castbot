package docstool

import (
	"strings"
	"testing"
)

func TestApplyAndInstructions(t *testing.T) {
	baseYAML := "name: CastBot\nbrain:\n  model: xai/grok-4.7\n"
	out := Apply(baseYAML)
	for _, want := range []string{"name: docs", "path: skills/docs", "list_docs: always-allow", "search_docs: always-allow", "read_doc: always-allow"} {
		if !strings.Contains(out, want) {
			t.Errorf("Apply missing %q:\n%s", want, out)
		}
	}
	// Idempotent.
	out2 := Apply(out)
	if strings.Count(out2, "path: skills/docs") != 1 {
		t.Fatalf("Apply duplicated skill:\n%s", out2)
	}
	notes := Instructions("Be helpful.")
	if !strings.Contains(notes, Heading) || !strings.Contains(notes, "Be helpful.") {
		t.Fatalf("Instructions missing guide:\n%s", notes)
	}
	if Instructions(notes) != notes {
		t.Fatal("Instructions not idempotent")
	}
}

func TestParseFences(t *testing.T) {
	vis, req, ok := Parse("Checking the docs.\n```castbot-docs\n{\"tool\":\"search_docs\",\"query\":\"ollama\"}\n```")
	if !ok || vis != "Checking the docs." || req.Tool != ToolSearch || req.Query != "ollama" {
		t.Fatalf("unexpected parse: ok=%v vis=%q req=%+v", ok, vis, req)
	}
	_, req, ok = Parse("```castbot-docs\n{\"tool\":\"read_doc\",\"slug\":\"install\",\"section\":\"Local / laptop Docker quickstart\"}\n```")
	if !ok || req.Tool != ToolRead || req.Slug != "install" || req.Section != "Local / laptop Docker quickstart" {
		t.Fatalf("unexpected read parse: ok=%v req=%+v", ok, req)
	}
	// Rejects placeholders and missing required fields.
	for _, bad := range []string{
		"```castbot-docs\n{\"tool\":\"TOOL\"}\n```",
		"```castbot-docs\n{\"tool\":\"search_docs\",\"query\":\"QUERY\"}\n```",
		"```castbot-docs\n{\"tool\":\"search_docs\"}\n```",
		"```castbot-docs\n{\"tool\":\"read_doc\",\"slug\":\"SLUG\"}\n```",
		"```castbot-docs\n{\"tool\":\"read_doc\"}\n```",
		"```castbot-docs\n{\"tool\":\"unknown_tool\"}\n```",
	} {
		if _, _, ok := Parse(bad); ok {
			t.Errorf("accepted invalid fence: %s", bad)
		}
	}
}
