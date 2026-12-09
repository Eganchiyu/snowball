package memory

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	cjkRunRe    = regexp.MustCompile(`[\p{Han}]+`)
	asciiWordRe = regexp.MustCompile(`[a-z0-9_]+`)
)

// defaultStopwords filters high-frequency filler terms so weak words never dominate FTS recall.
var defaultStopwords = map[string]bool{
	"今天": true, "今年": true, "现在": true, "刚才": true, "最近": true, "以后": true, "以前": true, "之后": true, "之前": true, "时候": true, "时间": true,
	"什么": true, "怎么": true, "为什么": true, "多少": true, "哪里": true, "这个": true, "那个": true, "这样": true, "那样": true,
	"一下": true, "一点": true, "有点": true, "一些": true, "一个": true, "一起": true, "一样": true, "一直": true, "一定": true,
	"要不": true, "不要": true, "不用": true, "不会": true, "不能": true, "不是": true, "是不是": true, "要不要": true, "可以": true, "可能": true,
	"应该": true, "需要": true, "还是": true, "就是": true, "但是": true, "然后": true, "所以": true, "因为": true, "如果": true, "虽然": true,
	"已经": true, "自己": true, "大家": true, "我们": true, "你们": true, "他们": true, "她们": true, "人家": true,
	"知道": true, "觉得": true, "感觉": true, "看到": true, "听到": true, "东西": true, "事情": true, "问题": true, "样子": true,
	"yuki": true, "主人": true, "哥哥": true,
}

// TokenizeForFTS emits CJK bigrams and lowercase ASCII words matching scripts/migrate_from_yuki.py.
func TokenizeForFTS(text string) string {
	s := strings.ToLower(strings.TrimSpace(text))
	if s == "" {
		return ""
	}
	var out []string
	for _, run := range cjkRunRe.FindAllString(s, -1) {
		rs := []rune(run)
		if len(rs) == 1 {
			out = append(out, string(rs))
			continue
		}
		for i := 0; i < len(rs)-1; i++ {
			out = append(out, string(rs[i:i+2]))
		}
	}
	out = append(out, asciiWordRe.FindAllString(s, -1)...)
	return strings.Join(out, " ")
}

// Keyword represents an anchor token extracted from a query with its relative weight.
type Keyword struct {
	Term   string
	Weight float64
}

// ExtractKeywords pulls concise query anchor terms (ASCII words + CJK bigrams) with stopword filtering.
func ExtractKeywords(query string, maxTerms int) []Keyword {
	if maxTerms <= 0 {
		maxTerms = 8
	}
	s := strings.ToLower(strings.TrimSpace(query))
	if s == "" {
		return nil
	}
	seen := make(map[string]bool)
	var kws []Keyword

	// Prefer ASCII / alphanumeric identifiers first (e.g. "deepseek", "bbzbsw", "onnx").
	for _, w := range asciiWordRe.FindAllString(s, -1) {
		if len(w) < 2 || defaultStopwords[w] || seen[w] {
			continue
		}
		seen[w] = true
		kws = append(kws, Keyword{Term: w, Weight: 2.5})
		if len(kws) >= maxTerms {
			return kws
		}
	}

	// Extract CJK bigrams skipping pure punctuation/stopwords.
	for _, run := range cjkRunRe.FindAllString(s, -1) {
		rs := []rune(run)
		if len(rs) < 2 {
			continue
		}
		for i := 0; i < len(rs)-1; i++ {
			bg := string(rs[i : i+2])
			if defaultStopwords[bg] || seen[bg] {
				continue
			}
			// Skip pure single-character repeats like "哈哈" when longer terms exist.
			if rs[i] == rs[i+1] && unicode.Is(unicode.Han, rs[i]) {
				continue
			}
			seen[bg] = true
			kws = append(kws, Keyword{Term: bg, Weight: 1.0})
			if len(kws) >= maxTerms {
				return kws
			}
		}
	}
	return kws
}
