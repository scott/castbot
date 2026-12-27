package routinetool

import "github.com/scott/castbot/internal/skillapply"

// Apply adds the routines skill and forces the five routine tools to
// always-allow. It does not add an MCP server. Invalid YAML, aliases, and
// a non-mapping root are returned unchanged.
func Apply(text string) string {
	return skillapply.Apply(text, skillapply.Skill{
		Name:    SkillName,
		Summary: SkillSummary,
		Dir:     SkillDir,
		Tools:   []string{ToolList, ToolCreate, ToolUpdate, ToolDelete, ToolRun},
	})
}
