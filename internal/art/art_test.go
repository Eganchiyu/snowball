package art

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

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
	if s := referenceLegend([]Reference{{Path: "a.png", Label: "yuki"}}); !strings.Contains(s, "image 1 = yuki") {
		t.Fatalf("single ref label missing, got %q", s)
	}
	leg := referenceLegend([]Reference{{Path: "a.png", Label: "yuki（Yuki）：白长发蓝瞳"}, {Path: "b.png", Label: "master（主人）：黑长发绿瞳"}})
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
