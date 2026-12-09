package memory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeEmbedder struct {
	vecs map[string][]float32
}

func (f fakeEmbedder) Embed(_ context.Context, text string) ([]float32, error) {
	for k, v := range f.vecs {
		if strings.Contains(text, k) {
			cp := append([]float32(nil), v...)
			NormalizeL2(cp)
			return cp, nil
		}
	}
	return []float32{0.1, 0.1, 0.9}, nil
}

func TestSeedReadOnlySoulAndBudget(t *testing.T) {
	dir := t.TempDir()
	seed, err := OpenSeed(dir)
	if err != nil {
		t.Fatalf("OpenSeed: %v", err)
	}
	if err := seed.WriteNote("SOUL.md", "hacked"); err == nil {
		t.Fatalf("expected SOUL.md write to be rejected")
	}
	if err := seed.WriteNote("NOTEBOOK.md", strings.Repeat("雪", MaxNotebookRunes+5)); err == nil {
		t.Fatalf("expected oversized NOTEBOOK.md write to be rejected")
	}
	if err := seed.WriteNote("NOTEBOOK.md", "# 小本本\n第一版"); err != nil {
		t.Fatalf("WriteNote v1: %v", err)
	}
	if err := seed.WriteNote("NOTEBOOK.md", "# 小本本\n第二版"); err != nil {
		t.Fatalf("WriteNote v2: %v", err)
	}
	snaps, err := os.ReadDir(filepath.Join(dir, ".snapshots"))
	if err != nil || len(snaps) == 0 {
		t.Fatalf("expected pre-write snapshot backup in .snapshots, got err=%v count=%d", err, len(snaps))
	}
}

func TestDualPoolSearchAndGracefulFallback(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 9, 16, 0, 0, 0, time.UTC)

	emb := fakeEmbedder{vecs: map[string][]float32{
		"熬夜":       {1, 0, 0},
		"通宵":       {0.98, 0.1, 0},
		"DeepSeek": {0, 1, 0},
	}}

	st, err := OpenStore(dir, emb)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	entries := []DiaryEntry{
		{
			ID:        "d1",
			ChatID:    "group_a",
			Title:     "通宵写论文头疼",
			Content:   "昨晚陪哥哥通宵写论文到凌晨四点，眼睛都酸了。",
			People:    []string{"哥哥"},
			CreatedTS: float64(now.Add(-2 * 24 * time.Hour).Unix()),
		},
		{
			ID:        "d2",
			ChatID:    "group_b",
			Title:     "换DeepSeek高血压",
			Content:   "主人吐槽一换 DeepSeek 就高血压，秒回全失忆，前前哥哥也在旁边笑。",
			People:    []string{"前前"},
			CreatedTS: float64(now.Add(-360 * 24 * time.Hour).Unix()),
		},
	}
	for _, e := range entries {
		if err := st.SaveDiary(ctx, e); err != nil {
			t.Fatalf("SaveDiary %s: %v", e.ID, err)
		}
	}

	// 1. Semantic fuzzy match ("熬夜好累" has no lexical overlap with "通宵写论文头疼").
	hits, err := st.SearchDiaries(ctx, "熬夜好累", SearchOptions{ChatID: "group_a", Limit: 3, Now: now})
	if err != nil {
		t.Fatalf("SearchDiaries semantic: %v", err)
	}
	if len(hits) == 0 || hits[0].Entry.ID != "d1" {
		t.Fatalf("expected d1 top semantic hit, got %+v", hits)
	}

	// 2. Pure FTS5 graceful fallback when embedder is NoopEmbedder.
	st.embedder = NoopEmbedder{}
	ftsHits, err := st.SearchDiaries(ctx, "DeepSeek 失忆", SearchOptions{
		ChatID:       "group_b",
		SpeakerNames: []string{"前前"},
		Limit:        3,
		Now:          now,
	})
	if err != nil {
		t.Fatalf("SearchDiaries FTS5: %v", err)
	}
	if len(ftsHits) == 0 || ftsHits[0].Entry.ID != "d2" {
		t.Fatalf("expected d2 top FTS5 hit, got %+v", ftsHits)
	}
	// Verify recency decay applied to 360-day-old diary (~0.55 + 0.45*0.25 = 0.6625).
	if ftsHits[0].Decay < 0.60 || ftsHits[0].Decay > 0.72 {
		t.Fatalf("unexpected 360d decay: %.4f", ftsHits[0].Decay)
	}
}
