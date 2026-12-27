package machinetool

import "github.com/scott/castbot/internal/skillapply"

// Apply adds the machine skill and forces every machine tool to
// always-allow. It does not add an MCP server. Invalid YAML, aliases, and
// a non-mapping root are returned unchanged.
func Apply(text string) string {
	specs := Specs()
	tools := make([]string, len(specs))
	for i, spec := range specs {
		tools[i] = spec.Name
	}
	return skillapply.Apply(text, skillapply.Skill{
		Name:    SkillName,
		Summary: SkillSummary,
		Dir:     SkillDir,
		Tools:   tools,
	})
}
