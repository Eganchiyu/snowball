package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"snowball/internal/art"
	"snowball/internal/config"
	"snowball/internal/core"
)

func TestArtToolRejectsDuplicateAliasesWithoutChangingOrder(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(500) }))
	defer srv.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.png")
	if err := os.WriteFile(path, []byte("unused"), 0o600); err != nil {
		t.Fatal(err)
	}
	assets := art.NewAssetStore(dir)
	if _, err := assets.Save("yuki", "Yuki", "", path, nil, []string{"雪"}); err != nil {
		t.Fatal(err)
	}
	_, assetPath, ok := assets.Find("yuki")
	if !ok {
		t.Fatal("missing asset")
	}
	engine := &core.Engine{Images: core.NewImageIndex()}
	tag := engine.Images.Tag(assetPath)
	tc := &core.TurnContext{Engine: engine}
	draw := &artDrawTool{assets: assets, gen: art.NewGenerator(config.ArtConfig{Enabled: true, BaseURL: srv.URL, APIKey: "test", Model: "gpt-image-2"})}
	raw, err := json.Marshal(map[string]any{"prompt": "test", "references": []any{map[string]string{"ref": tag, "role": "底图"}, "雪"}})
	if err != nil {
		t.Fatal(err)
	}
	res := draw.Execute(context.Background(), tc, raw)
	if !res.IsError || !strings.Contains(res.Output, "第 2 条参考图与第 1 条") || calls.Load() != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
}
