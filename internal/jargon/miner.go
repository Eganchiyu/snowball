package jargon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"snowball/internal/llm"
)

// Miner asynchronously extracts genuine group inside-jokes/jargons from archived chat segments
// and persists them into state.db::jargons (strictly without learning style_habits).
type Miner struct {
	matcher *Matcher
	llm     llm.Provider
	sem     chan struct{}
}

// NewMiner constructs a concurrency-bounded background jargon miner.
func NewMiner(m *Matcher, provider llm.Provider) *Miner {
	return &Miner{
		matcher: m,
		llm:     provider,
		sem:     make(chan struct{}, 1),
	}
}

type minedTerm struct {
	Term    string `json:"term"`
	Meaning string `json:"meaning"`
}

// MineAsync inspects dialogue lines in the background without blocking chat turns.
func (mn *Miner) MineAsync(chatID string, lines []string) {
	if mn == nil || mn.matcher == nil || mn.llm == nil || len(lines) < 6 {
		return
	}
	select {
	case mn.sem <- struct{}{}:
	default:
		return // skip if a previous mining job is still running
	}
	defer func() { <-mn.sem }()

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	prompt := fmt.Sprintf(`从以下 QQ 群聊天记录中，只提取**真正属于本群特有的黑话、缩写、人名外号或特定典故**（最多 3 个）；普通网络热词或日常词汇不要提取。如果没有，直接返回 []。

仅输出纯 JSON 数组：
[{"term": "黑话原词(2~12字)", "meaning": "15~40字简洁释义"}]

聊天记录：
%s`, strings.Join(lines, "\n"))

	temp := 0.2
	resp, err := mn.llm.Chat(ctx, llm.ChatRequest{
		SystemPrompt: "你是严谨的群黑话词典编纂助手，宁缺毋滥。",
		Messages:     []llm.Message{{Role: "user", Content: prompt}},
		Temperature:  &temp,
		MaxTokens:    512,
	})
	if err != nil {
		return
	}
	raw := strings.TrimSpace(resp.Content)
	if start := strings.Index(raw, "["); start >= 0 {
		if end := strings.LastIndex(raw, "]"); end > start {
			raw = raw[start : end+1]
		}
	}
	var items []minedTerm
	if err := json.Unmarshal([]byte(raw), &items); err != nil || len(items) == 0 {
		return
	}

	now := float64(time.Now().Unix())
	updated := false
	for _, it := range items {
		term := strings.TrimSpace(it.Term)
		meaning := strings.TrimSpace(it.Meaning)
		n := utf8.RuneCountInString(term)
		if n < 2 || n > 16 || meaning == "" {
			continue
		}
		normKey := strings.ToLower(term)
		scBytes, _ := json.Marshal(map[string]int{chatID: 1})
		_, err := mn.matcher.db.Exec(
			`INSERT INTO jargons(norm_key, content, meaning, session_counts_json, count, is_jargon, is_complete, created_at, updated_at)
			 VALUES (?, ?, ?, ?, 1, 1, 1, ?, ?)
			 ON CONFLICT(norm_key) DO UPDATE SET
			   meaning = CASE WHEN TRIM(jargons.meaning) = '' THEN excluded.meaning ELSE jargons.meaning END,
			   count = jargons.count + 1,
			   is_jargon = 1,
			   updated_at = excluded.updated_at`,
			normKey, term, meaning, string(scBytes), now, now,
		)
		if err == nil {
			updated = true
		}
	}
	if updated {
		_ = mn.matcher.Reload()
	}
}
