package memory

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Rerank constants ported from Yuki's verified modules/memory/rag.py.
const (
	ChatRelativeBoost       = 0.15
	SpeakerRelativeBoost    = 0.05
	SpeakerRelativeBoostCap = 0.15
	KeywordRelativeBoost    = 0.50
	KeywordRelativeBoostCap = 0.30
	RecencyHalfLifeDays     = 180.0
	RecencyFloor            = 0.55
)

// DiaryEntry represents a single first-person diary record (either legacy or micro-sliced).
type DiaryEntry struct {
	ID         string
	ChatID     string
	Title      string
	Content    string
	People     []string
	Mood       string
	MemoryType string
	Importance int
	CreatedTS  float64
	Vector     []float32
}

// SearchOptions configures dual-pool diary recall.
type SearchOptions struct {
	ChatID       string
	SpeakerNames []string
	Limit        int
	Now          time.Time
}

// SearchHit is one recalled diary item with detailed score breakdown.
type SearchHit struct {
	Entry     DiaryEntry
	Score     float64
	Relevance float64
	Decay     float64
	Source    string
	Debug     string
}

// ChannelEpoch tracks both Layer-1 KV-cache epoch start and diary archival watermark.
type ChannelEpoch struct {
	Channel           string
	EpochStartSeq     int64
	LastDiaryEventSeq int64
	UpdatedAt         time.Time
}

type vecRow struct {
	id  string
	vec []float32
}

// Store owns the single-file SQLite state.db plus an in-memory normalized float32 cache
// for sub-2ms brute-force cosine search over 7k+ diaries without ChromaDB or CGO.
type Store struct {
	db       *sql.DB
	embedder Embedder

	vecMu sync.RWMutex
	vecs  []vecRow
	byID  map[string]int

	stickerMu      sync.RWMutex
	stickers       []Sticker
	recentStickers []string
}

// OpenStore opens seedDir/state.db, initializes schema if needed, and loads diary vectors into RAM.
func OpenStore(seedDir string, embedder Embedder) (*Store, error) {
	if embedder == nil {
		embedder = NoopEmbedder{}
	}
	dbPath := filepath.Join(seedDir, "state.db")
	db, err := sql.Open("sqlite", dbPath+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)")
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)

	if err := initSchema(db); err != nil {
		_ = db.Close()
		return nil, err
	}

	st := &Store{
		db:       db,
		embedder: embedder,
		byID:     make(map[string]int),
	}
	if err := st.loadVectors(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := st.loadStickers(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return st, nil
}

func initSchema(db *sql.DB) error {
	schema := `
CREATE TABLE IF NOT EXISTS events (
	seq        INTEGER PRIMARY KEY AUTOINCREMENT,
	id         TEXT UNIQUE NOT NULL,
	source     TEXT NOT NULL,
	channel    TEXT NOT NULL,
	role       TEXT NOT NULL,
	actor_id   TEXT NOT NULL DEFAULT '',
	actor_name TEXT NOT NULL DEFAULT '',
	kind       TEXT NOT NULL DEFAULT 'message',
	content    TEXT NOT NULL DEFAULT '',
	media_json TEXT NOT NULL DEFAULT '[]',
	ts         TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_events_channel_seq ON events(channel, seq DESC);

CREATE TABLE IF NOT EXISTS diaries (
	id          TEXT PRIMARY KEY,
	chat_id     TEXT NOT NULL DEFAULT '',
	title       TEXT NOT NULL DEFAULT '',
	content     TEXT NOT NULL,
	people_json TEXT NOT NULL DEFAULT '[]',
	mood        TEXT NOT NULL DEFAULT '',
	memory_type TEXT NOT NULL DEFAULT 'summary',
	importance  INTEGER NOT NULL DEFAULT 3,
	created_ts  REAL NOT NULL DEFAULT 0,
	vec_dim     INTEGER NOT NULL DEFAULT 0,
	vec_blob    BLOB NOT NULL DEFAULT X'',
	fts_tokens  TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_diaries_created_ts ON diaries(created_ts DESC);
CREATE INDEX IF NOT EXISTS idx_diaries_chat ON diaries(chat_id, created_ts DESC);

CREATE VIRTUAL TABLE IF NOT EXISTS diaries_fts USING fts5(
	fts_tokens,
	title,
	people_json,
	content='diaries',
	content_rowid='rowid',
	tokenize='unicode61'
);

CREATE TRIGGER IF NOT EXISTS diaries_ai AFTER INSERT ON diaries BEGIN
	INSERT INTO diaries_fts(rowid, fts_tokens, title, people_json)
	VALUES (new.rowid, new.fts_tokens, new.title, new.people_json);
END;

CREATE TRIGGER IF NOT EXISTS diaries_ad AFTER DELETE ON diaries BEGIN
	INSERT INTO diaries_fts(diaries_fts, rowid, fts_tokens, title, people_json)
	VALUES ('delete', old.rowid, old.fts_tokens, old.title, old.people_json);
END;

CREATE TABLE IF NOT EXISTS jargons (
	id                   INTEGER PRIMARY KEY AUTOINCREMENT,
	norm_key             TEXT NOT NULL UNIQUE,
	content              TEXT NOT NULL,
	meaning              TEXT NOT NULL DEFAULT '',
	evidence_json        TEXT NOT NULL DEFAULT '[]',
	session_counts_json  TEXT NOT NULL DEFAULT '{}',
	count                INTEGER NOT NULL DEFAULT 0,
	is_jargon            INTEGER DEFAULT NULL,
	is_complete          INTEGER NOT NULL DEFAULT 0,
	last_inference_count INTEGER NOT NULL DEFAULT 0,
	created_at           REAL NOT NULL DEFAULT 0,
	updated_at           REAL NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_jargons_active ON jargons(is_jargon, count DESC);

CREATE TABLE IF NOT EXISTS wakes (
	id         TEXT PRIMARY KEY,
	due_at     TEXT NOT NULL,
	channel    TEXT NOT NULL DEFAULT '',
	note       TEXT NOT NULL,
	status     TEXT NOT NULL DEFAULT 'pending',
	created_at TEXT NOT NULL,
	fired_at   TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_wakes_pending_due ON wakes(status, due_at);

CREATE TABLE IF NOT EXISTS jobs (
	id         TEXT PRIMARY KEY,
	command    TEXT NOT NULL,
	channel    TEXT NOT NULL DEFAULT '',
	status     TEXT NOT NULL,
	output     TEXT NOT NULL DEFAULT '',
	started_at TEXT NOT NULL,
	ended_at   TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS channel_epochs (
	channel              TEXT PRIMARY KEY,
	epoch_start_seq      INTEGER NOT NULL DEFAULT 0,
	last_diary_event_seq INTEGER NOT NULL DEFAULT 0,
	updated_at           TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS sticker_cache (
	cache_key  TEXT PRIMARY KEY,
	caption    TEXT NOT NULL,
	updated_at REAL NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS stickers (
	id          TEXT PRIMARY KEY,
	filename    TEXT NOT NULL,
	emotion     TEXT NOT NULL DEFAULT '',
	description TEXT NOT NULL DEFAULT '',
	tags_json   TEXT NOT NULL DEFAULT '[]',
	vec_dim     INTEGER NOT NULL DEFAULT 0,
	vec_blob    BLOB NOT NULL DEFAULT X''
);

CREATE TABLE IF NOT EXISTS kv (
	k TEXT PRIMARY KEY,
	v TEXT NOT NULL
);
`
	_, err := db.Exec(schema)
	return err
}

// DB exposes the underlying handle for sibling modules sharing state.db.
func (s *Store) DB() *sql.DB {
	return s.db
}

// Close closes state.db.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Stats returns counts of stored diaries, in-memory vectors, jargons, and sticker captions.
func (s *Store) Stats() (diaries int, vectors int, jargons int, stickers int, err error) {
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM diaries`).Scan(&diaries); err != nil {
		return
	}
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM jargons`).Scan(&jargons)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM sticker_cache`).Scan(&stickers)
	s.vecMu.RLock()
	vectors = len(s.vecs)
	s.vecMu.RUnlock()
	return
}

func (s *Store) loadVectors() error {
	rows, err := s.db.Query(`SELECT id, vec_dim, vec_blob FROM diaries WHERE vec_dim > 0`)
	if err != nil {
		return err
	}
	defer rows.Close()

	s.vecMu.Lock()
	defer s.vecMu.Unlock()
	s.vecs = s.vecs[:0]
	s.byID = make(map[string]int)

	for rows.Next() {
		var id string
		var dim int
		var blob []byte
		if err := rows.Scan(&id, &dim, &blob); err != nil {
			return err
		}
		vec := decodeFloat32Blob(blob, dim)
		if len(vec) == 0 {
			continue
		}
		s.byID[id] = len(s.vecs)
		s.vecs = append(s.vecs, vecRow{id: id, vec: vec})
	}
	return rows.Err()
}

// SaveDiary persists a diary entry, computes its embedding via Embedder if missing,
// and updates both SQLite FTS5 and the in-memory vector cache.
func (s *Store) SaveDiary(ctx context.Context, d DiaryEntry) error {
	if strings.TrimSpace(d.Content) == "" {
		return fmt.Errorf("diary content is empty")
	}
	if d.ID == "" {
		d.ID = fmt.Sprintf("diary_%d", time.Now().UnixNano())
	}
	if d.MemoryType == "" {
		d.MemoryType = "summary"
	}
	if d.Importance <= 0 {
		d.Importance = 3
	}
	if d.CreatedTS <= 0 {
		d.CreatedTS = float64(time.Now().Unix())
	}

	embedText := d.Content
	if d.Title != "" {
		embedText = d.Title + "\n" + d.Content
	}
	if len(d.Vector) == 0 && s.embedder != nil {
		if vec, err := s.embedder.Embed(ctx, embedText); err == nil && len(vec) > 0 {
			d.Vector = vec
		}
	}
	if len(d.Vector) > 0 {
		NormalizeL2(d.Vector)
	}

	peopleJSON := "[]"
	if len(d.People) > 0 {
		if raw, err := json.Marshal(d.People); err == nil {
			peopleJSON = string(raw)
		}
	}
	ftsTokens := TokenizeForFTS(d.Title + " " + d.Content + " " + strings.Join(d.People, " "))
	vecBlob := encodeFloat32Blob(d.Vector)

	_, err := s.db.Exec(
		`INSERT OR REPLACE INTO diaries
		 (id, chat_id, title, content, people_json, mood, memory_type, importance, created_ts, vec_dim, vec_blob, fts_tokens)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.ChatID, d.Title, d.Content, peopleJSON, d.Mood, d.MemoryType,
		d.Importance, d.CreatedTS, len(d.Vector), vecBlob, ftsTokens,
	)
	if err != nil {
		return err
	}

	if len(d.Vector) > 0 {
		copied := append([]float32(nil), d.Vector...)
		s.vecMu.Lock()
		if idx, ok := s.byID[d.ID]; ok {
			s.vecs[idx].vec = copied
		} else {
			s.byID[d.ID] = len(s.vecs)
			s.vecs = append(s.vecs, vecRow{id: d.ID, vec: copied})
		}
		s.vecMu.Unlock()
	}
	return nil
}

// SearchDiaries performs dual-pool retrieval (in-memory cosine vector pool + SQLite FTS5 keyword pool)
// and applies Yuki's verified relative boosts and 180-day half-life recency decay.
func (s *Store) SearchDiaries(ctx context.Context, query string, opts SearchOptions) ([]SearchHit, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 5
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}

	keywords := ExtractKeywords(query, 8)
	var kwWeightSum float64
	for _, kw := range keywords {
		kwWeightSum += kw.Weight
	}

	type candidate struct {
		baseScore float64
		source    string
	}
	candMap := make(map[string]candidate)

	// 1. Dense semantic pool (in-memory brute-force cosine, ~1.5ms for 7k x 768d).
	maxVecScore := 0.0
	if s.embedder != nil {
		if qvec, err := s.embedder.Embed(ctx, query); err == nil && len(qvec) > 0 {
			poolK := maxInt(30, limit*6)
			topVec := s.topKVector(qvec, poolK)
			if len(topVec) > 0 {
				maxVecScore = topVec[0].score
				for _, item := range topVec {
					if item.score <= 0 {
						continue
					}
					candMap[item.id] = candidate{
						baseScore: item.score,
						source:    "语义池",
					}
				}
			}
		}
	}

	// 2. Keyword pool (SQLite FTS5 over CJK bigrams + ASCII words).
	if len(keywords) > 0 {
		ftsIDs, err := s.queryFTSIDs(keywords, maxInt(40, limit*8))
		if err == nil {
			// When vector pool is unavailable (degraded pure-FTS5 mode), anchor base score at 0.75.
			anchor := maxVecScore
			if anchor <= 0 {
				anchor = 0.75
			}
			for _, id := range ftsIDs {
				if _, exists := candMap[id]; exists {
					continue
				}
				candMap[id] = candidate{
					baseScore: anchor, // scaled by actual keyword coverage after fetching text
					source:    "关键词打捞",
				}
			}
		}
	}

	if len(candMap) == 0 {
		return nil, nil
	}

	ids := make([]string, 0, len(candMap))
	for id := range candMap {
		ids = append(ids, id)
	}
	entries, err := s.fetchDiariesByIDs(ids)
	if err != nil {
		return nil, err
	}

	hits := make([]SearchHit, 0, len(entries))
	for _, entry := range entries {
		cand := candMap[entry.ID]
		fullText := strings.ToLower(entry.Title + " " + entry.Content + " " + strings.Join(entry.People, " "))

		base := cand.baseScore
		source := cand.source
		if source == "关键词打捞" {
			cov := keywordCoverage(fullText, keywords, kwWeightSum)
			base = cand.baseScore * cov
			source = fmt.Sprintf("关键词打捞(覆盖率:%.2f)", cov)
		}

		hit := scoreEntry(entry, base, source, keywords, opts.ChatID, opts.SpeakerNames, now)
		if hit.Score > 0 {
			hits = append(hits, hit)
		}
	}

	sort.Slice(hits, func(i, j int) bool {
		return hits[i].Score > hits[j].Score
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

type scoredID struct {
	id    string
	score float64
}

func (s *Store) topKVector(qvec []float32, k int) []scoredID {
	s.vecMu.RLock()
	defer s.vecMu.RUnlock()
	if len(s.vecs) == 0 || k <= 0 {
		return nil
	}
	top := make([]scoredID, 0, k+1)
	minIdx := 0
	minScore := math.Inf(1)

	for _, row := range s.vecs {
		if len(row.vec) != len(qvec) {
			continue
		}
		sc := Dot(qvec, row.vec)
		if len(top) < k {
			top = append(top, scoredID{id: row.id, score: sc})
			if sc < minScore {
				minScore = sc
				minIdx = len(top) - 1
			}
			continue
		}
		if sc <= minScore {
			continue
		}
		top[minIdx] = scoredID{id: row.id, score: sc}
		// Recompute minimum inside small k (~30).
		minScore = top[0].score
		minIdx = 0
		for i := 1; i < len(top); i++ {
			if top[i].score < minScore {
				minScore = top[i].score
				minIdx = i
			}
		}
	}

	sort.Slice(top, func(i, j int) bool {
		return top[i].score > top[j].score
	})
	return top
}

func (s *Store) queryFTSIDs(keywords []Keyword, limit int) ([]string, error) {
	parts := make([]string, 0, len(keywords))
	for _, kw := range keywords {
		clean := strings.ReplaceAll(kw.Term, `"`, "")
		if clean == "" {
			continue
		}
		parts = append(parts, `"`+clean+`"`)
	}
	if len(parts) == 0 {
		return nil, nil
	}
	matchExpr := strings.Join(parts, " OR ")
	rows, err := s.db.Query(
		`SELECT d.id
		 FROM diaries_fts f
		 JOIN diaries d ON d.rowid = f.rowid
		 WHERE diaries_fts MATCH ?
		 ORDER BY bm25(diaries_fts)
		 LIMIT ?`,
		matchExpr, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) fetchDiariesByIDs(ids []string) ([]DiaryEntry, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	placeholders := strings.Repeat("?,", len(ids))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := s.db.Query(
		fmt.Sprintf(
			`SELECT id, chat_id, title, content, people_json, mood, memory_type, importance, created_ts
			 FROM diaries WHERE id IN (%s)`,
			placeholders,
		),
		args...,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []DiaryEntry
	for rows.Next() {
		var d DiaryEntry
		var peopleJSON string
		if err := rows.Scan(
			&d.ID, &d.ChatID, &d.Title, &d.Content, &peopleJSON,
			&d.Mood, &d.MemoryType, &d.Importance, &d.CreatedTS,
		); err != nil {
			return nil, err
		}
		if peopleJSON != "" && peopleJSON != "[]" {
			_ = json.Unmarshal([]byte(peopleJSON), &d.People)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func keywordCoverage(lowerDoc string, keywords []Keyword, weightSum float64) float64 {
	if len(keywords) == 0 || weightSum <= 0 {
		return 0
	}
	var hit float64
	for _, kw := range keywords {
		if strings.Contains(lowerDoc, kw.Term) {
			hit += kw.Weight
		}
	}
	return clamp(hit/weightSum, 0, 1)
}

func recencyDecay(createdTS float64, now time.Time) float64 {
	if createdTS <= 0 {
		return 1.0
	}
	ageDays := (float64(now.Unix()) - createdTS) / 86400.0
	if ageDays < 0 {
		ageDays = 0
	}
	decay := RecencyFloor + (1.0-RecencyFloor)*math.Pow(0.5, ageDays/RecencyHalfLifeDays)
	return clamp(decay, RecencyFloor, 1.0)
}

func scoreEntry(
	entry DiaryEntry,
	baseScore float64,
	source string,
	keywords []Keyword,
	chatID string,
	speakers []string,
	now time.Time,
) SearchHit {
	relevance := clamp(baseScore, 0, 1)
	lowerDoc := strings.ToLower(entry.Title + " " + entry.Content + " " + strings.Join(entry.People, " "))

	var kwHit float64
	var matchedWords []string
	var weightSum float64
	for _, kw := range keywords {
		weightSum += kw.Weight
		if strings.Contains(lowerDoc, kw.Term) {
			kwHit += kw.Weight
			matchedWords = append(matchedWords, kw.Term)
		}
	}
	kwRatio := 0.0
	if weightSum > 0 {
		kwRatio = kwHit / weightSum
	}
	kwBoost := math.Min(kwRatio*KeywordRelativeBoost, KeywordRelativeBoostCap) * relevance

	chatBoost := 0.0
	if chatID != "" && entry.ChatID == chatID {
		chatBoost = ChatRelativeBoost * relevance
	}

	var matchedSpeakers []string
	for _, sp := range speakers {
		s := strings.ToLower(strings.TrimSpace(sp))
		if s != "" && strings.Contains(lowerDoc, s) {
			matchedSpeakers = append(matchedSpeakers, sp)
		}
	}
	speakerBoost := math.Min(float64(len(matchedSpeakers))*SpeakerRelativeBoost, SpeakerRelativeBoostCap) * relevance

	decay := recencyDecay(entry.CreatedTS, now)
	finalScore := (relevance + kwBoost + chatBoost + speakerBoost) * decay

	return SearchHit{
		Entry:     entry,
		Score:     finalScore,
		Relevance: relevance,
		Decay:     decay,
		Source:    source,
		Debug: fmt.Sprintf(
			"[%s] 语义:%.2f + 词(+%.2f) + 群(+%.2f) + 人(+%.2f) × 衰减:%.2f = %.3f (词:%v 人:%v)",
			source, relevance, kwBoost, chatBoost, speakerBoost, decay, finalScore, matchedWords, matchedSpeakers,
		),
	}
}

// GetChannelEpoch reads the KV-cache epoch & diary archival watermark for channel.
func (s *Store) GetChannelEpoch(channel string) (ChannelEpoch, error) {
	ep := ChannelEpoch{Channel: channel}
	var updated string
	err := s.db.QueryRow(
		`SELECT epoch_start_seq, last_diary_event_seq, updated_at FROM channel_epochs WHERE channel = ?`,
		channel,
	).Scan(&ep.EpochStartSeq, &ep.LastDiaryEventSeq, &updated)
	if err == sql.ErrNoRows {
		return ep, nil
	}
	if err != nil {
		return ep, err
	}
	if updated != "" {
		ep.UpdatedAt, _ = time.Parse(time.RFC3339, updated)
	}
	return ep, nil
}

// SaveChannelEpoch persists the updated epoch and diary archival watermark.
func (s *Store) SaveChannelEpoch(ep ChannelEpoch) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.Exec(
		`INSERT INTO channel_epochs(channel, epoch_start_seq, last_diary_event_seq, updated_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(channel) DO UPDATE SET
			epoch_start_seq = excluded.epoch_start_seq,
			last_diary_event_seq = excluded.last_diary_event_seq,
			updated_at = excluded.updated_at`,
		ep.Channel, ep.EpochStartSeq, ep.LastDiaryEventSeq, now,
	)
	return err
}

func encodeFloat32Blob(vec []float32) []byte {
	if len(vec) == 0 {
		return nil
	}
	buf := make([]byte, len(vec)*4)
	for i, v := range vec {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(v))
	}
	return buf
}

func decodeFloat32Blob(blob []byte, dim int) []float32 {
	if dim <= 0 || len(blob) != dim*4 {
		return nil
	}
	out := make([]float32, dim)
	for i := 0; i < dim; i++ {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(blob[i*4:]))
	}
	return out
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
