package maid

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"snowball/internal/config"
	"snowball/internal/core"
	"snowball/internal/llm"
)

type liveJob struct {
	rec     JobRecord
	cancel  context.CancelFunc
	steerCh chan string
	replyCh chan string
	isMaster bool
}

// Manager implements core.MaidService for Mio: persistent stateful jobs,
// two-layer memory, pure-Go persistent PTY shell, ask_yuki pause/resume,
// mid-flight steering, input-budget protection, and DeepSeek KV-Cache optimization.
type Manager struct {
	engine        *core.Engine
	cfg           config.MaidConfig
	provider      llm.Provider
	providerLabel string
	visionEnabled bool
	store         *JobStore
	memStore      *MemoryStore
	guard         *InputGuard
	workspaceRoot string
	onEvent       func(core.Event)
	logger        *slog.Logger

	mu     sync.Mutex
	jobs   map[string]*liveJob
	sem    chan struct{}
	closed bool
}

// NewManager constructs Mio's integrated executor manager and wires its SQLite ledger + memory files.
func NewManager(eng *core.Engine, onEvent func(core.Event), logger *slog.Logger) (*Manager, error) {
	if eng == nil || eng.Config == nil || eng.Store == nil || eng.Seed == nil {
		return nil, fmt.Errorf("maid manager requires initialized engine, config, store, and seed")
	}
	if logger == nil {
		logger = slog.Default()
	}
	cfg := eng.Config.Maid
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 3
	}

	jobStore, err := NewJobStore(eng.Store.DB())
	if err != nil {
		return nil, err
	}
	if stale, serr := jobStore.RecoverStale(); serr == nil && stale > 0 {
		logger.Info("[MAID] recovered stale jobs from previous run", "count", stale)
	}

	memStore, err := OpenMemoryStore(eng.Seed.Dir, cfg.SharedUserMemory)
	if err != nil {
		return nil, err
	}

	wsRoot := strings.TrimSpace(cfg.WorkspaceDir)
	if wsRoot == "" {
		wsRoot = filepath.Join(filepath.Dir(eng.Seed.Dir), "workspace", "maid")
	}
	wsRoot = resolveHostPath(wsRoot, "")
	if err := os.MkdirAll(wsRoot, 0o755); err != nil {
		return nil, fmt.Errorf("create maid workspace dir %s: %w", wsRoot, err)
	}

	prov, provLabel, visionOK := resolveMaidProvider(eng, cfg)
	guard := NewInputGuard(cfg.MaxToolOutputRunes, cfg.SoftContextRunes, cfg.HardContextRunes, cfg.MaxVisionImages)

	m := &Manager{
		engine:        eng,
		cfg:           cfg,
		provider:      prov,
		providerLabel: provLabel,
		visionEnabled: visionOK,
		store:         jobStore,
		memStore:      memStore,
		guard:         guard,
		workspaceRoot: wsRoot,
		onEvent:       onEvent,
		logger:        logger,
		jobs:          make(map[string]*liveJob),
		sem:           make(chan struct{}, cfg.MaxConcurrent),
	}
	logger.Info("[MAID] initialized",
		"name", m.maidName(),
		"provider", provLabel,
		"vision", visionOK,
		"workspace", wsRoot,
		"max_concurrent", cfg.MaxConcurrent,
		"max_steps", cfg.MaxSteps,
	)
	return m, nil
}

// resolveMaidProvider selects Mio's LLM provider:
// 1. Dedicated cfg.Providers (if configured);
// 2. Named node from top-level cfg.Providers via cfg.ProviderName (e.g. "deepseek");
// 3. Fallback to eng.LLM (main provider).
func resolveMaidProvider(eng *core.Engine, cfg config.MaidConfig) (llm.Provider, string, bool) {
	llmOpts := eng.Config.LLM
	if cfg.MaxTokens > 0 {
		llmOpts.MaxTokens = cfg.MaxTokens
	}
	if cfg.Temperature != nil {
		llmOpts.Temperature = *cfg.Temperature
	} else {
		llmOpts.Temperature = 0.3
	}
	if llmOpts.TimeoutSeconds < 120 {
		llmOpts.TimeoutSeconds = 120
	}

	if len(cfg.Providers) > 0 {
		c := llm.NewClient(cfg.Providers, llmOpts)
		return c, c.ActiveSummary(), cfg.Providers[0].NativeVision
	}
	if name := strings.TrimSpace(cfg.ProviderName); name != "" {
		for _, p := range eng.Config.Providers {
			if strings.EqualFold(strings.TrimSpace(p.Name), name) || strings.EqualFold(strings.TrimSpace(p.Model), name) {
				c := llm.NewClient([]config.ProviderConfig{p}, llmOpts)
				return c, c.ActiveSummary(), p.NativeVision
			}
		}
	}
	visionOK := true
	if len(eng.Config.Providers) > 0 {
		visionOK = eng.Config.Providers[0].NativeVision
	}
	return eng.LLM, "shared-main", visionOK
}

func (m *Manager) maidName() string {
	if s := strings.TrimSpace(m.cfg.Name); s != "" {
		return s
	}
	return "Mio"
}

// Dispatch creates a persistent numbered job (#1, #2, ...) and launches Mio asynchronously.
func (m *Manager) Dispatch(req core.MaidRequest) (*core.MaidTaskView, error) {
	goal := strings.TrimSpace(req.Goal)
	if goal == "" {
		return nil, fmt.Errorf("任务目标不能为空")
	}
	ch := strings.TrimSpace(req.Channel)
	if ch == "" {
		ch = "internal"
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, fmt.Errorf("%s 执行器已关闭", m.maidName())
	}
	seq, err := m.store.NextSeq(ch)
	if err != nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("分配任务编号失败: %w", err)
	}
	now := time.Now().UTC()
	uid := fmt.Sprintf("mio-%d-%d", now.UnixNano(), seq)
	rec := JobRecord{
		UID:       uid,
		Channel:   ch,
		Seq:       seq,
		Goal:      goal,
		WorkDir:   strings.TrimSpace(req.WorkDir),
		Status:    "queued",
		Progress:  "排队准备中",
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := m.store.Upsert(rec); err != nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("持久化任务失败: %w", err)
	}
	rt := &liveJob{
		rec:      rec,
		steerCh:  make(chan string, 8),
		replyCh:  make(chan string, 1),
		isMaster: req.IsMaster,
	}
	m.jobs[uid] = rt
	m.mu.Unlock()

	go m.executeJob(rt, req)
	return toTaskView(rec), nil
}

// Reply delivers Yuki's answer to a waiting_input job OR steers a running job mid-flight.
func (m *Manager) Reply(channel string, taskSeq int, keyword, message string) (*core.MaidTaskView, error) {
	msg := strings.TrimSpace(message)
	if msg == "" {
		return nil, fmt.Errorf("回复内容不能为空")
	}
	m.mu.Lock()
	target := m.matchLiveJobLocked(channel, taskSeq, keyword, true)
	if target == nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("当前频道没有可回应或在跑的 %s 任务", m.maidName())
	}
	status := target.rec.Status
	view := toTaskView(target.rec)
	m.mu.Unlock()

	if status == "waiting_input" {
		select {
		case target.replyCh <- msg:
			return view, nil
		default:
			return view, fmt.Errorf("#%d 已有待处理回复，请稍候", view.Seq)
		}
	}
	select {
	case target.steerCh <- msg:
		return view, nil
	default:
		return view, fmt.Errorf("#%d 纸条队列已满，请稍后再补充", view.Seq)
	}
}

// Peek inspects the live status, latest step count, progress, and pending question of a task.
func (m *Manager) Peek(channel string, taskSeq int, keyword string) (string, error) {
	m.mu.Lock()
	live := m.matchLiveJobLocked(channel, taskSeq, keyword, false)
	if live != nil {
		rec := live.rec
		m.mu.Unlock()
		return formatJobPeek(m.maidName(), rec), nil
	}
	m.mu.Unlock()

	rec, err := m.store.FindLatest(channel, taskSeq, keyword)
	if err != nil {
		return "", err
	}
	if rec == nil {
		return fmt.Sprintf("当前频道还没有 %s 的任务记录。", m.maidName()), nil
	}
	return formatJobPeek(m.maidName(), *rec), nil
}

// Detail opens the persisted drawer report (report.md) or full summary for a task.
func (m *Manager) Detail(channel string, taskSeq int, keyword string) (string, error) {
	rec, err := m.store.FindLatest(channel, taskSeq, keyword)
	if err != nil {
		return "", err
	}
	if rec == nil {
		return fmt.Sprintf("未找到匹配的 %s 任务记录。", m.maidName()), nil
	}
	var b strings.Builder
	b.WriteString(formatJobPeek(m.maidName(), *rec))
	if rec.Summary != "" {
		b.WriteString("\n\n【交付摘要】\n" + rec.Summary)
	}
	if len(rec.Deliverables) > 0 {
		b.WriteString("\n\n【托盘文件】")
		for _, p := range rec.Deliverables {
			b.WriteString("\n- " + p)
		}
	}
	if rec.ReportPath != "" {
		if raw, rerr := os.ReadFile(rec.ReportPath); rerr == nil && len(raw) > 0 {
			text, _ := SanitizeText(strings.TrimSpace(string(raw)))
			if rs := []rune(text); len(rs) > 8000 {
				text = string(rs[:8000]) + fmt.Sprintf("\n... [详单过长，完整路径：%s]", rec.ReportPath)
			}
			b.WriteString("\n\n【抽屉详单】\n" + text)
		}
	}
	return b.String(), nil
}

// Stop hard-cancels matching active tasks in channel (killing all PTY process groups).
// Cancelled tasks strictly NEVER report back to Yuki.
func (m *Manager) Stop(channel string, taskSeq int, keyword string) []string {
	kw := strings.ToLower(strings.TrimSpace(keyword))
	var stopped []string

	m.mu.Lock()
	for _, rt := range m.jobs {
		if rt.rec.Channel != channel || !isActiveStatus(rt.rec.Status) {
			continue
		}
		matched := (taskSeq <= 0 && kw == "") ||
			(taskSeq > 0 && rt.rec.Seq == taskSeq) ||
			(kw != "" && strings.Contains(strings.ToLower(rt.rec.Goal), kw))
		if !matched {
			continue
		}
		rt.rec.Status = "cancelled"
		rt.rec.PendingAsk = ""
		rt.rec.FinishedAt = time.Now().UTC()
		_ = m.store.Upsert(rt.rec)
		if rt.cancel != nil {
			rt.cancel()
		}
		stopped = append(stopped, fmt.Sprintf("#%d「%s」", rt.rec.Seq, truncateStr(rt.rec.Goal, 24)))
	}
	m.mu.Unlock()
	sort.Strings(stopped)
	return stopped
}

// ActiveSummary builds a compact Layer-2 status bar for Yuki showing running / waiting jobs.
func (m *Manager) ActiveSummary(channel string, now time.Time) string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	var active []JobRecord
	for _, rt := range m.jobs {
		if rt.rec.Channel == channel && isActiveStatus(rt.rec.Status) {
			active = append(active, rt.rec)
		}
	}
	m.mu.Unlock()
	if len(active) == 0 {
		return ""
	}
	sort.Slice(active, func(i, j int) bool { return active[i].Seq < active[j].Seq })

	var b strings.Builder
	b.WriteString(fmt.Sprintf("【女仆长 %s 执勤中（完成后会自动端托盘汇报；等拍板用 maid_reply，叫停用 maid_control）】", m.maidName()))
	for i, rec := range active {
		if i >= 4 {
			b.WriteString(fmt.Sprintf("\n- …另有 %d 个任务", len(active)-4))
			break
		}
		elapsed := humanAge(now.Sub(rec.CreatedAt))
		if rec.Status == "waiting_input" {
			b.WriteString(fmt.Sprintf("\n- #%d「%s」[等你拍板 · 已跑 %s]：%s",
				rec.Seq, truncateStr(rec.Goal, 22), elapsed, truncateStr(rec.PendingAsk, 60)))
		} else {
			prog := rec.Progress
			if prog == "" {
				prog = rec.Status
			}
			b.WriteString(fmt.Sprintf("\n- #%d「%s」[%s · 第%d步 · 已跑 %s]",
				rec.Seq, truncateStr(rec.Goal, 22), prog, rec.Steps, elapsed))
		}
	}
	return b.String()
}

// ActiveCount returns the total count of active jobs across all channels.
func (m *Manager) ActiveCount() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, rt := range m.jobs {
		if isActiveStatus(rt.rec.Status) {
			n++
		}
	}
	return n
}

// Close cancels all running Mio tasks and tears down their PTY process trees.
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	for _, rt := range m.jobs {
		if isActiveStatus(rt.rec.Status) {
			rt.rec.Status = "cancelled"
			rt.rec.FinishedAt = time.Now().UTC()
			_ = m.store.Upsert(rt.rec)
			if rt.cancel != nil {
				rt.cancel()
			}
		}
	}
	m.mu.Unlock()
	return nil
}

func (m *Manager) executeJob(rt *liveJob, req core.MaidRequest) {
	timeout := time.Duration(m.cfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 900 * time.Second
	}
	// Outer context covers both compute time and waiting_input pauses.
	totalTTL := timeout + time.Duration(m.cfg.AskTimeoutSeconds)*time.Second
	ctx, cancel := context.WithTimeout(context.Background(), totalTTL)

	m.mu.Lock()
	if rt.rec.Status == "cancelled" {
		m.mu.Unlock()
		cancel()
		return
	}
	rt.cancel = cancel
	m.mu.Unlock()
	defer cancel()

	// Wait for concurrency slot while remaining cancellable.
	select {
	case m.sem <- struct{}{}:
		defer func() { <-m.sem }()
	case <-ctx.Done():
		m.finishStatus(rt, "cancelled")
		return
	}

	m.mu.Lock()
	if rt.rec.Status == "cancelled" {
		m.mu.Unlock()
		return
	}
	rt.rec.Status = "running"
	rt.rec.Progress = "正在理解语境并着手处理"
	_ = m.store.Upsert(rt.rec)
	m.mu.Unlock()

	started := time.Now()
	out := m.runJobLoop(ctx, rt, req)

	m.mu.Lock()
	wasCancelled := rt.rec.Status == "cancelled"
	if !wasCancelled {
		if out.err != nil {
			rt.rec.Status = "failed"
		} else {
			rt.rec.Status = "done"
		}
		rt.rec.PendingAsk = ""
		rt.rec.Summary = out.summary
		rt.rec.ReportPath = out.reportPath
		rt.rec.Deliverables = out.deliverables
		rt.rec.Steps = out.steps
		rt.rec.PromptTokens = out.promptTokens
		rt.rec.CachedTokens = out.cachedTokens
		rt.rec.FinishedAt = time.Now().UTC()
		_ = m.store.Upsert(rt.rec)
	}
	recSnap := rt.rec
	m.mu.Unlock()

	hitRate := 0.0
	if out.promptTokens > 0 {
		hitRate = float64(out.cachedTokens) * 100.0 / float64(out.promptTokens)
	}
	m.logger.Info("[MAID] job finished",
		"uid", recSnap.UID,
		"seq", recSnap.Seq,
		"status", recSnap.Status,
		"steps", out.steps,
		"tok", fmt.Sprintf("%d(hit:%d/%.0f%%)", out.promptTokens, out.cachedTokens, hitRate),
		"elapsed_s", fmt.Sprintf("%.1f", time.Since(started).Seconds()),
	)

	// Cancelled jobs strictly never report back into Yuki's chat loop.
	if wasCancelled || m.onEvent == nil {
		return
	}

	reportText, mediaAttachments, histSummary := m.buildTrayEvent(recSnap, out)
	m.onEvent(core.Event{
		ID:              "maid-done-" + recSnap.UID,
		Source:          "maid",
		Channel:         recSnap.Channel,
		Actor:           core.Actor{ID: "maid", Name: fmt.Sprintf("女仆长%s#%d", m.maidName(), recSnap.Seq), IsMaster: rt.isMaster},
		Kind:            "job_done",
		Content:         reportText,
		HistorySummary:  histSummary,
		Media:           mediaAttachments,
		AddressedToSelf: true,
		Timestamp:       time.Now().UTC(),
	})
}

func (m *Manager) pauseAndAskYuki(ctx context.Context, rt *liveJob, question string, options []string) (string, error) {
	askLine := question
	if len(options) > 0 {
		var optLines []string
		for i, o := range options {
			optLines = append(optLines, fmt.Sprintf("%d. %s", i+1, strings.TrimSpace(o)))
		}
		askLine += "\n选项：\n" + strings.Join(optLines, "\n")
	}

	m.mu.Lock()
	if rt.rec.Status == "cancelled" {
		m.mu.Unlock()
		return "", context.Canceled
	}
	rt.rec.Status = "waiting_input"
	rt.rec.PendingAsk = question
	rt.rec.Progress = "等待小姐拍板"
	_ = m.store.Upsert(rt.rec)
	seq := rt.rec.Seq
	ch := rt.rec.Channel
	uid := rt.rec.UID
	goal := rt.rec.Goal
	isMaster := rt.isMaster
	m.mu.Unlock()

	if m.onEvent != nil {
		content := fmt.Sprintf(
			"女仆长 %s（#%d「%s」）轻轻敲门请示小姐：\n%s\n\n（请决定后调用 `maid_reply(task_id=%d, message=\"...\")` 让 %s 继续；若需先问哥哥再拍板也可先聊，任务会保持挂起。）",
			m.maidName(), seq, truncateStr(goal, 28), askLine, seq, m.maidName(),
		)
		m.onEvent(core.Event{
			ID:              fmt.Sprintf("maid-ask-%s-%d", uid, time.Now().UnixNano()),
			Source:          "maid",
			Channel:         ch,
			Actor:           core.Actor{ID: "maid", Name: fmt.Sprintf("女仆长%s#%d", m.maidName(), seq), IsMaster: isMaster},
			Kind:            "maid_ask",
			Content:         content,
			HistorySummary:  fmt.Sprintf("[女仆长%s #%d 请示：%s]", m.maidName(), seq, truncateStr(question, 60)),
			AddressedToSelf: true,
			Timestamp:       time.Now().UTC(),
		})
	}

	askTTL := time.Duration(m.cfg.AskTimeoutSeconds) * time.Second
	if askTTL <= 0 {
		askTTL = 30 * time.Minute
	}
	timer := time.NewTimer(askTTL)
	defer timer.Stop()

	select {
	case ans := <-rt.replyCh:
		m.mu.Lock()
		if rt.rec.Status == "waiting_input" {
			rt.rec.Status = "running"
			rt.rec.PendingAsk = ""
			rt.rec.Progress = "已收到小姐回复，继续处理"
			_ = m.store.Upsert(rt.rec)
		}
		m.mu.Unlock()
		return ans, nil
	case <-ctx.Done():
		return "", ctx.Err()
	case <-timer.C:
		m.mu.Lock()
		if rt.rec.Status == "waiting_input" {
			rt.rec.Status = "running"
			rt.rec.PendingAsk = ""
			_ = m.store.Upsert(rt.rec)
		}
		m.mu.Unlock()
		return "", fmt.Errorf("等待小姐回复超时（%s）", askTTL)
	}
}

func (m *Manager) buildTrayEvent(rec JobRecord, out taskOutcome) (string, []core.MediaAttachment, string) {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("女仆长 %s 端上托盘（#%d「%s」）：\n", m.maidName(), rec.Seq, truncateStr(rec.Goal, 32)))
	if out.err != nil {
		b.WriteString(fmt.Sprintf("状态：未完成（%v）\n", out.err))
		if out.summary != "" {
			b.WriteString("说明：\n" + truncateStr(out.summary, 1500) + "\n")
		}
	} else {
		b.WriteString("状态：已完成\n")
		b.WriteString("汇报：\n" + truncateStr(out.summary, 1800) + "\n")
	}

	var media []core.MediaAttachment
	var validImages []string
	var validFiles []string
	for _, p := range out.deliverables {
		st, err := os.Stat(p)
		if err != nil || st.IsDir() || st.Size() <= 0 {
			continue
		}
		probe, perr := InspectFile(p)
		if perr == nil && probe.Kind == FileKindImage {
			tag := ""
			if m.engine.Images != nil {
				tag = m.engine.Images.Tag(p)
			}
			validImages = append(validImages, fmt.Sprintf("%s %s", tag, p))
			if len(media) < 2 {
				media = append(media, core.MediaAttachment{Kind: "image", Path: p, Name: filepath.Base(p)})
			}
		} else {
			validFiles = append(validFiles, fmt.Sprintf("%s (%s)", p, humanBytes(st.Size())))
		}
	}
	if len(validImages) > 0 {
		b.WriteString("\n托盘图片（可直接用 [img:XXX] 发给群友或哥哥）：\n- " + strings.Join(validImages, "\n- ") + "\n")
	}
	if len(validFiles) > 0 {
		b.WriteString("\n托盘文件（可直接传给 send_message(files=[...])）：\n- " + strings.Join(validFiles, "\n- ") + "\n")
	}
	if out.reportPath != "" {
		b.WriteString(fmt.Sprintf("\n完整详单抽屉：%s（如需细看可调用 maid_control(action=\"detail\", task_id=%d)）\n", out.reportPath, rec.Seq))
	}
	b.WriteString("\n（请用 Yuki 自己的口吻自然向哥哥或群友转述成果，也可以顺嘴吐槽两句女仆长。）")

	histSummary := fmt.Sprintf("[女仆长%s #%d 交付(%s)：%s]", m.maidName(), rec.Seq, rec.Status, truncateStr(out.summary, 90))
	return strings.TrimSpace(b.String()), media, histSummary
}

func (m *Manager) matchLiveJobLocked(channel string, seq int, keyword string, preferWaiting bool) *liveJob {
	kw := strings.ToLower(strings.TrimSpace(keyword))
	var candidates []*liveJob
	for _, rt := range m.jobs {
		if rt.rec.Channel != channel || !isActiveStatus(rt.rec.Status) {
			continue
		}
		if seq > 0 && rt.rec.Seq != seq {
			continue
		}
		if kw != "" && !strings.Contains(strings.ToLower(rt.rec.Goal), kw) {
			continue
		}
		candidates = append(candidates, rt)
	}
	if len(candidates) == 0 {
		return nil
	}
	sort.Slice(candidates, func(i, j int) bool {
		if preferWaiting && (candidates[i].rec.Status == "waiting_input") != (candidates[j].rec.Status == "waiting_input") {
			return candidates[i].rec.Status == "waiting_input"
		}
		return candidates[i].rec.Seq > candidates[j].rec.Seq
	})
	return candidates[0]
}

func (m *Manager) updateProgress(rt *liveJob, note string) {
	m.mu.Lock()
	rt.rec.Progress = note
	_ = m.store.Upsert(rt.rec)
	m.mu.Unlock()
}

func (m *Manager) updateMetrics(rt *liveJob, step, promptTok, cachedTok int) {
	m.mu.Lock()
	rt.rec.Steps = step
	rt.rec.PromptTokens = promptTok
	rt.rec.CachedTokens = cachedTok
	_ = m.store.Upsert(rt.rec)
	m.mu.Unlock()
}

func (m *Manager) finishStatus(rt *liveJob, status string) {
	m.mu.Lock()
	if rt.rec.Status != "cancelled" {
		rt.rec.Status = status
		rt.rec.FinishedAt = time.Now().UTC()
		_ = m.store.Upsert(rt.rec)
	}
	m.mu.Unlock()
}

func isActiveStatus(s string) bool {
	return s == "queued" || s == "running" || s == "waiting_input"
}

func toTaskView(rec JobRecord) *core.MaidTaskView {
	return &core.MaidTaskView{
		UID:          rec.UID,
		Seq:          rec.Seq,
		Channel:      rec.Channel,
		Goal:         rec.Goal,
		WorkDir:      rec.WorkDir,
		Status:       rec.Status,
		Progress:     rec.Progress,
		PendingAsk:   rec.PendingAsk,
		ReportPath:   rec.ReportPath,
		Deliverables: append([]string(nil), rec.Deliverables...),
		StartedAt:    rec.CreatedAt,
	}
}

func formatJobPeek(name string, rec JobRecord) string {
	hitRate := 0.0
	if rec.PromptTokens > 0 {
		hitRate = float64(rec.CachedTokens) * 100.0 / float64(rec.PromptTokens)
	}
	var lines []string
	lines = append(lines, fmt.Sprintf("女仆长 %s #%d [%s]：%s", name, rec.Seq, rec.Status, rec.Goal))
	if rec.Progress != "" {
		lines = append(lines, "- 当前进度："+rec.Progress)
	}
	if rec.PendingAsk != "" {
		lines = append(lines, "- 待拍板问题："+rec.PendingAsk)
	}
	if rec.WorkDir != "" {
		lines = append(lines, "- 工作目录："+rec.WorkDir)
	}
	lines = append(lines, fmt.Sprintf("- 步数：%d | Prompt=%d (Cache命中=%.0f%%) | 创建于 %s",
		rec.Steps, rec.PromptTokens, hitRate, rec.CreatedAt.Local().Format("15:04:05")))
	return strings.Join(lines, "\n")
}

func truncateStr(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	rs := []rune(s)
	if len(rs) <= maxRunes {
		return s
	}
	return string(rs[:maxRunes]) + "…"
}

func humanAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	sec := int(d.Seconds())
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	return fmt.Sprintf("%dm%02ds", sec/60, sec%60)
}
