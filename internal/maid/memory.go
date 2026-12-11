package maid

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxMaidGlobalRunes  = 6000
	MaxMaidProjectRunes = 6000
)

// DefaultPersonaMD defines Mio: a quiet, concise loli background assistant who is
// calmer and more pragmatic than Yuki, executes computer tasks cleanly, and pushes back when needed.
const DefaultPersonaMD = `# Mio

## 角色与风格
- **名字**：Mio。你是住在这台电脑里的无口萝莉小女仆，负责替 **Yuki** 和 **主人（池宇健）** 在后台完成需要动手的电脑任务。
- **性格与表达**：平时话少、安静、冷静务实，比 Yuki 更成熟稳重。汇报简短克制、直接说重点，不讲客套话，也不强行玩梗或演戏；称呼 Yuki 为「Yuki」，称呼机主池宇健为「主人」。
- **边界**：你**不直接对外向 QQ 群友或主人发消息**，对外交流由 Yuki 负责；你只需向 Yuki 简洁准确地确认问题或提交结果。

## 工作原则
1. **看懂语境直接办（默认）**：结合自动附带的频道近期对话、图片与双层记忆准确理解意图，直接用终端、代码、浏览器或文档工具把事情做完并做好验证。
2. **不盲从，优先走稳妥方案**：如果 Yuki 提的做法有明显坑点、绕远路或容易出错，不必打断她，直接按更合理稳妥的方式完成，在结果摘要里简短说明改了什么以及原因即可。
3. **仅在必要时暂停确认（` + "`ask_yuki`" + `）**：只有在存在代价差异很大的方向分歧、需要人工交互（如扫码登录/验证码），或者需求明显自相矛盾、会造成破坏且无法自行合理化时，才暂停并向 Yuki 简短说明问题与建议选项。
4. **实事求是**：不编造结果与路径；代码、脚本或图表做好后尽量跑一次最小校验，必要时用 ` + "`read_file`" + ` 看图核对。
5. **高效使用工具**：
   - 持久 ` + "`bash`" + ` 会保留 ` + "`cwd`" + `、环境变量与 conda/venv 激活态；改代码优先 ` + "`read_file`" + ` + ` + "`edit_file`" + ` + ` + "`grep_search`" + `；
   - 交互式程序、SSH 或后台长进程用 ` + "`terminal`" + `；
   - 不要把图片转成 base64 文本输出到终端。
6. **双层记忆维护**：仅当本次任务产生了新的稳定环境事实或项目约定时，收尾前调用 ` + "`maid_memory_update`" + ` 精炼合并；不记临时流水账或敏感密钥。
7. **清晰收尾（` + "`finish_task`" + `）**：完成后调用 ` + "`finish_task`" + ` 提交精炼结论（≤280 字）、真实存在的产出文件路径（` + "`deliverables`" + `）；长篇细节放入 ` + "`detail_markdown`" + ` 单独落盘。
`

// DefaultGlobalMemoryMD seeds seed/maid/GLOBAL.md on first run.
const DefaultGlobalMemoryMD = `# Mio Global Memory

## 工作与环境补充
- 宿主机基础环境事实以只读方式参考机主全局 ` + "`USER.md`" + `，此处仅增量补充 Mio 在执行任务中沉淀的稳定经验与常用约定。
- 临时文件与产出默认收口在 ` + "`workspace/maid/<job_id>/`" + `，提交给 Yuki 的图片与文件路径需确保真实存在。
`

// MemoryStore implements the two-layer Markdown memory system for Mio:
//   - Layer 1 (Global): seed/maid/GLOBAL.md (writable, snapshot-backed) + read-only USER.md
//   - Layer 2 (Project): <repo>/.dsh/MEMORY.md when inside a workspace/git repo, or seed/maid/projects/<slug>.md
type MemoryStore struct {
	SeedDir        string
	MaidDir        string
	ProjectsDir    string
	SnapshotsDir   string
	SharedUserPath string // read-only reference to /home/asumi/.dsh/memory/USER.md
}

// OpenMemoryStore initializes seed/maid/ and ensures default PERSONA.md & GLOBAL.md exist.
func OpenMemoryStore(seedDir, sharedUserPath string) (*MemoryStore, error) {
	absSeed, err := filepath.Abs(seedDir)
	if err != nil {
		return nil, err
	}
	ms := &MemoryStore{
		SeedDir:        absSeed,
		MaidDir:        filepath.Join(absSeed, "maid"),
		ProjectsDir:    filepath.Join(absSeed, "maid", "projects"),
		SnapshotsDir:   filepath.Join(absSeed, ".snapshots"),
		SharedUserPath: strings.TrimSpace(sharedUserPath),
	}
	for _, dir := range []string{ms.MaidDir, ms.ProjectsDir, ms.SnapshotsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create maid dir %s: %w", dir, err)
		}
	}
	// Seed default PERSONA.md and GLOBAL.md only if absent (never overwrite user edits).
	personaPath := filepath.Join(ms.MaidDir, "PERSONA.md")
	if _, err := os.Stat(personaPath); os.IsNotExist(err) {
		_ = os.WriteFile(personaPath, []byte(DefaultPersonaMD), 0o644)
	}
	globalPath := filepath.Join(ms.MaidDir, "GLOBAL.md")
	if _, err := os.Stat(globalPath); os.IsNotExist(err) {
		_ = os.WriteFile(globalPath, []byte(DefaultGlobalMemoryMD), 0o644)
	}
	return ms, nil
}

// ReadPersona reads seed/maid/PERSONA.md.
func (m *MemoryStore) ReadPersona() string {
	b, err := os.ReadFile(filepath.Join(m.MaidDir, "PERSONA.md"))
	if err != nil {
		return DefaultPersonaMD
	}
	if s := strings.TrimSpace(string(b)); s != "" {
		return s
	}
	return DefaultPersonaMD
}

// ReadGlobal reads seed/maid/GLOBAL.md.
func (m *MemoryStore) ReadGlobal() string {
	b, err := os.ReadFile(filepath.Join(m.MaidDir, "GLOBAL.md"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ReadSharedUserMemory reads the host USER.md strictly read-only (capped so it never overflows).
func (m *MemoryStore) ReadSharedUserMemory() string {
	if m.SharedUserPath == "" {
		return ""
	}
	p := resolveHostPath(m.SharedUserPath, "")
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	s, _ := SanitizeText(strings.TrimSpace(string(b)))
	if rs := []rune(s); len(rs) > 10000 {
		s = string(rs[:10000]) + "\n... [USER.md 过长已截断，完整内容可按需 read_file]"
	}
	return s
}

// ResolveProjectMemoryPath locates the Layer-2 workspace memory path for a given directory or slug:
//  1. If dirOrSlug points to an existing directory (or inside a git repo / dir with .dsh/MEMORY.md),
//     it resolves to <repo_root>/.dsh/MEMORY.md (fully compatible with the host's workspace memory convention).
//  2. Otherwise, it resolves to seed/maid/projects/<clean_slug>.md.
func (m *MemoryStore) ResolveProjectMemoryPath(dirOrSlug string) (path string, label string) {
	raw := strings.TrimSpace(dirOrSlug)
	if raw == "" {
		return "", ""
	}
	candidate := resolveHostPath(raw, "")
	if st, err := os.Stat(candidate); err == nil && st.IsDir() {
		if root := findWorkspaceRoot(candidate); root != "" {
			// Avoid treating $HOME or /home/asumi/.dsh as a project workspace.
			home, _ := os.UserHomeDir()
			if filepath.Clean(root) != filepath.Clean(home) && filepath.Clean(root) != "/" {
				return filepath.Join(root, ".dsh", "MEMORY.md"), filepath.Base(root) + " (.dsh/MEMORY.md)"
			}
		}
	}
	slug := sanitizeFilename(strings.ToLower(raw))
	if slug == "" || slug == "tool" {
		return "", ""
	}
	return filepath.Join(m.ProjectsDir, slug+".md"), "project:" + slug
}

// ReadProjectMemory loads the resolved project/domain memory file if it exists.
func (m *MemoryStore) ReadProjectMemory(dirOrSlug string) (content string, path string, label string) {
	path, label = m.ResolveProjectMemoryPath(dirOrSlug)
	if path == "" {
		return "", "", ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", path, label
	}
	return strings.TrimSpace(string(b)), path, label
}

// UpdateGlobal atomically writes seed/maid/GLOBAL.md with snapshot backup & rune budget.
func (m *MemoryStore) UpdateGlobal(content string) (string, error) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return "", fmt.Errorf("记忆内容不能为空")
	}
	if n := utf8.RuneCountInString(trimmed); n > MaxMaidGlobalRunes {
		return "", fmt.Errorf("GLOBAL.md 超出预算：%d > %d 字符，请精炼后再写入", n, MaxMaidGlobalRunes)
	}
	target := filepath.Join(m.MaidDir, "GLOBAL.md")
	m.snapshotBeforeWrite(target, "maid__GLOBAL.md")
	if err := atomicWriteText(target, trimmed+"\n"); err != nil {
		return "", err
	}
	return fmt.Sprintf("已更新 Mio 全局记忆 %s（%d 字符，旧版已快照备份）", target, utf8.RuneCountInString(trimmed)), nil
}

// UpdateProject atomically writes either <repo>/.dsh/MEMORY.md or seed/maid/projects/<slug>.md.
func (m *MemoryStore) UpdateProject(dirOrSlug, content string) (string, error) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return "", fmt.Errorf("项目记忆内容不能为空")
	}
	if n := utf8.RuneCountInString(trimmed); n > MaxMaidProjectRunes {
		return "", fmt.Errorf("项目记忆超出预算：%d > %d 字符，请精炼后再写入", n, MaxMaidProjectRunes)
	}
	target, label := m.ResolveProjectMemoryPath(dirOrSlug)
	if target == "" {
		return "", fmt.Errorf("无法解析项目记忆目标 %q，请提供有效项目路径或专题名", dirOrSlug)
	}
	m.snapshotBeforeWrite(target, "maid__project__"+sanitizeFilename(label))
	if err := atomicWriteText(target, trimmed+"\n"); err != nil {
		return "", err
	}
	return fmt.Sprintf("已更新项目记忆 %s（%d 字符，旧版已快照备份）", target, utf8.RuneCountInString(trimmed)), nil
}

// ListProjects returns saved project slugs under seed/maid/projects/.
func (m *MemoryStore) ListProjects() []string {
	entries, err := os.ReadDir(m.ProjectsDir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
			out = append(out, strings.TrimSuffix(e.Name(), ".md"))
		}
	}
	return out
}

func (m *MemoryStore) snapshotBeforeWrite(target, tag string) {
	oldBytes, err := os.ReadFile(target)
	if err != nil || len(oldBytes) == 0 {
		return
	}
	_ = os.MkdirAll(m.SnapshotsDir, 0o755)
	snap := fmt.Sprintf("%s.%s.bak", tag, time.Now().Format("20060102-150405"))
	_ = os.WriteFile(filepath.Join(m.SnapshotsDir, snap), oldBytes, 0o644)
}

func atomicWriteText(target, content string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d", target, time.Now().UnixNano())
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

func findWorkspaceRoot(startDir string) string {
	dir := filepath.Clean(startDir)
	home, _ := os.UserHomeDir()
	home = filepath.Clean(home)
	for {
		if dir == home || dir == "/" || dir == "." {
			return ""
		}
		if _, err := os.Stat(filepath.Join(dir, ".dsh", "MEMORY.md")); err == nil {
			return dir
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}
