package art

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	_ "modernc.org/sqlite"

	"snowball/internal/config"
)

var disambigTagRe = regexp.MustCompile(`(?i)[a-z0-9_.\-']+ \([a-z0-9_.\- :&'!]+\)`)

// GachaResult holds one parameterless prompt draw.
type GachaResult struct {
	Prompt string
	Source string // "zako" | "pool" | "builtin"
	Rating string
	Topic  string
}

// Gacha draws random anime inspiration prompts from Zako-Prompt-Tools (90%) + builtin/JSON pools (10%).
type Gacha struct {
	seedDir   string
	zakoDir   string
	ratings   []string
	zakoShare float64

	mu        sync.Mutex
	zakoCount int
	zakoReady bool
	zakoInit  bool
}

// NewGacha creates a parameterless prompt drawer.
func NewGacha(seedDir string, cfg config.ArtConfig) *Gacha {
	var safeRatings []string
	for _, r := range cfg.GachaRatings {
		u := strings.ToUpper(strings.TrimSpace(r))
		if u == "G" || u == "S" || u == "Q" {
			safeRatings = append(safeRatings, u)
		}
	}
	if len(safeRatings) == 0 {
		safeRatings = []string{"G", "S", "Q"}
	}
	share := cfg.ZakoShare
	if share <= 0 || share > 1 {
		share = 0.90
	}
	return &Gacha{
		seedDir:   seedDir,
		zakoDir:   strings.TrimSpace(cfg.ZakoDir),
		ratings:   safeRatings,
		zakoShare: share,
	}
}

// Draw picks one random anime prompt seed without requiring any user parameters.
func (g *Gacha) Draw() GachaResult {
	if g.zakoDir != "" && rand.Float64() < g.zakoShare {
		if res, ok := g.drawFromZako(); ok {
			return res
		}
	}
	if res, ok := g.drawFromPoolJSON(); ok {
		return res
	}
	return GachaResult{
		Prompt: "1girl, upper body, sunlit rooftop at golden hour, wind blowing hair, gentle smile, sparkling bokeh, anime illustration, crisp cel shading",
		Source: "builtin",
		Rating: "G",
	}
}

func (g *Gacha) drawFromZako() (GachaResult, bool) {
	promptsDB := filepath.Join(g.zakoDir, "prompts.db")
	if _, err := os.Stat(promptsDB); err != nil {
		return GachaResult{}, false
	}

	db, err := sql.Open("sqlite", "file:"+promptsDB+"?mode=ro&_busy_timeout=2000")
	if err != nil {
		return GachaResult{}, false
	}
	defer db.Close()

	placeholders := make([]string, len(g.ratings))
	args := make([]any, len(g.ratings))
	for i, r := range g.ratings {
		placeholders[i] = "?"
		args[i] = r
	}
	inClause := strings.Join(placeholders, ",")

	g.mu.Lock()
	if !g.zakoInit {
		g.zakoInit = true
		var cnt int
		q := fmt.Sprintf("SELECT COUNT(*) FROM prompts WHERE rating IN (%s)", inClause)
		if err := db.QueryRow(q, args...).Scan(&cnt); err == nil && cnt > 0 {
			g.zakoCount = cnt
			g.zakoReady = true
		}
	}
	ready, count := g.zakoReady, g.zakoCount
	g.mu.Unlock()
	if !ready || count <= 0 {
		return GachaResult{}, false
	}

	offset := rand.Intn(count)
	qArgs := append(append([]any(nil), args...), offset)
	q := fmt.Sprintf("SELECT tag_text, rating, topic FROM prompts WHERE rating IN (%s) LIMIT 1 OFFSET ?", inClause)
	var tagText, rating, topic string
	if err := db.QueryRow(q, qArgs...).Scan(&tagText, &rating, &topic); err != nil {
		return GachaResult{}, false
	}

	cleaned := g.cleanZakoTags(tagText)
	if cleaned == "" {
		return GachaResult{}, false
	}
	return GachaResult{
		Prompt: cleaned,
		Source: "zako",
		Rating: rating,
		Topic:  topic,
	}, true
}

func (g *Gacha) cleanZakoTags(tagText string) string {
	var rawTags []string
	seen := make(map[string]bool)
	for _, part := range strings.Split(tagText, ",") {
		tok := strings.TrimSpace(part)
		if tok == "" || disambigTagRe.MatchString(tok) {
			continue
		}
		key := strings.ToLower(tok)
		if seen[key] {
			continue
		}
		seen[key] = true
		rawTags = append(rawTags, tok)
	}
	if len(rawTags) == 0 {
		return ""
	}

	// Filter out character/artist/copyright tags via tag_map.sqlite if available (keep category 0=general, 5=meta).
	tagMapPath := filepath.Join(g.zakoDir, "tag_map.sqlite")
	if _, err := os.Stat(tagMapPath); err == nil {
		if tdb, err := sql.Open("sqlite", "file:"+tagMapPath+"?mode=ro&_busy_timeout=1500"); err == nil {
			defer tdb.Close()
			kept := make([]string, 0, len(rawTags))
			for _, tok := range rawTags {
				norm := strings.ReplaceAll(strings.ToLower(tok), " ", "_")
				var cat int
				err := tdb.QueryRow("SELECT category FROM tags WHERE name = ?", norm).Scan(&cat)
				if err == sql.ErrNoRows || (err == nil && (cat == 0 || cat == 5)) {
					kept = append(kept, tok)
				}
			}
			if len(kept) >= 4 {
				rawTags = kept
			}
		}
	}

	if len(rawTags) > 28 {
		rawTags = rawTags[:28]
	}
	return strings.Join(rawTags, ", ")
}

type poolFile struct {
	Slots      map[string][]any `json:"slots"`
	Blueprints []any            `json:"blueprints"`
}

func (g *Gacha) drawFromPoolJSON() (GachaResult, bool) {
	p := filepath.Join(g.seedDir, "art_gacha_pools.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		return GachaResult{}, false
	}
	var pf poolFile
	if err := json.Unmarshal(raw, &pf); err != nil {
		return GachaResult{}, false
	}

	// 30% chance to draw an SSR blueprint if present.
	if len(pf.Blueprints) > 0 && (len(pf.Slots) == 0 || rand.Float64() < 0.30) {
		bp := pf.Blueprints[rand.Intn(len(pf.Blueprints))]
		if text := extractPoolText(bp); text != "" {
			return GachaResult{Prompt: text, Source: "pool", Rating: "G"}, true
		}
	}

	slotOrder := []string{"composition", "style", "outfit", "action", "setting", "lighting"}
	var parts []string
	for _, slot := range slotOrder {
		items := pf.Slots[slot]
		if len(items) == 0 {
			continue
		}
		if text := extractPoolText(items[rand.Intn(len(items))]); text != "" {
			parts = append(parts, text)
		}
	}
	if len(parts) == 0 {
		return GachaResult{}, false
	}
	return GachaResult{
		Prompt: strings.Join(parts, ", "),
		Source: "pool",
		Rating: "G",
	}, true
}

func extractPoolText(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		for _, k := range []string{"prompt", "en", "text", "value", "tags"} {
			if s, ok := x[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}
