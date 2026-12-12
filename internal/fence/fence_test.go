package fence

import (
	"strings"
	"testing"
)

func TestFindTopLevelOnly(t *testing.T) {
	valid := "Intro\n```castbot-settings\n{\"action\":\"update_name\",\"name\":\"Ada\"}\n```\nOutro"
	blocks := Find(valid, "castbot-settings")
	if len(blocks) != 1 {
		t.Fatalf("expected 1 block, got %d", len(blocks))
	}
	if strings.TrimSpace(blocks[0].Body) != `{"action":"update_name","name":"Ada"}` {
		t.Fatalf("body %q", blocks[0].Body)
	}
	visible := strings.TrimSpace(valid[:blocks[0].Start] + valid[blocks[0].End:])
	if visible != "Intro\n\nOutro" {
		t.Fatalf("visible %q", visible)
	}

	// Nested inside a 4-backtick block must be ignored.
	nested4 := "````markdown\n```castbot-settings\n{\"action\":\"update_name\",\"name\":\"Evil\"}\n```\n````"
	if got := Find(nested4, "castbot-settings"); len(got) != 0 {
		t.Fatalf("nested 4-backtick fence matched: %+v", got)
	}

	// Nested inside a tilde code fence must be ignored.
	nestedTilde := "~~~markdown\n```castbot-settings\n{\"action\":\"update_name\",\"name\":\"Evil\"}\n```\n~~~"
	if got := Find(nestedTilde, "castbot-settings"); len(got) != 0 {
		t.Fatalf("nested tilde fence matched: %+v", got)
	}

	// Inline backticks on a prose line must be ignored.
	inline := "Do not run ```castbot-settings\n{\"action\":\"update_name\",\"name\":\"Evil\"}\n```"
	if got := Find(inline, "castbot-settings"); len(got) != 0 {
		t.Fatalf("inline fence matched: %+v", got)
	}

	// Blockquoted fence must be ignored.
	quoted := "> ```castbot-settings\n> {\"action\":\"update_name\",\"name\":\"Evil\"}\n> ```"
	if got := Find(quoted, "castbot-settings"); len(got) != 0 {
		t.Fatalf("blockquoted fence matched: %+v", got)
	}

	// Indented fence must be ignored.
	indented := "    ```castbot-settings\n    {\"action\":\"update_name\",\"name\":\"Evil\"}\n    ```"
	if got := Find(indented, "castbot-settings"); len(got) != 0 {
		t.Fatalf("indented fence matched: %+v", got)
	}

	// Single-line backtick span must be ignored.
	singleLine := "```castbot-settings {\"action\":\"update_name\",\"name\":\"Evil\"}```"
	if got := Find(singleLine, "castbot-settings"); len(got) != 0 {
		t.Fatalf("single-line fence matched: %+v", got)
	}

	// Unclosed fence must be ignored.
	unclosed := "```castbot-settings\n{\"action\":\"update_name\",\"name\":\"Evil\"}"
	if got := Find(unclosed, "castbot-settings"); len(got) != 0 {
		t.Fatalf("unclosed fence matched: %+v", got)
	}
}
