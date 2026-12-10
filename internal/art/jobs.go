package art

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"snowball/internal/core"
)

const keptArtJobs = 40

type JobMeta struct {
	Channel       string
	Actor         core.Actor
	UsedAssets    []string
	Note          string
	SkipAutoSend  bool
	PreloadGroups []string
}

type Job struct {
	ID         string
	Meta       JobMeta
	Status     string // queued | running | cancelling | delivering | done | failed | cancelled
	CreatedAt  time.Time
	StartedAt  time.Time
	FinishedAt time.Time
	Result     GenerateResult
	Sent       []bool
	Error      string
}

type jobEntry struct {
	Job
	req    GenerateRequest
	cancel context.CancelFunc
}

type JobPool struct {
	gen                   *Generator
	sender                core.Sender
	onEvent               func(core.Event)
	logger                *slog.Logger
	ctx                   context.Context
	cancel                context.CancelFunc
	maxRunning, maxQueued int
	mu                    sync.Mutex
	seq                   uint64
	running               int
	jobs                  map[string]*jobEntry
	queue                 []*jobEntry
	finished              []string
}

func NewJobPool(gen *Generator, sender core.Sender, onEvent func(core.Event), logger *slog.Logger) *JobPool {
	if logger == nil {
		logger = slog.Default()
	}
	workers, queued := gen.cfg.MaxConcurrent, gen.cfg.MaxQueued
	if workers <= 0 {
		workers = 2
	}
	if queued <= 0 {
		queued = 16
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &JobPool{gen: gen, sender: sender, onEvent: onEvent, logger: logger, ctx: ctx, cancel: cancel,
		maxRunning: workers, maxQueued: queued, jobs: make(map[string]*jobEntry)}
}

func (p *JobPool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cancel()
	for _, j := range p.queue {
		p.finishLocked(j, "cancelled")
	}
	p.queue = nil
}

func (p *JobPool) Submit(req GenerateRequest, meta JobMeta) (Job, error) {
	req, err := p.gen.validate(req)
	if err != nil {
		return Job{}, err
	}
	if err := req.pinInputs(); err != nil {
		return Job{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx.Err() != nil {
		return Job{}, fmt.Errorf("画板正在关闭")
	}
	if len(p.queue) >= p.maxQueued {
		return Job{}, fmt.Errorf("画图等待队列已满（%d 个），本次未提交", p.maxQueued)
	}
	p.seq++
	now := time.Now()
	id := fmt.Sprintf("art-%d-%d", now.UnixNano(), p.seq)
	req.References = slices.Clone(req.References)
	if req.Seed != nil {
		seed := *req.Seed
		req.Seed = &seed
	}
	meta.UsedAssets, meta.PreloadGroups = slices.Clone(meta.UsedAssets), slices.Clone(meta.PreloadGroups)
	j := &jobEntry{Job: Job{ID: id, Meta: meta, Status: "queued", CreatedAt: now}, req: req}
	p.jobs[id] = j
	p.queue = append(p.queue, j)
	p.dispatchLocked()
	return snapshot(j), nil
}

func (p *JobPool) dispatchLocked() {
	for p.ctx.Err() == nil && p.running < p.maxRunning && len(p.queue) > 0 {
		j := p.queue[0]
		p.queue[0] = nil
		p.queue = p.queue[1:]
		ctx, cancel := context.WithCancel(p.ctx)
		j.cancel, j.Status, j.StartedAt = cancel, "running", time.Now()
		p.running++
		go p.run(ctx, j)
	}
}

func (p *JobPool) finishLocked(j *jobEntry, status string) {
	j.Status, j.FinishedAt = status, time.Now()
	j.req = GenerateRequest{}
	p.finished = append(p.finished, j.ID)
	if len(p.finished) > keptArtJobs {
		delete(p.jobs, p.finished[0])
		p.finished = p.finished[1:]
	}
}

func snapshot(j *jobEntry) Job {
	copy := j.Job
	copy.Meta.PreloadGroups, copy.Meta.UsedAssets = slices.Clone(copy.Meta.PreloadGroups), slices.Clone(copy.Meta.UsedAssets)
	copy.Result.Images, copy.Result.Warnings, copy.Sent = slices.Clone(copy.Result.Images), slices.Clone(copy.Result.Warnings), slices.Clone(copy.Sent)
	return copy
}

func (p *JobPool) Get(channel, id string) (Job, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	j := p.jobs[id]
	if j == nil || j.Meta.Channel != channel {
		return Job{}, false
	}
	return snapshot(j), true
}

func (p *JobPool) Cancel(channel, actor, id string, isMaster bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	j := p.jobs[id]
	if j == nil || j.Meta.Channel != channel {
		return fmt.Errorf("当前会话没有该画图任务")
	}
	if !isMaster && (actor == "" || actor != j.Meta.Actor.ID) {
		return fmt.Errorf("只能停止自己提交的画图任务")
	}
	switch j.Status {
	case "queued":
		for i, q := range p.queue {
			if q == j {
				p.queue = slices.Delete(p.queue, i, i+1)
				break
			}
		}
		p.finishLocked(j, "cancelled")
	case "running":
		j.Status = "cancelling"
		j.cancel()
	case "cancelling", "cancelled":
		return nil
	default:
		return fmt.Errorf("任务状态为 %s，已不能取消", j.Status)
	}
	return nil
}

func (p *JobPool) ActiveSummary(channel string, now time.Time) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var active []*jobEntry
	for _, j := range p.jobs {
		if j.Meta.Channel != channel {
			continue
		}
		switch j.Status {
		case "queued", "running", "cancelling", "delivering":
			active = append(active, j)
		}
	}
	slices.SortFunc(active, func(a, b *jobEntry) int { return a.CreatedAt.Compare(b.CreatedAt) })
	if len(active) == 0 {
		return ""
	}
	var lines []string
	for _, j := range active[:min(4, len(active))] {
		s := j.Meta.Note
		if s == "" {
			s = j.req.Prompt
		}
		if rs := []rune(s); len(rs) > 28 {
			s = string(rs[:28]) + "…"
		}
		lines = append(lines, fmt.Sprintf("%s「%s」%s %ds", j.ID, s, j.Status, max(0, int(now.Sub(j.CreatedAt).Seconds()))))
	}
	if len(active) > 4 {
		lines = append(lines, fmt.Sprintf("另有 %d 个任务", len(active)-4))
	}
	return "【后台画图】" + strings.Join(lines, "；")
}

func (p *JobPool) run(ctx context.Context, j *jobEntry) {
	defer j.cancel()
	res, err := p.gen.Generate(ctx, j.req)
	p.mu.Lock()
	if ctx.Err() != nil {
		p.finishLocked(j, "cancelled")
		p.running--
		p.dispatchLocked()
		p.mu.Unlock()
		return
	}
	j.Result = res
	if err != nil {
		j.Error = err.Error()
	} else {
		j.Status = "delivering"
	}
	view := snapshot(j)
	p.mu.Unlock()

	var sent []bool
	if err == nil {
		sent = make([]bool, len(res.Images))
		if p.sender != nil && !view.Meta.SkipAutoSend {
			sendCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
			for i, img := range res.Images {
				if sendCtx.Err() != nil {
					break
				}
				if err := p.sender.Send(sendCtx, core.OutboundMessage{Channel: view.Meta.Channel, Images: []string{img.FilePath}}); err != nil {
					p.logger.Warn("[ART] auto-send failed", "id", view.ID, "image", i+1, "err", err)
				} else {
					sent[i] = true
				}
			}
			cancel()
		}
	}
	p.mu.Lock()
	status := "done"
	if ctx.Err() != nil {
		status = "cancelled"
	} else if err != nil {
		status = "failed"
	}
	j.Sent = sent
	p.finishLocked(j, status)
	view = snapshot(j)
	p.running--
	p.dispatchLocked()
	p.mu.Unlock()
	if status == "cancelled" || p.ctx.Err() != nil {
		return
	}
	p.logger.Info("[ART] job finished", "id", view.ID, "status", status, "images", len(view.Result.Images), "error", view.Error)
	if p.onEvent != nil {
		p.onEvent(artEvent(view))
	}
}

func artEvent(j Job) core.Event {
	ev := core.Event{ID: "art-result-" + j.ID, Source: "art", Channel: j.Meta.Channel,
		Actor: core.Actor{ID: "system", Name: "画板助手", IsMaster: j.Meta.Actor.IsMaster}, Kind: "art_done",
		AddressedToSelf: true, PreloadGroups: j.Meta.PreloadGroups, Timestamp: time.Now().UTC()}
	if j.Status == "failed" {
		ev.HistorySummary = fmt.Sprintf("[画图失败 %s]", j.ID)
		ev.Content = fmt.Sprintf("【画图失败】任务 %s：%s\n请告诉对方，不要在未确认要求的情况下重试或降低参数。", j.ID, j.Error)
		if slices.Contains(j.Meta.PreloadGroups, "poster") {
			ev.Content += "\n海报可改用默认头图继续合成。"
		}
		return ev
	}
	var lines []string
	lines = append(lines, fmt.Sprintf("【画图完成】任务 %s，实际出图 %d 张。", j.ID, len(j.Result.Images)))
	if j.Meta.Note != "" {
		lines = append(lines, "- 创作意图："+j.Meta.Note)
	}
	if len(j.Meta.UsedAssets) > 0 {
		lines = append(lines, "- 参考角色："+strings.Join(j.Meta.UsedAssets, "、"))
	}
	for i, img := range j.Result.Images {
		delivery := "自动发送未确认；仅在确认未收到且需要时补发此图"
		if j.Meta.SkipAutoSend {
			delivery = "按要求未自动发送"
		} else if j.Sent[i] {
			delivery = "已送达，不要重复发送"
		}
		lines = append(lines, fmt.Sprintf("- 图 %d：%s（%s %s；%s）", i+1, img.FilePath, img.Size, img.Format, delivery))
		ev.Media = append(ev.Media, core.MediaAttachment{Kind: "image", Path: img.FilePath, Name: filepath.Base(img.FilePath)})
	}
	for _, w := range j.Result.Warnings {
		lines = append(lines, "- "+w)
	}
	if slices.Contains(j.Meta.PreloadGroups, "poster") {
		lines = append(lines, "用该配图调用 render_diary_poster(illustration_path=...) 合成海报，不单发原图。")
	} else {
		lines = append(lines, "附成品供自检；如对方要求精修，可用该图作参考。")
	}
	ev.Content = strings.Join(lines, "\n")
	ev.HistorySummary = fmt.Sprintf("[画图完成 %s：%d 张]", j.ID, len(j.Result.Images))
	return ev
}
