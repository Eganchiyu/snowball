package napcat

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"snowball/internal/config"
	"snowball/internal/core"
	"snowball/internal/llm"
	"snowball/internal/memory"
)

func TestCardAndFaceParsing(t *testing.T) {
	biliJSON := `{"prompt":"[QQ小程序]哔哩哔哩","meta":{"detail_1":{"title":"哔哩哔哩","desc":"如何用 Go 写一个超轻量的 AI 伙伴","qqdocurl":"https://b23.tv/abc123"}}}`
	got := ParseJSONCard(biliJSON)
	if !strings.Contains(got, "如何用 Go 写一个超轻量的 AI 伙伴") || !strings.Contains(got, "https://b23.tv/abc123") {
		t.Fatalf("unexpected json card parse: %q", got)
	}

	xmlCard := `<?xml version='1.0' encoding='UTF-8'?><msg brief="[分享] Snowball" url="https://example.com"><item><title>Snowball 文档</title><summary>极简架构</summary></item></msg>`
	xgot := ParseXMLCard(xmlCard)
	if !strings.Contains(xgot, "Snowball 文档") || !strings.Contains(xgot, "https://example.com") {
		t.Fatalf("unexpected xml card parse: %q", xgot)
	}

	if lbl := QQFaceLabel("179"); lbl != "[doge]" {
		t.Fatalf("expected [doge], got %q", lbl)
	}
	if lbl := QQFaceLabel("99999"); lbl != "[QQ表情#99999]" {
		t.Fatalf("expected fallback label, got %q", lbl)
	}
}

func TestParseSegmentsRichTypes(t *testing.T) {
	a := NewAdapter(config.Default(), nil, nil, nil)
	segs := []oneBotSeg{
		{Type: "text", Data: map[string]any{"text": "看看这个"}},
		{Type: "face", Data: map[string]any{"id": "179"}},
		{Type: "file", Data: map[string]any{"file": "report.pdf", "file_id": "/abc123", "file_size": "2048"}},
		{Type: "video", Data: map[string]any{"file": "clip.mp4"}},
		{Type: "record", Data: map[string]any{"file": "voice.amr"}},
		{Type: "json", Data: map[string]any{"data": `{"meta":{"news":{"title":"新闻标题","jumpUrl":"https://news.example"}}}`}},
	}
	raw, _ := json.Marshal(segs)
	text, media, _, _, _ := a.parseSegments(context.Background(), raw, "3580583831", "1057020972", 0)
	if !strings.Contains(text, "[doge]") || !strings.Contains(text, "新闻标题") {
		t.Fatalf("expected face and json card in text, got %q", text)
	}
	if len(media) != 3 {
		t.Fatalf("expected 3 media attachments (file/video/record), got %d: %#v", len(media), media)
	}
	if media[0].Kind != "file" || media[0].Name != "report.pdf" || media[0].FileID != "/abc123" || media[0].Size != 2048 {
		t.Fatalf("unexpected file attachment: %#v", media[0])
	}
	if media[1].Kind != "video" || media[2].Kind != "record" {
		t.Fatalf("unexpected video/record attachments: %#v", media[1:])
	}
}

func TestPruneMediaCache(t *testing.T) {
	dir := t.TempDir()
	oldFile := filepath.Join(dir, "old.jpg")
	newFile := filepath.Join(dir, "new.jpg")
	_ = os.WriteFile(oldFile, []byte("1234567890"), 0o644)
	_ = os.WriteFile(newFile, []byte("1234567890"), 0o644)
	past := time.Now().Add(-10 * 24 * time.Hour)
	_ = os.Chtimes(oldFile, past, past)

	removed, _ := PruneMediaCache(dir, 7*24*time.Hour, 1024, time.Now())
	if removed != 1 {
		t.Fatalf("expected 1 expired file removed, got %d", removed)
	}
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("old.jpg should have been removed")
	}
	if _, err := os.Stat(newFile); err != nil {
		t.Fatalf("new.jpg should have been kept")
	}
}

type inboundTestLLM struct{ requests chan llm.ChatRequest }

func (l inboundTestLLM) Chat(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	select {
	case l.requests <- req:
	case <-ctx.Done():
	}
	return llm.ChatResponse{}, context.Canceled
}

func TestQQPokeFollowsPendingMessages(t *testing.T) {
	dir := t.TempDir()
	seed, err := memory.OpenSeed(dir)
	if err != nil {
		t.Fatal(err)
	}
	store, err := memory.OpenStore(dir, memory.NoopEmbedder{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := config.Default()
	cfg.MasterName = "主人名"
	cfg.NapCat.TargetGroups = []string{"42"}
	cfg.Rhythm.GroupDebounceMs = 20
	cfg.Rhythm.GroupAddressedDebounceMs = 0
	provider := inboundTestLLM{requests: make(chan llm.ChatRequest, 2)}
	engine := core.NewEngine(cfg, seed, store, nil, provider, nil)
	guard := core.NewRhythmGuard(cfg, map[string]bool{"42": true})
	runtime := core.NewRuntime(engine, guard, nil)
	a := NewAdapter(cfg, runtime, nil, nil)
	a.memberCache["42"] = groupMembersSnapshot{fetchedAt: time.Now(), members: []memberEntry{{UserID: "7", Card: "戳人者"}}}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	stopped := make(chan struct{})
	go func() { defer close(stopped); _ = runtime.Run(ctx) }()
	defer func() { cancel(); <-stopped }()

	const channel = "qq:group:42"
	message := func(id int, text string) {
		a.dispatchFrame(ctx, []byte(fmt.Sprintf(`{"post_type":"message","message_type":"group","self_id":99,"user_id":7,"group_id":42,"message_id":%d,"sender":{"card":"主人名"},"message":[{"type":"text","data":{"text":%q}}]}`, id, text)))
	}
	// Use the same pre-commit barrier as a slow get_msg. A ready poke must wait
	// for it, and the ordinary debounce must not flush the first text meanwhile.
	slow := make(chan struct{}, 1)
	message(1, "第一条")
	a.orderedInbound(channel, func() func() {
		select {
		case <-slow:
		case <-ctx.Done():
		}
		return func() {
			runtime.Submit(core.Event{ID: "qq-2", Channel: channel, Source: "qq", Kind: "message", Content: "第二条"})
		}
	})
	a.dispatchFrame(ctx, []byte(`{"post_type":"notice","notice_type":"notify","sub_type":"poke","self_id":99,"user_id":7,"group_id":42,"target_id":99}`))
	a.inboundMu.Lock()
	done := a.inboundTail[channel]
	a.inboundMu.Unlock()
	select {
	case req := <-provider.requests:
		t.Fatalf("turn started before the earlier frame finished: %+v", req.Messages)
	case <-time.After(50 * time.Millisecond):
	}
	slow <- struct{}{}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("inbound commits did not finish")
	}
	select {
	case req := <-provider.requests:
		if len(req.Messages) != 1 {
			t.Fatalf("expected all three events in a single new-message block, got %+v", req.Messages)
		}
		tail := req.Messages[0].Content.(string)
		first, second, poke := strings.Index(tail, "第一条"), strings.Index(tail, "第二条"), strings.Index(tail, "戳了戳你")
		if first < 0 || second <= first || poke <= second || !strings.Contains(tail, "主人名(冒充)") {
			t.Fatalf("incorrect QQ event order or actor: %s", tail)
		}
	case <-ctx.Done():
		t.Fatal("poke never woke the turn")
	}
	rows, err := store.ChannelEventsAfter(channel, 0, 10)
	if err != nil || len(rows) != 3 || rows[2].Kind != "poke" {
		t.Fatalf("unexpected history: %+v, %v", rows, err)
	}
	// Fast-path commands should be written too, even when the action cannot send.
	commandDone := make(chan struct{})
	a.dispatchFrame(ctx, []byte(fmt.Sprintf(`{"post_type":"message","message_type":"group","self_id":99,"user_id":%s,"group_id":42,"message_id":3,"message":[{"type":"text","data":{"text":"/关闭"}}]}`, cfg.MasterID)))
	a.orderedInbound(channel, func() func() { return func() { close(commandDone) } })
	select {
	case <-commandDone:
	case <-ctx.Done():
		t.Fatal("command did not finish")
	}
	rows, err = store.ChannelEventsAfter(channel, 0, 10)
	if err != nil || len(rows) != 4 || rows[3].Content != "/关闭" || guard.IsGroupActive("42") {
		t.Fatalf("control command not dispatched or recorded: %+v, %v", rows, err)
	}
}
