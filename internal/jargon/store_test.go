package jargon

import (
	"database/sql"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestJargonMatcherPrefersLocalGroupAndCapsChars(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open mem sqlite: %v", err)
	}
	defer db.Close()

	_, err = db.Exec(`
CREATE TABLE jargons (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	norm_key TEXT NOT NULL UNIQUE,
	content TEXT NOT NULL,
	meaning TEXT NOT NULL DEFAULT '',
	evidence_json TEXT NOT NULL DEFAULT '[]',
	session_counts_json TEXT NOT NULL DEFAULT '{}',
	count INTEGER NOT NULL DEFAULT 0,
	is_jargon INTEGER DEFAULT NULL,
	is_complete INTEGER NOT NULL DEFAULT 0,
	last_inference_count INTEGER NOT NULL DEFAULT 0,
	created_at REAL NOT NULL DEFAULT 0,
	updated_at REAL NOT NULL DEFAULT 0
);
INSERT INTO jargons(norm_key, content, meaning, session_counts_json, count, is_jargon)
VALUES
  ('k1', '小鱼干税', '亲一下 Yuki 要交的零食补偿', '{"1057020972": 5}', 5, 1),
  ('k2', '高血压', '换模型后失忆让人气急败坏', '{"999": 20}', 20, 1),
  ('k3', '未确认词', '尚未确认的黑话', '{}', 10, 0);
`)
	if err != nil {
		t.Fatalf("seed jargons: %v", err)
	}

	m, err := NewMatcher(db)
	if err != nil {
		t.Fatalf("NewMatcher: %v", err)
	}
	if m.Count() != 2 {
		t.Fatalf("expected 2 active jargons, got %d", m.Count())
	}

	hint := m.MatchHint("1057020972", "快交小鱼干税，换了模型真的高血压", 6, 450)
	if !strings.Contains(hint, "小鱼干税") || !strings.Contains(hint, "高血压") {
		t.Fatalf("expected both active jargons matched, got:\n%s", hint)
	}
	if strings.Index(hint, "小鱼干税") > strings.Index(hint, "高血压") {
		t.Fatalf("expected local-group jargon '小鱼干税' ranked before global '高血压':\n%s", hint)
	}
	if strings.Contains(hint, "未确认词") {
		t.Fatalf("inactive jargon leaked into hint")
	}
}
