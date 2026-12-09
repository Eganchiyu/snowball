package inbound

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"snowball/internal/config"
	"snowball/internal/core"
	"snowball/internal/poster"
)

// TriggerResult summarizes the outcome of triggering one subscription.
type TriggerResult struct {
	SubscriptionID string   `json:"subscription_id"`
	Dispatched     []string `json:"dispatched,omitempty"`
	Skipped        []string `json:"skipped,omitempty"`
	Errors         []string `json:"errors,omitempty"`
}

// Bus drives Snowball's periodic inbound subscriptions and local HTTP webhook injection.
type Bus struct {
	Runtime *core.Runtime
	Config  *config.Config
	Logger  *slog.Logger
}

// NewBus constructs an inbound subscription bus bound to rt.
func NewBus(rt *core.Runtime, cfg *config.Config, logger *slog.Logger) *Bus {
	if logger == nil {
		logger = slog.Default()
	}
	return &Bus{
		Runtime: rt,
		Config:  cfg,
		Logger:  logger,
	}
}

// Run starts the 30-second periodic subscription scheduler (blocking until ctx is cancelled).
func (b *Bus) RunScheduler(ctx context.Context) {
	if len(b.Config.Inbound.Subscriptions) == 0 {
		return
	}
	b.Logger.Info("inbound subscription scheduler started", "count", len(b.Config.Inbound.Subscriptions))
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	// Check once shortly after boot in case we started right inside the scheduled minute.
	b.tick(ctx, time.Now())

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			b.tick(ctx, now)
		}
	}
}

func (b *Bus) tick(ctx context.Context, now time.Time) {
	loc := b.Config.Location()
	localNow := now.In(loc)
	today := localNow.Format("2006-01-02")

	for _, sub := range b.Config.Inbound.Subscriptions {
		if !sub.Enabled || strings.TrimSpace(sub.ID) == "" {
			continue
		}
		if !matchesSchedule(sub.Schedule, sub.Weekdays, localNow) {
			continue
		}
		kvKey := fmt.Sprintf("sub_last_run:%s:%s", sub.ID, today)
		if last, ok, _ := b.Runtime.Engine.Store.GetKV(kvKey); ok && last != "" {
			continue
		}
		_ = b.Runtime.Engine.Store.SetKV(kvKey, localNow.Format(time.RFC3339))

		subCopy := sub
		go func() {
			res := b.ExecuteSubscription(ctx, subCopy, "", localNow)
			b.Logger.Info("[INBOUND] scheduled subscription executed",
				"id", subCopy.ID,
				"kind", subCopy.Kind,
				"dispatched", len(res.Dispatched),
				"skipped", len(res.Skipped),
				"errors", len(res.Errors),
			)
		}()
	}
}

func (b *Bus) hasSubscription(subID string) bool {
	subID = strings.TrimSpace(subID)
	if subID == "daily_diary_poster" || subID == "daily-diary-poster" {
		return true
	}
	for _, sub := range b.Config.Inbound.Subscriptions {
		if sub.ID == subID {
			return true
		}
	}
	return false
}

// TriggerByID manually executes a configured subscription (or built-in "daily_diary_poster" ad-hoc).
func (b *Bus) TriggerByID(ctx context.Context, subID, channelOverride string) (TriggerResult, error) {
	subID = strings.TrimSpace(subID)
	for _, sub := range b.Config.Inbound.Subscriptions {
		if sub.ID == subID {
			return b.ExecuteSubscription(ctx, sub, channelOverride, time.Now().In(b.Config.Location())), nil
		}
	}
	// Convenience: allow triggering built-in daily_diary_poster even if not yet listed in config.yaml.
	if subID == "daily_diary_poster" || subID == "daily-diary-poster" {
		adHoc := config.SubscriptionConfig{
			ID:            subID,
			Enabled:       true,
			Kind:          "daily_diary_poster",
			Target:        "active_groups",
			RequireActive: true,
			PreloadGroups: []string{"art", "poster"},
			MinMessages:   1,
		}
		return b.ExecuteSubscription(ctx, adHoc, channelOverride, time.Now().In(b.Config.Location())), nil
	}
	return TriggerResult{}, fmt.Errorf("subscription %q not found", subID)
}

// ExecuteSubscription resolves target channels and runs the subscription handler for each channel.
func (b *Bus) ExecuteSubscription(ctx context.Context, sub config.SubscriptionConfig, channelOverride string, now time.Time) TriggerResult {
	res := TriggerResult{SubscriptionID: sub.ID}
	targets := b.resolveTargets(sub, channelOverride)
	if len(targets) == 0 {
		res.Skipped = append(res.Skipped, "no_active_targets")
		return res
	}

	kind := strings.ToLower(strings.TrimSpace(sub.Kind))
	if kind == "" {
		kind = "prompt"
	}

	for _, ch := range targets {
		// Hard active-group gate BEFORE any diary transcription or LLM call.
		if sub.RequireActive && !b.isChannelActive(ch) {
			res.Skipped = append(res.Skipped, ch+":group_dormant")
			continue
		}
		switch kind {
		case "daily_diary_poster":
			dispatched, skipReason, err := b.runDailyDiaryPoster(ctx, sub, ch, now)
			if err != nil {
				res.Errors = append(res.Errors, ch+":"+err.Error())
			} else if !dispatched {
				res.Skipped = append(res.Skipped, ch+":"+skipReason)
			} else {
				res.Dispatched = append(res.Dispatched, ch)
			}
		default:
			if strings.TrimSpace(sub.Prompt) == "" {
				res.Skipped = append(res.Skipped, ch+":empty_prompt")
				continue
			}
			b.Runtime.Submit(core.Event{
				ID:              fmt.Sprintf("sub-%s-%d", sub.ID, time.Now().UnixNano()),
				Source:          "subscription",
				Channel:         ch,
				Actor:           core.Actor{ID: "system", Name: "定时订阅"},
				Kind:            "subscription",
				Content:         sub.Prompt,
				HistorySummary:  fmt.Sprintf("[定时订阅 %s]", sub.ID),
				AddressedToSelf: true,
				RequireActive:   sub.RequireActive,
				PreloadGroups:   sub.PreloadGroups,
				Timestamp:       time.Now().UTC(),
			})
			res.Dispatched = append(res.Dispatched, ch)
		}
	}
	return res
}

func (b *Bus) resolveTargets(sub config.SubscriptionConfig, channelOverride string) []string {
	if ch := strings.TrimSpace(channelOverride); ch != "" {
		return []string{ch}
	}
	target := strings.TrimSpace(sub.Target)
	if target == "" || strings.EqualFold(target, "active_groups") {
		if b.Runtime.Guard == nil {
			return nil
		}
		gids := b.Runtime.Guard.ActiveGroupIDs()
		out := make([]string, 0, len(gids))
		for _, gid := range gids {
			out = append(out, "qq:group:"+gid)
		}
		return out
	}
	if strings.HasPrefix(target, "qq:") || strings.HasPrefix(target, "cli:") {
		return []string{target}
	}
	// Bare numeric group ID shorthand.
	return []string{"qq:group:" + target}
}

func (b *Bus) isChannelActive(ch string) bool {
	if !strings.HasPrefix(ch, "qq:group:") {
		return true
	}
	if b.Runtime.Guard == nil {
		return true
	}
	gid := strings.TrimPrefix(ch, "qq:group:")
	return b.Runtime.Guard.IsGroupActive(gid)
}

func (b *Bus) runDailyDiaryPoster(ctx context.Context, sub config.SubscriptionConfig, channel string, now time.Time) (bool, string, error) {
	loc := b.Config.Location()
	dayStart, dayEnd := poster.DayWindow(now, loc)

	chatID := channel
	if strings.HasPrefix(channel, "qq:group:") {
		chatID = strings.TrimPrefix(channel, "qq:group:")
	} else if strings.HasPrefix(channel, "qq:private:") {
		chatID = strings.TrimPrefix(channel, "qq:private:")
	}

	events, err := b.Runtime.Engine.Store.ChannelEventsBetween(channel, dayStart, dayEnd, 3000)
	if err != nil {
		return false, "", err
	}
	diaries, err := b.Runtime.Engine.Store.ChannelDiariesBetween(chatID, dayStart, dayEnd, 30)
	if err != nil {
		return false, "", err
	}

	minMsgs := sub.MinMessages
	if minMsgs <= 0 {
		minMsgs = 3
	}
	// Count real chat messages (excluding meta events).
	chatCount := 0
	for _, ev := range events {
		if ev.Kind != "subscription" && ev.Kind != "wake_due" && ev.Kind != "consolidate" {
			chatCount++
		}
	}
	if chatCount < minMsgs && len(diaries) == 0 {
		return false, fmt.Sprintf("quiet_day(msgs=%d,diaries=0)", chatCount), nil
	}

	// If this group has unarchived messages from today, transcribe them into today's group diaries first!
	if ep, epErr := b.Runtime.Engine.Store.GetChannelEpoch(channel); epErr == nil {
		unarchivedToday := 0
		for _, ev := range events {
			if ev.Seq > ep.LastDiaryEventSeq && ev.Kind != "subscription" && ev.Kind != "wake_due" && ev.Kind != "consolidate" {
				unarchivedToday++
			}
		}
		if unarchivedToday >= 2 {
			archCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
			written, aerr := b.Runtime.Engine.ArchiveChannelDiaries(archCtx, channel, true)
			cancel()
			if aerr != nil {
				b.Logger.Warn("[INBOUND] pre-poster diary archive failed (continuing)", "ch", channel, "err", aerr)
			} else if written > 0 {
				b.Logger.Info("[INBOUND] pre-poster diary archived", "ch", channel, "written", written)
				if refreshed, rerr := b.Runtime.Engine.Store.ChannelDiariesBetween(chatID, dayStart, dayEnd, 30); rerr == nil {
					diaries = refreshed
				}
			}
		}
	}

	rep := poster.AnalyzeGroupDay(chatID, "", b.Config.Name, events, diaries, now, loc)
	brief := rep.FormatBriefForPrompt()

	var instr strings.Builder
	instr.WriteString(fmt.Sprintf("【定时任务 · %s 每日初雪晚安海报】\n", rep.DateStr))
	instr.WriteString("夜深啦，现在要为**本群**生成今天专属的「初雪晚安日报海报」并分享给群友（数据图会由 Go 自动根据今天本群的真实数据绘制，不用你手算）。\n\n")
	instr.WriteString(brief)
	instr.WriteString("\n\n【制作流程】\n")
	if b.Config.Art.Enabled {
		instr.WriteString("1. **先画一张专属配图（推荐）**：挑今天本群日记里最有画面感的一个瞬间，调用 `art_draw(prompt=..., aspect_ratio=\"16:9\", auto_send=false, note=\"今日初雪日记海报配图\")`（可带上 `assets=[\"yuki\"]`）。提交后本轮直接输出 `[SILENT]` 安静等画完回调。\n")
		instr.WriteString("2. **收到画图完成回调后合成海报**：调用 `render_diary_poster(title=..., summary=..., mood=..., keywords=[...], illustration_path=<刚刚画出的文件路径>)`，会自动把你的插画 + Go 数据图 + 晚安总结合成一张高清海报发到本群！\n")
		instr.WriteString("3. 如果觉得今天不适合画图或只想用默认星空初雪头图，也可以直接在本轮调用 `render_diary_poster(...)` 立刻生成发送。\n")
	} else {
		instr.WriteString("1. 请结合上面今天本群的真实日记与数据，直接调用 `render_diary_poster(title=..., summary=..., mood=..., keywords=[...])` 生成并发送今晚的初雪晚安海报。\n")
	}
	if extra := strings.TrimSpace(sub.Prompt); extra != "" {
		instr.WriteString("\n附加要求：" + extra + "\n")
	}

	preload := sub.PreloadGroups
	if len(preload) == 0 {
		if b.Config.Art.Enabled {
			preload = []string{"art", "poster"}
		} else {
			preload = []string{"poster"}
		}
	}

	b.Runtime.Submit(core.Event{
		ID:              fmt.Sprintf("sub-poster-%s-%s-%d", chatID, rep.DateStr, time.Now().UnixNano()),
		Source:          "subscription",
		Channel:         channel,
		Actor:           core.Actor{ID: "system", Name: "初雪日报"},
		Kind:            "subscription",
		Content:         instr.String(),
		HistorySummary:  fmt.Sprintf("[每日初雪日记海报任务 · %s · 消息%d条 · 日记%d则]", rep.DateStr, rep.TotalMessages, len(rep.Diaries)),
		AddressedToSelf: true,
		RequireActive:   sub.RequireActive,
		PreloadGroups:   preload,
		Timestamp:       time.Now().UTC(),
	})
	return true, "", nil
}

// matchesSchedule checks whether localNow matches "HH:MM" and optional weekday filter.
func matchesSchedule(hhmm string, weekdays []string, localNow time.Time) bool {
	parts := strings.Split(strings.TrimSpace(hhmm), ":")
	if len(parts) != 2 {
		return false
	}
	h, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	m, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return false
	}
	if localNow.Hour() != h || localNow.Minute() != m {
		return false
	}
	if len(weekdays) == 0 {
		return true
	}
	cur := strings.ToLower(localNow.Weekday().String()[:3]) // sun, mon, tue, ...
	for _, w := range weekdays {
		w = strings.ToLower(strings.TrimSpace(w))
		if len(w) >= 3 && w[:3] == cur {
			return true
		}
	}
	return false
}
