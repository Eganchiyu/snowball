package jargon

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

// Entry represents one active group jargon term loaded from state.db::jargons.
type Entry struct {
	NormKey       string
	Content       string
	Meaning       string
	Count         int
	SessionCounts map[string]int
}

// Matcher performs zero-LLM mechanical matching of known jargons for Layer-2 turn hints.
type Matcher struct {
	db      *sql.DB
	mu      sync.RWMutex
	entries []Entry
}

// NewMatcher loads active jargons from state.db into an in-memory read cache.
func NewMatcher(db *sql.DB) (*Matcher, error) {
	m := &Matcher{db: db}
	if err := m.Reload(); err != nil {
		return nil, err
	}
	return m, nil
}

// Reload refreshes the in-memory cache from state.db::jargons.
func (m *Matcher) Reload() error {
	if m == nil || m.db == nil {
		return nil
	}
	rows, err := m.db.Query(
		`SELECT norm_key, content, meaning, count, session_counts_json
		 FROM jargons
		 WHERE is_jargon = 1 AND TRIM(meaning) != ''
		 ORDER BY count DESC`,
	)
	if err != nil {
		return err
	}
	defer rows.Close()

	var list []Entry
	for rows.Next() {
		var e Entry
		var scJSON string
		if err := rows.Scan(&e.NormKey, &e.Content, &e.Meaning, &e.Count, &scJSON); err != nil {
			return err
		}
		e.SessionCounts = make(map[string]int)
		if scJSON != "" && scJSON != "{}" {
			_ = json.Unmarshal([]byte(scJSON), &e.SessionCounts)
		}
		list = append(list, e)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	m.entries = list
	m.mu.Unlock()
	return nil
}

// Count returns the number of active jargons cached in RAM.
func (m *Matcher) Count() int {
	if m == nil {
		return 0
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.entries)
}

// MatchHint mechanically matches jargons appearing in text and formats a compact hint block.
// Prefers jargons seen in chatID first, then higher global frequency.
func (m *Matcher) MatchHint(chatID, text string, limit, maxChars int) string {
	if m == nil || strings.TrimSpace(text) == "" {
		return ""
	}
	if limit <= 0 {
		limit = 6
	}
	if maxChars <= 0 {
		maxChars = 450
	}
	lower := strings.ToLower(text)

	m.mu.RLock()
	entries := m.entries
	m.mu.RUnlock()

	type scored struct {
		entry      Entry
		localCount int
	}
	var hits []scored
	for _, e := range entries {
		needle := strings.ToLower(strings.TrimSpace(e.Content))
		if utf8.RuneCountInString(needle) < 2 {
			continue
		}
		if strings.Contains(lower, needle) {
			hits = append(hits, scored{
				entry:      e,
				localCount: e.SessionCounts[chatID],
			})
		}
	}
	if len(hits) == 0 {
		return ""
	}

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].localCount != hits[j].localCount {
			return hits[i].localCount > hits[j].localCount
		}
		if len(hits[i].entry.Content) != len(hits[j].entry.Content) {
			return len(hits[i].entry.Content) > len(hits[j].entry.Content)
		}
		return hits[i].entry.Count > hits[j].entry.Count
	})

	var b strings.Builder
	b.WriteString("【本群黑话参考（仅作理解，不必刻意刷梗）】")
	used := 0
	for _, h := range hits {
		if used >= limit {
			break
		}
		line := fmt.Sprintf("\n- %s：%s", h.entry.Content, strings.TrimSpace(h.entry.Meaning))
		if utf8.RuneCountInString(b.String()+line) > maxChars {
			break
		}
		b.WriteString(line)
		used++
	}
	if used == 0 {
		return ""
	}
	return b.String()
}
