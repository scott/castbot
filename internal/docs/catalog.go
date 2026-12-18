// Package docs loads, indexes, searches, and renders CastBot's embedded
// markdown documentation for both the in-app docs browser and agent tools.
package docs

import (
	"fmt"
	"io/fs"
	"path"
	"strings"
	"sync"

	repodocs "github.com/scott/castbot/docs"
	"github.com/scott/castbot/internal/md"
)

// Entry defines one curated documentation page backed by a markdown file in docs/.
type Entry struct {
	Slug     string
	File     string
	Category string
	Title    string
	Summary  string
	Keywords []string
}

// Section is one h2 or h3 heading extracted from a documentation page.
type Section struct {
	Level      int
	Title      string
	ID         string
	Content    string
	titleLow   string
	contentLow string
	plainBody  string
}

// Doc is a loaded documentation page with its raw markdown and parsed sections.
type Doc struct {
	Entry
	Markdown string
	Plain    string
	Sections []Section
	titleLow string
	slugLow  string
	catLow   string
	sumLow   string
	kwLow    string
	bodyLow  string
}

// CategoryGroup groups ordered documentation pages for navigation.
type CategoryGroup struct {
	Name string
	Docs []Doc
}

// catalogOrder is the ordered list of all user-facing and operator docs.
// Every markdown file in docs/ and docs/connections/ (outside excludedNotes)
// must appear here; docs_test.go enforces this on every build.
var catalogOrder = []Entry{
	// Getting Started
	{
		Slug:     "overview",
		File:     "overview.md",
		Category: "Getting Started",
		Title:    "Overview",
		Summary:  "What CastBot is, core concepts, and a map of every capability.",
		Keywords: []string{"intro", "architecture", "capabilities", "features", "control plane"},
	},
	{
		Slug:     "getting-started",
		File:     "getting-started.md",
		Category: "Getting Started",
		Title:    "Getting started",
		Summary:  "First-time walkthrough: sign in, add a model key or Ollama, start CastBot, and create your first agent.",
		Keywords: []string{"quickstart", "first time", "setup", "onboarding", "assistant"},
	},

	// Setup and Hosting
	{
		Slug:     "install",
		File:     "INSTALL.md",
		Category: "Setup and Hosting",
		Title:    "Install and setup",
		Summary:  "Server install script, non-interactive automation, local Docker quickstart, Ollama, dev echo mode, and castbot.env reference.",
		Keywords: []string{"install.sh", "docker", "colima", "digitalocean", "ollama", "caddy", "https", "env", "castbot.env", "dev echo"},
	},
	{
		Slug:     "deploy",
		File:     "DEPLOY.md",
		Category: "Setup and Hosting",
		Title:    "Deploy updates",
		Summary:  "Deploying control-plane builds from a laptop with scripts/deploy.sh, dry runs, preflight checks, and rollback.",
		Keywords: []string{"deploy.sh", "production", "systemd", "rollback", "backup"},
	},
	{
		Slug:     "admin",
		File:     "admin.md",
		Category: "Setup and Hosting",
		Title:    "Admin and server CLI",
		Summary:  "Host admin commands (machines, replace-machine, rollback-runtime, backup, restore) and top-level castbot CLI subcommands.",
		Keywords: []string{"backup", "restore", "create-user", "create-assistant", "list-models", "save-provider-key", "serve"},
	},
	{
		Slug:     "releases",
		File:     "RELEASE.md",
		Category: "Setup and Hosting",
		Title:    "Releases and self-updates",
		Summary:  "Signed release workflow, automatic update checks, Ask me vs Install updates modes, and safe restart rollback.",
		Keywords: []string{"update", "minisign", "release.json", "version", "auto update"},
	},
	{
		Slug:     "runtime",
		File:     "runtime.md",
		Category: "Setup and Hosting",
		Title:    "Coding runtime image",
		Summary:  "Shared agent container image, preinstalled coding tools, /app/.local writable prefix, context compaction, and guest egress contract.",
		Keywords: []string{"dockerfile", "ghcr", "castlet", "context_size", "compaction", "python", "node", "go", "gh", "doctl"},
	},

	// Agents and Chat
	{
		Slug:     "agents",
		File:     "agents.md",
		Category: "Agents and Chat",
		Title:    "Agents and chat",
		Summary:  "Creating agents (describe, form, chat, import), bundles, streaming chat, threads, file uploads, previews, and memory.",
		Keywords: []string{"new agent", "describe", "import", "upload", "files", "threads", "sse", "streaming", "memory"},
	},
	{
		Slug:     "collaboration",
		File:     "collaboration.md",
		Category: "Agents and Chat",
		Title:    "Collaboration and groups",
		Summary:  "Agent delegation and handoffs, group chats with @Name mentions, sidebar sections, workspace invites, and sharing bots.",
		Keywords: []string{"groups", "delegate", "handoff", "mention", "members", "invite", "share", "sections", "pin"},
	},
	{
		Slug:     "machines",
		File:     "machines.md",
		Category: "Agents and Chat",
		Title:    "Machines",
		Summary:  "DigitalOcean MicroVMs vs local Docker containers, machine sizes (Small, Medium, Large), auto-pause, Replace, Resize, and Rollback.",
		Keywords: []string{"microvm", "docker", "small", "medium", "large", "pause", "wake", "replace", "resize", "upgrade", "rollback"},
	},
	{
		Slug:     "computer",
		File:     "computer.md",
		Category: "Agents and Chat",
		Title:    "Browser and computer",
		Summary:  "Medium-tier lightweight browser and Large-tier full Linux desktop, interactive Take control / Give back, handback cards, and redacted vision snapshots.",
		Keywords: []string{"browser", "desktop", "xfce", "chromium", "handback", "vision", "snapshot", "captcha", "login"},
	},

	// Automation and Outputs
	{
		Slug:     "routines",
		File:     "routines.md",
		Category: "Automation and Outputs",
		Title:    "Routines and webhooks",
		Summary:  "Scheduled cron routines with timezones and missed-run policies, plus HMAC-verified inbound routine webhooks.",
		Keywords: []string{"cron", "schedule", "webhook", "hmac", "trigger", "automation", "timezone"},
	},
	{
		Slug:     "pages",
		File:     "pages.md",
		Category: "Automation and Outputs",
		Title:    "Hosted pages",
		Summary:  "Agent-built reports, dashboards, trackers, and explainers with in-app editing and four sharing visibility levels.",
		Keywords: []string{"dashboard", "report", "tracker", "public link", "share page", "visibility"},
	},
	{
		Slug:     "notifications",
		File:     "notifications.md",
		Category: "Automation and Outputs",
		Title:    "Notifications",
		Summary:  "Alerts for approvals, secret requests, and routine runs delivered via Browser Web Push, Slack, Telegram, or SMTP Email.",
		Keywords: []string{"push", "pwa", "vapid", "smtp", "email", "alerts", "slack webhook", "telegram"},
	},
	{
		Slug:     "inbound-chat",
		File:     "inbound-chat.md",
		Category: "Automation and Outputs",
		Title:    "Inbound chat routing",
		Summary:  "Talk to your agents from Slack Events API mentions/DMs and Telegram webhooks with sender allowlists and reply routing.",
		Keywords: []string{"slack", "telegram", "events api", "bot", "dm", "mention", "inbound"},
	},

	// Security, Models and Integrations
	{
		Slug:     "security-approvals",
		File:     "security-approvals.md",
		Category: "Security, Models and Integrations",
		Title:    "Security and approvals",
		Summary:  "Sign-in, TOTP 2FA, approval cards, Auto risk mode, command environment scrubbing, and untrusted-origin protections.",
		Keywords: []string{"2fa", "totp", "auth", "approval", "auto", "always allow", "deny", "sandbox", "csrf", "isolation"},
	},
	{
		Slug:     "secrets",
		File:     "secrets.md",
		Category: "Security, Models and Integrations",
		Title:    "Secrets vault",
		Summary:  "Encrypted per-user vault, model keys, agent environment secrets, Available to commands, and masked secret cards in chat.",
		Keywords: []string{"vault", "secretbox", "api key", "request_secret", "delete_secret", "environment"},
	},
	{
		Slug:     "providers",
		File:     "providers.md",
		Category: "Security, Models and Integrations",
		Title:    "Model providers and budgets",
		Summary:  "Seven keyed cloud providers plus local Ollama, host model proxy, token usage metering, and daily/monthly spend caps.",
		Keywords: []string{"openrouter", "openai", "anthropic", "gemini", "xai", "opencode", "ollama", "pricing", "budget", "spend cap", "usage", "tokens"},
	},
	{
		Slug:     "connections",
		File:     "connections.md",
		Category: "Security, Models and Integrations",
		Title:    "Connections and custom MCP",
		Summary:  "Built-in catalog integrations, OAuth vs tokens, Shell Actions, host egress proxy, and custom remote HTTPS MCP servers.",
		Keywords: []string{"mcp", "custom mcp", "oauth", "github", "digitalocean", "shell actions", "proxy", "egress"},
	},

	// Connection Guides
	{
		Slug:     "connections/cloudflare",
		File:     "connections/cloudflare.md",
		Category: "Connection Guides",
		Title:    "Cloudflare connection",
		Summary:  "Connect Cloudflare via OAuth or API token to inspect zones, DNS, and Workers.",
		Keywords: []string{"cloudflare", "dns", "workers", "zones"},
	},
	{
		Slug:     "connections/google",
		File:     "connections/google.md",
		Category: "Connection Guides",
		Title:    "Google connection",
		Summary:  "Connect Gmail and Google Calendar via OAuth or app password.",
		Keywords: []string{"google", "gmail", "calendar", "email", "imap", "smtp"},
	},
	{
		Slug:     "connections/linear",
		File:     "connections/linear.md",
		Category: "Connection Guides",
		Title:    "Linear connection",
		Summary:  "Connect Linear issues and projects via OAuth or API key.",
		Keywords: []string{"linear", "issues", "projects", "tickets"},
	},
	{
		Slug:     "connections/notion",
		File:     "connections/notion.md",
		Category: "Connection Guides",
		Title:    "Notion connection",
		Summary:  "Connect Notion pages and databases via OAuth or integration token.",
		Keywords: []string{"notion", "pages", "databases", "wiki"},
	},
	{
		Slug:     "connections/sentry",
		File:     "connections/sentry.md",
		Category: "Connection Guides",
		Title:    "Sentry connection",
		Summary:  "Connect Sentry error tracking via OAuth or auth token.",
		Keywords: []string{"sentry", "errors", "issues", "monitoring"},
	},
	{
		Slug:     "connections/slack",
		File:     "connections/slack.md",
		Category: "Connection Guides",
		Title:    "Slack connection",
		Summary:  "Connect a Slack bot for reading/posting channels and inbound Events API routing.",
		Keywords: []string{"slack", "channels", "bot", "events api", "app_mention"},
	},
	{
		Slug:     "connections/stripe",
		File:     "connections/stripe.md",
		Category: "Connection Guides",
		Title:    "Stripe connection",
		Summary:  "Connect Stripe billing and payment inspection with a restricted key.",
		Keywords: []string{"stripe", "payments", "billing", "invoices"},
	},
	{
		Slug:     "connections/telegram",
		File:     "connections/telegram.md",
		Category: "Connection Guides",
		Title:    "Telegram connection",
		Summary:  "Connect a Telegram bot for sending messages, alerts, and inbound chat routing.",
		Keywords: []string{"telegram", "botfather", "webhook", "chat"},
	},
	{
		Slug:     "connections/todoist",
		File:     "connections/todoist.md",
		Category: "Connection Guides",
		Title:    "Todoist connection",
		Summary:  "Connect Todoist tasks and projects via OAuth or API token.",
		Keywords: []string{"todoist", "tasks", "todos"},
	},
	{
		Slug:     "connections/web",
		File:     "connections/web.md",
		Category: "Connection Guides",
		Title:    "Web search connection",
		Summary:  "Connect Brave Search API so agents can search the web.",
		Keywords: []string{"web", "brave", "search", "internet"},
	},

	// Agent Skills and CLI
	{
		Slug:     "agent-skills",
		File:     "agent-skills.md",
		Category: "Agent Skills and CLI",
		Title:    "Built-in agent skills",
		Summary:  "Reference of all built-in skills, MCP tools, and fallback fences shipped to every CastBot agent.",
		Keywords: []string{"skills", "tools", "mcp", "fences", "list_docs", "search_docs", "read_doc", "create_agent", "routines"},
	},
	{
		Slug:     "cli",
		File:     "cli.md",
		Category: "Agent Skills and CLI",
		Title:    "Cast CLI access",
		Summary:  "Connect your local Cast CLI to CastBot-managed machines with one-time tokens and cast import.",
		Keywords: []string{"cast connect", "cast import", "cli token", "terminal"},
	},
}

// excludedFiles lists historical internal notes in docs/ that are intentionally
// omitted from the user-facing documentation catalog.
var excludedFiles = map[string]bool{
	"s07c.md": true,
}

type index struct {
	docs       []Doc
	bySlug     map[string]int
	byFile     map[string]int
	categories []CategoryGroup
}

var (
	loadOnce sync.Once
	loaded   *index
	loadErr  error
)

func getIndex() *index {
	loadOnce.Do(func() {
		loaded, loadErr = buildIndex(repodocs.FS)
		if loadErr != nil {
			panic(fmt.Sprintf("docs: failed to load embedded documentation: %v", loadErr))
		}
	})
	return loaded
}

func buildIndex(fsys fs.FS) (*index, error) {
	idx := &index{
		docs:   make([]Doc, 0, len(catalogOrder)),
		bySlug: make(map[string]int, len(catalogOrder)),
		byFile: make(map[string]int, len(catalogOrder)),
	}
	catPos := map[string]int{}
	for _, entry := range catalogOrder {
		raw, err := fs.ReadFile(fsys, entry.File)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", entry.File, err)
		}
		src := strings.ReplaceAll(string(raw), "\r\n", "\n")
		sections := parseSections(src)
		for i := range sections {
			sections[i].titleLow = strings.ToLower(sections[i].Title)
			sections[i].contentLow = strings.ToLower(sections[i].Content)
			if _, bodyAfterHeading, hasBody := strings.Cut(sections[i].Content, "\n"); hasBody && strings.TrimSpace(bodyAfterHeading) != "" {
				sections[i].plainBody = stripMarkdown(bodyAfterHeading)
			} else {
				sections[i].plainBody = stripMarkdown(sections[i].Content)
			}
		}
		plain := stripMarkdown(src)
		doc := Doc{
			Entry:    entry,
			Markdown: src,
			Plain:    plain,
			Sections: sections,
			titleLow: strings.ToLower(entry.Title),
			slugLow:  strings.ToLower(entry.Slug),
			catLow:   strings.ToLower(entry.Category),
			sumLow:   strings.ToLower(entry.Summary),
			kwLow:    strings.ToLower(strings.Join(entry.Keywords, " ")),
			bodyLow:  strings.ToLower(plain),
		}
		pos := len(idx.docs)
		idx.docs = append(idx.docs, doc)
		idx.bySlug[entry.Slug] = pos
		idx.byFile[strings.ToLower(entry.File)] = pos
		ci, ok := catPos[entry.Category]
		if !ok {
			ci = len(idx.categories)
			catPos[entry.Category] = ci
			idx.categories = append(idx.categories, CategoryGroup{Name: entry.Category})
		}
		idx.categories[ci].Docs = append(idx.categories[ci].Docs, doc)
	}
	return idx, nil
}

// All returns every documentation page in catalog order.
func All() []Doc {
	idx := getIndex()
	out := make([]Doc, len(idx.docs))
	copy(out, idx.docs)
	return out
}

// Categories returns all documentation pages grouped by category.
func Categories() []CategoryGroup {
	idx := getIndex()
	out := make([]CategoryGroup, len(idx.categories))
	for i, c := range idx.categories {
		docsCopy := make([]Doc, len(c.Docs))
		copy(docsCopy, c.Docs)
		out[i] = CategoryGroup{Name: c.Name, Docs: docsCopy}
	}
	return out
}

// Get looks up one documentation page by slug (case-insensitive, optional .md suffix).
func Get(slug string) (Doc, bool) {
	idx := getIndex()
	norm := normalizeSlug(slug)
	if pos, ok := idx.bySlug[norm]; ok {
		return idx.docs[pos], true
	}
	if pos, ok := idx.byFile[strings.ToLower(strings.TrimPrefix(strings.TrimSpace(slug), "/"))]; ok {
		return idx.docs[pos], true
	}
	return Doc{}, false
}

// Neighbors returns the previous and next documentation pages in catalog order.
func Neighbors(slug string) (prev, next *Doc) {
	idx := getIndex()
	pos, ok := idx.bySlug[normalizeSlug(slug)]
	if !ok {
		return nil, nil
	}
	if pos > 0 {
		d := idx.docs[pos-1]
		prev = &d
	}
	if pos+1 < len(idx.docs) {
		d := idx.docs[pos+1]
		next = &d
	}
	return prev, next
}

var renderedHTMLCache sync.Map

// RenderHTML renders a documentation page to safe HTML with stable heading IDs
// and resolved internal /docs/... links. Results are cached per slug since
// embedded documentation is immutable for the lifetime of the binary.
func RenderHTML(slug string) (string, bool) {
	doc, ok := Get(slug)
	if !ok {
		return "", false
	}
	if cached, hit := renderedHTMLCache.Load(doc.Slug); hit {
		return cached.(string), true
	}
	body := stripLeadingH1(doc.Markdown)
	html := md.RenderDoc(body, func(href string) string {
		return resolveDocLink(doc.File, href)
	})
	renderedHTMLCache.Store(doc.Slug, html)
	return html, true
}

func resolveDocLink(currentFile, href string) string {
	href = strings.TrimSpace(href)
	if href == "" {
		return ""
	}
	filePart, frag, hasFrag := strings.Cut(href, "#")
	filePart = strings.TrimSpace(filePart)
	if filePart == "" {
		if anchor := md.HeadingID(frag); anchor != "" {
			return "#" + anchor
		}
		return ""
	}
	// Resolve relative to currentFile inside docs/.
	baseDir := path.Dir(currentFile)
	joined := path.Clean(path.Join(baseDir, filePart))
	joined = strings.TrimPrefix(joined, "./")
	idx := getIndex()
	pos, ok := idx.byFile[strings.ToLower(joined)]
	if !ok {
		// Also accept slug directly or with docs/ prefix stripped.
		trimmed := strings.TrimPrefix(joined, "docs/")
		if p2, ok2 := idx.byFile[strings.ToLower(trimmed)]; ok2 {
			pos = p2
			ok = true
		} else if p3, ok3 := idx.bySlug[normalizeSlug(trimmed)]; ok3 {
			pos = p3
			ok = true
		}
	}
	if !ok {
		return ""
	}
	target := "/docs/" + idx.docs[pos].Slug
	if hasFrag {
		if anchor := md.HeadingID(frag); anchor != "" {
			target += "#" + anchor
		}
	}
	return target
}

func normalizeSlug(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	s = strings.TrimPrefix(s, "/docs/")
	s = strings.TrimPrefix(s, "docs/")
	s = strings.Trim(s, "/")
	s = strings.TrimSuffix(s, ".md")
	return s
}

func stripLeadingH1(src string) string {
	lines := strings.Split(src, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "# ") {
			return strings.TrimLeft(strings.Join(lines[i+1:], "\n"), "\n")
		}
		break
	}
	return src
}

// parseSections splits markdown into h2/h3 sections while ignoring fenced code blocks.
func parseSections(src string) []Section {
	lines := strings.Split(src, "\n")
	type rawSec struct {
		level int
		title string
		id    string
		start int
	}
	var raw []rawSec
	seen := map[string]int{}
	inFence := false
	fenceMark := ""
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			mark := trimmed[:3]
			if !inFence {
				inFence = true
				fenceMark = mark
			} else if strings.HasPrefix(trimmed, fenceMark) {
				inFence = false
				fenceMark = ""
			}
			continue
		}
		if inFence {
			continue
		}
		level := 0
		title := ""
		if strings.HasPrefix(trimmed, "## ") {
			level = 2
			title = strings.TrimSpace(strings.TrimPrefix(trimmed, "## "))
		} else if strings.HasPrefix(trimmed, "### ") {
			level = 3
			title = strings.TrimSpace(strings.TrimPrefix(trimmed, "### "))
		}
		if level == 0 || title == "" {
			continue
		}
		base := md.HeadingID(title)
		id := base
		if base != "" {
			if c := seen[base]; c > 0 {
				id = fmt.Sprintf("%s-%d", base, c)
			}
			seen[base]++
		}
		raw = append(raw, rawSec{level: level, title: title, id: id, start: i})
	}
	sections := make([]Section, 0, len(raw))
	for idx, r := range raw {
		end := len(lines)
		for j := idx + 1; j < len(raw); j++ {
			if raw[j].level <= r.level {
				end = raw[j].start
				break
			}
		}
		content := strings.TrimSpace(strings.Join(lines[r.start:end], "\n"))
		sections = append(sections, Section{
			Level:   r.level,
			Title:   r.title,
			ID:      r.id,
			Content: content,
		})
	}
	return sections
}

// stripMarkdown produces searchable plain text by stripping markdown punctuation.
func stripMarkdown(src string) string {
	var b strings.Builder
	lines := strings.Split(src, "\n")
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			continue
		}
		if strings.HasPrefix(t, "|") && strings.Contains(t, "---") {
			continue
		}
		t = strings.TrimLeft(t, "#>-* ")
		t = stripMDLinks(t)
		t = strings.ReplaceAll(t, "`", "")
		t = strings.ReplaceAll(t, "**", "")
		t = strings.ReplaceAll(t, "__", "")
		t = strings.ReplaceAll(t, "|", " ")
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(strings.Join(strings.Fields(t), " "))
	}
	return b.String()
}

func stripMDLinks(s string) string {
	for {
		open := strings.IndexByte(s, '[')
		if open < 0 {
			return s
		}
		mid := strings.Index(s[open:], "](")
		if mid < 0 {
			return s
		}
		close := strings.IndexByte(s[open+mid+2:], ')')
		if close < 0 {
			return s
		}
		label := s[open+1 : open+mid]
		s = s[:open] + label + s[open+mid+2+close+1:]
	}
}
