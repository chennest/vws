package cmds

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// skillTarget describes one agent ecosystem's skill locations.
type skillTarget struct {
	id          string
	label       string
	globalDir   string // ~/<agent>/skills
	projectDir  string // ./.<agent>/skills
}

func skillTargets() []skillTarget {
	home, _ := os.UserHomeDir()
	return []skillTarget{
		{id: "claude", label: "Claude Code", globalDir: filepath.Join(home, ".claude", "skills"), projectDir: filepath.Join(".claude", "skills")},
		{id: "codex", label: "Codex", globalDir: filepath.Join(home, ".codex", "skills"), projectDir: filepath.Join(".codex", "skills")},
		{id: "agents", label: "agents (DSH/通用)", globalDir: filepath.Join(home, ".agents", "skills"), projectDir: filepath.Join(".agents", "skills")},
	}
}

// manifestName is the metadata file vws drops into an installed skill to
// remember where it came from (enables `vws skill update`).
const manifestName = ".vws-source.json"

type skillManifest struct {
	Source   string    `json:"source"`
	AddedAt  time.Time `json:"added_at"`
	Target   string    `json:"target"`
	Scope    string    `json:"scope"`
}

var skillNameRe = regexp.MustCompile(`(?m)^name:\s*(\S+)`)

// parseSkillName extracts the name from SKILL.md YAML frontmatter, falling
// back to the directory base name.
func parseSkillName(skillDir string) string {
	data, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md"))
	if err == nil {
		if m := skillNameRe.FindSubmatch(data); m != nil {
			return string(m[1])
		}
	}
	return filepath.Base(skillDir)
}

// resolveSkillSource accepts a SKILL.md file path or a skill directory and
// returns the skill directory.
func resolveSkillSource(src string) (string, error) {
	info, err := os.Stat(src)
	if err != nil {
		return "", fmt.Errorf("skill source not found: %s", src)
	}
	if !info.IsDir() {
		return filepath.Dir(src), nil
	}
	if _, err := os.Stat(filepath.Join(src, "SKILL.md")); err != nil {
		return "", fmt.Errorf("%s has no SKILL.md inside", src)
	}
	abs, err := filepath.Abs(src)
	if err != nil {
		return "", err
	}
	return abs, nil
}

// copySkillDir copies srcDir into dstParent/<name>, excluding vws manifests.
func copySkillDir(srcDir, dstParent, name string) (string, error) {
	dst := filepath.Join(dstParent, name)
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return "", err
	}
	err := filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			rel, _ := filepath.Rel(srcDir, path)
			if rel == "." {
				return nil
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if d.Name() == manifestName {
			return nil // stale manifests from the source are not copied
		}
		rel, rerr := filepath.Rel(srcDir, path)
		if rerr != nil {
			return rerr
		}
		return copyFile(path, filepath.Join(dst, rel))
	})
	if err != nil {
		return "", err
	}
	return dst, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func writeManifest(skillDir, source, target, scope string) error {
	m := skillManifest{Source: source, AddedAt: time.Now().UTC(), Target: target, Scope: scope}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(skillDir, manifestName), b, 0o644)
}

func readManifest(skillDir string) (*skillManifest, error) {
	b, err := os.ReadFile(filepath.Join(skillDir, manifestName))
	if err != nil {
		return nil, err
	}
	var m skillManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// parseTargetList resolves a comma-separated target selector ("all" or
// "claude,codex,agents") to concrete targets.
func parseTargetList(spec string) ([]skillTarget, error) {
	all := skillTargets()
	if spec == "" || spec == "all" {
		return all, nil
	}
	want := strings.Split(spec, ",")
	var out []skillTarget
	for _, w := range want {
		w = strings.TrimSpace(strings.ToLower(w))
		found := false
		for _, t := range all {
			if t.id == w {
				out = append(out, t)
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("unknown target %q (valid: claude, codex, agents, all)", w)
		}
	}
	return out, nil
}

// parseScopeList resolves a comma-separated scope selector.
func parseScopeList(spec string) ([]string, error) {
	if spec == "" {
		return []string{"global"}, nil
	}
	var out []string
	for _, s := range strings.Split(spec, ",") {
		s = strings.TrimSpace(strings.ToLower(s))
		if s != "global" && s != "project" {
			return nil, fmt.Errorf("unknown scope %q (valid: global, project)", s)
		}
		out = append(out, s)
	}
	return out, nil
}

func targetDir(t skillTarget, scope string) string {
	if scope == "project" {
		return t.projectDir
	}
	return t.globalDir
}

// Skill implements the `vws skill` subcommands:
//
//	vws skill add SRC [--name N] [--target t1,t2|all] [--scope global,project]
//	vws skill update [--name N] [--target ...] [--scope ...]
//	vws skill remove NAME [--target ...] [--scope ...]
//	vws skill list
func Skill(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: vws skill add|update|remove|list ... (see README)")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "add":
		return skillAdd(rest)
	case "update":
		return skillUpdate(rest)
	case "remove", "rm":
		return skillRemove(rest)
	case "list", "ls":
		return skillList(rest)
	default:
		return fmt.Errorf("unknown skill subcommand %q (valid: add, update, remove, list)", sub)
	}
}

func skillFlags(cmd string) (*flag.FlagSet, *string, *string, *string) {
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	target := fs.String("target", "all", "targets: claude, codex, agents, all (comma-separated)")
	scope := fs.String("scope", "global", "scopes: global, project (comma-separated)")
	name := fs.String("name", "", "skill name (default: from SKILL.md frontmatter / dir name)")
	return fs, target, scope, name
}

func skillAdd(args []string) error {
	fs, targetSpec, scopeSpec, nameFlag := skillFlags("add")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"target": true, "scope": true, "name": true})); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: vws skill add <SKILL.md 或 skill 目录> [--name N] [--target ...] [--scope ...]")
	}
	src, err := resolveSkillSource(fs.Arg(0))
	if err != nil {
		return err
	}
	targets, err := parseTargetList(*targetSpec)
	if err != nil {
		return err
	}
	scopes, err := parseScopeList(*scopeSpec)
	if err != nil {
		return err
	}
	name := *nameFlag
	if name == "" {
		name = parseSkillName(src)
	}
	if name == "" || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("invalid skill name %q", name)
	}

	for _, t := range targets {
		for _, scope := range scopes {
			dst, err := copySkillDir(src, targetDir(t, scope), name)
			if err != nil {
				return fmt.Errorf("install to %s(%s): %w", t.id, scope, err)
			}
			if err := writeManifest(dst, src, t.id, scope); err != nil {
				return err
			}
			rel, _ := filepath.Rel(mustWd(), dst)
			fmt.Printf("  ✓ %-7s %-7s %s\n", t.id, scope, rel)
		}
	}
	fmt.Printf("skill %q installed from %s\n", name, src)
	return nil
}

func skillUpdate(args []string) error {
	fs, targetSpec, scopeSpec, nameFlag := skillFlags("update")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"target": true, "scope": true, "name": true})); err != nil {
		return err
	}
	if *nameFlag == "" {
		return fmt.Errorf("--name is required for update (or run add again to re-install)")
	}
	targets, err := parseTargetList(*targetSpec)
	if err != nil {
		return err
	}
	scopes, err := parseScopeList(*scopeSpec)
	if err != nil {
		return err
	}
	updated := 0
	for _, t := range targets {
		for _, scope := range scopes {
			dst := filepath.Join(targetDir(t, scope), *nameFlag)
			m, err := readManifest(dst)
			if err != nil {
				fmt.Printf("  – %-7s %-7s %s: 未安装或无来源记录（用 add 安装）\n", t.id, scope, *nameFlag)
				continue
			}
			if _, err := copySkillDir(m.Source, targetDir(t, scope), *nameFlag); err != nil {
				return fmt.Errorf("update %s(%s): %w", t.id, scope, err)
			}
			if err := writeManifest(dst, m.Source, t.id, scope); err != nil {
				return err
			}
			fmt.Printf("  ✓ %-7s %-7s ← %s\n", t.id, scope, m.Source)
			updated++
		}
	}
	fmt.Printf("updated %d location(s)\n", updated)
	return nil
}

func skillRemove(args []string) error {
	fs, targetSpec, scopeSpec, _ := skillFlags("remove")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"target": true, "scope": true})); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: vws skill remove NAME [--target ...] [--scope ...]")
	}
	name := fs.Arg(0)
	targets, err := parseTargetList(*targetSpec)
	if err != nil {
		return err
	}
	scopes, err := parseScopeList(*scopeSpec)
	if err != nil {
		return err
	}
	for _, t := range targets {
		for _, scope := range scopes {
			dst := filepath.Join(targetDir(t, scope), name)
			if _, err := os.Stat(dst); err != nil {
				continue
			}
			if err := os.RemoveAll(dst); err != nil {
				return fmt.Errorf("remove %s(%s): %w", t.id, scope, err)
			}
			fmt.Printf("  ✓ removed %-7s %-7s %s\n", t.id, scope, dst)
		}
	}
	return nil
}

func skillList(args []string) error {
	for _, t := range skillTargets() {
		for _, scope := range []string{"global", "project"} {
			dir := targetDir(t, scope)
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			var names []string
			for _, e := range entries {
				if e.IsDir() {
					if _, err := os.Stat(filepath.Join(dir, e.Name(), "SKILL.md")); err == nil {
						names = append(names, e.Name())
					}
				}
			}
			if len(names) == 0 {
				continue
			}
			sort.Strings(names)
			rel := dir
			if r, err := filepath.Rel(mustWd(), dir); err == nil && !strings.HasPrefix(r, "..") {
				rel = r
			}
			fmt.Printf("%s [%s] %s:\n", t.label, scope, rel)
			for _, n := range names {
				src := ""
				if m, err := readManifest(filepath.Join(dir, n)); err == nil {
					src = "  ← " + m.Source
				}
				fmt.Printf("  %s%s\n", n, src)
			}
		}
	}
	return nil
}

func mustWd() string {
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	return wd
}
