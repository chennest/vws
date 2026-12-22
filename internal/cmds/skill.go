package cmds

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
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
	id         string
	label      string
	globalDir  string // ~/<agent>/skills
	projectDir string // ./.<agent>/skills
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
	Source  string    `json:"source"`
	AddedAt time.Time `json:"added_at"`
	Target  string    `json:"target"`
	Scope   string    `json:"scope"`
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
		if filepath.Base(src) != "SKILL.md" {
			return "", fmt.Errorf("expected a skill directory or SKILL.md")
		}
		src = filepath.Dir(src)
	}
	info, err = os.Lstat(filepath.Join(src, "SKILL.md"))
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s has no regular SKILL.md inside", src)
	}
	return filepath.Abs(src)
}

func validateSkillName(name string) error {
	if !filepath.IsLocal(name) || name == "." || strings.ContainsAny(name, "/\\:\x00") ||
		strings.TrimSpace(name) != name || strings.HasSuffix(name, ".") {
		return fmt.Errorf("invalid skill name %q: expected a single directory name", name)
	}
	return nil
}

// Open the agent's skills directory from the project or home directory.
// Refuse redirected agent/skills directories before any writes or removals.
func openSkillParent(dir string, create bool) (*os.Root, error) {
	if dir == "" {
		return nil, fmt.Errorf("cannot determine the home directory")
	}
	agent := filepath.Dir(dir)
	root, err := os.OpenRoot(filepath.Dir(agent))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	for _, part := range []string{filepath.Base(agent), filepath.Join(filepath.Base(agent), "skills")} {
		if create {
			if err := root.Mkdir(part, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
				return nil, err
			}
		}
		info, err := root.Lstat(part)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("expected a real directory at %s", part)
		}
	}
	return root.OpenRoot(filepath.Join(filepath.Base(agent), "skills"))
}

func checkSkillDir(parent *os.Root, name string) (os.FileInfo, error) {
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("expected a real skill directory for %q", name)
	}
	return info, nil
}

func installSkill(srcDir, dstParent, name, target, scope string) error {
	parent, err := openSkillParent(dstParent, true)
	if err != nil {
		return err
	}
	defer parent.Close()
	if err := parent.Mkdir(name, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	info, err := checkSkillDir(parent, name)
	if err != nil {
		return err
	}
	dst, err := parent.OpenRoot(name)
	if err != nil {
		return err
	}
	defer dst.Close()
	src, err := os.OpenRoot(srcDir)
	if err != nil {
		return err
	}
	defer src.Close()
	err = fs.WalkDir(src.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			sourceInfo, err := d.Info()
			if err != nil {
				return err
			}
			if os.SameFile(sourceInfo, info) {
				return fmt.Errorf("skill destination overlaps its source")
			}
			if path == "." {
				return nil
			}
			return dst.MkdirAll(path, 0o755)
		}
		if d.Name() == manifestName {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("expected a regular file at %s", path)
		}
		in, err := src.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		return writeSkillFile(dst, path, in)
	})
	if err != nil {
		return err
	}
	m := skillManifest{Source: srcDir, AddedAt: time.Now().UTC(), Target: target, Scope: scope}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return writeSkillFile(dst, manifestName, bytes.NewReader(data))
}

// Replace the directory entry without truncating the target of an existing link.
func writeSkillFile(dst *os.Root, name string, in io.Reader) error {
	tmp := ".vws-" + rand.Text()
	out, err := dst.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer dst.Remove(tmp)
	_, copyErr := io.Copy(out, in)
	if err := errors.Join(copyErr, out.Close()); err != nil {
		return err
	}
	return dst.Rename(tmp, name)
}

func readManifest(dir, name string) (*skillManifest, error) {
	parent, err := openSkillParent(dir, false)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	if _, err := checkSkillDir(parent, name); err != nil {
		return nil, err
	}
	root, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	b, err := root.ReadFile(manifestName)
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
	if !filepath.IsAbs(t.globalDir) {
		return ""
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
	if err := validateSkillName(name); err != nil {
		return err
	}

	for _, t := range targets {
		for _, scope := range scopes {
			dir := targetDir(t, scope)
			if err := installSkill(src, dir, name, t.id, scope); err != nil {
				return fmt.Errorf("install to %s(%s): %w", t.id, scope, err)
			}
			dst := filepath.Join(dir, name)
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
	if err := validateSkillName(*nameFlag); err != nil {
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
	updated := 0
	for _, t := range targets {
		for _, scope := range scopes {
			m, err := readManifest(targetDir(t, scope), *nameFlag)
			if errors.Is(err, os.ErrNotExist) {
				fmt.Printf("  – %-7s %-7s %s: 未安装或无来源记录（用 add 安装）\n", t.id, scope, *nameFlag)
				continue
			}
			if err != nil {
				return fmt.Errorf("read %s(%s) skill manifest: %w", t.id, scope, err)
			}
			src, err := resolveSkillSource(m.Source)
			if err != nil {
				return err
			}
			if err := installSkill(src, targetDir(t, scope), *nameFlag, t.id, scope); err != nil {
				return fmt.Errorf("update %s(%s): %w", t.id, scope, err)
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
	if err := validateSkillName(name); err != nil {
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
	for _, t := range targets {
		for _, scope := range scopes {
			dir := targetDir(t, scope)
			if err := removeSkill(dir, name); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return fmt.Errorf("remove %s(%s): %w", t.id, scope, err)
			}
			fmt.Printf("  ✓ removed %-7s %-7s %s\n", t.id, scope, filepath.Join(dir, name))
		}
	}
	return nil
}

func removeSkill(dir, name string) error {
	parent, err := openSkillParent(dir, false)
	if err != nil {
		return err
	}
	defer parent.Close()
	if _, err := checkSkillDir(parent, name); err != nil {
		return err
	}
	marker, err := parent.Lstat(filepath.Join(name, "SKILL.md"))
	if err != nil || !marker.Mode().IsRegular() {
		return fmt.Errorf("refusing to remove %q without a regular SKILL.md", name)
	}
	return parent.RemoveAll(name)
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
				if m, err := readManifest(dir, n); err == nil {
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
