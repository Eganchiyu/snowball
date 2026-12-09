package napcat

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/alecthomas/chroma/v2"
	chromahtml "github.com/alecthomas/chroma/v2/formatters/html"
	"github.com/alecthomas/chroma/v2/lexers"
)

var (
	yukiCodeStyle = chroma.MustNewStyle("yuki-frost", chroma.StyleEntries{
		chroma.Background:          "#eef4ff bg:#1d273b",
		chroma.Comment:             "italic #7d91b5",
		chroma.Keyword:             "bold #7dd3fc",
		chroma.KeywordType:         "#f9a8d4",
		chroma.Operator:            "#93c5fd",
		chroma.Punctuation:         "#a8bddb",
		chroma.NameFunction:        "#bae6fd",
		chroma.NameClass:           "bold #fbcfe8",
		chroma.NameBuiltin:         "#c4b5fd",
		chroma.NameDecorator:       "#f9a8d4",
		chroma.NameTag:             "bold #7dd3fc",
		chroma.NameAttribute:       "#d8e4f7",
		chroma.LiteralString:       "#a7f3d0",
		chroma.LiteralStringEscape: "#fde68a",
		chroma.LiteralNumber:       "#fda4af",
		chroma.GenericInserted:     "#a7f3d0",
		chroma.GenericDeleted:      "#fda4af",
		chroma.GenericHeading:      "bold #f8fafc",
		chroma.Error:               "#fda4af",
	})
	codeLangAliases = map[string]string{
		"yml": "yaml", "jsonc": "json", "patch": "diff", "kt": "kotlin",
		"sh": "bash", "shell": "bash", "zsh": "bash", "py": "python",
		"ts": "typescript", "js": "javascript", "golang": "go",
	}
)

const (
	cardMaxContentRunes = 12000
	cardLongTextRunes   = 240
	forwardNodeMaxRunes = 800
)

var (
	mdFenceRe          = regexp.MustCompile("^\\s{0,3}([`~]{3,})([^\\r\\n]*)$")
	mdHeadingRe        = regexp.MustCompile(`^(#{1,6})\s+(.+)$`)
	mdQuoteRe          = regexp.MustCompile(`^>\s*(.*)$`)
	mdOrderedRe        = regexp.MustCompile(`^\d+[.)]\s+(.+)$`)
	mdBulletRe         = regexp.MustCompile(`^[-*+]\s+(.+)$`)
	mdTaskRe           = regexp.MustCompile(`^\[([ xX])\](?:\s+(.*))?$`)
	mdHRRe             = regexp.MustCompile(`^(?:-{3,}|\*{3,}|_{3,}|—{2,}|－{3,})$`)
	mdTableSepCell     = regexp.MustCompile(`^:?-{1,}:?$`)
	inlineCodeRe       = regexp.MustCompile("`([^`]+)`")
	inlineBoldItalicRe = regexp.MustCompile(`\*\*\*([^*\n]+?)\*\*\*|___([^_\n]+?)___`)
	inlineBoldRe       = regexp.MustCompile(`\*\*(.+?)\*\*|__(.+?)__`)
	inlineStrikeRe     = regexp.MustCompile(`~~(.+?)~~`)
	inlineItalicRe     = regexp.MustCompile(`\*([^*\n]+)\*`)
	inlineLinkRe       = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^)\s]+)\)`)
)

func highlightCodeHTML(code, lang string) string {
	key := strings.ToLower(strings.TrimSpace(lang))
	if alias, ok := codeLangAliases[key]; ok {
		key = alias
	}
	var lexer chroma.Lexer
	if key != "" {
		lexer = lexers.Get(key)
	}
	if lexer == nil {
		lexer = lexers.Analyse(code)
	}
	if lexer == nil {
		return html.EscapeString(code)
	}
	lexer = chroma.Coalesce(lexer)
	it, err := lexer.Tokenise(nil, code)
	if err != nil {
		return html.EscapeString(code)
	}
	formatter := chromahtml.New(
		chromahtml.PreventSurroundingPre(true),
		chromahtml.WithClasses(false),
	)
	var buf bytes.Buffer
	if err := formatter.Format(&buf, yukiCodeStyle, it); err != nil {
		return html.EscapeString(code)
	}
	return buf.String()
}

// HasRichStructure reports whether text contains block-level Markdown structures
// (fenced code, headings, tables, blockquotes, or multi-item lists) that break in plain QQ bubbles.
func HasRichStructure(text string) bool {
	src := normalizeFences(text)
	if strings.TrimSpace(src) == "" {
		return false
	}
	totalRunes := len([]rune(strings.TrimSpace(src)))
	tableRows := 0
	listItems := 0
	for _, raw := range strings.Split(src, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			listItems = 0
			continue
		}
		if mdFenceRe.MatchString(line) || mdHRRe.MatchString(line) || mdHeadingRe.MatchString(line) ||
			(strings.HasPrefix(line, ">") && len(strings.TrimSpace(line[1:])) > 0) {
			return true
		}
		if strings.Count(line, "|") >= 2 {
			tableRows++
			if tableRows >= 2 {
				return true
			}
			continue
		}
		if mdOrderedRe.MatchString(line) || mdBulletRe.MatchString(line) {
			listItems++
			if listItems >= 3 || (listItems >= 2 && totalRunes >= 80) {
				return true
			}
			continue
		}
		listItems = 0
	}
	return false
}

// ShouldRenderAsCard decides whether a bubble should be delivered as Yuki's Note Card + merged forward.
func ShouldRenderAsCard(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	if HasRichStructure(trimmed) {
		return true
	}
	if len([]rune(trimmed)) > cardLongTextRunes {
		return true
	}
	nonEmptyLines := 0
	for _, line := range strings.Split(trimmed, "\n") {
		if strings.TrimSpace(line) != "" {
			nonEmptyLines++
		}
	}
	return nonEmptyLines >= 6
}

// SplitForwardNodes chunks text by lines into <= maxRunes blocks for OneBot forward messages.
func SplitForwardNodes(text string, maxRunes int) []string {
	if maxRunes <= 0 {
		maxRunes = forwardNodeMaxRunes
	}
	var chunks []string
	var cur strings.Builder
	curLen := 0

	flush := func() {
		if cur.Len() > 0 {
			chunks = append(chunks, cur.String())
			cur.Reset()
			curLen = 0
		}
	}

	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		r := []rune(line)
		for len(r) > maxRunes {
			flush()
			chunks = append(chunks, string(r[:maxRunes]))
			r = r[maxRunes:]
		}
		lineStr := string(r)
		lineLen := len(r)
		if curLen == 0 {
			cur.WriteString(lineStr)
			curLen = lineLen
		} else if curLen+1+lineLen <= maxRunes {
			cur.WriteByte('\n')
			cur.WriteString(lineStr)
			curLen += 1 + lineLen
		} else {
			flush()
			cur.WriteString(lineStr)
			curLen = lineLen
		}
	}
	flush()
	if len(chunks) == 0 {
		return []string{""}
	}
	return chunks
}

// RenderYukiCardHTML builds Yuki's signature "初雪手账 · Snowbell Stationery" HTML card:
// bright winter-morning frost-sky & sakura-blush outer frame, fine stationery-grid snow-white sheet,
// comfortable 20px editorial typography for mobile QQ readability, and twilight-frost code blocks.
func RenderYukiCardHTML(personaName, content string, now time.Time) string {
	if strings.TrimSpace(personaName) == "" {
		personaName = "Yuki"
	}
	r := []rune(strings.TrimSpace(content))
	if len(r) > cardMaxContentRunes {
		content = string(r[:cardMaxContentRunes]) + "\n\n*(内容较长，完整原文见下方合并转发)*"
	}
	bodyHTML := renderMarkdownBody(normalizeFences(content))
	stamp := now.Format("2006.01.02 · 15:04")

	return fmt.Sprintf(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<style>
  * { box-sizing: border-box; }
  html, body {
    margin: 0;
    padding: 0;
    width: 800px;
    background: #e6f3ff;
    -webkit-font-smoothing: antialiased;
    text-rendering: optimizeLegibility;
  }
  #yuki-card {
    position: relative;
    width: 800px;
    padding: 32px 28px 32px;
    background:
      radial-gradient(circle at 88%% 6%%, rgba(165, 224, 255, 0.72) 0%%, rgba(186, 230, 253, 0.16) 34%%, transparent 58%%),
      radial-gradient(circle at 12%% 94%%, rgba(251, 207, 232, 0.62) 0%%, rgba(253, 219, 237, 0.14) 36%%, transparent 58%%),
      radial-gradient(rgba(125, 175, 232, 0.17) 1px, transparent 1px),
      linear-gradient(148deg, #e2f1ff 0%%, #f3f7ff 46%%, #fff1f7 100%%);
    background-size: auto, auto, 18px 18px, auto;
    font-family: "Microsoft YaHei", "Noto Sans CJK SC", "WenQuanYi Zen Hei", system-ui, -apple-system, sans-serif;
    overflow: hidden;
  }
  .snow-deco-top {
    position: absolute;
    top: -28px;
    right: -22px;
    width: 196px;
    height: 196px;
    pointer-events: none;
    opacity: 0.44;
  }
  .snow-deco-bottom {
    position: absolute;
    bottom: -24px;
    left: -18px;
    width: 156px;
    height: 156px;
    pointer-events: none;
    opacity: 0.36;
  }
  .sheet {
    position: relative;
    background-color: #ffffff;
    background-image:
      linear-gradient(to right, rgba(147, 197, 253, 0.085) 1px, transparent 1px),
      linear-gradient(to bottom, rgba(147, 197, 253, 0.085) 1px, transparent 1px),
      linear-gradient(180deg, rgba(240, 249, 255, 0.45) 0%%, rgba(255, 255, 255, 0) 140px);
    background-size: 24px 24px, 24px 24px, 100%% 100%%;
    border-radius: 24px;
    border: 1.5px solid rgba(186, 224, 255, 0.85);
    box-shadow:
      inset 0 1px 0 rgba(255, 255, 255, 0.96),
      0 20px 44px rgba(72, 118, 184, 0.14),
      0 4px 12px rgba(244, 114, 182, 0.06);
    overflow: hidden;
  }
  .ribbon {
    height: 6px;
    width: 100%%;
    background: linear-gradient(90deg, #7dd3fc 0%%, #60a5fa 34%%, #c4b5fd 68%%, #f9a8d4 100%%);
    box-shadow: 0 1px 0 rgba(255, 255, 255, 0.85);
  }
  .sheet-inner {
    padding: 26px 38px 26px;
  }
  .masthead {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    padding-bottom: 18px;
    margin-bottom: 22px;
    border-bottom: 1.5px dashed #d6e6f9;
  }
  .brand {
    display: flex;
    align-items: center;
    gap: 12px;
    min-width: 0;
  }
  .emblem {
    width: 38px;
    height: 38px;
    flex-shrink: 0;
    filter: drop-shadow(0 3px 6px rgba(56, 189, 248, 0.18));
  }
  .brand-titles {
    display: flex;
    flex-direction: column;
    gap: 2px;
  }
  .brand-word {
    font-size: 16.5px;
    font-weight: 800;
    letter-spacing: 2.2px;
    color: #19355a;
    text-transform: uppercase;
    line-height: 1.15;
  }
  .brand-sub {
    font-size: 11.5px;
    font-weight: 600;
    letter-spacing: 1.4px;
    color: #7c97ba;
    text-transform: uppercase;
    line-height: 1.1;
  }
  .persona-pill {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding: 4px 13px;
    border-radius: 999px;
    background: linear-gradient(135deg, #ecf7ff 0%%, #fff0f7 100%%);
    border: 1px solid #d5e6fc;
    box-shadow: inset 0 1px 0 rgba(255, 255, 255, 0.9);
    color: #29568f;
    font-size: 13.5px;
    font-weight: 700;
    letter-spacing: 0.4px;
  }
  .persona-dot {
    width: 6px;
    height: 6px;
    border-radius: 50%%;
    background: linear-gradient(135deg, #38bdf8, #f472b6);
  }
  .meta {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    padding: 5px 13px;
    border-radius: 999px;
    background: rgba(243, 249, 255, 0.92);
    border: 1px solid #dfecfb;
    font-family: "JetBrains Mono", "Noto Sans Mono CJK SC", Consolas, "WenQuanYi Zen Hei Mono", ui-monospace, monospace;
    font-size: 13px;
    color: #557094;
    letter-spacing: 0.2px;
    flex-shrink: 0;
  }
  .meta-snow {
    color: #38bdf8;
    font-size: 14px;
    line-height: 1;
  }
  .content {
    color: #233349;
    font-size: 20px;
    line-height: 1.8;
    word-break: break-word;
  }
  .content > *:first-child { margin-top: 0; }
  .content > *:last-child { margin-bottom: 0; }
  p { margin: 0 0 15px; }
  h2 {
    position: relative;
    margin: 26px 0 16px;
    padding: 10px 18px 10px 20px;
    border-radius: 13px;
    background: linear-gradient(92deg, rgba(224, 242, 254, 0.74) 0%%, rgba(252, 231, 243, 0.44) 64%%, rgba(255, 255, 255, 0.05) 100%%);
    font-size: 25.5px;
    line-height: 1.38;
    color: #142844;
    font-weight: 800;
    letter-spacing: 0.3px;
  }
  h2::before {
    content: "";
    position: absolute;
    left: 0;
    top: 8px;
    bottom: 8px;
    width: 5px;
    border-radius: 999px;
    background: linear-gradient(180deg, #38bdf8 0%%, #818cf8 52%%, #f472b6 100%%);
  }
  h3 {
    position: relative;
    margin: 24px 0 12px;
    padding: 0 0 6px 21px;
    border-bottom: 1.5px dashed #e1eefc;
    font-size: 21.5px;
    line-height: 1.44;
    color: #1b375c;
    font-weight: 700;
  }
  h3::before {
    content: "";
    position: absolute;
    left: 3px;
    top: 11px;
    width: 8px;
    height: 8px;
    border-radius: 2.5px;
    transform: rotate(45deg);
    background: linear-gradient(135deg, #38bdf8 0%%, #f472b6 100%%);
    box-shadow: 0 0 0 3px rgba(186, 230, 253, 0.45);
  }
  h4 {
    position: relative;
    margin: 18px 0 9px;
    padding-left: 15px;
    font-size: 20px;
    line-height: 1.46;
    color: #2b4a70;
    font-weight: 700;
  }
  h4::before {
    content: "";
    position: absolute;
    left: 2px;
    top: 12px;
    width: 6px;
    height: 6px;
    border-radius: 50%%;
    background: #60a5fa;
  }
  strong {
    color: #12233b;
    font-weight: 700;
    background: linear-gradient(transparent 64%%, rgba(125, 211, 252, 0.36) 64%%);
    padding: 0 3px;
    border-radius: 4px;
  }
  em {
    color: #4b6382;
    font-style: italic;
  }
  strong em {
    color: #1c3252;
    font-style: italic;
  }
  del {
    color: #94a3b8;
    text-decoration-thickness: 1.5px;
    text-decoration-color: rgba(148, 163, 184, 0.85);
  }
  a {
    color: #2563eb;
    text-decoration: none;
    border-bottom: 1.5px solid rgba(56, 189, 248, 0.52);
    padding-bottom: 1px;
  }
  code {
    font-family: "JetBrains Mono", "Noto Sans Mono CJK SC", Consolas, "WenQuanYi Zen Hei Mono", ui-monospace, monospace;
    font-size: 16.5px;
    background: #edf6ff;
    border: 1px solid #cce4ff;
    color: #1e4ec8;
    padding: 1.5px 7px;
    border-radius: 7px;
  }
  blockquote {
    position: relative;
    margin: 16px 0 18px;
    padding: 14px 22px 14px 20px;
    background: linear-gradient(95deg, #fff3f8 0%%, #f9f8ff 72%%, #f4f9ff 100%%);
    border: 1px solid rgba(249, 168, 212, 0.34);
    border-left: 4.5px solid #f472b6;
    border-radius: 6px 15px 15px 6px;
    color: #42556e;
    box-shadow: 0 4px 14px rgba(244, 114, 182, 0.06);
  }
  blockquote::after {
    content: "\201C";
    position: absolute;
    top: -4px;
    right: 14px;
    font-family: Georgia, serif;
    font-size: 46px;
    line-height: 1;
    color: rgba(244, 114, 182, 0.18);
    pointer-events: none;
  }
  ul, ol {
    margin: 9px 0 16px;
    padding-left: 28px;
  }
  ul ul, ul ol, ol ul, ol ol {
    margin: 6px 0 6px;
    padding-left: 26px;
  }
  li {
    margin: 6px 0;
  }
  ul li::marker {
    color: #38bdf8;
  }
  ul ul li {
    list-style-type: circle;
  }
  ul ul li::marker {
    color: #f472b6;
  }
  ul ul ul li {
    list-style-type: square;
  }
  ul ul ul li::marker {
    color: #a78bfa;
  }
  ol li::marker {
    color: #3b82f6;
    font-weight: 700;
  }
  ul.task-list {
    list-style: none;
    padding-left: 4px;
  }
  li.task-item {
    list-style: none;
    display: flex;
    align-items: flex-start;
    gap: 12px;
    margin: 9px 0;
  }
  .task-box {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 21px;
    height: 21px;
    margin-top: 7.5px;
    border-radius: 6.5px;
    border: 2px solid #7dd3fc;
    background: #ffffff;
    box-shadow: inset 0 1px 2px rgba(56, 189, 248, 0.12);
    flex-shrink: 0;
  }
  .task-item.is-done > .task-box {
    border-color: transparent;
    background: linear-gradient(135deg, #38bdf8 0%%, #818cf8 50%%, #f472b6 100%%);
    color: #ffffff;
    box-shadow: 0 3px 8px rgba(56, 189, 248, 0.28);
  }
  .task-box svg {
    width: 13px;
    height: 13px;
    display: block;
  }
  .task-body {
    flex: 1;
    min-width: 0;
  }
  .task-item.is-done > .task-body > .task-text {
    color: #6c819d;
    text-decoration: line-through;
    text-decoration-color: rgba(148, 163, 184, 0.65);
    text-decoration-thickness: 1.5px;
  }
  hr {
    position: relative;
    overflow: visible;
    border: 0;
    height: 1.5px;
    margin: 26px 0;
    background: linear-gradient(90deg, transparent 0%%, #bae6fd 24%%, #f9a8d4 50%%, #bae6fd 76%%, transparent 100%%);
  }
  hr::after {
    content: "❄";
    position: absolute;
    left: 50%%;
    top: 50%%;
    transform: translate(-50%%, -50%%);
    padding: 0 10px;
    background: #ffffff;
    color: #7dd3fc;
    font-size: 13px;
    line-height: 1;
    border-radius: 999px;
  }
  figure.code-block {
    margin: 16px 0 20px;
    border-radius: 16px;
    overflow: hidden;
    background: linear-gradient(180deg, #1e293e 0%%, #182235 100%%);
    border: 1px solid #304160;
    box-shadow:
      inset 0 1px 0 rgba(255, 255, 255, 0.06),
      0 12px 28px rgba(27, 46, 82, 0.16);
  }
  .code-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 10px 16px;
    background: rgba(41, 56, 84, 0.88);
    border-bottom: 1px solid rgba(147, 197, 253, 0.16);
  }
  .code-dots {
    display: inline-flex;
    align-items: center;
    gap: 7px;
  }
  .code-dots i {
    display: inline-block;
    width: 9.5px;
    height: 9.5px;
    border-radius: 50%%;
  }
  .code-dots i:nth-child(1) { background: #f9a8d4; }
  .code-dots i:nth-child(2) { background: #fde68a; }
  .code-dots i:nth-child(3) { background: #7dd3fc; }
  .code-lang {
    font-family: "JetBrains Mono", "Noto Sans Mono CJK SC", Consolas, "WenQuanYi Zen Hei Mono", ui-monospace, monospace;
    font-size: 12.5px;
    color: #cbeaff;
    background: rgba(125, 211, 252, 0.12);
    border: 1px solid rgba(125, 211, 252, 0.24);
    padding: 2px 9px;
    border-radius: 999px;
    letter-spacing: 0.5px;
    text-transform: lowercase;
  }
  pre {
    margin: 0;
    padding: 16px 20px;
    color: #eef4ff;
    font-family: "JetBrains Mono", "Noto Sans Mono CJK SC", Consolas, "WenQuanYi Zen Hei Mono", ui-monospace, monospace;
    font-size: 16px;
    line-height: 1.66;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }
  pre code {
    background: transparent;
    border: 0;
    color: inherit;
    padding: 0;
    font-size: inherit;
  }
  table {
    width: 100%%;
    margin: 16px 0 20px;
    border-collapse: separate;
    border-spacing: 0;
    background: #ffffff;
    border: 1px solid #d1e4fa;
    border-radius: 14px;
    box-shadow: 0 5px 16px rgba(74, 121, 186, 0.06);
    overflow: hidden;
    table-layout: auto;
    font-size: 17.5px;
    line-height: 1.6;
  }
  thead tr {
    background: linear-gradient(90deg, #ebf6ff 0%%, #f3f5ff 58%%, #fdf1f7 100%%);
  }
  th, td {
    padding: 11px 16px;
    text-align: left;
    vertical-align: top;
    overflow-wrap: anywhere;
    border-bottom: 1px solid #e6f0fb;
  }
  th + th, td + td { border-left: 1px solid #e6f0fb; }
  tbody tr:last-child td { border-bottom: 0; }
  th {
    background: transparent;
    color: #162c4a;
    font-weight: 700;
    border-bottom: 1.5px solid #cfe3fa;
  }
  tbody tr:nth-child(even) td { background: #f8fbff; }
  .colophon {
    display: flex;
    align-items: center;
    justify-content: space-between;
    margin-top: 26px;
    padding-top: 15px;
    border-top: 1.5px dashed #d6e6f9;
    font-size: 13px;
    color: #7a92b2;
    letter-spacing: 0.6px;
  }
  .colophon-right {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 3px 11px;
    border-radius: 999px;
    background: linear-gradient(135deg, #eff8ff 0%%, #fff1f7 100%%);
    border: 1px solid #dcebfc;
    color: #4b86d6;
    font-weight: 700;
  }
</style>
</head>
<body>
<article id="yuki-card">
  <svg class="snow-deco-top" viewBox="0 0 180 180" fill="none" aria-hidden="true">
    <g stroke="#7dd3fc" stroke-width="1.8" stroke-linecap="round">
      <line x1="90" y1="20" x2="90" y2="160"/>
      <line x1="29" y1="55" x2="151" y2="125"/>
      <line x1="151" y1="55" x2="29" y2="125"/>
      <path d="M77 35L90 48L103 35M77 145L90 132L103 145"/>
      <path d="M39 72L54 68L50 53M141 108L126 112L130 127"/>
      <path d="M130 53L126 68L141 72M50 127L54 112L39 108"/>
    </g>
    <circle cx="90" cy="90" r="11" fill="#fbcfe8" opacity="0.65"/>
    <circle cx="90" cy="90" r="5" fill="#ffffff" opacity="0.9"/>
    <path d="M36 28L38.5 34L44.5 36.5L38.5 39L36 45L33.5 39L27.5 36.5L33.5 34Z" fill="#f9a8d4" opacity="0.72"/>
  </svg>
  <svg class="snow-deco-bottom" viewBox="0 0 140 140" fill="none" aria-hidden="true">
    <g stroke="#f9a8d4" stroke-width="1.6" stroke-linecap="round">
      <line x1="70" y1="22" x2="70" y2="118"/>
      <line x1="28" y1="46" x2="112" y2="94"/>
      <line x1="112" y1="46" x2="28" y2="94"/>
      <path d="M61 34L70 43L79 34M61 106L70 97L79 106"/>
    </g>
    <circle cx="70" cy="70" r="7.5" fill="#bae6fd" opacity="0.82"/>
    <path d="M112 24L114 29L119 31L114 33L112 38L110 33L105 31L110 29Z" fill="#7dd3fc" opacity="0.78"/>
  </svg>
  <div class="sheet">
    <div class="ribbon"></div>
    <div class="sheet-inner">
      <header class="masthead">
        <div class="brand">
          <svg class="emblem" viewBox="0 0 40 40" fill="none" aria-hidden="true">
            <defs>
              <linearGradient id="yuki-badge-bg" x1="2" y1="2" x2="38" y2="38" gradientUnits="userSpaceOnUse">
                <stop offset="0%%" stop-color="#e8f6ff"/>
                <stop offset="100%%" stop-color="#fff0f7"/>
              </linearGradient>
              <linearGradient id="yuki-badge-stroke" x1="2" y1="2" x2="38" y2="38" gradientUnits="userSpaceOnUse">
                <stop offset="0%%" stop-color="#7dd3fc"/>
                <stop offset="100%%" stop-color="#f9a8d4"/>
              </linearGradient>
            </defs>
            <rect x="2" y="2" width="36" height="36" rx="12" fill="url(#yuki-badge-bg)" stroke="url(#yuki-badge-stroke)" stroke-width="1.5"/>
            <g stroke="#38bdf8" stroke-width="1.9" stroke-linecap="round">
              <line x1="20" y1="8" x2="20" y2="32"/>
              <line x1="9.6" y1="14" x2="30.4" y2="26"/>
              <line x1="30.4" y1="14" x2="9.6" y2="26"/>
              <path d="M17.2 11.2L20 14L22.8 11.2M17.2 28.8L20 26L22.8 28.8"/>
            </g>
            <circle cx="20" cy="20" r="3.6" fill="#f472b6"/>
            <circle cx="20" cy="20" r="1.4" fill="#ffffff"/>
          </svg>
          <div class="brand-titles">
            <span class="brand-word">YUKI'S NOTE</span>
            <span class="brand-sub">Snowbell Stationery</span>
          </div>
          <span class="persona-pill"><i class="persona-dot"></i><span>%s · 雪球小笔记</span></span>
        </div>
        <div class="meta">
          <span class="meta-snow">❄</span>
          <span>%s</span>
        </div>
      </header>
      <div class="content">%s</div>
      <footer class="colophon">
        <span>snowball · yuki stationery</span>
        <span class="colophon-right"><span>❄</span><span>初雪手账</span></span>
      </footer>
    </div>
  </div>
</article>
</body>
</html>`, html.EscapeString(personaName), html.EscapeString(stamp), bodyHTML)
}

const playwrightCardScript = `
import shutil
import sys
from pathlib import Path
from playwright.sync_api import sync_playwright

html_path, out_path = sys.argv[1], sys.argv[2]
launch_args = ["--no-sandbox", "--disable-gpu", "--disable-dev-shm-usage"]

def launch_ephemeral(p):
    try:
        return p.chromium.launch(headless=True, args=launch_args)
    except Exception:
        for exe in ("/usr/bin/google-chrome", "/usr/bin/chromium", "/usr/bin/chromium-browser",
                    shutil.which("google-chrome"), shutil.which("chromium")):
            if exe and Path(exe).is_file():
                return p.chromium.launch(executable_path=exe, headless=True, args=launch_args)
        raise

with sync_playwright() as p:
    browser = launch_ephemeral(p)
    try:
        page = browser.new_page(viewport={"width": 800, "height": 640}, device_scale_factor=2)
        page.goto(Path(html_path).resolve().as_uri(), wait_until="load")
        card = page.locator("#yuki-card")
        box = card.bounding_box()
        if box and box["height"] > 7200:
            page.set_viewport_size({"width": 800, "height": 7200})
            page.screenshot(path=out_path, clip={"x": 0, "y": 0, "width": 800, "height": 7200})
        else:
            card.screenshot(path=out_path)
    finally:
        browser.close()
`

// RenderYukiCardPNG renders Yuki's HTML note card to a crisp 2x PNG via ephemeral headless Chromium.
// It never touches the host user's Chrome instance.
func RenderYukiCardPNG(ctx context.Context, pythonOverride, personaName, content string, now time.Time) ([]byte, error) {
	py := findCardPython(pythonOverride)
	if py == "" {
		return nil, fmt.Errorf("playwright python not available")
	}
	tmpDir, err := os.MkdirTemp("", "snowball-card-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	htmlPath := filepath.Join(tmpDir, "yuki_card.html")
	pngPath := filepath.Join(tmpDir, "yuki_card.png")
	if err := os.WriteFile(htmlPath, []byte(RenderYukiCardHTML(personaName, content, now)), 0o644); err != nil {
		return nil, err
	}

	renderCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(renderCtx, py, "-c", playwrightCardScript, htmlPath, pngPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("playwright render failed: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return os.ReadFile(pngPath)
}

func findCardPython(override string) string {
	candidates := []string{
		strings.TrimSpace(override),
		"/home/asumi/miniconda3/envs/yuki/bin/python",
		"python3",
		"python",
	}
	for _, cand := range candidates {
		if cand == "" {
			continue
		}
		if filepath.IsAbs(cand) {
			if _, err := os.Stat(cand); err == nil {
				return cand
			}
			continue
		}
		if p, err := exec.LookPath(cand); err == nil {
			return p
		}
	}
	return ""
}

func normalizeFences(text string) string {
	text = strings.ReplaceAll(text, "｀", "`")
	text = strings.ReplaceAll(text, "～", "~")
	return text
}

type mdListItem struct {
	indent  int
	tag     string // "ul" or "ol"
	isTask  bool
	checked bool
	html    string
}

type mdListBlock struct {
	tag    string
	indent int
	items  []*mdListNode
}

type mdListNode struct {
	isTask   bool
	checked  bool
	html     string
	children []*mdListBlock
}

func leadingIndent(line string) int {
	n := 0
	for _, ch := range line {
		switch ch {
		case ' ':
			n++
		case '\t':
			n += 2
		default:
			return n
		}
	}
	return n
}

func renderNestedList(items []mdListItem) string {
	if len(items) == 0 {
		return ""
	}
	root := &mdListBlock{tag: items[0].tag, indent: items[0].indent}
	stack := []*mdListBlock{root}

	for _, it := range items {
		for len(stack) > 1 && it.indent < stack[len(stack)-1].indent {
			stack = stack[:len(stack)-1]
		}
		top := stack[len(stack)-1]
		if it.indent > top.indent && len(top.items) > 0 {
			child := &mdListBlock{tag: it.tag, indent: it.indent}
			parent := top.items[len(top.items)-1]
			parent.children = append(parent.children, child)
			stack = append(stack, child)
			top = child
		} else if it.indent == top.indent && it.tag != top.tag && len(stack) > 1 {
			stack = stack[:len(stack)-1]
			parentBlock := stack[len(stack)-1]
			if len(parentBlock.items) > 0 {
				child := &mdListBlock{tag: it.tag, indent: it.indent}
				parent := parentBlock.items[len(parentBlock.items)-1]
				parent.children = append(parent.children, child)
				stack = append(stack, child)
				top = child
			} else {
				top = parentBlock
			}
		}
		top.items = append(top.items, &mdListNode{
			isTask:  it.isTask,
			checked: it.checked,
			html:    it.html,
		})
	}
	return renderListBlock(root)
}

func renderListBlock(b *mdListBlock) string {
	allTasks := b.tag == "ul" && len(b.items) > 0
	if allTasks {
		for _, item := range b.items {
			if !item.isTask {
				allTasks = false
				break
			}
		}
	}
	var out strings.Builder
	if allTasks {
		out.WriteString(`<ul class="task-list">`)
	} else {
		out.WriteString("<" + b.tag + ">")
	}
	for _, item := range b.items {
		if item.isTask {
			if item.checked {
				out.WriteString(`<li class="task-item is-done"><span class="task-box" aria-hidden="true"><svg viewBox="0 0 12 12" fill="none"><path d="M2.3 6.3L4.8 8.8L9.7 3.4" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/></svg></span><div class="task-body"><span class="task-text">`)
			} else {
				out.WriteString(`<li class="task-item"><span class="task-box" aria-hidden="true"></span><div class="task-body"><span class="task-text">`)
			}
			out.WriteString(item.html)
			out.WriteString(`</span>`)
			for _, child := range item.children {
				out.WriteString(renderListBlock(child))
			}
			out.WriteString(`</div></li>`)
		} else {
			out.WriteString("<li>")
			out.WriteString(item.html)
			for _, child := range item.children {
				out.WriteString(renderListBlock(child))
			}
			out.WriteString("</li>")
		}
	}
	out.WriteString("</" + b.tag + ">")
	return out.String()
}

func renderMarkdownBody(content string) string {
	var blocks []string
	var para []string
	var listItems []mdListItem
	var tableLines []string
	var codeLines []string
	codeLang := ""
	inCode := false
	quoteOpen := false

	flushPara := func() {
		if len(para) == 0 {
			return
		}
		rendered := make([]string, len(para))
		for i, l := range para {
			rendered[i] = renderInline(l)
		}
		blocks = append(blocks, "<p>"+strings.Join(rendered, "<br>")+"</p>")
		para = nil
	}
	flushList := func() {
		if len(listItems) == 0 {
			return
		}
		blocks = append(blocks, renderNestedList(listItems))
		listItems = nil
	}
	flushCode := func() {
		if len(codeLines) == 0 {
			codeLang = ""
			return
		}
		langBadge := ""
		if codeLang != "" {
			langBadge = fmt.Sprintf(`<span class="code-lang">%s</span>`, html.EscapeString(codeLang))
		}
		blocks = append(blocks, fmt.Sprintf(
			`<figure class="code-block"><div class="code-head"><span class="code-dots"><i></i><i></i><i></i></span>%s</div><pre><code>%s</code></pre></figure>`,
			langBadge, highlightCodeHTML(strings.Join(codeLines, "\n"), codeLang),
		))
		codeLines = nil
		codeLang = ""
	}
	flushTable := func() {
		if len(tableLines) == 0 {
			return
		}
		if len(tableLines) < 2 || !isTableSep(tableLines[1]) {
			for _, l := range tableLines {
				blocks = append(blocks, "<p>"+renderInline(l)+"</p>")
			}
			tableLines = nil
			return
		}
		headers := splitTableRow(tableLines[0])
		aligns := tableAlignments(tableLines[1])
		cols := len(headers)
		var rows [][]string
		for _, rline := range tableLines[2:] {
			cells := splitTableRow(rline)
			if len(cells) > cols {
				cols = len(cells)
			}
			rows = append(rows, cells)
		}
		var b strings.Builder
		b.WriteString("<table><thead><tr>")
		for i := 0; i < cols; i++ {
			val := ""
			if i < len(headers) {
				val = headers[i]
			}
			b.WriteString(tableCell("th", val, alignAt(aligns, i)))
		}
		b.WriteString("</tr></thead><tbody>")
		for _, row := range rows {
			b.WriteString("<tr>")
			for i := 0; i < cols; i++ {
				val := ""
				if i < len(row) {
					val = row[i]
				}
				b.WriteString(tableCell("td", val, alignAt(aligns, i)))
			}
			b.WriteString("</tr>")
		}
		b.WriteString("</tbody></table>")
		blocks = append(blocks, b.String())
		tableLines = nil
	}

	for _, raw := range strings.Split(strings.TrimSpace(content), "\n") {
		line := strings.TrimRight(raw, " \t\r")
		wasQuote := quoteOpen
		quoteOpen = false

		if m := mdFenceRe.FindStringSubmatch(line); m != nil {
			flushTable()
			flushPara()
			flushList()
			if inCode {
				flushCode()
			} else {
				fields := strings.Fields(strings.TrimSpace(m[2]))
				if len(fields) > 0 {
					codeLang = fields[0]
				}
			}
			inCode = !inCode
			continue
		}
		if inCode {
			codeLines = append(codeLines, line)
			continue
		}
		clean := strings.TrimSpace(line)
		if clean == "" {
			flushTable()
			flushPara()
			flushList()
			continue
		}
		if mdHRRe.MatchString(clean) {
			flushTable()
			flushPara()
			flushList()
			blocks = append(blocks, "<hr>")
			continue
		}
		if m := mdHeadingRe.FindStringSubmatch(clean); m != nil {
			flushTable()
			flushPara()
			flushList()
			lvl := len(m[1]) + 1
			if lvl > 4 {
				lvl = 4
			}
			blocks = append(blocks, fmt.Sprintf("<h%d>%s</h%d>", lvl, renderInline(m[2]), lvl))
			continue
		}
		if m := mdQuoteRe.FindStringSubmatch(clean); m != nil {
			flushTable()
			flushPara()
			flushList()
			q := renderInline(m[1])
			if wasQuote && len(blocks) > 0 && strings.HasSuffix(blocks[len(blocks)-1], "</blockquote>") {
				blocks[len(blocks)-1] = strings.TrimSuffix(blocks[len(blocks)-1], "</blockquote>") + "<br>" + q + "</blockquote>"
			} else {
				blocks = append(blocks, "<blockquote>"+q+"</blockquote>")
			}
			quoteOpen = true
			continue
		}
		if m := mdOrderedRe.FindStringSubmatch(clean); m != nil {
			flushTable()
			flushPara()
			indent := leadingIndent(line)
			if len(listItems) > 0 && indent <= listItems[0].indent && listItems[0].tag != "ol" {
				flushList()
			}
			listItems = append(listItems, mdListItem{
				indent: indent,
				tag:    "ol",
				html:   renderInline(m[1]),
			})
			continue
		}
		if m := mdBulletRe.FindStringSubmatch(clean); m != nil {
			flushTable()
			flushPara()
			indent := leadingIndent(line)
			if len(listItems) > 0 && indent <= listItems[0].indent && listItems[0].tag != "ul" {
				flushList()
			}
			item := mdListItem{
				indent: indent,
				tag:    "ul",
			}
			if tm := mdTaskRe.FindStringSubmatch(m[1]); tm != nil {
				item.isTask = true
				item.checked = tm[1] == "x" || tm[1] == "X"
				item.html = renderInline(tm[2])
			} else {
				item.html = renderInline(m[1])
			}
			listItems = append(listItems, item)
			continue
		}
		flushList()
		if strings.Count(clean, "|") >= 2 {
			flushPara()
			tableLines = append(tableLines, clean)
		} else {
			flushTable()
			para = append(para, line)
		}
	}
	if inCode {
		flushCode()
	}
	flushTable()
	flushPara()
	flushList()
	return strings.Join(blocks, "")
}

func renderInline(line string) string {
	var codeTokens []string
	masked := inlineCodeRe.ReplaceAllStringFunc(line, func(m string) string {
		inner := strings.TrimSuffix(strings.TrimPrefix(m, "`"), "`")
		idx := len(codeTokens)
		codeTokens = append(codeTokens, "<code>"+html.EscapeString(inner)+"</code>")
		return fmt.Sprintf("\x00CODE%d\x00", idx)
	})

	escaped := html.EscapeString(masked)
	escaped = inlineLinkRe.ReplaceAllString(escaped, `<a href="$2">$1</a>`)
	escaped = inlineBoldItalicRe.ReplaceAllStringFunc(escaped, func(m string) string {
		if strings.HasPrefix(m, "***") {
			return "<strong><em>" + strings.TrimSuffix(strings.TrimPrefix(m, "***"), "***") + "</em></strong>"
		}
		return "<strong><em>" + strings.TrimSuffix(strings.TrimPrefix(m, "___"), "___") + "</em></strong>"
	})
	escaped = inlineBoldRe.ReplaceAllStringFunc(escaped, func(m string) string {
		if strings.HasPrefix(m, "**") {
			return "<strong>" + strings.TrimSuffix(strings.TrimPrefix(m, "**"), "**") + "</strong>"
		}
		return "<strong>" + strings.TrimSuffix(strings.TrimPrefix(m, "__"), "__") + "</strong>"
	})
	escaped = inlineStrikeRe.ReplaceAllString(escaped, "<del>$1</del>")
	escaped = inlineItalicRe.ReplaceAllString(escaped, "<em>$1</em>")

	for i, tok := range codeTokens {
		escaped = strings.ReplaceAll(escaped, fmt.Sprintf("\x00CODE%d\x00", i), tok)
	}
	return escaped
}

func splitTableRow(line string) []string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "|")
	s = strings.TrimSuffix(s, "|")
	raw := strings.Split(s, "|")
	out := make([]string, len(raw))
	for i, c := range raw {
		out[i] = strings.TrimSpace(c)
	}
	return out
}

func isTableSep(line string) bool {
	cells := splitTableRow(line)
	if len(cells) == 0 {
		return false
	}
	for _, c := range cells {
		if !mdTableSepCell.MatchString(strings.TrimSpace(c)) {
			return false
		}
	}
	return true
}

func tableAlignments(line string) []string {
	cells := splitTableRow(line)
	aligns := make([]string, len(cells))
	for i, c := range cells {
		c = strings.TrimSpace(c)
		left := strings.HasPrefix(c, ":")
		right := strings.HasSuffix(c, ":")
		switch {
		case left && right:
			aligns[i] = "center"
		case right:
			aligns[i] = "right"
		default:
			aligns[i] = "left"
		}
	}
	return aligns
}

func alignAt(aligns []string, idx int) string {
	if idx >= 0 && idx < len(aligns) {
		return aligns[idx]
	}
	return "left"
}

func tableCell(tag, val, align string) string {
	style := ""
	if align == "center" || align == "right" {
		style = fmt.Sprintf(` style="text-align:%s"`, align)
	}
	return fmt.Sprintf("<%s%s>%s</%s>", tag, style, renderInline(val), tag)
}
