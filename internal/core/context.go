package core

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"snowball/internal/llm"
	"snowball/internal/memory"
)

// BuildStaticSystemPrompt builds Layer 0: a strictly static, channel-scoped system prompt.
// Invariant: NEVER include timestamps, per-turn RAG diaries, or per-turn jargon hints here,
// so upstream Prompt/KV Cache stays warm (~99% hit rate) across turns.
func (e *Engine) BuildStaticSystemPrompt(channel string) string {
	var sections []string

	if soul := e.Seed.ReadSoul(); soul != "" {
		sections = append(sections, soul)
	} else {
		sections = append(sections, fmt.Sprintf("你是 %s，主人 %s 最亲近的电子妹妹与小管家。", e.Config.Name, e.Config.MasterName))
	}

	if nb := e.Seed.ReadNotebook(); nb != "" {
		sections = append(sections, nb)
	}

	// Channel-scoped permanent Markdown archive: group chats load only their own group file;
	// private/CLI chats load master profile instead.
	if gid, ok := extractGroupID(channel); ok {
		if gdoc := e.Seed.ReadGroupMemory(gid); gdoc != "" {
			sections = append(sections, gdoc)
		}
	} else {
		if masterDoc := e.Seed.ReadPersonMemory("master"); masterDoc != "" {
			sections = append(sections, masterDoc)
		}
	}

	if ongoing := e.Seed.ReadOngoing(); ongoing != "" {
		sections = append(sections, ongoing)
	}

	var env strings.Builder
	env.WriteString("# 运行约定\n")
	env.WriteString("- 对外说话必须调用 `send_message`（支持 `bubbles`/`text` 多气泡、`meme` 表情包、`images` 发本地图、`files` 发文件、`reply_to` 引用指定消息、`at` 艾特群友、`continue_turn` 发完继续干活）；未调用该工具时，模型的普通文本仅用于内部，不会发出；内心盘算可写在 `<thought>...</thought>` 中。\n")
	env.WriteString("- 日常闲聊保持简短自然的纯口语短气泡、不要用 Markdown；只有在写代码、做表格或长篇资料整理总结时，把完整 Markdown 放进单条气泡（系统会自动渲染成 Yuki 手账卡片图并附可复制合并转发）。注意：`send_message` 默认调用完就结束本轮，想配开场白请一起放进同一次的 `bubbles: [\"开场白\", \"完整 Markdown 正文\"]`；只有发完还需继续调工具干活时才传 `continue_turn: true`。\n")
	if emos := e.Store.StickerEmotions(); len(emos) > 0 {
		env.WriteString("- 可用表情包情绪（情绪到位时偶尔在 `send_message` 的 `meme` 参数填情绪词，或在文本里写 `[MEME:情绪]`，单次最多 1-2 个，不要每条都发）：" + strings.Join(emos, "、") + "\n")
	}
	env.WriteString("- 群里若是别人之间闲聊、不需要你插话，不要调 `send_message`，直接只输出 `[SILENT]` 静默旁听；但只要有人直接 `@` 你、叫你名字、回复你或私聊你，就请自然回应，不要误输出 `[SILENT]`。\n")
	if e.Maid != nil {
		maidName := strings.TrimSpace(e.Config.Maid.Name)
		if maidName == "" {
			maidName = "Mio"
		}
		env.WriteString(fmt.Sprintf("- 你身边有小女仆「%s」（性格安静稳重，具备宿主机持久终端、改代码/读写文件、多步调研与外设操作能力，且会自动同步当前频道近期对话与图片，不必手抄前情）。遇到耗时或需要动手操作电脑的任务，可先应一声再调 `maid_dispatch` 交给她并行处理；她暂停请求确认或你需要中途补充要求时用 `maid_reply`；查进度、看完整报告或叫停用 `maid_control`。\n", maidName))
	}
	env.WriteString("- 需要查群成员、群文件、群历史或给好友点赞可用 `qq_action`；想在群聊中悄悄汇报给哥哥大人可用 `send_master_private`。\n")
	env.WriteString("- 需要查实时资讯/资料可用 `web_search`（支持并发多关键词），读网页或 GitHub 仓库可用 `web_fetch`，阅读本地文件或下载的群文件（PDF/Word/Excel/PPT/Markdown 等）可用 `read_document`。\n")
	env.WriteString("- 如需回忆更早的往事，可调用 `search_diary`；只有真正珍贵且值得长期记住的新约定/心愿，才用 `memory_write` 更新 `NOTEBOOK.md` 或档案。\n")
	env.WriteString("- 群聊或工具消息中的图片会附带短索引 `[img:XXX]`（如 `[img:001]`），可直接传给 `art_draw(image_paths=[\"[img:001]\"])`、`art_asset(image_path=\"[img:001]\")` 或 `send_message(images=[\"[img:001]\"])` 引用。")
	if groups := e.Tools.DeferredGroups(); len(groups) > 0 {
		env.WriteString("\n- 按需扩展工具包（需要时先调 `load_tools(groups=[...])` 挂载）：")
		for _, g := range groups {
			env.WriteString(fmt.Sprintf("\n  - `%s`：%s", g.Name, g.Summary))
		}
	}
	sections = append(sections, env.String())

	return strings.Join(sections, "\n\n")
}

// BuildEpochMessages builds Layer 1 (frozen clean history since epoch_start_seq)
// plus Layer 2 (transient per-turn user message carrying timestamp, Top-K recalled diaries,
// matched group jargons, and the new incoming batch).
func (e *Engine) BuildEpochMessages(
	channel string,
	epochHistory []memory.HistoryEvent,
	batch []Event,
	recalled []memory.SearchHit,
	jargonHint string,
	now time.Time,
) []llm.Message {
	msgs := make([]llm.Message, 0, len(epochHistory)+1)
	loc := e.Config.Location()

	// Layer 1: Frozen byte-stable dialogue history within the current cache epoch.
	// Render all past lines (including Yuki's own replies) as neutral user-role transcript records
	// rather than plain-text assistant turns, preventing in-context few-shot cloning that makes
	// models stop calling send_message after 2 turns—while preserving per-turn KV-cache prefix hits.
	for _, h := range epochHistory {
		ts := h.Timestamp.In(loc).Format("01-02 15:04")
		if h.Role == "assistant" {
			msgs = append(msgs, llm.Message{
				Role:    "user",
				Content: fmt.Sprintf("[%s] %s(你): %s", ts, e.Config.Name, h.Content),
			})
			continue
		}
		who := h.ActorName
		if who == "" {
			who = h.ActorID
		}
		if e.Config.IsMasterID(h.ActorID) {
			who += "(主人)"
		}
		msgs = append(msgs, llm.Message{
			Role:    "user",
			Content: fmt.Sprintf("[%s] %s: %s", ts, who, h.Content),
		})
	}

	// Layer 2: Transient tail-only context block (NEVER persisted back into Layer 1).
	var tail strings.Builder
	tail.WriteString(fmt.Sprintf("[当前时间: %s | 通道: %s]", now.In(loc).Format("2006-01-02 15:04 Mon"), channel))

	if len(recalled) > 0 {
		tail.WriteString("\n\n【潜意识闪回（相关往事日记，自然融入记忆即可，勿生硬复述；标 [群:…] 的是别的群发生过的事，不要当成当前对话里刚发生的情节）】")
		for _, h := range recalled {
			prefix := ""
			if h.Entry.Title != "" {
				prefix = fmt.Sprintf("《%s》", h.Entry.Title)
			}
			body := strings.ReplaceAll(strings.TrimSpace(h.Entry.Content), "\n", " ")
			tail.WriteString(fmt.Sprintf("\n- %s %s%s", e.RecallOriginTag(channel, h.Entry.ChatID), prefix, body))
		}
	}

	if strings.TrimSpace(jargonHint) != "" {
		tail.WriteString("\n\n" + strings.TrimSpace(jargonHint))
	}

	if e.Maid != nil {
		if activeMaid := e.Maid.ActiveSummary(channel, now); activeMaid != "" {
			tail.WriteString("\n\n" + activeMaid)
		}
	}
	for _, fn := range e.StatusProviders {
		if fn == nil {
			continue
		}
		if s := strings.TrimSpace(fn(channel, now)); s != "" {
			tail.WriteString("\n\n" + s)
		}
	}
	if e.Focus != nil {
		if hint := e.Focus.CompactHint(channel); hint != "" {
			tail.WriteString("\n\n" + hint)
		}
	}

	tail.WriteString("\n\n【本轮新消息】")
	var imagePaths []string
	humanAddressedGroup := false
	isGroupCh := strings.Contains(channel, ":group:")
	for _, ev := range batch {
		if isGroupCh && ev.AddressedToSelf && !ev.Actor.IsBot && (ev.Kind == "message" || ev.Kind == "poke") {
			humanAddressedGroup = true
		}
		who := ev.Actor.Name
		if who == "" {
			who = ev.Actor.ID
		}
		if ev.Actor.IsMaster {
			who += "(主人)"
		}
		line := strings.TrimSpace(ev.Content)
		if ev.ReplyToSummary != "" {
			line = fmt.Sprintf("(回复:%s) %s", ev.ReplyToSummary, line)
		}
		for _, m := range ev.Media {
			switch m.Kind {
			case "image":
				tag := ""
				if m.Path != "" {
					imagePaths = append(imagePaths, m.Path)
					if e.Images != nil {
						tag = e.Images.Tag(m.Path)
					}
				}
				switch {
				case m.Caption != "" && tag != "":
					line += fmt.Sprintf(" [图片 %s:%s]", tag, m.Caption)
				case m.Caption != "":
					line += fmt.Sprintf(" [图片:%s]", m.Caption)
				case tag != "":
					line += fmt.Sprintf(" [图片 %s]", tag)
				case m.Path != "":
					line += " [图片]"
				}
			case "sticker":
				if m.Caption != "" {
					line += fmt.Sprintf(" [表情包:%s]", m.Caption)
				} else {
					line += " [表情包]"
				}
			case "file":
				meta := m.Name
				if meta == "" {
					meta = "未命名文件"
				}
				if m.Size > 0 {
					meta += fmt.Sprintf(" (%s)", formatByteSize(m.Size))
				}
				if m.FileID != "" {
					meta += " file_id=" + m.FileID
				}
				line += fmt.Sprintf(" [文件:%s]", meta)
			case "video":
				if m.Name != "" {
					line += fmt.Sprintf(" [视频:%s]", m.Name)
				} else {
					line += " [视频]"
				}
			case "record":
				line += " [语音消息]"
			}
		}
		prefix := who
		if ev.PlatformMsgID != "" {
			prefix = fmt.Sprintf("[#%s] %s", ev.PlatformMsgID, who)
		}
		tail.WriteString(fmt.Sprintf("\n%s: %s", prefix, strings.TrimSpace(line)))
	}
	if humanAddressedGroup {
		tail.WriteString("\n[提示：本轮有群友直接叫了你或艾特了你，请用 Yuki 的口吻自然回应并调用 send_message，不要输出 [SILENT]]")
	}

	if len(imagePaths) > 0 {
		parts := []llm.ContentPart{{Type: "text", Text: tail.String()}}
		for _, p := range imagePaths {
			parts = append(parts, llm.ContentPart{Type: "image_url", ImageURL: &llm.ImageURL{URL: p}})
		}
		msgs = append(msgs, llm.Message{Role: "user", Content: parts})
	} else {
		msgs = append(msgs, llm.Message{Role: "user", Content: tail.String()})
	}
	return msgs
}

// PruneOldVisionMessages folds inline image parts in earlier user messages during multi-step tool turns,
// keeping only the most recent keepLast multimodal messages intact so token bills never snowball.
func PruneOldVisionMessages(msgs []llm.Message, keepLast int) {
	if keepLast < 1 {
		keepLast = 1
	}
	var mediaIdx []int
	for i, m := range msgs {
		if m.Role != "user" {
			continue
		}
		parts, ok := m.Content.([]llm.ContentPart)
		if !ok {
			continue
		}
		for _, p := range parts {
			if p.Type == "image_url" && p.ImageURL != nil {
				mediaIdx = append(mediaIdx, i)
				break
			}
		}
	}
	if len(mediaIdx) <= keepLast {
		return
	}
	for _, idx := range mediaIdx[:len(mediaIdx)-keepLast] {
		parts := msgs[idx].Content.([]llm.ContentPart)
		var folded []string
		for _, p := range parts {
			switch p.Type {
			case "text":
				if s := strings.TrimSpace(p.Text); s != "" {
					folded = append(folded, s)
				}
			case "image_url":
				if p.ImageURL != nil && !strings.HasPrefix(p.ImageURL.URL, "data:") && p.ImageURL.URL != "" {
					folded = append(folded, fmt.Sprintf("（较早步骤已查看图片：%s）", filepath.Base(p.ImageURL.URL)))
				} else {
					folded = append(folded, "（较早步骤已查看图片）")
				}
			}
		}
		msgs[idx].Content = strings.Join(folded, "\n")
	}
}

func extractGroupID(channel string) (string, bool) {
	if strings.HasPrefix(channel, "qq:group:") {
		return strings.TrimPrefix(channel, "qq:group:"), true
	}
	return "", false
}

// ChatIDForChannel returns the diary chat_id used for a channel (group id for groups, channel otherwise).
func ChatIDForChannel(channel string) string {
	if gid, ok := extractGroupID(channel); ok {
		return gid
	}
	return channel
}

// RecallOriginTag labels where a recalled diary happened, mirroring Yuki's [本群]/[群:xxx] tags so the
// model never presents another group's memory as something that just happened in the current chat.
func (e *Engine) RecallOriginTag(channel, docChatID string) string {
	localTag := "[本对话]"
	if _, isGroup := extractGroupID(channel); isGroup {
		localTag = "[本群]"
	}
	docID := strings.TrimPrefix(strings.TrimSpace(docChatID), "qq:group:")
	if docID == "" || docID == "manual_record" {
		return "[未标注]"
	}
	if docID == ChatIDForChannel(channel) {
		return localTag
	}
	name := ""
	if e != nil && e.Seed != nil {
		name = e.Seed.GroupName(docID)
	}
	if name == "" {
		name = docID
	}
	return "[群:" + name + "]"
}

func formatByteSize(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1fMB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1fKB", float64(n)/1024)
	default:
		return fmt.Sprintf("%dB", n)
	}
}
