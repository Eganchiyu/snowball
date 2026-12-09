package memory

import (
	"context"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Sticker represents one sendable sticker image with emotion tag and optional 768d semantic vector.
type Sticker struct {
	ID          string
	Filename    string
	Emotion     string
	Description string
	Vector      []float32
}

func (s *Store) loadStickers() error {
	rows, err := s.db.Query(`SELECT id, filename, emotion, description, vec_dim, vec_blob FROM stickers`)
	if err != nil {
		return nil // table may not exist on legacy test dbs
	}
	defer rows.Close()

	s.stickerMu.Lock()
	defer s.stickerMu.Unlock()
	s.stickers = s.stickers[:0]
	for rows.Next() {
		var st Sticker
		var dim int
		var blob []byte
		if err := rows.Scan(&st.ID, &st.Filename, &st.Emotion, &st.Description, &dim, &blob); err != nil {
			return err
		}
		st.Vector = decodeFloat32Blob(blob, dim)
		s.stickers = append(s.stickers, st)
	}
	return rows.Err()
}

// StickerEmotions returns sorted distinct emotion categories available in the sticker library.
func (s *Store) StickerEmotions() []string {
	s.stickerMu.RLock()
	defer s.stickerMu.RUnlock()
	seen := make(map[string]bool)
	var out []string
	for _, st := range s.stickers {
		if e := strings.TrimSpace(st.Emotion); e != "" && !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	sort.Strings(out)
	return out
}

// StickerCount returns the number of loaded sendable stickers.
func (s *Store) StickerCount() int {
	s.stickerMu.RLock()
	defer s.stickerMu.RUnlock()
	return len(s.stickers)
}

// PickSticker chooses the best matching sticker file path under seedDir/assets/stickers
// combining emotion match, dense semantic similarity (via local ONNX when available),
// and recent-use deduplication so Yuki doesn't spam the exact same image twice in a row.
func (s *Store) PickSticker(ctx context.Context, seedDir, memeQuery, replyContext string) (absPath string, chosen Sticker, ok bool) {
	query := strings.TrimSpace(memeQuery)
	if query == "" {
		return "", Sticker{}, false
	}

	s.stickerMu.RLock()
	list := append([]Sticker(nil), s.stickers...)
	recent := append([]string(nil), s.recentStickers...)
	s.stickerMu.RUnlock()

	if len(list) == 0 {
		return "", Sticker{}, false
	}

	var qvec []float32
	if s.embedder != nil {
		combined := query
		if strings.TrimSpace(replyContext) != "" {
			combined = query + " " + strings.TrimSpace(replyContext)
		}
		if v, err := s.embedder.Embed(ctx, combined); err == nil && len(v) > 0 {
			qvec = v
		}
	}

	recentSet := make(map[string]bool, len(recent))
	for _, id := range recent {
		recentSet[id] = true
	}

	lowerQ := strings.ToLower(query)
	type scoredSticker struct {
		st    Sticker
		path  string
		score float64
	}
	var cands []scoredSticker
	stickerRoot := filepath.Join(seedDir, "assets", "stickers")

	for _, st := range list {
		full := filepath.Join(stickerRoot, st.Filename)
		if _, err := os.Stat(full); err != nil {
			continue
		}
		sc := 0.0
		if len(qvec) > 0 && len(st.Vector) == len(qvec) {
			sc += Dot(qvec, st.Vector)
		}
		lowerEmo := strings.ToLower(strings.TrimSpace(st.Emotion))
		if lowerEmo != "" && (lowerEmo == lowerQ || strings.Contains(lowerQ, lowerEmo) || strings.Contains(lowerEmo, lowerQ)) {
			sc += 0.40
		}
		if strings.Contains(strings.ToLower(st.Description), lowerQ) {
			sc += 0.20
		}
		if recentSet[st.ID] {
			sc -= 0.25 // gentle penalty to rotate stickers naturally
		}
		cands = append(cands, scoredSticker{st: st, path: full, score: sc})
	}
	if len(cands) == 0 {
		return "", Sticker{}, false
	}

	sort.Slice(cands, func(i, j int) bool {
		return cands[i].score > cands[j].score
	})

	// Pick randomly among top-3 close candidates for natural variety.
	topN := 1
	bestScore := cands[0].score
	for i := 1; i < len(cands) && i < 3; i++ {
		if cands[i].score >= bestScore-0.08 {
			topN = i + 1
		}
	}
	pick := cands[rand.Intn(topN)]

	s.stickerMu.Lock()
	s.recentStickers = append(s.recentStickers, pick.st.ID)
	if len(s.recentStickers) > 4 {
		s.recentStickers = s.recentStickers[len(s.recentStickers)-4:]
	}
	s.stickerMu.Unlock()

	return pick.path, pick.st, true
}
