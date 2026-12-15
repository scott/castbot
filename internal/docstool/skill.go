// Package docstool is the skill and fallback fence every CastBot agent uses
// to quickly and efficiently browse, search, and read CastBot's built-in
// documentation. The runtime is not modified. The tools are listed on the
// agents MCP server, and the control plane reads a castbot-docs fence after
// the turn when an older runtime image does not list them yet.
package docstool

import "strings"

const (
	// SkillName is the skill the runtime loads from the agent directory.
	SkillName = "docs"
	// SkillFile is the skill path merged into every served bundle.
	SkillFile = "skills/docs/SKILL.md"
	// SkillDir is the directory named by the skill path in agent.yaml.
	SkillDir = "skills/docs"

	// ToolList returns the compact documentation table of contents.
	ToolList = "list_docs"
	// ToolSearch searches across all CastBot docs and returns ranked snippets.
	ToolSearch = "search_docs"
	// ToolRead reads one documentation page or a single named section.
	ToolRead = "read_doc"

	// Fence is the markdown language tag used when the tools are absent.
	Fence = "castbot-docs"
	// Heading marks the served instructions section. Stored instructions omit it.
	Heading = "## CastBot documentation"

	// PlaceholderTool is the sample tool name in the fence example.
	PlaceholderTool = "TOOL"
	// PlaceholderQuery is the sample query in the fence example.
	PlaceholderQuery = "QUERY"
	// PlaceholderSlug is the sample slug in the fence example.
	PlaceholderSlug = "SLUG"

	// ReadCap is the largest read_doc reply egress will forward (40 KiB).
	ReadCap = 40 << 10

	// SkillSummary is the one-line description in SKILL.md and agent.yaml.
	SkillSummary = "Browse, search, and read CastBot product documentation for capabilities, setup methods, connections, skills, and troubleshooting."
)

const skillBody = `Use these tools whenever the person asks how CastBot works, how to set up or deploy CastBot, how to configure a connection, provider, machine, routine, webhook, notification, or security feature, or when you need to verify an exact CastBot capability, route, or setting before answering.

Stay token-efficient:
1. Call search_docs(query) first when you know the topic (for example "docker ollama", "custom remote mcp", "spend cap", "slack inbound", "redacted vision").
2. Call list_docs(category?) to see the compact table of contents (slugs, summaries, and section headings) when browsing.
3. Call read_doc(slug, section?) to read only the specific section you need. Omit section only when you need the whole page.

These tools are read-only product documentation lookups. They do not inspect private user data or make changes. Do not pass user_id or agent_id. Never guess environment variable names, URLs, or setup steps when the docs are one call away.

If the tools are not listed, end your reply with one castbot-docs fence and no other docs fence. Do not write that fence after the tools are listed.

` + "```castbot-docs\n" + `{"tool":"TOOL"}` + "\n```" + `

Replace TOOL with list_docs, search_docs, or read_doc. Add category, query, slug, section, or limit only when that tool uses them. Do not leave TOOL, QUERY, or SLUG in place.`

// SkillMarkdown is the SKILL.md file, frontmatter plus body.
func SkillMarkdown() string {
	return "---\nname: " + SkillName + "\ndescription: " + SkillSummary + "\n---\n\n" + skillBody + "\n"
}

// Guide is the instructions section served with every bundle.
// The stored instructions file stays unchanged.
func Guide() string {
	return Heading + "\n\n" + skillBody + "\n"
}

// Instructions appends the guide when the heading is not already there.
func Instructions(base string) string {
	if strings.Contains(base, Heading) {
		return base
	}
	base = strings.TrimRight(base, "\n")
	if base == "" {
		return Guide()
	}
	return base + "\n\n" + Guide()
}

// BundleFiles is the skill file merged into a bundle.
func BundleFiles() map[string]string {
	return map[string]string{SkillFile: SkillMarkdown()}
}

// MergeExtras adds the skill file. That path wins over a stored copy.
func MergeExtras(in map[string]string) map[string]string {
	out := make(map[string]string, len(in)+1)
	for name, body := range in {
		out[name] = body
	}
	for name, body := range BundleFiles() {
		out[name] = body
	}
	return out
}

// Spec describes one documentation MCP tool.
type Spec struct {
	Name        string
	Description string
}

// Specs returns the stable tool list in the order castbot-mcp exposes them.
func Specs() []Spec {
	return []Spec{
		{Name: ToolList, Description: "List CastBot documentation pages with slug, category, summary, and section headings. Pass optional category to filter."},
		{Name: ToolSearch, Description: "Search CastBot documentation by keywords and return ranked slugs, matching sections, and snippets."},
		{Name: ToolRead, Description: "Read one CastBot documentation page by slug. Pass optional section to read just that section and save tokens."},
	}
}

// Known reports whether name is a documentation tool.
func Known(name string) bool {
	_, ok := Lookup(name)
	return ok
}

// Lookup returns the spec for a documentation tool name.
func Lookup(name string) (Spec, bool) {
	name = strings.TrimSpace(name)
	for _, spec := range Specs() {
		if spec.Name == name {
			return spec, true
		}
	}
	return Spec{}, false
}
