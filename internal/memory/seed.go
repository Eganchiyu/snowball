package memory

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// Soft rune budgets keep Layer-0 system prompt compact and KV-cache friendly.
	MaxNotebookRunes = 1200
	MaxGroupDocRunes = 1000
	MaxNoteDocRunes  = 1000
)

// Seed manages the portable plain-text Markdown memory files of an individual Yuki instance.
type Seed struct {
	Dir string
}

// OpenSeed ensures the canonical seed directory layout exists.
func OpenSeed(dir string) (*Seed, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("seed dir is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for _, sub := range []string{
		abs,
		filepath.Join(abs, "memory"),
		filepath.Join(abs, "memory", "groups"),
		filepath.Join(abs, "memory", "people"),
		filepath.Join(abs, "assets", "stickers"),
		filepath.Join(abs, ".snapshots"),
	} {
		if err := os.MkdirAll(sub, 0o755); err != nil {
			return nil, fmt.Errorf("create seed dir %s: %w", sub, err)
		}
	}
	return &Seed{Dir: abs}, nil
}

// ReadSoul reads the read-only core identity file SOUL.md.
func (s *Seed) ReadSoul() string {
	b, err := os.ReadFile(filepath.Join(s.Dir, "SOUL.md"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ReadNotebook reads NOTEBOOK.md (Yuki's upgraded Markdown notebook).
func (s *Seed) ReadNotebook() string {
	b, err := os.ReadFile(filepath.Join(s.Dir, "NOTEBOOK.md"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ReadGroupMemory reads the channel-scoped permanent Markdown archive memory/groups/<gid>.md.
func (s *Seed) ReadGroupMemory(groupID string) string {
	gid := strings.TrimSpace(groupID)
	if gid == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(s.Dir, "memory", "groups", gid+".md"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// GroupName reads the human-readable group title from memory/groups/<gid>.md,
// whose first line is "# 群档案：<名> (<gid>)". Placeholder titles that only repeat
// the numeric id are reported as empty so callers can fall back to the raw group id.
func (s *Seed) GroupName(groupID string) string {
	gid := strings.TrimSpace(groupID)
	if gid == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(s.Dir, "memory", "groups", gid+".md"))
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0])
	const prefix = "# 群档案："
	if !strings.HasPrefix(line, prefix) {
		return ""
	}
	name := strings.TrimSpace(strings.TrimPrefix(line, prefix))
	if i := strings.LastIndex(name, " ("); i > 0 {
		name = strings.TrimSpace(name[:i])
	}
	if name == "" || name == "QQ群 "+gid {
		return ""
	}
	return name
}

// ReadOngoing reads memory/ongoing.md.
func (s *Seed) ReadOngoing() string {
	b, err := os.ReadFile(filepath.Join(s.Dir, "memory", "ongoing.md"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ReadPersonMemory reads memory/people/<name>.md.
func (s *Seed) ReadPersonMemory(name string) string {
	n := strings.TrimSpace(name)
	if n == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(s.Dir, "memory", "people", n+".md"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ResolveWritablePath validates a writable Markdown memory path.
// SOUL.md is explicitly read-only and rejected here to prevent persona drift.
func (s *Seed) ResolveWritablePath(rel string) (string, int, error) {
	cleaned := filepath.Clean(strings.TrimSpace(rel))
	if cleaned == "" || cleaned == "." || filepath.IsAbs(cleaned) || strings.HasPrefix(cleaned, "..") {
		return "", 0, fmt.Errorf("invalid memory path %q", rel)
	}
	slash := filepath.ToSlash(cleaned)
	if strings.EqualFold(slash, "SOUL.md") {
		return "", 0, fmt.Errorf("SOUL.md is read-only and cannot be modified by tools")
	}
	limit := 0
	switch {
	case slash == "NOTEBOOK.md":
		limit = MaxNotebookRunes
	case strings.HasPrefix(slash, "memory/groups/") && strings.HasSuffix(slash, ".md"):
		limit = MaxGroupDocRunes
	case strings.HasPrefix(slash, "memory/") && strings.HasSuffix(slash, ".md"):
		limit = MaxNoteDocRunes
	default:
		return "", 0, fmt.Errorf("path %q must be NOTEBOOK.md or memory/**/*.md", rel)
	}

	full := filepath.Join(s.Dir, cleaned)
	absFull, err := filepath.Abs(full)
	if err != nil {
		return "", 0, err
	}
	if !strings.HasPrefix(absFull, s.Dir+string(filepath.Separator)) {
		return "", 0, fmt.Errorf("path escapes seed directory: %q", rel)
	}
	return absFull, limit, nil
}

// ReadNote reads any readable Markdown memory file (including SOUL.md).
func (s *Seed) ReadNote(rel string) (string, error) {
	cleaned := filepath.Clean(strings.TrimSpace(rel))
	if cleaned == "" || cleaned == "." || filepath.IsAbs(cleaned) || strings.HasPrefix(cleaned, "..") {
		return "", fmt.Errorf("invalid memory path %q", rel)
	}
	slash := filepath.ToSlash(cleaned)
	if slash != "SOUL.md" && slash != "NOTEBOOK.md" && !strings.HasPrefix(slash, "memory/") {
		return "", fmt.Errorf("path %q is outside readable memory scope", rel)
	}
	full := filepath.Join(s.Dir, cleaned)
	absFull, err := filepath.Abs(full)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(absFull, s.Dir+string(filepath.Separator)) {
		return "", fmt.Errorf("path escapes seed directory: %q", rel)
	}
	b, err := os.ReadFile(absFull)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// WriteNote atomically updates NOTEBOOK.md or memory/**/*.md with rune budget enforcement
// and pre-write snapshot backup under .snapshots/.
func (s *Seed) WriteNote(rel, content string) error {
	full, maxRunes, err := s.ResolveWritablePath(rel)
	if err != nil {
		return err
	}
	trimmed := strings.TrimSpace(content)
	if n := utf8.RuneCountInString(trimmed); maxRunes > 0 && n > maxRunes {
		return fmt.Errorf("%s exceeds budget: %d runes > max %d runes (please condense before writing)", rel, n, maxRunes)
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	// Save rolling pre-write backup so accidental LLM edits can always be restored.
	if oldBytes, err := os.ReadFile(full); err == nil && len(oldBytes) > 0 {
		safeName := strings.ReplaceAll(filepath.ToSlash(filepath.Clean(rel)), "/", "__")
		snapName := fmt.Sprintf("%s.%s.bak", safeName, time.Now().Format("20060102-150405"))
		_ = os.WriteFile(filepath.Join(s.Dir, ".snapshots", snapName), oldBytes, 0o644)
	}

	tmp := full + ".tmp"
	if err := os.WriteFile(tmp, []byte(trimmed+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, full)
}

// ListNotes enumerates NOTEBOOK.md and memory/**/*.md for consolidation or inspection.
func (s *Seed) ListNotes() []string {
	var out []string
	if info, err := os.Stat(filepath.Join(s.Dir, "NOTEBOOK.md")); err == nil && !info.IsDir() {
		out = append(out, "NOTEBOOK.md")
	}
	memRoot := filepath.Join(s.Dir, "memory")
	_ = filepath.WalkDir(memRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".md") {
			return nil
		}
		if rel, rerr := filepath.Rel(s.Dir, path); rerr == nil {
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(out)
	return out
}
