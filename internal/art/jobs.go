package art

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"snowball/internal/core"
)

// JobMeta captures compact human-readable metadata for one async drawing job.
type JobMeta struct {
	Channel       string
	Actor         core.Actor
	UsedAssets    []string
	Note          string
	AspectRatio   string
	Background    string
	Quality       string
	Prompt        string
	SkipAutoSend  bool     // when true, do not auto-send raw artwork (e.g. illustration meant to be embedded in a poster)
	PreloadGroups []string // optional deferred groups to pre-load on art_done callback
}

// Job tracks one in-flight or completed background artwork generation.
type Job struct {
	ID         string
	Channel    string
	Prompt     string
	Meta       JobMeta
	Status     string // "running" | "done" | "failed"
	FilePath   string
	Error      string
	StartedAt  time.Time
	FinishedAt time.Time
}

// JobPool runs image generations asynchronously so QQ chat is never blocked for 30-90s,
// delivers finished artworks automatically via Engine.Sender, and submits an art_done
// callback event carrying the image preview for visual self-inspection.
type JobPool struct {
	gen      *Generator
	sender   core.Sender
	onEvent  func(core.Event)
	logger   *slog.Logger
	seq      atomic.Int64
	mu       sync.Mutex
	jobs     map[string]*Job
	jobOrder []string
}

// NewJobPool creates an async art generation pool.
func NewJobPool(gen *Generator, sender core.Sender, onEvent func(core.Event), logger *slog.Logger) *JobPool {
	if logger == nil {
		logger = slog.Default()
	}
	return &JobPool{
		gen:     gen,
		sender:  sender,
		onEvent: onEvent,
		logger:  logger,
		jobs:    make(map[string]*Job),
	}
}

// Submit launches an async generation goroutine and returns immediately.
func (p *JobPool) Submit(req GenerateRequest, meta JobMeta) *Job {
	id := fmt.Sprintf("art-%d", p.seq.Add(1))
	job := &Job{
		ID:        id,
		Channel:   meta.Channel,
		Prompt:    meta.Prompt,
		Meta:      meta,
		Status:    "running",
		StartedAt: time.Now(),
	}
	p.mu.Lock()
	p.jobs[id] = job
	p.jobOrder = append(p.jobOrder, id)
	if len(p.jobOrder) > 40 {
		drop := p.jobOrder[0]
		p.jobOrder = p.jobOrder[1:]
		if j := p.jobs[drop]; j != nil && j.Status != "running" {
			delete(p.jobs, drop)
		}
	}
	p.mu.Unlock()

	p.logger.Info("[ART] job queued", "id", id, "ch", meta.Channel, "assets", strings.Join(meta.UsedAssets, ","))
	go p.runJob(job, req)
	return job
}

// ActiveSummary returns a compact Layer-2 progress line if this channel has running art jobs.
func (p *JobPool) ActiveSummary(channel string, now time.Time) string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var lines []string
	for _, id := range p.jobOrder {
		j := p.jobs[id]
		if j == nil || j.Channel != channel || j.Status != "running" {
			continue
		}
		sec := int(now.Sub(j.StartedAt).Seconds())
		if sec < 0 {
			sec = 0
		}
		desc := strings.TrimSpace(j.Meta.Note)
		if desc == "" {
			desc = j.Prompt
		}
		if rs := []rune(desc); len(rs) > 28 {
			desc = string(rs[:28]) + "…"
		}
		lines = append(lines, fmt.Sprintf("%s「%s」(%ds)", j.ID, desc, sec))
	}
	if len(lines) == 0 {
		return ""
	}
	return "【后台画图中】" + strings.Join(lines, "；")
}

func (p *JobPool) runJob(job *Job, req GenerateRequest) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	res, err := p.gen.Generate(ctx, req)
	p.mu.Lock()
	job.FinishedAt = time.Now()
	if err != nil {
		job.Status = "failed"
		job.Error = err.Error()
		p.mu.Unlock()
		p.logger.Error("[ART] job failed", "id", job.ID, "ch", job.Channel, "err", err)
		p.emitFailure(job)
		return
	}
	job.Status = "done"
	job.FilePath = res.FilePath
	p.mu.Unlock()

	p.logger.Info("[ART] job done", "id", job.ID, "ch", job.Channel, "file", filepath.Base(res.FilePath), "size", res.Size, "bytes", res.Bytes)

	autoSent := false
	if p.sender != nil && !job.Meta.SkipAutoSend {
		sendCtx, scancel := context.WithTimeout(context.Background(), 45*time.Second)
		if serr := p.sender.Send(sendCtx, core.OutboundMessage{
			Channel: job.Channel,
			Images:  []string{res.FilePath},
		}); serr != nil {
			p.logger.Warn("[ART] auto-send image failed", "id", job.ID, "err", serr)
		} else {
			autoSent = true
		}
		scancel()
	}

	p.emitSuccess(job, res, autoSent)
}

func (p *JobPool) emitSuccess(job *Job, res GenerateResult, autoSent bool) {
	if p.onEvent == nil {
		return
	}
	var lines []string
	lines = append(lines, fmt.Sprintf("【画图完成】后台那张图已经画完啦（任务 %s）。", job.ID))
	lines = append(lines, fmt.Sprintf("- 文件: %s（画幅 %s，背景 %s）", res.FilePath, res.Size, job.Meta.Background))
	if job.Meta.Note != "" {
		lines = append(lines, "- 创作意图: "+job.Meta.Note)
	}
	if len(job.Meta.UsedAssets) > 0 {
		lines = append(lines, "- 参考资产: "+strings.Join(job.Meta.UsedAssets, "、"))
	}
	if job.Meta.SkipAutoSend {
		lines = append(lines, "- 按要求未单独发出原图，可直接把该文件路径传给后续排版工具（如 render_diary_poster 的 illustration_path）或 send_message(images=[...])。")
	} else if autoSent {
		lines = append(lines, "- 这张成品已经自动发到当前会话里了，**不要**再用 send_message(images=...) 重复发送。")
	} else {
		lines = append(lines, "- 自动发送未成功，请用 send_message(images=[该文件路径], bubbles=[...]) 把它发出去。")
	}
	lines = append(lines, "下面附了成品预览图给你自检（看看构图/五官/文字）：自然点评一两句即可；若发现局部瑕疵需要精修，可直接用 art_draw(image_paths=[该文件路径], prompt=\"Keep everything else identical, only fix...\", input_fidelity=\"high\") 重绘。")

	summary := fmt.Sprintf("[画图完成 %s：%s]", job.ID, filepath.Base(res.FilePath))
	p.onEvent(core.Event{
		ID:              "art-done-" + job.ID,
		Source:          "art",
		Channel:         job.Channel,
		Actor:           core.Actor{ID: "system", Name: "画板助手", IsMaster: job.Meta.Actor.IsMaster},
		Kind:            "art_done",
		Content:         strings.Join(lines, "\n"),
		HistorySummary:  summary,
		Media:           []core.MediaAttachment{{Kind: "image", Path: res.FilePath, Name: filepath.Base(res.FilePath)}},
		AddressedToSelf: true,
		PreloadGroups:   job.Meta.PreloadGroups,
		Timestamp:       time.Now().UTC(),
	})
}

func (p *JobPool) emitFailure(job *Job) {
	if p.onEvent == nil {
		return
	}
	errMsg := job.Error
	if rs := []rune(errMsg); len(rs) > 180 {
		errMsg = string(rs[:180]) + "…"
	}
	content := fmt.Sprintf("【画图失败】任务 %s 生成失败：%s\n请用 Yuki 的语气自然告诉对方，必要时调整描述后重试。", job.ID, errMsg)
	summary := fmt.Sprintf("[画图失败 %s：%s]", job.ID, errMsg)
	p.onEvent(core.Event{
		ID:              "art-fail-" + job.ID,
		Source:          "art",
		Channel:         job.Channel,
		Actor:           core.Actor{ID: "system", Name: "画板助手", IsMaster: job.Meta.Actor.IsMaster},
		Kind:            "art_done",
		Content:         content,
		HistorySummary:  summary,
		AddressedToSelf: true,
		Timestamp:       time.Now().UTC(),
	})
}
