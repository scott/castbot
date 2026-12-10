package turn

import "testing"

func TestThinkingHidesFillersOnly(t *testing.T) {
	for _, line := range []string{
		"Let me check the files.",
		"Looking at the logs.",
		"Checking the host.",
		"Okay.",
		"One sec.",
		"Working on it.",
	} {
		if !Thinking(line) {
			t.Fatalf("want thinking %q", line)
		}
	}
	plan := "On it - I'll start the CRM locally and open it on the agent's desktop so you can click through it. First, recon so I don't hit the stale-process trap that bit me during the build."
	if Thinking(plan) {
		t.Fatalf("hid the plan")
	}
	md := "The CRM is visible in the browser on the desktop at `http://127.0.0.1:8085/`, showing the Dashboard. ## Why it went blank, and the actual fix Last time I reported a black screen and worked around it."
	if Thinking(md) || !HasMarkup(md) {
		t.Fatalf("hid the markdown %v %v", Thinking(md), HasMarkup(md))
	}
	for _, line := range []string{
		"Open `http://127.0.0.1:8085/`.",
		"Use **Replace machine** next.",
		"See [the docs](https://example.com).",
		"## Status",
		"- Live at the site",
		"Let me check `config.yaml`.",
	} {
		if Thinking(line) || !HasMarkup(line) {
			t.Fatalf("markdown must stay visible %q thinking=%v markup=%v", line, Thinking(line), HasMarkup(line))
		}
	}
	if Thinking("The records are missing.") {
		t.Fatalf("hid a useful short line")
	}
}

func TestRestoreMarkupBreaksHeadings(t *testing.T) {
	in := "showing the Dashboard. ## Why it went blank, and the actual fix"
	got := RestoreMarkup(in)
	if got != "showing the Dashboard.\n\n## Why it went blank, and the actual fix" {
		t.Fatalf("restore %q", got)
	}
}
