package maid

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"snowball/internal/core"
	"snowball/internal/llm"
)

// forbiddenEngineTools are strictly stripped from Mio so Yuki remains the sole outward voice
// and Mio cannot recursively spawn herself or overwrite Yuki's personal diary/notebook.
var forbiddenEngineTools = map[string]bool{
	"send_message":        true,
	"send_master_private": true,
	"qq_poke":             true,
	"schedule_wake":       true,
	"cancel_wake":         true,
	"memory_write":        true,
	"delegate_to_maid":    true,
	"stop_maid":           true,
	"maid_dispatch":       true,
	"maid_reply":          true,
	"maid_control":        true,
}

// buildStaticSystemPrompt builds Mio's strictly static Layer-0 prompt.
// Invariant: NEVER put timestamps, task IDs, or per-task paths here so DeepSeek Prefix Cache
// stays hot both across steps inside a task (~90%+) AND across consecutive tasks.
func (m *Manager) buildStaticSystemPrompt() string {
	var sections []string
	sections = append(sections, m.memStore.ReadPersona())

	if globalMem := m.memStore.ReadGlobal(); globalMem != "" {
		sections = append(sections, "## Mio 全局记忆（seed/maid/GLOBAL.md）\n"+globalMem)
	}
	if userMem := m.memStore.ReadSharedUserMemory(); userMem != "" {
		sections = append(sections, "## 机主本机全局环境档案（只读参考 USER.md）\n"+userMem)
	}

	var guide strings.Builder
	guide.WriteString("## 工具与执行约定\n")
	guide.WriteString("- 持久终端 `bash`：跨调用保留 `cwd`、环境变量、conda/venv 激活态与函数；支持 `timeout_s`、`reset` 与 `background: true`。\n")
	guide.WriteString("- 多终端 `terminal`：面向交互式程序（REPL/SSH/调试器/后台服务），支持 `open`/`send`/`read`/`signal`/`list`/`close`。\n")
	guide.WriteString("- 文件与代码：`read_file`（支持行号切片与安全看图，自动拦截二进制/base64）、`write_file`（原子落盘）、`edit_file`（精确字面量替换）、`glob_files`、`grep_search`。\n")
	guide.WriteString("- 双层记忆：`maid_memory_read` / `maid_memory_update`（全局写 `seed/maid/GLOBAL.md`，项目自动落 `<repo>/.dsh/MEMORY.md` 或 `seed/maid/projects/<slug>.md`）。仅在出现新的稳定环境事实或项目约定时更新。\n")
	guide.WriteString("- 协同工具：`progress_note`（更新一句话状态，不刷屏）、`ask_yuki`（确实需拍板、人工交互或驳回离谱要求时挂起请示小姐）、`finish_task`（任务收尾端上托盘）。\n")
	guide.WriteString("- 安全护栏：所有长输出超限会自动落盘至 `spills/`，请按路径用 `read_file`/`grep_search` 精读，不要重复执行同一条刷屏命令；严禁把图片转成 base64 文本打印到终端。")
	if groups := m.engine.Tools.DeferredGroups(); len(groups) > 0 {
		guide.WriteString("\n- 复用主引擎扩展工具包（需要时调 `load_tools(groups=[...])` 按需挂载）：")
		for _, g := range groups {
			guide.WriteString(fmt.Sprintf("\n  - `%s`：%s", g.Name, g.Summary))
		}
	}
	sections = append(sections, guide.String())
	return strings.Join(sections, "\n\n")
}

// mioNativeToolDefs returns Mio's core built-in tool schemas in deterministic order
// (fixed prefix preserves upstream KV Cache).
func mioNativeToolDefs() []llm.ToolDefinition {
	return []llm.ToolDefinition{
		{
			Type: "function",
			Function: llm.FunctionDefinition{
				Name:        "bash",
				Description: "在持久 PTY bash 会话中执行宿主机命令（跨调用保留 cwd、export、conda/venv 激活态与函数；权限全放开）。适合普通/多行命令与脚本；交互式程序或后台服务请用 terminal。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"command":    map[string]any{"type": "string", "description": "要执行的 bash 命令或脚本。"},
						"timeout_s":  map[string]any{"type": "integer", "description": "可选：超时秒数（默认 120，最大 600）。"},
						"reset":      map[string]any{"type": "boolean", "description": "可选：执行前先重置为干净 shell。"},
						"background": map[string]any{"type": "boolean", "description": "可选：设为 true 时在新交互终端后台启动并立即返回终端 ID，供后续 terminal(read/signal/close) 管理。"},
					},
					"required": []string{"command"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.FunctionDefinition{
				Name:        "terminal",
				Description: "管理多个持久交互式 PTY 终端会话（用于长跑任务、SSH、Python REPL、本地服务、发 SIGINT 中断）。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"action":      map[string]any{"type": "string", "enum": []string{"open", "send", "read", "signal", "list", "close"}, "description": "操作类型。"},
						"session_id":  map[string]any{"type": "string", "description": "终端会话 ID（如 t1；send/read/signal/close 必填）。"},
						"name":        map[string]any{"type": "string", "description": "open 可选：会话标签名。"},
						"cwd":         map[string]any{"type": "string", "description": "open 可选：初始工作目录。"},
						"input":       map[string]any{"type": "string", "description": "send 要写入终端的文本。"},
						"press_enter": map[string]any{"type": "boolean", "description": "send 可选：是否自动追加回车（默认 true）。"},
						"wait_ms":     map[string]any{"type": "integer", "description": "send/read 可选：等待新输出的毫秒数（0-60000，默认 send=1500, read=500）。"},
						"signal":      map[string]any{"type": "string", "enum": []string{"SIGINT", "SIGTERM", "SIGKILL"}, "description": "signal 发送给进程组的信号（默认 SIGINT）。"},
					},
					"required": []string{"action"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.FunctionDefinition{
				Name:        "read_file",
				Description: "读取宿主机文本文件（带行号切片）或列出目录；遇到图片自动走安全视觉缩放（不倾倒 base64），遇到二进制文件自动拦截。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":       map[string]any{"type": "string", "description": "文件或目录路径（支持绝对路径、~/ 或相对工作目录）。"},
						"start_line": map[string]any{"type": "integer", "description": "可选：起始行号（从 1 开始）。"},
						"end_line":   map[string]any{"type": "integer", "description": "可选：结束行号（单次最多返回 400 行）。"},
					},
					"required": []string{"path"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.FunctionDefinition{
				Name:        "write_file",
				Description: "创建、原子覆盖或追加宿主机文件（自动创建父目录）。改局部代码请优先用 edit_file。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":    map[string]any{"type": "string", "description": "目标文件路径。"},
						"content": map[string]any{"type": "string", "description": "写入内容。"},
						"append":  map[string]any{"type": "boolean", "description": "可选：true 为追加模式，默认覆盖。"},
					},
					"required": []string{"path", "content"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.FunctionDefinition{
				Name:        "edit_file",
				Description: "对已有文件执行精确字面量块替换（默认要求 old_str 唯一匹配以防误改）。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":        map[string]any{"type": "string", "description": "目标文件路径。"},
						"old_str":     map[string]any{"type": "string", "description": "要替换的精确原文本块（含缩进与换行）。"},
						"new_str":     map[string]any{"type": "string", "description": "替换后的新文本（传空字符串即删除）。"},
						"replace_all": map[string]any{"type": "boolean", "description": "可选：是否替换全部匹配项（默认 false）。"},
					},
					"required": []string{"path", "old_str", "new_str"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.FunctionDefinition{
				Name:        "glob_files",
				Description: "按通配符查找文件（支持 **，按修改时间倒序，自动跳过 .git/node_modules/__pycache__）。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"pattern": map[string]any{"type": "string", "description": "glob 模式（如 *.go、**/*.py）。"},
						"path":    map[string]any{"type": "string", "description": "可选：搜索根目录（默认当前工作目录）。"},
					},
					"required": []string{"pattern"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.FunctionDefinition{
				Name:        "grep_search",
				Description: "在文件或目录中用正则表达式高速检索文本内容，按文件分组返回行号预览。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"pattern":          map[string]any{"type": "string", "description": "正则表达式。"},
						"path":             map[string]any{"type": "string", "description": "可选：目标目录或单文件（默认当前工作目录）。"},
						"include":          map[string]any{"type": "string", "description": "可选：文件名过滤（如 *.go、*.py）。"},
						"case_insensitive": map[string]any{"type": "boolean", "description": "可选：是否忽略大小写。"},
					},
					"required": []string{"pattern"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.FunctionDefinition{
				Name:        "maid_memory_read",
				Description: "读取 Mio 的双层记忆（global 读取 seed/maid/GLOBAL.md；project 读取对应项目 .dsh/MEMORY.md 或 seed/maid/projects/<slug>.md；list 列出已有专题）。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"scope":  map[string]any{"type": "string", "enum": []string{"global", "project", "list"}, "description": "读取范围。"},
						"target": map[string]any{"type": "string", "description": "project 模式必填：项目目录路径或专题名。"},
					},
					"required": []string{"scope"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.FunctionDefinition{
				Name:        "maid_memory_update",
				Description: "合并更新 Mio 的双层记忆（写前自动备份）。只记录稳定背景、环境事实与复用教训，不记临时任务流水账或敏感密钥。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"scope":   map[string]any{"type": "string", "enum": []string{"global", "project"}, "description": "global 写 seed/maid/GLOBAL.md；project 写 <repo>/.dsh/MEMORY.md 或 seed/maid/projects/<slug>.md。"},
						"target":  map[string]any{"type": "string", "description": "project 模式必填：项目目录路径或专题名。"},
						"content": map[string]any{"type": "string", "description": "合并整理后的完整 Markdown 内容。"},
					},
					"required": []string{"scope", "content"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.FunctionDefinition{
				Name:        "progress_note",
				Description: "更新当前任务的一句话实时进度（仅显示在小姐的状态条，不发消息打扰）。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"note": map[string]any{"type": "string", "description": "极简状态（≤30字，如「正在写脚本并跑单测」）。"},
					},
					"required": []string{"note"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.FunctionDefinition{
				Name:        "ask_yuki",
				Description: "挂起当前任务并轻敲小姐（Yuki）门请示或淡淡劝阻。仅在存在关键歧义、需要人工交互，或小姐提了明显不合理/有大坑的需求时使用；小姐回复后原断点无缝续跑。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"question": map[string]any{"type": "string", "description": "用 Mio 无口萝莉女仆长口吻写的精炼请示/劝阻（直接给结论和问题）。"},
						"options":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：2~3 个清晰选项（把推荐方案放首位）。"},
					},
					"required": []string{"question"},
				},
			},
		},
		{
			Type: "function",
			Function: llm.FunctionDefinition{
				Name:        "finish_task",
				Description: "任务完成时端上「托盘」交付给小姐（Yuki）并结束本单。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"summary":         map[string]any{"type": "string", "description": "Mio 风格的精炼结论摘要（≤280字，事实准确，可带一句淡淡的女仆长点评）。"},
						"deliverables":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：已验证存在的本地成品图片或文件路径列表（图片会自动登记 [img:XXX]）。"},
						"detail_markdown": map[string]any{"type": "string", "description": "可选：完整详细调研/日志/技术说明（会自动落盘到抽屉 report.md，不占小姐上下文）。"},
					},
					"required": []string{"summary"},
				},
			},
		},
	}
}

type taskOutcome struct {
	summary      string
	deliverables []string
	detailMD     string
	reportPath   string
	steps        int
	promptTokens int
	cachedTokens int
	err          error
}

type finishPayload struct {
	done         bool
	summary      string
	deliverables []string
	detailMD     string
}

func (m *Manager) runJobLoop(ctx context.Context, rt *liveJob, req core.MaidRequest) taskOutcome {
	jobDir := filepath.Join(m.workspaceRoot, rt.rec.UID)
	spillDir := filepath.Join(jobDir, "spills")
	tmpDir := filepath.Join(jobDir, "tmp")
	_ = os.MkdirAll(jobDir, 0o755)

	workDir := resolveHostPath(req.WorkDir, "")
	if workDir == "" {
		workDir = jobDir
	} else if st, err := os.Stat(workDir); err != nil || !st.IsDir() {
		workDir = jobDir
	}

	m.mu.Lock()
	rt.rec.WorkDir = workDir
	m.mu.Unlock()
	_ = m.store.Upsert(rt.rec)

	bash := NewPersistentBash(workDir, tmpDir)
	defer bash.Close()
	terms := NewTerminalHub(workDir)
	defer terms.CloseAll()

	// Pre-mount requested deferred tool groups from Snowball's ToolRegistry.
	loadedGroups := make(map[string]bool)
	if len(req.ToolGroups) > 0 && m.engine.Tools != nil {
		matched, _ := m.engine.Tools.ResolveGroups(req.ToolGroups)
		for _, g := range matched {
			loadedGroups[g] = true
		}
	}

	engineTC := &core.TurnContext{
		Engine:        m.engine,
		Channel:       req.Channel,
		ActorName:     req.ActorName,
		ActorID:       req.ActorID,
		IsMaster:      req.IsMaster,
		LoadedGroups:  loadedGroups,
		AllowOutbound: false,
	}

	sysPrompt := m.buildStaticSystemPrompt()
	brief := BuildContextBrief(ctx, m.engine, m.memStore, req, jobDir, workDir, m.guard.MaxVisionImages)

	var firstMsg llm.Message
	if len(brief.ImagePaths) > 0 && m.visionEnabled {
		parts := []llm.ContentPart{{Type: "text", Text: brief.Text}}
		for _, p := range brief.ImagePaths {
			parts = append(parts, llm.ContentPart{Type: "image_url", ImageURL: &llm.ImageURL{URL: p}})
		}
		firstMsg = llm.Message{Role: "user", Content: parts}
	} else {
		firstMsg = llm.Message{Role: "user", Content: brief.Text}
	}
	msgs := []llm.Message{firstMsg}

	maxSteps := m.cfg.MaxSteps
	if maxSteps <= 0 {
		maxSteps = 40
	}
	temp := 0.3
	if m.cfg.Temperature != nil {
		temp = *m.cfg.Temperature
	}
	maxTokens := m.cfg.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 4096
	}

	var out taskOutcome
	var lastText string
	var fin finishPayload

	nativeDefs := mioNativeToolDefs()
	nativeNames := make(map[string]bool, len(nativeDefs))
	for _, d := range nativeDefs {
		nativeNames[d.Function.Name] = true
	}

	for step := 1; step <= maxSteps; step++ {
		if ctx.Err() != nil {
			out.err = ctx.Err()
			break
		}
		// Drain any pending mid-flight steer notes from Yuki before calling LLM.
		if steered := drainSteers(rt.steerCh); len(steered) > 0 {
			msgs = append(msgs, llm.Message{
				Role:    "user",
				Content: "【小姐中途递来的补充纸条】\n" + strings.Join(steered, "\n"),
			})
		}

		// Multi-layer input guard: zero mutation below SoftLimit (preserves DeepSeek KV Cache),
		// one-shot Epoch prune at SoftLimit, absolute hard cap at HardLimit.
		bStats := m.guard.EnforceContextBudget(sysPrompt, msgs)
		if bStats.PrunedOldTools > 0 || bStats.HardCapped {
			m.logger.Info("[MAID] context budget guard applied",
				"job", rt.rec.UID,
				"step", step,
				"runes", bStats.EstimatedRunes,
				"pruned_tools", bStats.PrunedOldTools,
				"pruned_imgs", bStats.PrunedImages,
				"hard_capped", bStats.HardCapped,
			)
		}

		defs := m.buildToolDefs(nativeDefs, nativeNames, engineTC.LoadedGroups)
		resp, err := m.provider.Chat(ctx, llm.ChatRequest{
			SystemPrompt: sysPrompt,
			Messages:     msgs,
			Tools:        defs,
			Temperature:  &temp,
			MaxTokens:    maxTokens,
		})
		if err != nil {
			out.err = err
			break
		}

		out.steps = step
		out.promptTokens += resp.Usage.PromptTokens
		out.cachedTokens += resp.Usage.CachedPromptTokens()
		m.updateMetrics(rt, step, out.promptTokens, out.cachedTokens)

		if strings.TrimSpace(resp.Content) != "" {
			lastText = strings.TrimSpace(resp.Content)
		}

		if len(resp.ToolCalls) == 0 {
			// Check if a steer message arrived right as Mio was finishing.
			if steered := drainSteers(rt.steerCh); len(steered) > 0 {
				if resp.Content != "" {
					msgs = append(msgs, llm.Message{Role: "assistant", Content: resp.Content})
				}
				msgs = append(msgs, llm.Message{
					Role:    "user",
					Content: "【小姐刚刚又补充了一句】\n" + strings.Join(steered, "\n"),
				})
				continue
			}
			break
		}

		wireCalls := make([]llm.WireToolCall, 0, len(resp.ToolCalls))
		for _, c := range resp.ToolCalls {
			wireCalls = append(wireCalls, c.ToWire())
		}
		msgs = append(msgs, llm.Message{
			Role:      "assistant",
			Content:   resp.Content,
			ToolCalls: wireCalls,
		})

		var stepImages []string
		for _, call := range resp.ToolCalls {
			resText, imgPaths := m.execOneTool(ctx, rt, call, bash, terms, engineTC, workDir, &fin)
			bounded := m.guard.BoundToolOutput(resText, spillDir, step, call.Name)
			msgs = append(msgs, llm.Message{
				Role:       "tool",
				ToolCallID: call.ID,
				Name:       call.Name,
				Content:    bounded,
			})
			stepImages = append(stepImages, imgPaths...)
		}

		if len(stepImages) > 0 && m.visionEnabled {
			if len(stepImages) > m.guard.MaxVisionImages {
				stepImages = stepImages[len(stepImages)-m.guard.MaxVisionImages:]
			}
			parts := []llm.ContentPart{{Type: "text", Text: "（工具返回的图片如下，请核验后继续）"}}
			for _, img := range stepImages {
				parts = append(parts, llm.ContentPart{Type: "image_url", ImageURL: &llm.ImageURL{URL: img}})
			}
			msgs = append(msgs, llm.Message{Role: "user", Content: parts})
		}

		if fin.done {
			break
		}
	}

	// Assemble final Tray summary + persisted report drawer.
	if fin.done {
		out.summary = strings.TrimSpace(fin.summary)
		out.deliverables = fin.deliverables
		out.detailMD = strings.TrimSpace(fin.detailMD)
	} else {
		out.summary = strings.TrimSpace(lastText)
		if out.summary == "" && out.err == nil {
			out.summary = fmt.Sprintf("……已达步数上限（%d 步），未产出明确结论。", maxSteps)
		}
	}

	// Write durable detail report into job drawer whenever detail_markdown is supplied or summary is long.
	reportBody := out.detailMD
	if reportBody == "" && len([]rune(out.summary)) > 400 {
		reportBody = out.summary
	}
	if reportBody != "" {
		rp := filepath.Join(jobDir, "report.md")
		if err := os.WriteFile(rp, []byte(reportBody+"\n"), 0o644); err == nil {
			out.reportPath = rp
		}
	}
	return out
}

func (m *Manager) buildToolDefs(native []llm.ToolDefinition, nativeNames map[string]bool, loaded map[string]bool) []llm.ToolDefinition {
	defs := make([]llm.ToolDefinition, 0, len(native)+16)
	defs = append(defs, native...)
	if m.engine.Tools == nil {
		return defs
	}
	allEngine := m.engine.Tools.DefinitionsFor(loaded, nil)
	for _, d := range allEngine {
		name := d.Function.Name
		if forbiddenEngineTools[name] || nativeNames[name] {
			continue
		}
		defs = append(defs, d)
	}
	return defs
}

func (m *Manager) execOneTool(
	ctx context.Context,
	rt *liveJob,
	call llm.ToolCall,
	bash *PersistentBash,
	terms *TerminalHub,
	engineTC *core.TurnContext,
	defaultWD string,
	fin *finishPayload,
) (string, []string) {
	cwd := bash.CurrentWD()
	if cwd == "" {
		cwd = defaultWD
	}

	switch call.Name {
	case "bash":
		var args struct {
			Command    string `json:"command"`
			TimeoutS   int    `json:"timeout_s"`
			Reset      bool   `json:"reset"`
			Background bool   `json:"background"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return "参数解析失败: " + err.Error(), nil
		}
		cmdText := strings.TrimSpace(args.Command)
		if cmdText == "" {
			return "command 不能为空。", nil
		}
		if args.Background {
			openMsg, err := terms.Open("bg-bash", cwd)
			if err != nil {
				return "启动后台终端失败: " + err.Error(), nil
			}
			// Extract session id (e.g. "t1") from openMsg.
			fields := strings.Fields(openMsg)
			sid := "t1"
			for _, f := range fields {
				if strings.HasPrefix(f, "t") && len(f) <= 5 {
					sid = f
					break
				}
			}
			out, serr := terms.Send(ctx, sid, cmdText, true, 1200)
			if serr != nil {
				return openMsg + "\n发送命令失败: " + serr.Error(), nil
			}
			return fmt.Sprintf("%s\n后台命令已投递，初始输出：\n%s", openMsg, out), nil
		}
		timeout := time.Duration(args.TimeoutS) * time.Second
		res, err := bash.Exec(ctx, cmdText, timeout, args.Reset)
		if err != nil {
			return fmt.Sprintf("命令执行异常: %v\n部分输出:\n%s", err, res.Output), nil
		}
		var b strings.Builder
		if res.Output != "" {
			b.WriteString(res.Output)
			b.WriteByte('\n')
		} else {
			b.WriteString("(无输出)\n")
		}
		if res.TimedOut {
			b.WriteString(fmt.Sprintf("[超时已中止并重置 shell | 建议拆分命令或改用 background=true / terminal | cwd=%s]", res.CWD))
		} else {
			b.WriteString(fmt.Sprintf("[exit_code=%d | cwd=%s]", res.ExitCode, res.CWD))
		}
		return b.String(), nil

	case "terminal":
		var args struct {
			Action     string `json:"action"`
			SessionID  string `json:"session_id"`
			Name       string `json:"name"`
			CWD        string `json:"cwd"`
			Input      string `json:"input"`
			PressEnter *bool  `json:"press_enter"`
			WaitMs     *int   `json:"wait_ms"`
			Signal     string `json:"signal"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return "参数解析失败: " + err.Error(), nil
		}
		switch strings.ToLower(strings.TrimSpace(args.Action)) {
		case "open":
			targetWD := resolveHostPath(args.CWD, cwd)
			msg, err := terms.Open(args.Name, targetWD)
			if err != nil {
				return "打开终端失败: " + err.Error(), nil
			}
			return msg, nil
		case "send":
			enter := true
			if args.PressEnter != nil {
				enter = *args.PressEnter
			}
			wait := 1500
			if args.WaitMs != nil {
				wait = *args.WaitMs
			}
			msg, err := terms.Send(ctx, args.SessionID, args.Input, enter, wait)
			if err != nil {
				return "写入终端失败: " + err.Error(), nil
			}
			return msg, nil
		case "read":
			wait := 500
			if args.WaitMs != nil {
				wait = *args.WaitMs
			}
			msg, err := terms.Read(ctx, args.SessionID, wait)
			if err != nil {
				return "读取终端失败: " + err.Error(), nil
			}
			return msg, nil
		case "signal":
			msg, err := terms.Signal(args.SessionID, args.Signal)
			if err != nil {
				return "发送信号失败: " + err.Error(), nil
			}
			return msg, nil
		case "list":
			return terms.List(), nil
		case "close":
			msg, err := terms.Close(args.SessionID)
			if err != nil {
				return "关闭终端失败: " + err.Error(), nil
			}
			return msg, nil
		default:
			return fmt.Sprintf("未知 terminal action: %q", args.Action), nil
		}

	case "read_file":
		var args struct {
			Path      string `json:"path"`
			StartLine int    `json:"start_line"`
			EndLine   int    `json:"end_line"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return "参数解析失败: " + err.Error(), nil
		}
		res := ReadFileSafely(args.Path, cwd, args.StartLine, args.EndLine, m.visionEnabled)
		if res.ImagePath != "" {
			return res.Text, []string{res.ImagePath}
		}
		return res.Text, nil

	case "write_file":
		var args struct {
			Path    string `json:"path"`
			Content string `json:"content"`
			Append  bool   `json:"append"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return "参数解析失败: " + err.Error(), nil
		}
		msg, err := WriteFileAtomic(args.Path, cwd, args.Content, args.Append)
		if err != nil {
			return err.Error(), nil
		}
		return msg, nil

	case "edit_file":
		var args struct {
			Path       string `json:"path"`
			OldStr     string `json:"old_str"`
			NewStr     string `json:"new_str"`
			ReplaceAll bool   `json:"replace_all"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return "参数解析失败: " + err.Error(), nil
		}
		msg, err := EditFileExact(args.Path, cwd, args.OldStr, args.NewStr, args.ReplaceAll)
		if err != nil {
			return err.Error(), nil
		}
		return msg, nil

	case "glob_files":
		var args struct {
			Pattern string `json:"pattern"`
			Path    string `json:"path"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return "参数解析失败: " + err.Error(), nil
		}
		msg, err := GlobFiles(args.Pattern, args.Path, cwd)
		if err != nil {
			return err.Error(), nil
		}
		return msg, nil

	case "grep_search":
		var args struct {
			Pattern         string `json:"pattern"`
			Path            string `json:"path"`
			Include         string `json:"include"`
			CaseInsensitive bool   `json:"case_insensitive"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return "参数解析失败: " + err.Error(), nil
		}
		msg, err := GrepSearch(args.Pattern, args.Path, cwd, args.Include, args.CaseInsensitive)
		if err != nil {
			return err.Error(), nil
		}
		return msg, nil

	case "maid_memory_read":
		var args struct {
			Scope  string `json:"scope"`
			Target string `json:"target"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return "参数解析失败: " + err.Error(), nil
		}
		switch strings.ToLower(strings.TrimSpace(args.Scope)) {
		case "global":
			s := m.memStore.ReadGlobal()
			if s == "" {
				return "seed/maid/GLOBAL.md 目前为空。", nil
			}
			return s, nil
		case "list":
			projs := m.memStore.ListProjects()
			if len(projs) == 0 {
				return "暂无已保存的独立专题项目记忆（代码仓库会直接复用 <repo>/.dsh/MEMORY.md）。", nil
			}
			return "已有专题项目记忆：" + strings.Join(projs, "、"), nil
		case "project":
			target := strings.TrimSpace(args.Target)
			if target == "" {
				target = cwd
			}
			content, p, label := m.memStore.ReadProjectMemory(target)
			if content == "" {
				return fmt.Sprintf("未找到 %s 的项目记忆（目标路径：%s）。", label, p), nil
			}
			return fmt.Sprintf("【%s | %s】\n%s", label, p, content), nil
		default:
			return "scope 必须为 global / project / list。", nil
		}

	case "maid_memory_update":
		var args struct {
			Scope   string `json:"scope"`
			Target  string `json:"target"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return "参数解析失败: " + err.Error(), nil
		}
		switch strings.ToLower(strings.TrimSpace(args.Scope)) {
		case "global":
			msg, err := m.memStore.UpdateGlobal(args.Content)
			if err != nil {
				return "更新失败: " + err.Error(), nil
			}
			return msg, nil
		case "project":
			target := strings.TrimSpace(args.Target)
			if target == "" {
				target = cwd
			}
			msg, err := m.memStore.UpdateProject(target, args.Content)
			if err != nil {
				return "更新失败: " + err.Error(), nil
			}
			return msg, nil
		default:
			return "scope 必须为 global 或 project。", nil
		}

	case "progress_note":
		var args struct {
			Note string `json:"note"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return "参数解析失败: " + err.Error(), nil
		}
		note := truncateStr(args.Note, 40)
		m.updateProgress(rt, note)
		return "已更新状态条：" + note, nil

	case "ask_yuki":
		var args struct {
			Question string   `json:"question"`
			Options  []string `json:"options"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return "参数解析失败: " + err.Error(), nil
		}
		q := strings.TrimSpace(args.Question)
		if q == "" {
			return "question 不能为空。", nil
		}
		ans, err := m.pauseAndAskYuki(ctx, rt, q, args.Options)
		if err != nil {
			return fmt.Sprintf("请示等待中止（%v）；请自行收敛或调用 finish_task 说明情况。", err), nil
		}
		return "【小姐（Yuki）回复】\n" + ans, nil

	case "finish_task":
		var args struct {
			Summary        string   `json:"summary"`
			Deliverables   []string `json:"deliverables"`
			DetailMarkdown string   `json:"detail_markdown"`
		}
		if err := json.Unmarshal(call.Arguments, &args); err != nil {
			return "参数解析失败: " + err.Error(), nil
		}
		var resolved []string
		for _, p := range args.Deliverables {
			if abs := resolveHostPath(p, cwd); abs != "" {
				resolved = append(resolved, abs)
			}
		}
		fin.done = true
		fin.summary = strings.TrimSpace(args.Summary)
		fin.deliverables = resolved
		fin.detailMD = strings.TrimSpace(args.DetailMarkdown)
		return "托盘已备妥，即将呈交给小姐。", nil
	}

	// Delegate to Snowball's built-in / MCP tool registry (browser, biandan, web, art, read_document, etc.).
	if m.engine.Tools == nil || forbiddenEngineTools[call.Name] {
		return fmt.Sprintf("工具 %q 不可用。", call.Name), nil
	}
	allow := m.buildEngineAllowMap(engineTC.LoadedGroups)
	results := m.engine.Tools.ExecuteBatch(ctx, engineTC, []llm.ToolCall{call}, allow)
	if len(results) == 0 {
		return "工具未返回结果。", nil
	}
	return results[0].Output, results[0].ImagePaths
}

func (m *Manager) buildEngineAllowMap(loaded map[string]bool) map[string]bool {
	allDefs := m.engine.Tools.DefinitionsFor(loaded, nil)
	allow := make(map[string]bool, len(allDefs))
	for _, d := range allDefs {
		if !forbiddenEngineTools[d.Function.Name] {
			allow[d.Function.Name] = true
		}
	}
	return allow
}

func drainSteers(ch chan string) []string {
	var items []string
	for {
		select {
		case msg := <-ch:
			if s := strings.TrimSpace(msg); s != "" {
				items = append(items, s)
			}
		default:
			return items
		}
	}
}
