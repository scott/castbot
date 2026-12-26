package memorytool

import "github.com/scott/castbot/internal/skillapply"

// Apply adds the memory skill and sets every memory and shared knowledge read
// tool to always-allow. Invalid YAML, aliases, and non-mapping roots are
// returned unchanged.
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
