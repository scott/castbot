package bundle

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/scott/castbot/internal/agentskill"
)

func TestInstallRejectsIntermediateSymlink(t *testing.T) {
	root := t.TempDir()
	agentDir := filepath.Join(root, "agent")
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	// Plant an intermediate symlink inside agentDir pointing outside.
	if err := os.Symlink(outside, filepath.Join(agentDir, "skills")); err != nil {
		t.Fatal(err)
	}

	raw, _, err := ArchiveFiles("name: test\n", "hi\n", map[string]string{
		agentskill.SkillFile: "skill",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := Install(agentDir, raw); err == nil {
		t.Fatal("Install followed intermediate symlink skills -> outside")
	}
	if _, err := os.Stat(filepath.Join(outside, "create-agent", "SKILL.md")); !os.IsNotExist(err) {
		t.Fatal("Install wrote through intermediate symlink")
	}
	info, err := os.Stat(outside)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("Install changed outside directory mode to %o", info.Mode().Perm())
	}
}
