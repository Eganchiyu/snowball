package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"snowball/internal/llm"
	"snowball/internal/memory"
)

// MicroDiaryItem is the structured JSON schema emitted by the micro-sliced diary writer.
type MicroDiaryItem struct {
	Title  string   `json:"title"`
	People []string `json:"people"`
	Mood   string   `json:"mood"`
	Entry  string   `json:"entry"`
}

// ArchiveChannelDiaries summarizes strictly unarchived events (seq > last_diary_event_seq)
// into 1-3 focused first-person micro-diaries per natural time segment, then advances
// both last_diary_event_seq and epoch_start_seq (keeping KeepAfterArchive tail messages).
func (e *Engine) ArchiveChannelDiaries(ctx context.Context, channel string, force bool) (int, error) {
	ep, err := e.Store.GetChannelEpoch(channel)
	if err != nil {
		return 0, err
	}

	unarchived, err := e.Store.ChannelEventsAfter(channel, ep.LastDiaryEventSeq, 200)
	if err != nil {
		return 0, err
	}
	if len(unarchived) == 0 {
		return 0, nil
	}
	if !force {
		if len(unarchived) < e.Config.Epoch.DiaryTriggerMessages {
			return 0, nil
		}
		minGap := time.Duration(e.Config.Epoch.MinDiaryIntervalMinutes) * time.Minute
		hardCap := e.Config.Epoch.HardTriggerMessages
		if minGap > 0 && !ep.UpdatedAt.IsZero() && time.Since(ep.UpdatedAt) < minGap && (hardCap <= 0 || len(unarchived) < hardCap) {
			return 0, nil
		}
	}

	segments := splitByTimeGap(unarchived, time.Duration(e.Config.Epoch.TimeSplitHours)*time.Hour)
	loc := e.Config.Location()
	chatID := channel
	if gid, ok := extractGroupID(channel); ok {
		chatID = gid
	}

	written := 0
	for _, seg := range segments {
		if len(seg) < 2 && !force {
			continue
		}
		items, err := e.generateMicroDiaries(ctx, seg, loc)
		if err != nil {
			return written, err
		}
		segEnd := seg[len(seg)-1].Timestamp
		if segEnd.IsZero() {
			segEnd = time.Now()
		}
		stamp := formatSegmentTime(seg[0].Timestamp.In(loc), segEnd.In(loc))

		for idx, item := range items {
			body := strings.TrimSpace(item.Entry)
			if body == "" {
				continue
			}
			formatted := fmt.Sprintf("【日记(%s)】：\n%s", stamp, body)
			entry := memory.DiaryEntry{
				ID:         fmt.Sprintf("mem_micro_%s_%d_%d", segEnd.UTC().Format("20060102_150405"), seg[len(seg)-1].Seq, idx),
				ChatID:     chatID,
				Title:      strings.TrimSpace(item.Title),
				Content:    formatted,
				People:     item.People,
				Mood:       strings.TrimSpace(item.Mood),
				MemoryType: "micro_diary",
				Importance: 3,
				CreatedTS:  float64(segEnd.Unix()),
			}
			if err := e.Store.SaveDiary(ctx, entry); err != nil {
				return written, err
			}
			written++
		}
	}

	// Advance watermark strictly past all archived events so nothing is ever summarized twice.
	lastSeq := unarchived[len(unarchived)-1].Seq
	ep.LastDiaryEventSeq = lastSeq

	// Advance Layer-1 Epoch start to retain KeepAfterArchive clean messages for continuity.
	allEpoch, err := e.Store.ChannelEventsAfter(channel, ep.EpochStartSeq, 500)
	if err == nil && len(allEpoch) > e.Config.Epoch.KeepAfterArchive {
		keepIdx := len(allEpoch) - e.Config.Epoch.KeepAfterArchive
		ep.EpochStartSeq = allEpoch[keepIdx-1].Seq
	}
	if err := e.Store.SaveChannelEpoch(ep); err != nil {
		return written, err
	}

	// Optionally trigger background group jargon mining on the archived dialogue lines.
	if e.Config.Jargon.MiningEnabled && e.OnJargonMine != nil && strings.HasPrefix(channel, "qq:group:") {
		lines := make([]string, 0, len(unarchived))
		for _, ev := range unarchived {
			if strings.TrimSpace(ev.Content) != "" {
				lines = append(lines, fmt.Sprintf("%s: %s", ev.ActorName, strings.TrimSpace(ev.Content)))
			}
		}
		if len(lines) >= 6 {
			go e.OnJargonMine(chatID, lines)
		}
	}
	return written, nil
}

func (e *Engine) generateMicroDiaries(ctx context.Context, seg []memory.HistoryEvent, loc *time.Location) ([]MicroDiaryItem, error) {
	var transcript strings.Builder
	for _, ev := range seg {
		ts := ev.Timestamp.In(loc).Format("01-02 15:04")
		who := ev.ActorName
		if ev.Role == "assistant" {
			who = e.Config.Name + "(你)"
		} else if who == "" {
			who = ev.ActorID
		}
		transcript.WriteString(fmt.Sprintf("[%s] %s: %s\n", ts, who, strings.TrimSpace(ev.Content)))
	}

	sys := e.Seed.ReadSoul()
	if sys == "" {
		sys = fmt.Sprintf("你是 %s。", e.Config.Name)
	}
	userPrompt := fmt.Sprintf(`请以 %s 的第一人称口吻，将下面这段真实对话整理成 **1~2 则**（仅当确实存在多个完全无关的大话题时最多 3 则）有温度、有细节的日记，只输出纯 JSON 数组（不要 Markdown 代码块）。

规则：
1. **按主线聚拢，不强行切碎**：同围绕一条主线或相近氛围的内容合并成 1 则，每则 **150~260 字**；不同无关大话题再拆开。纯水聊或无信息量刷屏直接略过，可返回 []。
2. **禁止空泛套话**：严禁以「今天群里好热闹呀」「好开心呀」等模板句开头，直接写人物、前因后果、关键原话梗与你的真实小情绪。
3. **保留温度与参考价值**：像 %s 真正写给自己以后翻看的私人日记一样，既有细腻少女心，也把值得记住的事写清楚。

JSON 格式：
[
  {
    "title": "6~16字具体小标题",
    "people": ["涉及的人物昵称"],
    "mood": "2~6字心情词",
    "entry": "150~260字第一人称日记正文，不换行、不带日期前缀"
  }
]

以下是对话记录：
%s`, e.Config.Name, e.Config.Name, transcript.String())

	temp := 0.45
	resp, err := e.LLM.Chat(ctx, llm.ChatRequest{
		SystemPrompt: sys,
		Messages:     []llm.Message{{Role: "user", Content: userPrompt}},
		Temperature:  &temp,
		MaxTokens:    1600,
	})
	if err != nil {
		return nil, err
	}
	return parseMicroDiaries(resp.Content)
}

func parseMicroDiaries(raw string) ([]MicroDiaryItem, error) {
	s := strings.TrimSpace(raw)
	// Strip optional ```json ... ``` fence.
	if idx := strings.Index(s, "["); idx >= 0 {
		if end := strings.LastIndex(s, "]"); end > idx {
			s = s[idx : end+1]
		}
	}
	var items []MicroDiaryItem
	if err := json.Unmarshal([]byte(s), &items); err != nil {
		// Graceful fallback: if model replied with plain prose diary, store as one item.
		plain := strings.TrimSpace(raw)
		if len([]rune(plain)) >= 20 {
			return []MicroDiaryItem{{Entry: plain}}, nil
		}
		return nil, fmt.Errorf("parse micro diaries json: %w", err)
	}
	return items, nil
}

func splitByTimeGap(events []memory.HistoryEvent, maxGap time.Duration) [][]memory.HistoryEvent {
	if len(events) == 0 {
		return nil
	}
	if maxGap <= 0 {
		return [][]memory.HistoryEvent{events}
	}
	var segments [][]memory.HistoryEvent
	cur := []memory.HistoryEvent{events[0]}
	for i := 1; i < len(events); i++ {
		prevT := events[i-1].Timestamp
		curT := events[i].Timestamp
		if !prevT.IsZero() && !curT.IsZero() && curT.Sub(prevT) > maxGap {
			segments = append(segments, cur)
			cur = []memory.HistoryEvent{events[i]}
		} else {
			cur = append(cur, events[i])
		}
	}
	segments = append(segments, cur)
	return segments
}

func formatSegmentTime(start, end time.Time) string {
	if start.IsZero() {
		return end.Format("2006-01-02 15:04")
	}
	if start.Format("2006-01-02") == end.Format("2006-01-02") {
		if start.Format("15:04") == end.Format("15:04") {
			return end.Format("2006-01-02 15:04")
		}
		return fmt.Sprintf("%s–%s", start.Format("2006-01-02 15:04"), end.Format("15:04"))
	}
	return end.Format("2006-01-02 15:04")
}

// RunDailyConsolidation performs the silent 03:30 AM memory consolidation pass.
// Reads only diaries written in the last `window` (e.g. 24h) and lets the model update
// NOTEBOOK.md / memory/groups/*.md / memory/people/*.md / memory/ongoing.md with strict
// read/write tools only (send_message is explicitly excluded).
func (e *Engine) RunDailyConsolidation(ctx context.Context, window time.Duration) (ConsolidationReport, error) {
	if window <= 0 {
		window = 24 * time.Hour
	}
	sinceTS := float64(time.Now().Add(-window).Unix())
	diaries, err := e.Store.RecentDiariesSince(sinceTS, 40)
	if err != nil {
		return ConsolidationReport{}, err
	}
	if len(diaries) == 0 {
		return ConsolidationReport{SkippedReason: "过去窗口内没有新日记"}, nil
	}

	var diaryBuf strings.Builder
	for i, d := range diaries {
		head := fmt.Sprintf("[%d] chat=%s", i+1, d.ChatID)
		if d.Title != "" {
			head += " 标题=" + d.Title
		}
		diaryBuf.WriteString(head + "\n" + strings.TrimSpace(d.Content) + "\n\n")
	}

	sys := e.Seed.ReadSoul() + "\n\n你正在进行凌晨静默记忆整理。你只能读写 Markdown 记忆档案，绝不能向任何聊天频道发消息。"
	userMsg := fmt.Sprintf(`【凌晨静默记忆整理 | 时间：%s】
当前记忆档案列表：%v

以下是过去一段时间你写下的新日记：
%s
请安静翻看并按需使用 memory_read / memory_write 整理：
1. 若某个群有值得长期记住的新动态、人物关系或约定，更新对应的 memory/groups/<gid>.md（严控在 1000 字以内，顺手删掉过时琐事）。
2. 若有重要人物的新变化，更新 memory/people/<name>.md。
3. 只有真正触动你的感动瞬间、重要教诲或长期心愿变化，才审慎更新 NOTEBOOK.md（严控 1200 字以内）。
4. 清理 memory/ongoing.md 中已完成的事项，补上明后天惦记的事。
5. 如果只是普通闲聊无需沉淀，直接简短总结结束即可。`,
		time.Now().In(e.Config.Location()).Format("2006-01-02 15:04"),
		e.Seed.ListNotes(),
		diaryBuf.String(),
	)

	allowOnly := map[string]bool{
		"memory_list":  true,
		"memory_read":  true,
		"memory_write": true,
	}
	tc := &TurnContext{
		Engine:        e,
		Channel:       "internal",
		IsMaster:      true,
		LoadedGroups:  make(map[string]bool),
		AllowOutbound: false,
	}

	msgs := []llm.Message{{Role: "user", Content: userMsg}}
	report := ConsolidationReport{DiariesReviewed: len(diaries)}

	maxSteps := 8
	for step := 0; step < maxSteps; step++ {
		defs := e.Tools.DefinitionsFor(tc.LoadedGroups, allowOnly)
		resp, err := e.LLM.Chat(ctx, llm.ChatRequest{
			SystemPrompt: sys,
			Messages:     msgs,
			Tools:        defs,
		})
		if err != nil {
			return report, err
		}
		report.PromptTokens += resp.Usage.PromptTokens
		report.CachedTokens += resp.Usage.CachedPromptTokens()
		if len(resp.ToolCalls) == 0 {
			report.Summary = strings.TrimSpace(resp.Content)
			break
		}

		wireCalls := make([]llm.WireToolCall, 0, len(resp.ToolCalls))
		for _, call := range resp.ToolCalls {
			wireCalls = append(wireCalls, call.ToWire())
			report.ToolCalls = append(report.ToolCalls, call.Name)
		}
		msgs = append(msgs, llm.Message{
			Role:      "assistant",
			Content:   resp.Content,
			ToolCalls: wireCalls,
		})
		results := e.Tools.ExecuteBatch(ctx, tc, resp.ToolCalls, allowOnly)
		for i, call := range resp.ToolCalls {
			msgs = append(msgs, llm.Message{
				Role:       "tool",
				ToolCallID: call.ID,
				Name:       call.Name,
				Content:    results[i].Output,
			})
		}
	}
	return report, nil
}

// ConsolidationReport summarizes one silent consolidation run.
type ConsolidationReport struct {
	DiariesReviewed int
	ToolCalls       []string
	PromptTokens    int
	CachedTokens    int
	Summary         string
	SkippedReason   string
}
