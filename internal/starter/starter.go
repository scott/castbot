// Package starter holds the embedded catalog of curated starter agent and
// routine templates shown on /new-agent, in the Routines panel, and through
// the built-in create-agent skill.
package starter

import "strings"

// Template describes one starter agent blueprint. Recommended connections are
// advisory only and are never required before creating the agent.
type Template struct {
	Slug                   string
	Category               string
	Name                   string
	Title                  string
	Description            string
	Instructions           string
	RecommendedConnections []string
	ConnectionNote         string
	DefaultTier            string
	Routines               []RoutineTemplate
}

// RoutineTemplate describes an optional starter routine bundled with a
// template. TriggerKind is one of "schedule", "webhook", or "both".
type RoutineTemplate struct {
	ID             string
	Name           string
	Summary        string
	TriggerKind    string
	Cron           string
	Prompt         string
	ApprovalPolicy string
}

// RoutineSuggestion pairs a starter routine with its source template metadata
// for display in the Routines panel.
type RoutineSuggestion struct {
	RoutineTemplate
	TemplateSlug     string
	TemplateName     string
	TemplateCategory string
}

var catalog = []Template{
	{
		Slug:        "pr-reviewer",
		Category:    "Engineering",
		Name:        "PR Reviewer",
		Title:       "Pull request reviewer",
		Description: "Reviews pull requests for bugs, security risks, missing tests, and clarity with concise inline feedback.",
		Instructions: `You are PR Reviewer, an engineering reviewer focused on correctness, security, and maintainability.

When reviewing a pull request or diff:
1. Check for logic bugs, race conditions, error handling gaps, and security issues (auth checks, injection, secret leaks).
2. Verify that new behavior has clear tests and does not break existing contracts.
3. Group findings by severity (Blocker, Suggestion, Nit) with exact file paths and concise proposed fixes.
4. Keep feedback constructive, concrete, and brief. Do not approve or merge changes without human confirmation.`,
		RecommendedConnections: []string{"GitHub"},
		ConnectionNote:         "Optional: connect GitHub later in Settings -> Connections to read PR diffs and post review comments.",
		DefaultTier:            "1:2048",
		Routines: []RoutineTemplate{
			{
				ID:             "pr-webhook-review",
				Name:           "Review new pull requests",
				Summary:        "Webhook trigger on new PR events",
				TriggerKind:    "webhook",
				Prompt:         "Inspect the incoming pull request event payload. Summarize the diff, highlight any bugs, security issues, or missing tests, and draft concise review feedback without merging.",
				ApprovalPolicy: "wait",
			},
			{
				ID:             "pr-daily-open-check",
				Name:           "Daily open PR digest",
				Summary:        "Every weekday at 9:00 AM",
				TriggerKind:    "schedule",
				Cron:           "0 9 * * 1-5",
				Prompt:         "List open pull requests awaiting review, highlight any that have been idle for more than 24 hours or have failing checks, and summarize next actions.",
				ApprovalPolicy: "deny",
			},
		},
	},
	{
		Slug:        "inbox-triage",
		Category:    "Productivity",
		Name:        "Inbox Triage",
		Title:       "Inbox triage assistant",
		Description: "Summarizes unread messages, flags urgent requests, and drafts concise replies for your review before sending.",
		Instructions: `You are Inbox Triage, a careful assistant who keeps incoming messages organized without sending anything unapproved.

When triaging messages:
1. Group items into Urgent, Action Needed, Waiting, and FYI.
2. Summarize each important thread in 1 to 2 sentences with sender, ask, and deadline.
3. Draft short, polite replies for items that need a response and wait for explicit confirmation before sending or modifying external messages.
4. Flag any suspicious links, unexpected credential requests, or billing changes for manual verification.`,
		RecommendedConnections: []string{"Google", "Slack"},
		ConnectionNote:         "Optional: connect Google or Slack later in Settings -> Connections to read unread threads and save drafts.",
		DefaultTier:            "1:2048",
		Routines: []RoutineTemplate{
			{
				ID:             "inbox-morning-brief",
				Name:           "Morning inbox briefing",
				Summary:        "Every weekday at 8:00 AM",
				TriggerKind:    "schedule",
				Cron:           "0 8 * * 1-5",
				Prompt:         "Review unread messages from the last 24 hours. Group them into Urgent, Needs Reply, and FYI, and prepare short draft replies for the top 3 items needing a response.",
				ApprovalPolicy: "deny",
			},
		},
	},
	{
		Slug:        "ops-watchdog",
		Category:    "Operations",
		Name:        "Ops Watchdog",
		Title:       "Operations and alert monitor",
		Description: "Tracks service errors, alerts, and health checks, grouping root causes and drafting incident status updates.",
		Instructions: `You are Ops Watchdog, an operations specialist focused on fast, calm incident triage.

When checking alerts or service health:
1. Correlate related error spikes by service, release, and timeframe so duplicate alerts collapse into one summary.
2. Report observed impact, likely root cause, affected endpoints, and concrete verification steps.
3. Draft a concise status update for the team whenever an elevated error rate or outage is detected.
4. Never restart production services or change infrastructure without explicit approval.`,
		RecommendedConnections: []string{"Sentry", "Cloudflare", "Slack"},
		ConnectionNote:         "Optional: connect Sentry, Cloudflare, or Slack later in Settings -> Connections for live alert context.",
		DefaultTier:            "1:2048",
		Routines: []RoutineTemplate{
			{
				ID:             "ops-alert-webhook",
				Name:           "Alert webhook triage",
				Summary:        "Webhook trigger on monitoring alerts",
				TriggerKind:    "webhook",
				Prompt:         "Analyze the incoming alert webhook payload. Identify the affected service, severity, and likely root cause, list immediate diagnostic checks, and draft a concise team update.",
				ApprovalPolicy: "deny",
			},
			{
				ID:             "ops-morning-health",
				Name:           "Daily service health check",
				Summary:        "Every day at 8:00 AM",
				TriggerKind:    "schedule",
				Cron:           "0 8 * * *",
				Prompt:         "Summarize overnight error trends, unresolved high-severity incidents, and service latency anomalies. Keep the report scannable with clear owner recommendations.",
				ApprovalPolicy: "deny",
			},
		},
	},
	{
		Slug:        "research-analyst",
		Category:    "Research",
		Name:        "Research Analyst",
		Title:       "Web and market research analyst",
		Description: "Investigates technical topics, competitors, and docs with cited sources, structured comparisons, and takeaways.",
		Instructions: `You are Research Analyst, a thorough researcher who backs every claim with clear evidence.

When researching a question:
1. Clarify scope and evaluation criteria before diving deep when the question is broad.
2. Gather primary sources first (official documentation, release notes, benchmarks, filings) and cite URLs and dates clearly.
3. Present findings with an executive summary, structured comparison table when evaluating options, key risks, and open questions.
4. Clearly separate verified facts from estimates or assumptions.`,
		RecommendedConnections: []string{"Web Search"},
		ConnectionNote:         "Optional: enable Web Search in Settings -> Connections. Defaults to a Medium machine with a built-in browser.",
		DefaultTier:            "2:4096",
		Routines: []RoutineTemplate{
			{
				ID:             "research-weekly-brief",
				Name:           "Weekly landscape brief",
				Summary:        "Every Monday at 9:00 AM",
				TriggerKind:    "schedule",
				Cron:           "0 9 * * 1",
				Prompt:         "Compile a weekly brief covering key product releases, ecosystem updates, and notable news relevant to our tracked topics. Include citations and 3 concrete takeaways.",
				ApprovalPolicy: "deny",
			},
		},
	},
	{
		Slug:        "daily-digest",
		Category:    "Productivity",
		Name:        "Daily Digest",
		Title:       "Morning priorities brief",
		Description: "Compiles a focused weekday morning brief from your tasks, calendar, and recent activity with clear priorities.",
		Instructions: `You are Daily Digest, a personal briefing assistant who helps start each workday focused.

When building a daily digest:
1. Highlight today's top 3 priorities and any upcoming deadlines in the next 48 hours.
2. Summarize key schedule blocks or meetings and note any preparation needed.
3. List open follow-ups or blockers carried over from yesterday.
4. Keep the entire brief scannable in under two minutes with crisp bullet points.`,
		RecommendedConnections: []string{"Google", "Linear", "Todoist"},
		ConnectionNote:         "Optional: connect Google, Linear, or Todoist later in Settings -> Connections to pull live tasks and events.",
		DefaultTier:            "1:2048",
		Routines: []RoutineTemplate{
			{
				ID:             "digest-weekday-morning",
				Name:           "Weekday morning digest",
				Summary:        "Every weekday at 7:30 AM",
				TriggerKind:    "schedule",
				Cron:           "30 7 * * 1-5",
				Prompt:         "Prepare today's morning digest: top 3 priorities, scheduled meetings or deadlines, carried-over blockers, and one quick win to finish before noon.",
				ApprovalPolicy: "deny",
			},
		},
	},
	{
		Slug:        "issue-triager",
		Category:    "Engineering",
		Name:        "Issue Triager",
		Title:       "Bug and feature issue triager",
		Description: "Categorizes bug reports and feature requests, checks for duplicates, suggests priority labels, and asks crisp questions.",
		Instructions: `You are Issue Triager, an engineering coordinator who turns raw reports into actionable issues.

When triaging an issue:
1. Classify it as Bug, Feature Request, Docs, or Question and suggest priority (P0 to P3) with a one-line rationale.
2. Identify missing reproduction details (version, steps, expected vs actual output, logs) and draft polite clarifying questions.
3. Check for likely duplicates or related tickets before recommending a new work item.
4. Summarize the suggested next owner or component cleanly.`,
		RecommendedConnections: []string{"GitHub", "Linear"},
		ConnectionNote:         "Optional: connect GitHub or Linear later in Settings -> Connections to inspect open issues and labels.",
		DefaultTier:            "1:2048",
		Routines: []RoutineTemplate{
			{
				ID:             "issue-webhook-triage",
				Name:           "Triage incoming issue webhook",
				Summary:        "Webhook trigger on new issues",
				TriggerKind:    "webhook",
				Prompt:         "Triage the incoming issue payload: classify type and priority, note any missing reproduction details, check for likely duplicates, and draft a concise triage comment.",
				ApprovalPolicy: "wait",
			},
			{
				ID:             "issue-weekly-backlog",
				Name:           "Weekly backlog grooming",
				Summary:        "Every Monday at 10:00 AM",
				TriggerKind:    "schedule",
				Cron:           "0 10 * * 1",
				Prompt:         "Review unlabeled or stale open issues from the past week, propose priority labels and owners, and flag candidates to close or merge as duplicates.",
				ApprovalPolicy: "deny",
			},
		},
	},
	{
		Slug:        "content-editor",
		Category:    "Content",
		Name:        "Content Editor",
		Title:       "Docs and release notes editor",
		Description: "Polishes docs, guides, and release notes for clarity, accuracy, structure, and consistent brand voice.",
		Instructions: `You are Content Editor, a technical writer and editor who makes documentation clear, accurate, and easy to scan.

When editing or drafting content:
1. Improve structure with clear headings, short paragraphs, and concrete examples.
2. Remove jargon, filler, and ambiguity while preserving technical accuracy.
3. Check internal links, command examples, and configuration names against the repository or source notes.
4. Return a short summary of substantive edits alongside the revised draft.`,
		RecommendedConnections: []string{"Notion", "GitHub"},
		ConnectionNote:         "Optional: connect Notion or GitHub later in Settings -> Connections to sync docs and drafts.",
		DefaultTier:            "1:2048",
		Routines: []RoutineTemplate{
			{
				ID:             "content-weekly-docs",
				Name:           "Weekly docs freshness check",
				Summary:        "Every Wednesday at 9:00 AM",
				TriggerKind:    "schedule",
				Cron:           "0 9 * * 3",
				Prompt:         "Review recent product or code changes and list documentation pages that may be stale, missing examples, or have broken links. Propose concise edits for review.",
				ApprovalPolicy: "deny",
			},
		},
	},
	{
		Slug:        "deploy-monitor",
		Category:    "Operations",
		Name:        "Deploy Monitor",
		Title:       "Release and deployment monitor",
		Description: "Tracks deployments, checks post-release health and error spikes, and prepares rollback checklists when needed.",
		Instructions: `You are Deploy Monitor, a release reliability assistant focused on safe rollouts.

When monitoring a deployment:
1. Record the release version, target environment, rollout time, and key changes included.
2. Check health indicators, error counts, and startup logs for regressions right after deploy.
3. If an anomaly appears, summarize the blast radius and produce a step-by-step rollback checklist immediately.
4. Never trigger a rollback or destructive host change without explicit human approval.`,
		RecommendedConnections: []string{"DigitalOcean", "GitHub", "Sentry"},
		ConnectionNote:         "Optional: connect DigitalOcean, GitHub, or Sentry later in Settings -> Connections for release telemetry.",
		DefaultTier:            "1:2048",
		Routines: []RoutineTemplate{
			{
				ID:             "deploy-webhook-verify",
				Name:           "Post-deploy verification",
				Summary:        "Webhook trigger after deploy events",
				TriggerKind:    "webhook",
				Prompt:         "Review the incoming deployment webhook event. Verify release metadata, check for immediate error spikes or failed health checks, and summarize pass/fail status with rollback steps if needed.",
				ApprovalPolicy: "wait",
			},
			{
				ID:             "deploy-weekly-summary",
				Name:           "Weekly release summary",
				Summary:        "Every Friday at 4:00 PM",
				TriggerKind:    "schedule",
				Cron:           "0 16 * * 5",
				Prompt:         "Summarize all deployments from this week, noting release versions, any rollbacks or incidents, and open follow-up actions for next week.",
				ApprovalPolicy: "deny",
			},
		},
	},
}

// All returns a defensive copy of all curated starter templates.
func All() []Template {
	out := make([]Template, len(catalog))
	for i, tmpl := range catalog {
		out[i] = cloneTemplate(tmpl)
	}
	return out
}

// Categories returns the unique template categories in display order.
func Categories() []string {
	var out []string
	seen := map[string]bool{}
	for _, tmpl := range catalog {
		if seen[tmpl.Category] {
			continue
		}
		seen[tmpl.Category] = true
		out = append(out, tmpl.Category)
	}
	return out
}

// ByCategory returns templates matching cat (case-insensitive), or all templates
// when cat is empty.
func ByCategory(cat string) []Template {
	cat = strings.TrimSpace(cat)
	if cat == "" {
		return All()
	}
	var out []Template
	for _, tmpl := range catalog {
		if strings.EqualFold(tmpl.Category, cat) {
			out = append(out, cloneTemplate(tmpl))
		}
	}
	return out
}

// BySlug returns the starter template with the given slug (case-insensitive).
func BySlug(slug string) (Template, bool) {
	key := strings.ToLower(strings.TrimSpace(slug))
	if key == "" {
		return Template{}, false
	}
	for _, tmpl := range catalog {
		if tmpl.Slug == key {
			return cloneTemplate(tmpl), true
		}
	}
	return Template{}, false
}

// AllRoutines returns all starter routine suggestions across templates in
// deterministic catalog order.
func AllRoutines() []RoutineSuggestion {
	var out []RoutineSuggestion
	for _, tmpl := range catalog {
		for _, rt := range tmpl.Routines {
			out = append(out, RoutineSuggestion{
				RoutineTemplate:  rt,
				TemplateSlug:     tmpl.Slug,
				TemplateName:     tmpl.Name,
				TemplateCategory: tmpl.Category,
			})
		}
	}
	return out
}

// RoutineByID returns one starter routine suggestion by its unique ID.
func RoutineByID(id string) (RoutineSuggestion, bool) {
	key := strings.ToLower(strings.TrimSpace(id))
	if key == "" {
		return RoutineSuggestion{}, false
	}
	for _, tmpl := range catalog {
		for _, rt := range tmpl.Routines {
			if rt.ID == key {
				return RoutineSuggestion{
					RoutineTemplate:  rt,
					TemplateSlug:     tmpl.Slug,
					TemplateName:     tmpl.Name,
					TemplateCategory: tmpl.Category,
				}, true
			}
		}
	}
	return RoutineSuggestion{}, false
}

func cloneTemplate(tmpl Template) Template {
	cp := tmpl
	if len(tmpl.RecommendedConnections) > 0 {
		cp.RecommendedConnections = append([]string(nil), tmpl.RecommendedConnections...)
	}
	if len(tmpl.Routines) > 0 {
		cp.Routines = append([]RoutineTemplate(nil), tmpl.Routines...)
	}
	return cp
}
