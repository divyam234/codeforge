package skills

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadSkillDirectory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "review")
	if err := os.MkdirAll(filepath.Join(dir, "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	skillMD := "---\nname: review\ndescription: Review repository changes.\nmetadata:\n  owner: engineering\n---\n\n# Review\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(skillMD), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "references", "checks.md"), []byte("# Checks\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	skill, err := loadSkill(dir, "review")
	if err != nil {
		t.Fatal(err)
	}
	if skill.URI != "skill://codeforge/review/SKILL.md" || skill.Frontmatter["name"] != "review" {
		t.Fatalf("unexpected skill: %#v", skill)
	}
	if len(skill.Files) != 2 {
		t.Fatalf("skill files = %d, want 2: %#v", len(skill.Files), skill.Files)
	}
	if skill.Files[0].URI != "skill://codeforge/review/SKILL.md" || skill.Files[1].URI != "skill://codeforge/review/references/checks.md" {
		t.Fatalf("unexpected skill resources: %#v", skill.Files)
	}
}

func TestLoadSkillRejectsMismatchedNameAndSymlink(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "review")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: other\ndescription: nope\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSkill(dir, "review"); err == nil {
		t.Fatal("expected mismatched name error")
	}

	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: review\ndescription: ok\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "outside.txt")
	if err := os.WriteFile(target, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "linked.txt")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := loadSkill(dir, "review"); err == nil {
		t.Fatal("expected symlink rejection")
	}
}
