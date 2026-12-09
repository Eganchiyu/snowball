package napcat

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"snowball/internal/config"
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
