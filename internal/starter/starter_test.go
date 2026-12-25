package starter

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/scott/castbot/internal/cron"
)

func TestCatalogIntegrity(t *testing.T) {
	all := All()
	if len(all) < 6 || len(all) > 8 {
		t.Fatalf("expected 6-8 curated templates, got %d", len(all))
	}
	slugs := map[string]bool{}
	routineIDs := map[string]bool{}
	validTiers := map[string]bool{"1:2048": true, "2:4096": true, "8:16384": true}
	for _, tmpl := range all {
		if tmpl.Slug == "" || slugs[tmpl.Slug] {
			t.Fatalf("missing or duplicate slug %q", tmpl.Slug)
		}
		slugs[tmpl.Slug] = true
		if tmpl.Category == "" {
			t.Fatalf("%s missing category", tmpl.Slug)
		}
		if n := utf8.RuneCountInString(tmpl.Name); n == 0 || n > 40 {
			t.Fatalf("%s invalid name length %d", tmpl.Slug, n)
		}
		if n := utf8.RuneCountInString(tmpl.Title); n == 0 || n > 80 {
			t.Fatalf("%s invalid title length %d", tmpl.Slug, n)
		}
		if n := utf8.RuneCountInString(tmpl.Description); n == 0 || n > 160 {
			t.Fatalf("%s description length %d exceeds 160", tmpl.Slug, n)
		}
		if strings.TrimSpace(tmpl.Instructions) == "" {
			t.Fatalf("%s missing instructions", tmpl.Slug)
		}
		if !validTiers[tmpl.DefaultTier] {
			t.Fatalf("%s invalid tier %q", tmpl.Slug, tmpl.DefaultTier)
		}
		for _, text := range []string{tmpl.Name, tmpl.Title, tmpl.Description, tmpl.Instructions, tmpl.ConnectionNote} {
			if strings.ContainsRune(text, '\u2014') {
				t.Fatalf("%s contains em dash", tmpl.Slug)
			}
		}
		for _, rt := range tmpl.Routines {
			if rt.ID == "" || routineIDs[rt.ID] {
				t.Fatalf("%s missing or duplicate routine id %q", tmpl.Slug, rt.ID)
			}
			routineIDs[rt.ID] = true
			if n := utf8.RuneCountInString(rt.Name); n == 0 || n > 80 {
				t.Fatalf("%s routine %s invalid name length %d", tmpl.Slug, rt.ID, n)
			}
			if strings.TrimSpace(rt.Prompt) == "" || len(rt.Prompt) > 8000 {
				t.Fatalf("%s routine %s invalid prompt", tmpl.Slug, rt.ID)
			}
			switch rt.TriggerKind {
			case "schedule", "both":
				sched, err := cron.Parse(rt.Cron)
				if err != nil {
					t.Fatalf("%s routine %s invalid cron %q: %v", tmpl.Slug, rt.ID, rt.Cron, err)
				}
				if cron.TooFrequent(sched, time.UTC) {
					t.Fatalf("%s routine %s cron too frequent: %q", tmpl.Slug, rt.ID, rt.Cron)
				}
			case "webhook":
			default:
				t.Fatalf("%s routine %s invalid trigger kind %q", tmpl.Slug, rt.ID, rt.TriggerKind)
			}
			if rt.ApprovalPolicy != "wait" && rt.ApprovalPolicy != "deny" {
				t.Fatalf("%s routine %s invalid approval policy %q", tmpl.Slug, rt.ID, rt.ApprovalPolicy)
			}
			for _, text := range []string{rt.Name, rt.Summary, rt.Prompt} {
				if strings.ContainsRune(text, '\u2014') {
					t.Fatalf("%s routine %s contains em dash", tmpl.Slug, rt.ID)
				}
			}
		}
	}
}

func TestLookupsAndDefensiveCopies(t *testing.T) {
	tmpl, ok := BySlug("PR-Reviewer")
	if !ok || tmpl.Slug != "pr-reviewer" {
		t.Fatalf("expected pr-reviewer, got %+v ok=%v", tmpl, ok)
	}
	tmpl.RecommendedConnections[0] = "MUTATED"
	again, _ := BySlug("pr-reviewer")
	if again.RecommendedConnections[0] == "MUTATED" {
		t.Fatal("BySlug returned shared slice")
	}
	if _, ok := BySlug("does-not-exist"); ok {
		t.Fatal("unknown slug matched")
	}
	if len(Categories()) < 4 {
		t.Fatalf("expected categories, got %v", Categories())
	}
	eng := ByCategory("engineering")
	if len(eng) < 2 {
		t.Fatalf("expected engineering templates, got %d", len(eng))
	}
	rt, ok := RoutineByID("ops-alert-webhook")
	if !ok || rt.TriggerKind != "webhook" || rt.TemplateSlug != "ops-watchdog" {
		t.Fatalf("unexpected routine lookup: %+v ok=%v", rt, ok)
	}
	if len(AllRoutines()) < 8 {
		t.Fatalf("expected starter routines, got %d", len(AllRoutines()))
	}
}
