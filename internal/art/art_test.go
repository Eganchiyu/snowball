package art

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"snowball/internal/config"
	"snowball/internal/core"
)

func TestAssetStoreResolveAndSave(t *testing.T) {
	dir := t.TempDir()
	refSrc := filepath.Join(dir, "sample.png")
	pngBytes := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0}
	if err := os.WriteFile(refSrc, pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	store := NewAssetStore(dir)
	saved, err := store.Save("yuki", "Yuki", "白长发蓝瞳", refSrc, []string{"立绘"}, []string{"自己", "我"})
	if err != nil {
		t.Fatalf("save failed: %v", err)
	}
	if saved.Reference != "assets/character/yuki_reference.png" {
		t.Fatalf("unexpected ref path: %q", saved.Reference)
	}

	absPath, asset, err := store.ResolveReference("自己")
	if err != nil || asset == nil || asset.Key != "yuki" {
		t.Fatalf("expected alias resolve to yuki, got path=%q asset=%#v err=%v", absPath, asset, err)
	}
	if _, err := os.Stat(absPath); err != nil {
		t.Fatalf("resolved reference missing on disk: %v", err)
	}
	if _, err := store.Delete("yuki"); err == nil {
		t.Fatalf("core asset yuki should not be deletable")
	}
}

func TestGeneratorGenerationsAndEditsWith400Downgrade(t *testing.T) {
	dir := t.TempDir()
	refPath := filepath.Join(dir, "ref.png")
	pngBytes := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3, 4}
	_ = os.WriteFile(refPath, pngBytes, 0o644)

	calls := 0
	var lastEndpoint string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		lastEndpoint = r.URL.Path
		if calls == 1 {
			// Force 400 on first attempt to verify automatic downgrade chain.
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"unsupported parameter response_format"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{"b64_json": base64.StdEncoding.EncodeToString(pngBytes)},
			},
		})
	}))
	defer srv.Close()

	gen := NewGenerator(config.ArtConfig{
		Enabled:        true,
		BaseURL:        srv.URL,
		APIKey:         "test-key",
		Model:          "gpt-image-2.6",
		TimeoutSeconds: 10,
		OutputDir:      filepath.Join(dir, "out"),
	})

	// 1. Text-to-image with 400 downgrade
	res, err := gen.Generate(context.Background(), GenerateRequest{Prompt: "cute anime girl", AspectRatio: "3:4"})
	if err != nil {
		t.Fatalf("text-to-image failed: %v", err)
	}
	if calls < 2 || lastEndpoint != "/images/generations" {
		t.Fatalf("expected downgrade retry on /images/generations, calls=%d endpoint=%s", calls, lastEndpoint)
	}
	if _, err := os.Stat(res.FilePath); err != nil {
		t.Fatalf("generated file missing: %v", err)
	}

	// 2. Reference-guided edit
	res2, err := gen.Generate(context.Background(), GenerateRequest{
		Prompt:         "yuki drinking cocoa",
		ReferencePaths: []string{refPath},
	})
	if err != nil {
		t.Fatalf("edit failed: %v", err)
	}
	if lastEndpoint != "/images/edits" {
		t.Fatalf("expected /images/edits, got %s", lastEndpoint)
	}
	if _, err := os.Stat(res2.FilePath); err != nil {
		t.Fatalf("edited file missing: %v", err)
	}
}

func TestGachaDrawFromPoolJSON(t *testing.T) {
	dir := t.TempDir()
	pool := `{"slots":{"style":["anime cel shading"],"setting":["starry rooftop"]},"blueprints":[]}`
	_ = os.WriteFile(filepath.Join(dir, "art_gacha_pools.json"), []byte(pool), 0o644)

	g := NewGacha(dir, config.ArtConfig{GachaRatings: []string{"G", "S", "Q"}})
	res := g.Draw()
	if !strings.Contains(res.Prompt, "anime cel shading") || !strings.Contains(res.Prompt, "starry rooftop") {
		t.Fatalf("unexpected pool gacha result: %#v", res)
	}
}

func TestBuildReferenceLegend(t *testing.T) {
	if s := BuildReferenceLegend([]string{"a.png"}, map[string]string{"a.png": "yuki"}); s != "" {
		t.Fatalf("single ref should return empty legend, got %q", s)
	}
	leg := BuildReferenceLegend(
		[]string{"a.png", "b.png"},
		map[string]string{"a.png": "yuki（Yuki）：白长发蓝瞳", "b.png": "master（主人）：黑长发绿瞳"},
	)
	if !strings.Contains(leg, "image 1 = yuki") || !strings.Contains(leg, "image 2 = master") {
		t.Fatalf("unexpected multi-ref legend: %q", leg)
	}
}

type mockSender struct {
	mu     sync.Mutex
	images []string
}

func (m *mockSender) Send(_ context.Context, msg core.OutboundMessage) error {
	m.mu.Lock()
	m.images = append(m.images, msg.Images...)
	m.mu.Unlock()
	return nil
}

func TestAsyncJobPoolAutoSendAndCallback(t *testing.T) {
	dir := t.TempDir()
	pngBytes := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 9, 8, 7, 6}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"b64_json": base64.StdEncoding.EncodeToString(pngBytes)}},
		})
	}))
	defer srv.Close()

	gen := NewGenerator(config.ArtConfig{
		Enabled:        true,
		BaseURL:        srv.URL,
		APIKey:         "k",
		Model:          "gpt-image-2.6",
		TimeoutSeconds: 10,
		OutputDir:      filepath.Join(dir, "out"),
	})
	sender := &mockSender{}
	gotEv := make(chan core.Event, 1)
	pool := NewJobPool(gen, sender, func(ev core.Event) { gotEv <- ev }, nil)

	job := pool.Submit(GenerateRequest{Prompt: "snowy evening"}, JobMeta{
		Channel:    "qq:group:1057020972",
		UsedAssets: []string{"yuki"},
		Background: "opaque",
		Prompt:     "snowy evening",
	})
	if job.ID == "" {
		t.Fatalf("expected non-empty job id")
	}

	select {
	case ev := <-gotEv:
		if ev.Kind != "art_done" || len(ev.Media) != 1 || ev.Media[0].Kind != "image" {
			t.Fatalf("unexpected callback event: %#v", ev)
		}
		if ev.HistorySummary == "" || strings.Contains(ev.HistorySummary, "艺术总监") {
			t.Fatalf("expected compact HistorySummary, got %q", ev.HistorySummary)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for async art callback")
	}

	sender.mu.Lock()
	defer sender.mu.Unlock()
	if len(sender.images) != 1 {
		t.Fatalf("expected auto-sent 1 image, got %d", len(sender.images))
	}
}
