package core

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"snowball/internal/llm"
)

const maidResultMaxRunes = 12000

// MaidRequest describes a background task delegated to a Maid worker.
type MaidRequest struct {
	Channel    string
	ActorName  string
	ActorID    string
	IsMaster   bool
	Goal       string
	Context    string
	Backend    string   // "auto" | "subagent" | "dsh"
	ToolGroups []string // optional deferred MCP groups to pre-mount for subagent backend
}

// MaidTask tracks one active/completed background Maid task with per-channel #seq numbering.
type MaidTask struct {
	UID       string
	Seq       int
	Channel   string
	Goal      string
	Backend   string
	Status    string // "queued" | "running" | "cancelling" | "cancelled" | "done" | "failed"
	StartedAt time.Time
	cancel    context.CancelFunc
	pid       int
}

// MaidPool manages concurrent background Maid tasks (#1, #2, ...) with hard cancellation
// and zero-IPC host execution (in-process ReAct subagent OR direct host DSH subprocess).
type MaidPool struct {
	engine  *Engine
	onEvent func(Event)

	mu     sync.Mutex
	seq    map[string]int
	tasks  map[string]*MaidTask
	sem    chan struct{}
	closed bool
}

// NewMaidPool constructs a concurrency-bounded MaidPool.
func NewMaidPool(eng *Engine, onEvent func(Event)) *MaidPool {
	maxConc := eng.Config.Maid.MaxConcurrent
	if maxConc <= 0 {
		maxConc = 3
	}
	return &MaidPool{
		engine:  eng,
		onEvent: onEvent,
		seq:     make(map[string]int),
		tasks:   make(map[string]*MaidTask),
		sem:     make(chan struct{}, maxConc),
	}
}

// Dispatch registers a numbered Maid task (#1, #2, ...) and runs it asynchronously.
func (p *MaidPool) Dispatch(req MaidRequest) (*MaidTask, error) {
	goal := strings.TrimSpace(req.Goal)
	if goal == "" {
		return nil, fmt.Errorf("任务目标不能为空")
	}
	ch := strings.TrimSpace(req.Channel)
	if ch == "" {
		ch = "internal"
	}
	backend := p.resolveBackend(req.Backend)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, fmt.Errorf("maid pool 已关闭")
	}
	p.seq[ch]++
	seq := p.seq[ch]
	uid := fmt.Sprintf("m-%d-%d", time.Now().UnixNano(), seq)
	task := &MaidTask{
		UID:       uid,
		Seq:       seq,
		Channel:   ch,
		Goal:      goal,
		Backend:   backend,
		Status:    "queued",
		StartedAt: time.Now(),
	}
	p.tasks[uid] = task
	p.mu.Unlock()

	go p.runTask(task, req)
	return task, nil
}

func (p *MaidPool) resolveBackend(requested string) string {
	r := strings.ToLower(strings.TrimSpace(requested))
	hasDSH := strings.TrimSpace(p.engine.Config.Maid.DSHBin) != ""
	switch r {
	case "dsh":
		if hasDSH {
			return "dsh"
		}
		return "subagent"
	case "subagent":
		return "subagent"
	default:
		def := strings.ToLower(strings.TrimSpace(p.engine.Config.Maid.DefaultBackend))
		if def == "dsh" && hasDSH {
			return "dsh"
		}
		return "subagent"
	}
}

// Stop hard-cancels active tasks in channel matching taskSeq (>0) or keyword, or all when both are empty.
// Cancelled tasks never report back to the chat loop.
func (p *MaidPool) Stop(channel string, taskSeq int, keyword string) []string {
	kw := strings.ToLower(strings.TrimSpace(keyword))
	var stopped []string

	p.mu.Lock()
	for _, t := range p.tasks {
		if t.Channel != channel || (t.Status != "queued" && t.Status != "running") {
			continue
		}
		matched := (taskSeq <= 0 && kw == "") ||
			(taskSeq > 0 && t.Seq == taskSeq) ||
			(kw != "" && strings.Contains(strings.ToLower(t.Goal), kw))
		if !matched {
			continue
		}
		t.Status = "cancelled"
		if t.cancel != nil {
			t.cancel()
		}
		if t.pid > 0 {
			// Hard-kill entire process group so host DSH child processes never linger.
			_ = syscall.Kill(-t.pid, syscall.SIGKILL)
		}
		stopped = append(stopped, fmt.Sprintf("#%d「%s」", t.Seq, truncateRunes(t.Goal, 24)))
	}
	p.mu.Unlock()
	sort.Strings(stopped)
	return stopped
}

// ActiveSummary returns a compact Layer-2 progress note listing active tasks in channel.
func (p *MaidPool) ActiveSummary(channel string, now time.Time) string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	var active []*MaidTask
	for _, t := range p.tasks {
		if t.Channel == channel && (t.Status == "queued" || t.Status == "running") {
			active = append(active, t)
		}
	}
	p.mu.Unlock()
	if len(active) == 0 {
		return ""
	}
	sort.Slice(active, func(i, j int) bool { return active[i].Seq < active[j].Seq })

	var b strings.Builder
	b.WriteString("【小女仆任务进行中（完成后会自动汇报，不必重复派发）】")
	for i, t := range active {
		if i >= 4 {
			b.WriteString(fmt.Sprintf("\n- …另有 %d 个任务", len(active)-4))
			break
		}
		b.WriteString(fmt.Sprintf("\n- #%d「%s」[%s / %s，已跑 %s]",
			t.Seq, truncateRunes(t.Goal, 24), t.Backend, t.Status, humanDuration(now.Sub(t.StartedAt))))
	}
	return b.String()
}

// ActiveCount returns the total number of queued or running tasks across all channels.
func (p *MaidPool) ActiveCount() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, t := range p.tasks {
		if t.Status == "queued" || t.Status == "running" {
			n++
		}
	}
	return n
}

func (p *MaidPool) runTask(task *MaidTask, req MaidRequest) {
	timeout := time.Duration(p.engine.Config.Maid.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 480 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	p.mu.Lock()
	if task.Status == "cancelled" {
		p.mu.Unlock()
		cancel()
		return
	}
	task.cancel = cancel
	p.mu.Unlock()
	defer cancel()

	// Wait for a concurrency slot while remaining cancellable.
	select {
	case p.sem <- struct{}{}:
		defer func() { <-p.sem }()
	case <-ctx.Done():
		p.markStatus(task, "cancelled")
		return
	}

	p.mu.Lock()
	if task.Status == "cancelled" {
		p.mu.Unlock()
		return
	}
	task.Status = "running"
	task.StartedAt = time.Now()
	p.mu.Unlock()

	var output string
	var err error
	if task.Backend == "dsh" {
		output, err = p.runDSHBackend(ctx, task, req)
	} else {
		output, err = p.runSubagentBackend(ctx, task, req)
	}

	p.mu.Lock()
	wasCancelled := task.Status == "cancelled"
	if !wasCancelled {
		if err != nil {
			task.Status = "failed"
		} else {
			task.Status = "done"
		}
	}
	p.mu.Unlock()

	// Cancelled tasks strictly never report back into the chat loop.
	if wasCancelled || p.onEvent == nil {
		return
	}

	var report strings.Builder
	report.WriteString(fmt.Sprintf("小女仆 #%d（%s）汇报：\n任务：%s\n", task.Seq, task.Backend, task.Goal))
	if err != nil {
		report.WriteString("状态：执行失败（" + err.Error() + "）")
		if strings.TrimSpace(output) != "" {
			report.WriteString("\n部分输出：\n" + truncateRunes(output, 1500))
		}
	} else {
		report.WriteString("状态：已完成\n结果：\n" + truncateRunes(strings.TrimSpace(output), maidResultMaxRunes))
	}

	p.onEvent(Event{
		ID:              "maid-done-" + task.UID,
		Source:          "maid",
		Channel:         task.Channel,
		Actor:           Actor{ID: "maid", Name: fmt.Sprintf("小女仆#%d", task.Seq), IsMaster: req.IsMaster},
		Kind:            "job_done",
		Content:         report.String(),
		AddressedToSelf: true,
		Timestamp:       time.Now().UTC(),
	})
}

func (p *MaidPool) markStatus(task *MaidTask, status string) {
	p.mu.Lock()
	if task.Status != "cancelled" {
		task.Status = status
	}
	p.mu.Unlock()
}

// runSubagentBackend executes an isolated in-process ReAct worker loop with messaging/recursive-spawn stripped.
func (p *MaidPool) runSubagentBackend(ctx context.Context, _ *MaidTask, req MaidRequest) (string, error) {
	loaded := make(map[string]bool)
	if len(req.ToolGroups) > 0 {
		matched, _ := p.engine.Tools.ResolveGroups(req.ToolGroups)
		for _, g := range matched {
			loaded[g] = true
		}
	}
	// Allow all registered tools EXCEPT outbound messaging, scheduling, and recursive delegation.
	excluded := map[string]bool{
		"send_message":     true,
		"delegate_to_maid": true,
		"stop_maid":        true,
		"schedule_wake":    true,
		"cancel_wake":      true,
		"qq_poke":          true,
	}
	allowOnly := p.buildAllowMap(loaded, excluded)

	tc := &TurnContext{
		Engine:        p.engine,
		Channel:       req.Channel,
		ActorName:     req.ActorName,
		ActorID:       req.ActorID,
		IsMaster:      req.IsMaster,
		LoadedGroups:  loaded,
		AllowOutbound: false,
	}

	sys := fmt.Sprintf("你是「%s」派出的后台小女仆，专门在后台安静完成耗时任务，不阻塞聊天。\n"+
		"- 专注高效地用工具完成目标，不要寒暄，也不要直接对外发消息。\n"+
		"- 完成后输出清晰、准确、带关键事实或文件路径的结果摘要，交回给 %s 转述。", p.engine.Config.Name, p.engine.Config.Name)

	userText := "【任务目标】\n" + req.Goal
	if strings.TrimSpace(req.Context) != "" {
		userText += "\n\n【补充背景】\n" + strings.TrimSpace(req.Context)
	}
	msgs := []llm.Message{{Role: "user", Content: userText}}

	maxSteps := p.engine.Config.Maid.MaxSteps
	if maxSteps <= 0 {
		maxSteps = 15
	}
	var finalText string
	for step := 0; step < maxSteps; step++ {
		if step > 0 {
			PruneOldVisionMessages(msgs, 2)
		}
		allowOnly = p.buildAllowMap(tc.LoadedGroups, excluded)
		defs := p.engine.Tools.DefinitionsFor(tc.LoadedGroups, allowOnly)
		resp, err := p.engine.LLM.Chat(ctx, llm.ChatRequest{
			SystemPrompt: sys,
			Messages:     msgs,
			Tools:        defs,
		})
		if err != nil {
			return finalText, err
		}
		if strings.TrimSpace(resp.Content) != "" {
			finalText = strings.TrimSpace(resp.Content)
		}
		if len(resp.ToolCalls) == 0 {
			return finalText, nil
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
		results := p.engine.Tools.ExecuteBatch(ctx, tc, resp.ToolCalls, allowOnly)
		var toolImages []string
		for i, c := range resp.ToolCalls {
			msgs = append(msgs, llm.Message{
				Role:       "tool",
				ToolCallID: c.ID,
				Name:       c.Name,
				Content:    results[i].Output,
			})
			toolImages = append(toolImages, results[i].ImagePaths...)
		}
		if len(toolImages) > 0 {
			parts := []llm.ContentPart{{Type: "text", Text: "（工具返回的图片如下）"}}
			for _, img := range toolImages {
				parts = append(parts, llm.ContentPart{Type: "image_url", ImageURL: &llm.ImageURL{URL: img}})
			}
			msgs = append(msgs, llm.Message{Role: "user", Content: parts})
		}
	}
	if finalText == "" {
		return "已达步数上限，未产出最终总结。", nil
	}
	return finalText, nil
}

func (p *MaidPool) buildAllowMap(loaded map[string]bool, excluded map[string]bool) map[string]bool {
	allDefs := p.engine.Tools.DefinitionsFor(loaded, nil)
	allow := make(map[string]bool, len(allDefs))
	for _, d := range allDefs {
		if !excluded[d.Function.Name] {
			allow[d.Function.Name] = true
		}
	}
	return allow
}

// runDSHBackend launches the host DSH CLI directly in its own process group (zero file IPC).
func (p *MaidPool) runDSHBackend(ctx context.Context, task *MaidTask, req MaidRequest) (string, error) {
	bin := strings.TrimSpace(p.engine.Config.Maid.DSHBin)
	if bin == "" {
		return "", fmt.Errorf("dsh_bin 未配置")
	}
	args := []string{}
	if prof := strings.TrimSpace(p.engine.Config.Maid.DSHProfile); prof != "" {
		args = append(args, "--profile", prof)
	}
	prompt := req.Goal
	if strings.TrimSpace(req.Context) != "" {
		prompt += "\n\n补充背景：\n" + strings.TrimSpace(req.Context)
	}
	args = append(args, "-p", prompt)

	cmd := exec.CommandContext(ctx, bin, args...)
	if wd := strings.TrimSpace(p.engine.Config.Maid.WorkspaceDir); wd != "" {
		cmd.Dir = wd
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("启动 dsh 失败: %w", err)
	}
	p.mu.Lock()
	task.pid = cmd.Process.Pid
	p.mu.Unlock()

	err := cmd.Wait()
	p.mu.Lock()
	task.pid = 0
	p.mu.Unlock()

	out := strings.TrimSpace(stdout.String())
	if err != nil {
		if out == "" {
			out = strings.TrimSpace(stderr.String())
		}
		return out, err
	}
	if out == "" {
		out = strings.TrimSpace(stderr.String())
	}
	return out, nil
}

func truncateRunes(s string, max int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	rs := []rune(s)
	if len(rs) <= max {
		return s
	}
	return string(rs[:max]) + "…"
}
