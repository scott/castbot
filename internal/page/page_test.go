package page

import (
	"errors"
	"strings"
	"testing"
)

func TestParseSample(t *testing.T) {
	doc, err := Parse(Example())
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Blocks) != 7 {
		t.Fatalf("blocks %d", len(doc.Blocks))
	}
	chart := doc.Blocks[4]
	if chart.Kind != "bar" || chart.Series[0].Points[0].Y != 3 {
		t.Fatalf("%+v", chart)
	}
	if doc.Blocks[0].When["range"] != "30 days" {
		t.Fatalf("when %#v", doc.Blocks[0].When)
	}
}

func TestParseRejects(t *testing.T) {
	cases := []string{
		``,
		`{}`,
		`{"v":2,"blocks":[{"type":"markdown","text":"Hi"}]}`,
		`{"v":1,"blocks":[]}`,
		`{"v":1,"blocks":[{"type":"markdown","text":"Hi"}],"extra":1}`,
		`{"v":1,"blocks":[{"type":"markdown","text":"Hi","html":"<script>"}]}`,
		`{"v":1,"blocks":[{"type":"markdown","text":"   "}]}`,
		`{"v":1,"blocks":[{"type":"callout","tone":"loud","text":"Hi"}]}`,
		`{"v":1,"blocks":[{"type":"stats","items":[]}]}`,
		`{"v":1,"blocks":[{"type":"table","columns":["A"],"rows":[{"cells":["1","2"]}]}]}`,
		`{"v":1,"blocks":[{"type":"chart","kind":"pie","series":[{"name":"A","points":[{"x":"M","y":1}]}]}]}`,
		`{"v":1,"blocks":[{"type":"chart","kind":"line","series":[{"name":"A","points":[{"x":"M"}]}]}]}`,
		`{"v":1,"blocks":[{"type":"chart","kind":"line","series":[{"name":"A","points":[{"x":"M","y":1e309}]}]}]}`,
		`{"v":1,"blocks":[{"type":"control","id":"Range","label":"Range","options":["A","B"]}]}`,
		`{"v":1,"blocks":[{"type":"control","id":"range","label":"Range","options":["A"]}]}`,
		`{"v":1,"blocks":[{"type":"control","id":"range","label":"Range","options":["A","A"]}]}`,
		`{"v":1,"blocks":[{"type":"markdown","text":"Hi","when":{"missing":"A"}}]}`,
		`{"v":1,"blocks":[{"type":"control","id":"range","label":"Range","options":["A","B"]},{"type":"control","id":"range","label":"Other","options":["A","B"]}]}`,
		`{"v":1,"blocks":[{"type":"markdown","text":"Hi"}]}` + `{"v":1,"blocks":[{"type":"markdown","text":"Hi"}]}`,
		`{"v":1,"blocks":[{"type":"nope","text":"Hi"}]}`,
	}
	for _, raw := range cases {
		if _, err := Parse(raw); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	huge := `{"v":1,"blocks":[{"type":"markdown","text":"` + strings.Repeat("a", MaxDocument) + `"}]}`
	if _, err := Parse(huge); err == nil {
		t.Fatal("accepted a document over the cap")
	}
}

func TestCleanTitle(t *testing.T) {
	if got, ok := CleanTitle("  Signups  "); !ok || got != "Signups" {
		t.Fatalf("%q %v", got, ok)
	}
	if _, ok := CleanTitle(" "); ok {
		t.Fatal("blank")
	}
	if _, ok := CleanTitle(strings.Repeat("a", MaxTitle+1)); ok {
		t.Fatal("long")
	}
	if _, ok := CleanTitle("two\nlines"); ok {
		t.Fatal("newline")
	}
}

func TestParseReasons(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{`{"v":2,"blocks":[{"type":"markdown","text":"Hi"}]}`, "Set v to 1."},
		{`{"v":1,"blocks":[{"type":"markdown","text":"Hi","html":"<script>"}]}`, "Remove the unknown field html."},
		{`{"v":1,"blocks":[{"type":"table","columns":["A"],"rows":[{"cells":["1","2"]}]}]}`, "Each table row needs 1 cell, one per column."},
		{`{"v":1,"blocks":[{"type":"chart","kind":"pie","series":[{"name":"A","points":[{"x":"M","y":1}]}]}]}`, "A chart kind is bar or line."},
		{`{"v":1,"blocks":[{"type":"table","columns":["A"],"rows":[{"cells":["1"],"col":"extra"}]}]}`, "Remove the unknown field col."},
	}
	for _, tc := range cases {
		_, err := Parse(tc.raw)
		if !errors.Is(err, ErrInvalid) || err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: %v", tc.raw, err)
		}
	}
}

func TestParseActionBlocks(t *testing.T) {
	// Backwards-compatible v1 document without actions still parses cleanly.
	if _, err := Parse(`{"v":1,"blocks":[{"type":"markdown","text":"Hello"}]}`); err != nil {
		t.Fatalf("v1 without actions: %v", err)
	}
	// Example() includes an action block and parses cleanly.
	doc, err := Parse(Example())
	if err != nil {
		t.Fatalf("Example() failed: %v", err)
	}
	found := false
	for _, b := range doc.Blocks {
		if b.Type == "action" && b.ID == "follow_up" && b.Target == "agent" && len(b.Fields) == 3 {
			found = true
		}
	}
	if !found {
		t.Fatal("Example() missing parsed action block")
	}

	// Valid routine action.
	if _, err := Parse(`{"v":1,"blocks":[{"type":"action","id":"run_check","title":"Run check","submit":"Run now","target":"routine","routine_id":"abc123"}]}`); err != nil {
		t.Fatalf("valid routine action: %v", err)
	}

	// Invalid action cases.
	bad := []string{
		`{"v":1,"blocks":[{"type":"action","id":"BadID","title":"T","submit":"Go","target":"agent","prompt":"Do it"}]}`,
		`{"v":1,"blocks":[{"type":"action","id":"dup","title":"T1","submit":"Go","target":"agent","prompt":"Do it"},{"type":"action","id":"dup","title":"T2","submit":"Go","target":"agent","prompt":"Do it"}]}`,
		`{"v":1,"blocks":[{"type":"action","id":"a","title":"T","submit":"Go","target":"agent"}]}`,
		`{"v":1,"blocks":[{"type":"action","id":"a","title":"T","submit":"Go","target":"routine","prompt":"Nope"}]}`,
		`{"v":1,"blocks":[{"type":"action","id":"a","title":"T","submit":"Go","target":"agent","prompt":"Hi","fields":[{"id":"f1","label":"Choice","kind":"select","options":["OnlyOne"]}]}]}`,
		`{"v":1,"blocks":[{"type":"action","id":"a","title":"T","submit":"Go","target":"agent","prompt":"Hi","fields":[{"id":"f1","label":"Bad","kind":"html"}]}]}`,
		`{"v":1,"blocks":[{"type":"action","id":"a","title":"T","submit":"Go","target":"agent","prompt":"Hi","fields":[{"id":"f1","label":"Note","kind":"text","max_length":999}]}]}`,
	}
	for _, raw := range bad {
		if _, err := Parse(raw); !errors.Is(err, ErrInvalid) {
			t.Fatalf("expected ErrInvalid for %s, got %v", raw, err)
		}
	}
}
