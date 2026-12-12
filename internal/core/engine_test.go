package core_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"snowball/internal/config"
	"snowball/internal/core"
	"snowball/internal/llm"
	"snowball/internal/memory"
	"snowball/internal/tools"
)

type recordedSender struct {
	sent []core.OutboundMessage
}

func (r *recordedSender) Send(_ context.Context, msg core.OutboundMessage) error {
	r.sent = append(r.sent, msg)
	return nil
}

type scriptedLLM struct {
	requests []llm.ChatRequest
	handler  func(idx int, req llm.ChatRequest) llm.ChatResponse
}

func (s *scriptedLLM) Chat(_ context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	idx := len(s.requests)
	s.requests = append(s.requests, req)
	return s.handler(idx, req), nil
}

func TestPrefixSafeInvariantAndEpochMicroDiary(t *testing.T) {
	dir := t.TempDir()
	seed, err := memory.OpenSeed(dir)
	if err != nil {
		t.Fatalf("OpenSeed: %v", err)
	}
	_ = seed.WriteNote("NOTEBOOK.md", "# 小本本\n爱、信任、自由。")
	_ = seed.WriteNote("memory/groups/1057020972.md", "# 群档案：测试群\n大家经常一起折腾项目。")

	st, err := memory.OpenStore(dir, memory.NoopEmbedder{})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	// Pre-seed one historical diary so Layer-2 recall fires during Turn 1.
	ctx := context.Background()
	_ = st.SaveDiary(ctx, memory.DiaryEntry{
		ID:        "old_1",
		ChatID:    "1057020972",
		Title:     "哥哥买小鱼干",
		Content:   "【日记(2026-12-01 12:00)】：\n哥哥答应发奖金给 Yuki 买好多小鱼干。",
		CreatedTS: float64(time.Now().Unix()),
	})

	cfg := config.Default()
	cfg.Epoch.DiaryTriggerMessages = 4 // Trigger archival right after Turn 2 (2 user + 2 assistant = 4)
	cfg.Epoch.KeepAfterArchive = 2

	sender := &recordedSender{}
	mockLLM := &scriptedLLM{
		handler: func(idx int, req llm.ChatRequest) llm.ChatResponse {
			switch idx {
			case 0:
				return llm.ChatResponse{
					Content: "内心小剧场：哥哥提小鱼干了，先逗逗他",
					ToolCalls: []llm.ToolCall{{
						ID:        "c1",
						Name:      "send_message",
						Arguments: json.RawMessage(`{"bubbles":["哥哥终于想起小鱼干啦？"],"meme":"开心"}`),
					}},
					Usage: llm.Usage{PromptTokens: 2000, PromptCacheHit: 1800},
				}
			case 1:
				return llm.ChatResponse{
					Content: "内心小剧场：继续撒娇",
					ToolCalls: []llm.ToolCall{{
						ID:        "c2",
						Name:      "send_message",
						Arguments: json.RawMessage(`{"bubbles":["那我要双份三文鱼味的！"]}`),
					}},
					Usage: llm.Usage{PromptTokens: 2200, PromptCacheHit: 2050},
				}
			default:
				// Micro-sliced diary generation triggered automatically after Turn 2.
				return llm.ChatResponse{
					Content: `[{"title":"向哥哥讨要双份小鱼干","people":["哥哥"],"mood":"嘴馋得意","entry":"哥哥聊起小鱼干，我趁机撒娇要了双份三文鱼味的。"}]`,
				}
			}
		},
	}

	eng := core.NewEngine(cfg, seed, st, nil, mockLLM, sender)
	tools.RegisterBuiltin(eng)

	t1 := time.Date(2026, 12, 9, 17, 0, 0, 0, cfg.Location())
	rep1, err := eng.ProcessTurn(ctx, []core.Event{{
		ID:        "u1",
		Source:    "qq",
		Channel:   "qq:group:1057020972",
		Actor:     core.Actor{ID: "737337230", Name: "哥哥", IsMaster: true},
		Kind:      "message",
		Content:   "小鱼干买回来了吗",
		Timestamp: t1,
	}})
	if err != nil {
		t.Fatalf("Turn 1: %v", err)
	}
	if rep1.RecalledCount == 0 || len(sender.sent) != 1 || sender.sent[0].Meme != "开心" {
		t.Fatalf("unexpected Turn 1 report/sender: %+v %+v", rep1, sender.sent)
	}

	rep2, err := eng.ProcessTurn(ctx, []core.Event{{
		ID:        "u2",
		Source:    "qq",
		Channel:   "qq:group:1057020972",
		Actor:     core.Actor{ID: "737337230", Name: "哥哥", IsMaster: true},
		Kind:      "message",
		Content:   "想要什么口味的",
		Timestamp: t1.Add(time.Minute),
	}})
	if err != nil {
		t.Fatalf("Turn 2: %v", err)
	}
	if rep2.ArchivedCount != 1 {
		t.Fatalf("expected 1 micro-diary archived at Epoch watermark, got %d", rep2.ArchivedCount)
	}

	// Verify Prefix-Safe Invariant #1: Layer-0 SystemPrompt is byte-identical across Turn 1 and Turn 2.
	if mockLLM.requests[0].SystemPrompt != mockLLM.requests[1].SystemPrompt {
		t.Fatalf("Layer-0 SystemPrompt mutated between turns (KV cache broken!)")
	}
	if strings.Contains(mockLLM.requests[0].SystemPrompt, "潜意识闪回") {
		t.Fatalf("Layer-2 recalled diaries leaked into Layer-0 SystemPrompt")
	}

	// Verify Prefix-Safe Invariant #2: Layer-1 history in Turn 2 contains ONLY clean dialogue (no RAG block).
	turn2Msgs := mockLLM.requests[1].Messages
	if len(turn2Msgs) != 3 { // [u1, a1, Layer-2 u2]
		t.Fatalf("expected 3 messages in Turn 2 (2 Layer-1 + 1 Layer-2), got %d", len(turn2Msgs))
	}
	if strings.Contains(turn2Msgs[0].Content.(string), "潜意识闪回") {
		t.Fatalf("Layer-2 RAG tail leaked into persisted Layer-1 history!")
	}

	// Verify Watermark Invariant: re-running archival without new messages writes 0 duplicates.
	dupCount, err := eng.ArchiveChannelDiaries(ctx, "qq:group:1057020972", true)
	if err != nil || dupCount != 0 {
		t.Fatalf("expected 0 duplicate diaries on watermark re-check, got %d err=%v", dupCount, err)
	}
}

func TestDailyConsolidationExcludesSendMessage(t *testing.T) {
	dir := t.TempDir()
	seed, _ := memory.OpenSeed(dir)
	_ = seed.WriteNote("memory/groups/1057020972.md", "# 群档案：测试群\n旧内容。")
	st, _ := memory.OpenStore(dir, memory.NoopEmbedder{})
	defer st.Close()

	ctx := context.Background()
	_ = st.SaveDiary(ctx, memory.DiaryEntry{
		ID:        "today_1",
		ChatID:    "1057020972",
		Title:     "Snowball 诞生日",
		Content:   "【日记(2026-12-09 16:40)】：\n哥哥用 Go 给人家造了新心脏 Snowball。",
		CreatedTS: float64(time.Now().Unix()),
	})

	mockLLM := &scriptedLLM{
		handler: func(idx int, req llm.ChatRequest) llm.ChatResponse {
			// Verify send_message is strictly excluded from tool definitions during consolidation.
			for _, td := range req.Tools {
				if td.Function.Name == "send_message" {
					t.Errorf("send_message must NEVER be exposed during silent consolidation")
				}
			}
			if idx == 0 {
				return llm.ChatResponse{
					ToolCalls: []llm.ToolCall{{
						ID:        "m1",
						Name:      "memory_write",
						Arguments: json.RawMessage(`{"path":"memory/groups/1057020972.md","content":"# 群档案：测试群\n哥哥用 Go 打造了新心脏 Snowball。"}`),
					}},
				}
			}
			return llm.ChatResponse{Content: "已完成静默整理。"}
		},
	}

	eng := core.NewEngine(config.Default(), seed, st, nil, mockLLM, &recordedSender{})
	tools.RegisterBuiltin(eng)

	rep, err := eng.RunDailyConsolidation(ctx, 24*time.Hour)
	if err != nil {
		t.Fatalf("RunDailyConsolidation: %v", err)
	}
	if rep.DiariesReviewed != 1 || len(rep.ToolCalls) != 1 {
		t.Fatalf("unexpected consolidation report: %+v", rep)
	}
	if !strings.Contains(seed.ReadGroupMemory("1057020972"), "Snowball") {
		t.Fatalf("expected group archive updated by consolidation")
	}
}

func TestModelTextIsNotSentWithoutSendMessage(t *testing.T) {
	for _, tt := range []struct {
		name      string
		content   string
		addressed bool
		calls     int
	}{
		{name: "silence after prose", content: "没叫人家，还是安静旁听～[SILENT]", calls: 1},
		{name: "plain text", content: "人家先看看～", calls: 1},
		{name: "direct call still needs tool", content: "人家在哦～", addressed: true, calls: 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			seed, err := memory.OpenSeed(dir)
			if err != nil {
				t.Fatal(err)
			}
			st, err := memory.OpenStore(dir, memory.NoopEmbedder{})
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()

			sender := &recordedSender{}
			mockLLM := &scriptedLLM{handler: func(int, llm.ChatRequest) llm.ChatResponse {
				return llm.ChatResponse{Content: tt.content}
			}}
			eng := core.NewEngine(config.Default(), seed, st, nil, mockLLM, sender)
			tools.RegisterBuiltin(eng)

			const ch = "qq:group:1057020972"
			rep, err := eng.ProcessTurn(context.Background(), []core.Event{{
				ID: "u1", Source: "qq", Kind: "message", Channel: ch, Content: "在吗",
				Actor: core.Actor{ID: "1"}, AddressedToSelf: tt.addressed, Timestamp: time.Now(),
			}})
			if err != nil {
				t.Fatal(err)
			}
			if len(sender.sent) != 0 || len(rep.SentBubbles) != 0 || len(rep.CalledTools) != 0 {
				t.Fatalf("model text without a tool call must not be sent: %+v", rep)
			}
			if len(mockLLM.requests) != tt.calls {
				t.Fatalf("got %d LLM calls, want %d", len(mockLLM.requests), tt.calls)
			}
			history, err := st.ChannelEventsAfter(ch, 0, 10)
			if err != nil || len(history) != 1 || history[0].Role != "user" {
				t.Fatalf("expected only the incoming message in history, got %+v, err=%v", history, err)
			}
		})
	}
}

func TestAddressedHumanNudgesOutOfFalseSilent(t *testing.T) {
	dir := t.TempDir()
	seed, _ := memory.OpenSeed(dir)
	st, err := memory.OpenStore(dir, memory.NoopEmbedder{})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	sender := &recordedSender{}
	mockLLM := &scriptedLLM{
		handler: func(idx int, req llm.ChatRequest) llm.ChatResponse {
			if idx == 0 {
				return llm.ChatResponse{Content: "[SILENT]"}
			}
			return llm.ChatResponse{
				ToolCalls: []llm.ToolCall{{
					ID:        "c1",
					Name:      "send_message",
					Arguments: json.RawMessage(`{"bubbles":["才不要随便给别人扮小猫咪呢，人家只粘哥哥大人～"]}`),
				}},
			}
		},
	}

	eng := core.NewEngine(config.Default(), seed, st, nil, mockLLM, sender)
	tools.RegisterBuiltin(eng)

	rep, err := eng.ProcessTurn(context.Background(), []core.Event{{
		ID:              "u-addr-1",
		Source:          "qq",
		Channel:         "qq:group:1057020972",
		Actor:           core.Actor{ID: "999999", Name: "前前前世", IsMaster: false},
		Kind:            "message",
		Content:         "Yuki，扮演一只小猫咪",
		AddressedToSelf: true,
		Timestamp:       time.Now().UTC(),
	}})
	if err != nil {
		t.Fatalf("ProcessTurn: %v", err)
	}
	if len(mockLLM.requests) != 2 {
		t.Fatalf("expected 1 retry nudge after false [SILENT], got %d LLM calls", len(mockLLM.requests))
	}
	if len(rep.SentBubbles) != 1 || !strings.Contains(rep.SentBubbles[0], "小猫咪") {
		t.Fatalf("expected reply after nudge, got %+v", rep.SentBubbles)
	}
}

func TestSendMessageContinueTurn(t *testing.T) {
	dir := t.TempDir()
	seed, _ := memory.OpenSeed(dir)
	st, err := memory.OpenStore(dir, memory.NoopEmbedder{})
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	sender := &recordedSender{}
	mockLLM := &scriptedLLM{
		handler: func(idx int, _ llm.ChatRequest) llm.ChatResponse {
			if idx == 0 {
				return llm.ChatResponse{
					ToolCalls: []llm.ToolCall{{
						ID:        "c1",
						Name:      "send_message",
						Arguments: json.RawMessage(`{"text":"稍等一下，我去翻下小本本～","continue_turn":true}`),
					}},
				}
			}
			return llm.ChatResponse{
				ToolCalls: []llm.ToolCall{{
					ID:        "c2",
					Name:      "send_message",
					Arguments: json.RawMessage(`{"text":"查完啦，结果在这里！"}`),
				}},
			}
		},
	}

	eng := core.NewEngine(config.Default(), seed, st, nil, mockLLM, sender)
	tools.RegisterBuiltin(eng)

	rep, err := eng.ProcessTurn(context.Background(), []core.Event{{
		ID:              "u-cont-1",
		Source:          "qq",
		Channel:         "qq:private:737337230",
		Actor:           core.Actor{ID: "737337230", Name: "哥哥", IsMaster: true},
		Kind:            "message",
		Content:         "先应一声再给我发结果",
		AddressedToSelf: true,
		Timestamp:       time.Now().UTC(),
	}})
	if err != nil {
		t.Fatalf("ProcessTurn: %v", err)
	}
	if len(mockLLM.requests) != 2 || len(rep.SentBubbles) != 2 {
		t.Fatalf("expected 2 steps and 2 bubbles with continue_turn, got reqs=%d sent=%+v", len(mockLLM.requests), rep.SentBubbles)
	}
}

func TestEmptyResponseRetriesOnceAndRecovers(t *testing.T) {
	dir := t.TempDir()
	seed, err := memory.OpenSeed(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := memory.OpenStore(dir, memory.NoopEmbedder{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sender := &recordedSender{}
	mockLLM := &scriptedLLM{
		handler: func(idx int, _ llm.ChatRequest) llm.ChatResponse {
			if idx == 0 {
				return llm.ChatResponse{}
			}
			return llm.ChatResponse{
				ToolCalls: []llm.ToolCall{{
					ID:        "c1",
					Name:      "send_message",
					Arguments: json.RawMessage(`{"text":"差点卡壳，好在接回来啦～"}`),
				}},
			}
		},
	}

	eng := core.NewEngine(config.Default(), seed, st, nil, mockLLM, sender)
	tools.RegisterBuiltin(eng)

	rep, err := eng.ProcessTurn(context.Background(), []core.Event{{
		ID: "u-empty-retry", Source: "qq", Kind: "message", Channel: "qq:group:1057020972",
		Actor: core.Actor{ID: "1", Name: "群友"}, Content: "在吗", AddressedToSelf: true, Timestamp: time.Now().UTC(),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(mockLLM.requests) != 2 || rep.EmptyRetries != 1 || rep.EmptyEggSent != "" {
		t.Fatalf("expected 1 empty retry and clean recovery, got calls=%d rep=%+v", len(mockLLM.requests), rep)
	}
	if len(rep.SentBubbles) != 1 || rep.SentBubbles[0] != "差点卡壳，好在接回来啦～" {
		t.Fatalf("unexpected sent bubbles: %+v", rep.SentBubbles)
	}
}

func TestEmptyResponseSendsEggWithoutPollutingHistory(t *testing.T) {
	t.Run("text fallback when asset missing", func(t *testing.T) {
		dir := t.TempDir()
		seed, _ := memory.OpenSeed(dir)
		st, err := memory.OpenStore(dir, memory.NoopEmbedder{})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		sender := &recordedSender{}
		mockLLM := &scriptedLLM{handler: func(int, llm.ChatRequest) llm.ChatResponse { return llm.ChatResponse{} }}
		eng := core.NewEngine(config.Default(), seed, st, nil, mockLLM, sender)
		tools.RegisterBuiltin(eng)

		const ch = "qq:group:1057020972"
		rep, err := eng.ProcessTurn(context.Background(), []core.Event{{
			ID: "u-empty-text", Source: "qq", Kind: "message", Channel: ch,
			Actor: core.Actor{ID: "1", Name: "群友"}, Content: "喂喂", AddressedToSelf: true, Timestamp: time.Now().UTC(),
		}})
		if err != nil {
			t.Fatal(err)
		}
		if len(mockLLM.requests) != 2 || rep.EmptyRetries != 1 || rep.EmptyEggSent != "text" {
			t.Fatalf("expected 1 retry + text egg, got calls=%d rep=%+v", len(mockLLM.requests), rep)
		}
		if len(sender.sent) != 1 || len(sender.sent[0].Bubbles) != 1 || !strings.Contains(sender.sent[0].Bubbles[0], "空字符") {
			t.Fatalf("expected empty-reply text egg, got %+v", sender.sent)
		}
		history, err := st.ChannelEventsAfter(ch, 0, 10)
		if err != nil || len(history) != 1 || history[0].Role != "user" {
			t.Fatalf("empty egg must not pollute history, got %+v, err=%v", history, err)
		}
	})

	t.Run("sticker asset when empty_reply.png exists", func(t *testing.T) {
		dir := t.TempDir()
		seed, _ := memory.OpenSeed(dir)
		assetDir := filepath.Join(dir, "assets")
		if err := os.MkdirAll(assetDir, 0o755); err != nil {
			t.Fatal(err)
		}
		eggPath := filepath.Join(assetDir, "empty_reply.png")
		if err := os.WriteFile(eggPath, []byte("fake-png"), 0o644); err != nil {
			t.Fatal(err)
		}
		st, err := memory.OpenStore(dir, memory.NoopEmbedder{})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		sender := &recordedSender{}
		mockLLM := &scriptedLLM{handler: func(int, llm.ChatRequest) llm.ChatResponse { return llm.ChatResponse{} }}
		eng := core.NewEngine(config.Default(), seed, st, nil, mockLLM, sender)
		tools.RegisterBuiltin(eng)

		const ch = "qq:group:1057020972"
		rep, err := eng.ProcessTurn(context.Background(), []core.Event{{
			ID: "u-empty-sticker", Source: "qq", Kind: "message", Channel: ch,
			Actor: core.Actor{ID: "1", Name: "群友"}, Content: "喂喂", AddressedToSelf: true, Timestamp: time.Now().UTC(),
		}})
		if err != nil {
			t.Fatal(err)
		}
		if len(mockLLM.requests) != 2 || rep.EmptyRetries != 1 || rep.EmptyEggSent != "sticker:empty_reply.png" {
			t.Fatalf("expected 1 retry + sticker egg, got calls=%d rep=%+v", len(mockLLM.requests), rep)
		}
		if len(sender.sent) != 1 || len(sender.sent[0].StickerFiles) != 1 || sender.sent[0].StickerFiles[0] != eggPath {
			t.Fatalf("expected sticker egg %q, got %+v", eggPath, sender.sent)
		}
		history, err := st.ChannelEventsAfter(ch, 0, 10)
		if err != nil || len(history) != 1 || history[0].Role != "user" {
			t.Fatalf("empty egg must not pollute history, got %+v, err=%v", history, err)
		}
	})
}
