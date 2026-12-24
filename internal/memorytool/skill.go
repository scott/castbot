// Package memorytool is the skill and fallback fence every CastBot agent uses
// to search its own past threads (FTS5) and read shared workspace knowledge
// notes. The runtime is not modified. The tools are listed on the agents MCP
// server, and the control plane reads a castbot-memory fence after the turn
// when an older runtime image does not list them yet.
package memorytool

import "strings"

const (
	// SkillName is the skill the runtime loads from the agent directory.
	SkillName = "memory"
	// SkillFile is the skill path merged into every served bundle.
	SkillFile = "skills/memory/SKILL.md"
	// SkillDir is the directory named by the skill path in agent.yaml.
	SkillDir = "skills/memory"

	// ToolSearchMemory searches this agent's past threads using FTS5.
	ToolSearchMemory = "search_memory"
	// ToolListKnowledge lists shared workspace knowledge notes.
	ToolListKnowledge = "list_knowledge"
	// ToolSearchKnowledge searches shared workspace knowledge notes using FTS5.
	ToolSearchKnowledge = "search_knowledge"
	// ToolReadKnowledge reads one shared workspace knowledge note by slug.
	ToolReadKnowledge = "read_knowledge"

	// Fence is the markdown language tag used when the tools are absent.
	Fence = "castbot-memory"
	// Heading marks the served instructions section. Stored instructions omit it.
	Heading = "## CastBot memory and workspace knowledge"

	// PlaceholderTool is the sample tool name in the fence example.
	PlaceholderTool = "TOOL"
	// PlaceholderQuery is the sample query in the fence example.
	PlaceholderQuery = "QUERY"
	// PlaceholderSlug is the sample slug in the fence example.
	PlaceholderSlug = "SLUG"

	// ReadCap is the largest read_knowledge reply egress will forward (40 KiB).
	ReadCap = 40 << 10

	// SkillSummary is the one-line description in SKILL.md and agent.yaml.
	SkillSummary = "Search past chat threads for this agent and read shared workspace knowledge notes."
)

const skillBody = `Use these tools when you need context from earlier threads or shared workspace knowledge:

1. Call search_memory(query, limit?) to search across your earlier threads and routine runs by keywords.
2. Call list_knowledge() to see the shared workspace knowledge notes maintained by the team.
3. Call search_knowledge(query, limit?) to find relevant shared workspace knowledge notes by keywords.
4. Call read_knowledge(slug) to read the full markdown body of one shared workspace knowledge note.

Your own durable notes also live in memory/ (for example memory/notes.md). Shared workspace knowledge is read-only from tools; the workspace team edits it in the Memory panel. Do not pass user_id or agent_id.

If the tools are not listed, end your reply with one castbot-memory fence and no other memory fence. Do not write that fence after the tools are listed.

` + "```castbot-memory\n" + `{"tool":"TOOL"}` + "\n```" + `

Replace TOOL with search_memory, list_knowledge, search_knowledge, or read_knowledge. Add query, slug, or limit only when that tool uses them. Do not leave TOOL, QUERY, or SLUG in place.`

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

// Spec describes one memory or shared knowledge MCP tool.
type Spec struct {
	Name        string
	Description string
}

// Specs returns the stable tool list in the order castbot-mcp exposes them.
func Specs() []Spec {
	return []Spec{
		{Name: ToolSearchMemory, Description: "Search this agent's past chat threads and routine runs by keywords and return ranked snippets."},
		{Name: ToolListKnowledge, Description: "List shared workspace knowledge notes with slug, title, tags, and update time."},
		{Name: ToolSearchKnowledge, Description: "Search shared workspace knowledge notes by keywords and return ranked slugs and snippets."},
		{Name: ToolReadKnowledge, Description: "Read one shared workspace knowledge note by slug."},
	}
}

// Known reports whether name is a memory or shared knowledge tool.
func Known(name string) bool {
	_, ok := Lookup(name)
	return ok
}

// Lookup returns the spec for a memory or shared knowledge tool name.
func Lookup(name string) (Spec, bool) {
	name = strings.TrimSpace(name)
	for _, spec := range Specs() {
		if spec.Name == name {
			return spec, true
		}
	}
	return Spec{}, false
}
