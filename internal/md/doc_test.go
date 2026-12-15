package md

import (
	"strings"
	"testing"
)

func TestRenderDocLinksAndHeadings(t *testing.T) {
	src := "# Title\n\n## Setup and Hosting\n\nSee [Connections](connections.md) and [External](https://example.org) and [Section](#setup-and-hosting) and [Bad](javascript:alert(1)).\n\n### Setup and Hosting\n"
	got := RenderDoc(src, func(href string) string {
		if href == "connections.md" {
			return "/docs/connections"
		}
		return ""
	})
	wants := []string{
		`<h2 id="setup-and-hosting">Setup and Hosting</h2>`,
		`<h3 id="setup-and-hosting-1">Setup and Hosting</h3>`,
		`<a href="/docs/connections">Connections</a>`,
		`<a href="https://example.org" target="_blank" rel="noopener noreferrer nofollow">External</a>`,
		`<a href="#setup-and-hosting">Section</a>`,
	}
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
	if strings.Contains(got, "javascript:") {
		t.Fatalf("unsafe scheme survived: %s", got)
	}
}
