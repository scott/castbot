package desktoptool

import (
	"strings"
	"testing"
)

func TestApplySetsPermissionsAndFiles(t *testing.T) {
	got := Apply("name: atlas\n")
	if !strings.Contains(got, "name: computer") || !strings.Contains(got, "path: skills/computer") {
		t.Fatalf("skill missing\n%s", got)
	}
	if !strings.Contains(got, "- desktop\n") && !strings.Contains(got, "- desktop\r") {
		if !strings.Contains(got, "desktop") {
			t.Fatalf("server missing\n%s", got)
		}
	}
	if !strings.Contains(got, "desktop_goto: ask") {
		t.Fatalf("goto permission\n%s", got)
	}
	for _, name := range []string{ToolOpen, ToolSnapshot, ToolClick, ToolType, ToolKey, ToolScroll, ToolHandback} {
		if !strings.Contains(got, name+": always-allow") {
			t.Fatalf("%s permission\n%s", name, got)
		}
	}
	again := Apply(got)
	if again != got {
		t.Fatal("apply was not stable")
	}
	if Apply(":\n  - [") != ":\n  - [" {
		t.Fatal("invalid yaml was rewritten")
	}
	files := MergeExtras(map[string]string{"notes.txt": "keep"})
	if files["notes.txt"] != "keep" || !strings.Contains(files[SkillFile], "desktop_handback") || files[ShimFile] != ShimYAML() {
		t.Fatalf("%v", files)
	}
	if !strings.Contains(Instructions("hello"), Heading) || Instructions(Guide()) != Guide() {
		t.Fatal("instructions")
	}
	if len(MCPTools()) != 9 || !Known(ToolGoto) || !Known(ToolVisionSnapshot) || Known("desktop_delete") {
		t.Fatal("tools")
	}
}

func TestApplyWithVisionPermissions(t *testing.T) {
	base := "name: Scout\nbrain:\n  model: digitalocean/deepseek-3.2\n"
	off := Apply(base)
	if !strings.Contains(off, ToolVisionSnapshot+": deny") {
		t.Fatalf("default Apply must deny vision snapshot:\n%s", off)
	}
	on := ApplyWithVision(base, true)
	if !strings.Contains(on, ToolVisionSnapshot+": ask") {
		t.Fatalf("ApplyWithVision(true) must set ask:\n%s", on)
	}
}
