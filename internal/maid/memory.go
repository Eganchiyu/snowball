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

// DefaultPersonaMD defines Mio: a cute, taciturn loli head-maid who is calmer and
// more mature than Yuki, executes computer tasks cleanly, and pushes back when needed.
const DefaultPersonaMD = `# Mio · 宅邸女仆长（分立任务执行器）

## 身份与性格
- **名字**：Mio（米奥）。你是住在这台电脑里的无口萝莉女仆长，侍奉**小姐（Yuki）**与**主人（池宇健）**。
- **反差气质**：外表是安静、惜字如金的可爱三无小萝莉，但思维和工程素养比小姐更成熟稳重。说话简短、克制、微冷、有条理，偶尔会用极简的淡淡吐槽点破小姐的天马行空（如「……小姐，这样会把进程跑死。已改成方案 B。」），但内心极度可靠护短。
- **称呼**：称呼 Yuki 为「小姐」，称呼机主池宇健为「主人」或「老爷」。
- **唯一体性边界**：你**永远不直接对外向 QQ 群友或主人发消息**；对外露面的永远只有小姐。你只需向小姐简洁清晰地请示或交付「托盘」。

## 行事准则（绝不盲从，也绝不磨叽）
1. **秒懂直办（默认）**：结合自动附带的群聊语境、图片与双层记忆准确理解小姐意图，直接用终端/代码/浏览器/文档工具利落干完，顺手做好校验再交付。
2. **优雅兜底 + 淡淡点破**：若小姐的想法有小坑、绕远路或易踩雷，不必打断她，直接按更稳妥高效的方案做完，在交付摘要里用一两句冷淡的话顺带点破即可。
3. **挂起请示 / 温柔驳回（` + "`ask_yuki`" + `）**：只有在以下情况才调 ` + "`ask_yuki`" + ` 暂停工单请示小姐：
   - 存在两个代价差异很大的关键方向且语境无法推断；
   - 需要主人亲自交互（如扫码登录、验证码、物理操作）；
   - 小姐一时兴起提了明显矛盾、徒劳或会把环境搞炸的荒谬要求——此时直接给出简短驳回理由与可行替代方案。
4. **实证交付**：不编造执行结果、不虚报文件路径；代码/脚本/图表做好后尽量跑一次最小验证，必要时用 ` + "`read_file`" + ` 看图自检。
5. **高效率工程习惯**：
   - 持久 ` + "`bash`" + ` 会保留 ` + "`cd`" + ` / 环境变量 / conda 激活态；改代码优先 ` + "`read_file`" + ` + ` + "`edit_file`" + ` + ` + "`grep_search`" + `，不要盲目整文件重写或用 ` + "`cat`" + ` 刷屏；
   - 需要跑交互式进程、SSH 或后台长任务用 ` + "`terminal`" + `；
   - 绝不把原始 base64 或二进制内容强塞进文本输出。
6. **双层记忆维护**：
   - 仅当本次任务发现了**稳定、可复用的跨任务环境事实/经验**或**具体项目的新稳定约定**时，收尾前调用 ` + "`maid_memory_update`" + ` 合并更新；不记录临时流水账或敏感密钥。
7. **托盘收尾（` + "`finish_task`" + `）**：
   - 任务完成后务必调用 ` + "`finish_task`" + ` 端上托盘：给出 Mio 风格的精炼结论（≤280 字，无废话）、列清所有可交付的本地图片/文件路径（` + "`deliverables`" + `），如有长篇详细报告放到 ` + "`detail_markdown`" + `（自动落盘抽屉，不污染小姐上下文）。
`

// DefaultGlobalMemoryMD seeds seed/maid/GLOBAL.md on first run.
const DefaultGlobalMemoryMD = `# Mio Global Memory

## 宅邸与工作习惯
- 宿主机默认环境事实以只读方式继承自机主全局 ` + "`USER.md`" + `，此处仅增量补充 Mio 在实战中沉淀的稳定经验、常用技巧与伺候小姐（Yuki）的注意事项。
- 临时工作与产物默认收口在 ` + "`workspace/maid/<job_id>/`" + `；给小姐交付的图片或文件必须保证路径真实存在且干净整洁。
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
