package core

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"snowball/internal/config"
	"snowball/internal/jargon"
	"snowball/internal/llm"
	"snowball/internal/memory"
)

var thoughtTagRe = regexp.MustCompile(`(?is)<(?:thought|layout)>.*?</(?:thought|layout)>`)

// TurnReport exposes observability metrics (KV cache hit rate, latency, recalls) for CLI & logs.
type TurnReport struct {
	Channel        string
	ProviderName   string
	Model          string
	Thought        string
	SentBubbles    []string
	SentMemes      []string
	SentImages     []string
	SentFiles      []string
	CalledTools    []string
	RecalledCount  int
	TopRecallScore float64
	PromptTokens   int
	CachedTokens   int
	TotalTokens    int
	Elapsed        time.Duration
	ArchivedCount  int
}

// Engine coordinates Seed, Store, Jargon, LLM, Tools, and Prefix-Safe multi-step turns.
type Engine struct {
	Config *config.Config
	Seed   *memory.Seed
	Store  *memory.Store
	Jargon *jargon.Matcher
	LLM    llm.Provider
	Tools  *ToolRegistry
	Sender Sender
	Maid   *MaidPool
	Focus  *SoftFocusManager
	Images *ImageIndex

	// Optional Layer-2 status providers (e.g. background art job progress).
	StatusProviders []func(channel string, now time.Time) string

	// Optional async callback invoked with clean dialogue text when Epoch archives diaries.
	OnJargonMine func(chatID string, dialogueLines []string)

	turnMu      sync.Mutex // single-writer serialization across turns
	activeMu    sync.Mutex
	activeTurn  *activeTurnInbox
	onUnflushed func([]Event)
}

// NewEngine wires core dependencies without global singletons.
func NewEngine(
	cfg *config.Config,
	seed *memory.Seed,
	store *memory.Store,
	jm *jargon.Matcher,
	provider llm.Provider,
	sender Sender,
) *Engine {
	return &Engine{
		Config: cfg,
		Seed:   seed,
		Store:  store,
		Jargon: jm,
		LLM:    provider,
		Tools:  NewToolRegistry(),
		Sender: sender,
		Focus:  NewSoftFocusManager(),
		Images: NewImageIndex(),
	}
}

// ProcessTurn executes one complete Prefix-Safe multi-step ReAct turn:
// 1. Load Layer 1 frozen Epoch history BEFORE persisting the new batch;
// 2. Run dual-pool diary recall + zero-LLM jargon matching for Layer 2 tail injection;
// 3. Execute multi-step LLM + tool loop (only explicit send_message goes outward);
// 4. Commit ONLY clean incoming user messages + actual sent replies (and 1-line tool folds) to state.db;
// 5. Trigger micro-sliced diary archival when the Epoch hits its watermark.
func (e *Engine) ProcessTurn(ctx context.Context, batch []Event) (TurnReport, error) {
	if len(batch) == 0 {
		return TurnReport{}, nil
	}
	e.turnMu.Lock()
	defer e.turnMu.Unlock()

	started := time.Now()
	primary := batch[len(batch)-1]
	channel := primary.Channel
	if channel == "" {
		channel = "cli:master"
	}

	ep, err := e.Store.GetChannelEpoch(channel)
	if err != nil {
		return TurnReport{}, err
	}
	epochHistory, err := e.Store.ChannelEventsAfter(channel, ep.EpochStartSeq, 200)
	if err != nil {
		return TurnReport{}, err
	}

	// Build search query from incoming batch texts.
	var queryParts []string
	var speakers []string
	seenSpeaker := make(map[string]bool)
	allMaster := true
	for _, ev := range batch {
		if !ev.Actor.IsMaster {
			allMaster = false
		}
		qPart := strings.TrimSpace(ev.Content)
		if strings.TrimSpace(ev.HistorySummary) != "" {
			qPart = strings.TrimSpace(ev.HistorySummary)
		}
		if qPart != "" {
			queryParts = append(queryParts, qPart)
		}
		if ev.Actor.Name != "" && !seenSpeaker[ev.Actor.Name] {
			seenSpeaker[ev.Actor.Name] = true
			speakers = append(speakers, ev.Actor.Name)
		}
	}
	queryText := strings.Join(queryParts, " ")

	chatID := channel
	if gid, ok := extractGroupID(channel); ok {
		chatID = gid
	}

	// Dual-pool diary recall (vector + FTS5) for Layer 2 transient tail.
	var recalled []memory.SearchHit
	if queryText != "" {
		recalled, _ = e.Store.SearchDiaries(ctx, queryText, memory.SearchOptions{
			ChatID:       chatID,
			SpeakerNames: speakers,
			Limit:        e.Config.Memory.RecallTopK,
			Now:          started,
		})
	}
	topScore := 0.0
	if len(recalled) > 0 {
		topScore = recalled[0].Relevance
	}

	// Zero-LLM group jargon match for Layer 2 transient tail.
	jargonHint := ""
	if e.Config.Jargon.Enabled && e.Jargon != nil && queryText != "" {
		jargonHint = e.Jargon.MatchHint(chatID, queryText, e.Config.Jargon.MaxInject, e.Config.Jargon.MaxInjectChars)
	}

	// Persist clean incoming user events immediately so history is lossless even if LLM fails.
	// Use compact HistorySummary when provided so verbose one-shot guides (e.g. /抽图 director prompt)
	// or system completion notes NEVER pollute Layer-1 history or bloat future turns.
	for _, ev := range batch {
		persistContent := ev.Content
		if strings.TrimSpace(ev.HistorySummary) != "" {
			persistContent = strings.TrimSpace(ev.HistorySummary)
		}
		mediaJSON := "[]"
		if len(ev.Media) > 0 {
			for _, m := range ev.Media {
				if m.Kind == "image" && m.Path != "" && e.Images != nil {
					if tag := e.Images.Tag(m.Path); tag != "" && !strings.Contains(persistContent, tag) {
						if persistContent == "" {
							persistContent = "[图片 " + tag + "]"
						} else {
							persistContent += " [图片 " + tag + "]"
						}
					}
				}
			}
			if raw, merr := json.Marshal(ev.Media); merr == nil {
				mediaJSON = string(raw)
			}
		}
		_, _ = e.Store.AppendEvent(memory.HistoryEvent{
			ID:        ev.ID,
			Source:    ev.Source,
			Channel:   channel,
			Role:      "user",
			ActorID:   ev.Actor.ID,
			ActorName: ev.Actor.Name,
			Kind:      ev.Kind,
			Content:   persistContent,
			MediaJSON: mediaJSON,
			Timestamp: ev.Timestamp,
		})
	}

	systemPrompt := e.BuildStaticSystemPrompt(channel)
	messages := e.BuildEpochMessages(channel, epochHistory, batch, recalled, jargonHint, started)

	tc := &TurnContext{
		Engine:        e,
		Channel:       channel,
		ActorName:     primary.Actor.Name,
		ActorID:       primary.Actor.ID,
		IsMaster:      allMaster,
		LoadedGroups:  make(map[string]bool),
		AllowOutbound: true,
	}
	// Restore active channel soft-focus group (appended after static eager tools to protect KV prefix).
	if e.Focus != nil {
		if activeGroup := e.Focus.ActiveGroup(channel); activeGroup != "" {
			tc.LoadedGroups[activeGroup] = true
		}
	}
	for _, ev := range batch {
		if len(ev.PreloadGroups) > 0 {
			matched, _ := e.Tools.ResolveGroups(ev.PreloadGroups)
			for _, g := range matched {
				tc.LoadedGroups[g] = true
			}
		}
	}

	report := TurnReport{
		Channel:        channel,
		RecalledCount:  len(recalled),
		TopRecallScore: topScore,
	}

	maxSteps := e.Config.LLM.MaxToolSteps
	if maxSteps <= 0 {
		maxSteps = 12
	}

	var actorIDs []string
	humanAddressed := false
	for _, ev := range batch {
		if ev.Actor.ID != "" && !ev.Actor.IsBot {
			actorIDs = append(actorIDs, ev.Actor.ID)
		}
		if ev.AddressedToSelf && !ev.Actor.IsBot && (ev.Kind == "message" || ev.Kind == "poke") {
			humanAddressed = true
		}
	}
	inbox := e.attachActiveTurn(channel, strings.Contains(channel, ":group:"), actorIDs, allMaster)
	defer func() {
		if unflushed := e.detachActiveTurn(inbox); len(unflushed) > 0 && e.onUnflushed != nil {
			e.onUnflushed(unflushed)
		}
	}()

	nudgedAddressed := false
	for step := 0; step < maxSteps; step++ {
		if step > 0 {
			PruneOldVisionMessages(messages, 2)
		}
		defs := e.Tools.DefinitionsFor(tc.LoadedGroups, nil)
		resp, err := e.LLM.Chat(ctx, llm.ChatRequest{
			SystemPrompt: systemPrompt,
			Messages:     messages,
			Tools:        defs,
		})
		if err != nil {
			report.Elapsed = time.Since(started)
			return report, err
		}
		report.ProviderName = resp.ProviderName
		report.Model = resp.Model
		report.PromptTokens += resp.Usage.PromptTokens
		report.CachedTokens += resp.Usage.CachedPromptTokens()
		report.TotalTokens += resp.Usage.TotalTokens
		if strings.TrimSpace(resp.Content) != "" {
			report.Thought = strings.TrimSpace(resp.Content)
		}

		if len(resp.ToolCalls) == 0 {
			if step < maxSteps-1 && e.injectMidTurnMessages(inbox, &messages, resp.Content) {
				continue
			}
			// Guard against LLM false [SILENT] when a real user directly addressed Yuki.
			if humanAddressed && tc.AllowOutbound && tc.SentCount == 0 && !nudgedAddressed &&
				step < maxSteps-1 && extractFallbackSpoken(resp.Content) == "" {
				nudgedAddressed = true
				if strings.TrimSpace(resp.Content) != "" {
					messages = append(messages, llm.Message{Role: "assistant", Content: resp.Content})
				}
				messages = append(messages, llm.Message{
					Role:    "user",
					Content: "刚刚有人直接叫了你的名字或艾特了你，不要保持沉默哦～不管对方是不是哥哥大人，都可以用 Yuki 机灵可爱的口吻自然回一句（想调皮拒绝或吐槽也完全可以），请调用 send_message 发出去。",
				})
				continue
			}
			break
		}

		wireCalls := make([]llm.WireToolCall, 0, len(resp.ToolCalls))
		for _, call := range resp.ToolCalls {
			wireCalls = append(wireCalls, call.ToWire())
			report.CalledTools = append(report.CalledTools, call.Name)
		}
		messages = append(messages, llm.Message{
			Role:      "assistant",
			Content:   resp.Content,
			ToolCalls: wireCalls,
		})

		results := e.Tools.ExecuteBatch(ctx, tc, resp.ToolCalls, nil)
		endTurn := true
		var toolImages []string
		for i, call := range resp.ToolCalls {
			if !results[i].EndTurn {
				endTurn = false
			}
			messages = append(messages, llm.Message{
				Role:       "tool",
				ToolCallID: call.ID,
				Name:       call.Name,
				Content:    results[i].Output,
			})
			toolImages = append(toolImages, results[i].ImagePaths...)
		}
		if len(toolImages) > 0 {
			var tags []string
			for _, img := range toolImages {
				if e.Images != nil {
					if tag := e.Images.Tag(img); tag != "" {
						tags = append(tags, tag)
					}
				}
			}
			header := "（工具返回的图片如下，请结合画面继续判断）"
			if len(tags) > 0 {
				header = fmt.Sprintf("（工具返回的图片如下，可用 %s 引用，请结合画面继续判断）", strings.Join(tags, "、"))
			}
			parts := []llm.ContentPart{{Type: "text", Text: header}}
			for _, img := range toolImages {
				parts = append(parts, llm.ContentPart{Type: "image_url", ImageURL: &llm.ImageURL{URL: img}})
			}
			messages = append(messages, llm.Message{Role: "user", Content: parts})
			endTurn = false
		}
		if endTurn {
			if step < maxSteps-1 && e.injectMidTurnMessages(inbox, &messages, "") {
				continue
			}
			break
		}
	}

	// Safety fallback: if the model forgot to invoke send_message and emitted spoken prose
	// (neither empty nor [SILENT] nor purely <thought>/<layout>), deliver it cleanly so chat never stalls.
	if tc.SentCount == 0 && tc.AllowOutbound && len(report.CalledTools) == 0 && report.Thought != "" {
		if spoken := extractFallbackSpoken(report.Thought); spoken != "" {
			bubbles := splitFallbackBubbles(spoken)
			if e.Sender == nil || e.Sender.Send(ctx, OutboundMessage{Channel: channel, Bubbles: bubbles}) == nil {
				tc.SentBubbles = append(tc.SentBubbles, bubbles...)
				tc.SentCount++
				report.CalledTools = append(report.CalledTools, "fallback_text")
			}
		}
	}

	// Commit ONLY clean assistant replies (and compact 1-line tool folds if any) to Layer-1 history.
	// Layer-2 recalled diaries, jargons, and verbose tool outputs are NEVER written into events.
	var persistParts []string
	if len(tc.ToolFoldNotes) > 0 {
		persistParts = append(persistParts, strings.Join(tc.ToolFoldNotes, "；"))
	}
	if len(tc.SentBubbles) > 0 {
		persistParts = append(persistParts, strings.Join(tc.SentBubbles, " "))
	}
	if len(tc.SentImages) > 0 {
		persistParts = append(persistParts, fmt.Sprintf("[发送了 %d 张图片]", len(tc.SentImages)))
	}
	if len(tc.SentFiles) > 0 {
		persistParts = append(persistParts, fmt.Sprintf("[发送了 %d 个文件]", len(tc.SentFiles)))
	}
	if len(persistParts) > 0 {
		_, _ = e.Store.AppendEvent(memory.HistoryEvent{
			ID:        fmt.Sprintf("asst-%d", time.Now().UnixNano()),
			Source:    primary.Source,
			Channel:   channel,
			Role:      "assistant",
			ActorName: e.Config.Name,
			Kind:      "message",
			Content:   strings.Join(persistParts, "\n"),
			Timestamp: time.Now().UTC(),
		})
	}

	report.SentBubbles = tc.SentBubbles
	report.SentMemes = tc.SentMemes
	report.SentImages = tc.SentImages
	report.SentFiles = tc.SentFiles

	// Advance soft-focus idle counter (keeps sticky art/browser focus across consecutive turns
	// and auto-releases after MaxIdle turns without domain tool usage).
	if e.Focus != nil {
		if activeGroup := e.Focus.ActiveGroup(channel); activeGroup != "" {
			usedFocused := false
			for _, tn := range report.CalledTools {
				if e.Tools.GroupOfTool(tn) == activeGroup || tn == "load_tools" {
					usedFocused = true
					break
				}
			}
			// Do not penalize idle count on art completion callback turns.
			if primary.Kind == "art_done" {
				usedFocused = true
			}
			e.Focus.AfterTurn(channel, usedFocused)
		}
	}

	// Check Epoch diary archival watermark.
	if archived, aerr := e.ArchiveChannelDiaries(ctx, channel, false); aerr == nil && archived > 0 {
		report.ArchivedCount = archived
	}
	report.Elapsed = time.Since(started)
	return report, nil
}

func extractFallbackSpoken(raw string) string {
	cleaned := strings.TrimSpace(thoughtTagRe.ReplaceAllString(raw, ""))
	if cleaned == "" {
		return ""
	}
	upper := strings.ToUpper(cleaned)
	if upper == "[SILENT]" || upper == "SILENT" || upper == "[SKIP]" || upper == "SKIP" {
		return ""
	}
	return cleaned
}

func splitFallbackBubbles(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return []string{strings.TrimSpace(text)}
	}
	if len(out) > 3 {
		out = []string{strings.Join(out, " ")}
	}
	return out
}
