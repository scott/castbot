package secretask

import "github.com/scott/castbot/internal/skillapply"

// Apply adds the API key skill and forces request_secret and delete_secret
// to always-allow. The card is the consent. Invalid YAML, aliases, and a
// non-mapping root are returned unchanged.
func Apply(text string) string {
	return skillapply.Apply(text, skillapply.Skill{
		Name:    SkillName,
		Summary: SkillSummary,
		Dir:     SkillDir,
		Tools:   []string{ToolSave, ToolDelete},
	})
}
