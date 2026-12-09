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
	mdFenceRe      = regexp.MustCompile("^\\s{0,3}([`~]{3,})([^\\r\\n]*)$")
	mdHeadingRe    = regexp.MustCompile(`^(#{1,6})\s+(.+)$`)
	mdQuoteRe      = regexp.MustCompile(`^>\s*(.*)$`)
	mdOrderedRe    = regexp.MustCompile(`^\d+[.)]\s+(.+)$`)
	mdBulletRe     = regexp.MustCompile(`^[-*+]\s+(.+)$`)
	mdHRRe         = regexp.MustCompile(`^(?:-{3,}|\*{3,}|_{3,}|—{2,}|－{3,})$`)
	mdTableSepCell = regexp.MustCompile(`^:?-{3,}:?$`)
	inlineCodeRe   = regexp.MustCompile("`([^`]+)`")
	inlineBoldRe   = regexp.MustCompile(`\*\*(.+?)\*\*|__(.+?)__`)
	inlineStrikeRe = regexp.MustCompile(`~~(.+?)~~`)
	inlineItalicRe = regexp.MustCompile(`\*([^*\n]+)\*`)
	inlineLinkRe   = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^)\s]+)\)`)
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
// bright winter-morning frost-sky & sakura-blush outer frame, crisp snow-white paper sheet,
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
    background: #eaf4ff;
    -webkit-font-smoothing: antialiased;
    text-rendering: optimizeLegibility;
  }
  #yuki-card {
    position: relative;
    width: 800px;
    padding: 30px 28px 30px;
    background:
      radial-gradient(circle at 90%% 7%%, rgba(186, 230, 253, 0.65) 0%%, rgba(186, 230, 253, 0.14) 32%%, transparent 58%%),
      radial-gradient(circle at 10%% 93%%, rgba(251, 207, 232, 0.52) 0%%, rgba(251, 207, 232, 0.12) 34%%, transparent 56%%),
      linear-gradient(150deg, #e7f3ff 0%%, #f3f7ff 48%%, #fff4f8 100%%);
    font-family: "Microsoft YaHei", "PingFang SC", "Noto Sans CJK SC", "WenQuanYi Zen Hei", system-ui, -apple-system, sans-serif;
    overflow: hidden;
  }
  .snow-deco-top {
    position: absolute;
    top: -30px;
    right: -24px;
    width: 190px;
    height: 190px;
    pointer-events: none;
    opacity: 0.36;
  }
  .snow-deco-bottom {
    position: absolute;
    bottom: -26px;
    left: -20px;
    width: 148px;
    height: 148px;
    pointer-events: none;
    opacity: 0.30;
  }
  .sheet {
    position: relative;
    background: #ffffff;
    border-radius: 22px;
    border: 1px solid rgba(147, 197, 253, 0.42);
    box-shadow:
      0 18px 42px rgba(74, 121, 186, 0.14),
      0 3px 10px rgba(74, 121, 186, 0.06);
    overflow: hidden;
  }
  .ribbon {
    height: 5px;
    width: 100%%;
    background: linear-gradient(90deg, #7dd3fc 0%%, #93c5fd 52%%, #f9a8d4 100%%);
  }
  .sheet-inner {
    padding: 26px 36px 24px;
  }
  .masthead {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding-bottom: 16px;
    margin-bottom: 22px;
    border-bottom: 1.5px dashed #dbe8f8;
  }
  .brand {
    display: flex;
    align-items: center;
    gap: 11px;
  }
  .emblem {
    width: 32px;
    height: 32px;
    flex-shrink: 0;
  }
  .brand-word {
    font-size: 16px;
    font-weight: 800;
    letter-spacing: 2.2px;
    color: #1e3a5f;
    text-transform: uppercase;
  }
  .persona-pill {
    display: inline-flex;
    align-items: center;
    padding: 3px 12px;
    border-radius: 999px;
    background: linear-gradient(135deg, #eff8ff 0%%, #fff1f7 100%%);
    border: 1px solid #d5e8fc;
    color: #2c5b96;
    font-size: 14px;
    font-weight: 700;
    letter-spacing: 0.5px;
  }
  .meta {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    padding: 4px 12px;
    border-radius: 999px;
    background: #f5f9ff;
    border: 1px solid #e2eefb;
    font-family: "Cascadia Mono", Consolas, "WenQuanYi Zen Hei Mono", ui-monospace, monospace;
    font-size: 13.5px;
    color: #5b7496;
    letter-spacing: 0.3px;
  }
  .meta-snow {
    color: #38bdf8;
    font-size: 14px;
  }
  .content {
    color: #243247;
    font-size: 20px;
    line-height: 1.82;
    word-break: break-word;
  }
  .content > *:first-child { margin-top: 0; }
  .content > *:last-child { margin-bottom: 0; }
  p { margin: 0 0 15px; }
  h2 {
    margin: 24px 0 13px;
    padding-left: 14px;
    border-left: 4.5px solid #60a5fa;
    border-image: linear-gradient(180deg, #38bdf8 0%%, #f472b6 100%%) 1;
    font-size: 24.5px;
    line-height: 1.4;
    color: #16263d;
    font-weight: 700;
  }
  h3 {
    margin: 20px 0 11px;
    font-size: 22px;
    line-height: 1.44;
    color: #1d3557;
    font-weight: 700;
  }
  h4 {
    margin: 16px 0 9px;
    font-size: 20.5px;
    line-height: 1.46;
    color: #2d4a6e;
    font-weight: 700;
  }
  strong {
    color: #132238;
    font-weight: 700;
    background: linear-gradient(transparent 66%%, rgba(125, 211, 252, 0.38) 66%%);
    padding: 0 3px;
    border-radius: 3px;
  }
  em {
    color: #4f6482;
    font-style: italic;
  }
  del {
    color: #94a3b8;
  }
  a {
    color: #2563eb;
    text-decoration: none;
    border-bottom: 1.5px solid rgba(56, 189, 248, 0.45);
  }
  code {
    font-family: "Cascadia Mono", Consolas, "WenQuanYi Zen Hei Mono", ui-monospace, monospace;
    font-size: 17px;
    background: #eef7ff;
    border: 1px solid #cfe6ff;
    color: #1d4ed8;
    padding: 1px 7px;
    border-radius: 7px;
  }
  blockquote {
    margin: 15px 0 17px;
    padding: 13px 18px;
    background: #fdf6fa;
    border-left: 4px solid #f472b6;
    border-radius: 0 14px 14px 0;
    color: #45556c;
  }
  ul, ol {
    margin: 9px 0 17px;
    padding-left: 26px;
  }
  li {
    margin: 7px 0;
  }
  ul li::marker {
    color: #38bdf8;
  }
  ol li::marker {
    color: #3b82f6;
    font-weight: 700;
  }
  hr {
    border: 0;
    height: 1.5px;
    margin: 22px 0;
    background: linear-gradient(90deg, transparent 0%%, #bae6fd 25%%, #f9a8d4 50%%, #bae6fd 75%%, transparent 100%%);
  }
  figure.code-block {
    margin: 16px 0 20px;
    border-radius: 16px;
    overflow: hidden;
    background: #1d273b;
    border: 1px solid #2e3d59;
    box-shadow: 0 10px 24px rgba(30, 48, 84, 0.14);
  }
  .code-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 9px 16px;
    background: #25324b;
    border-bottom: 1px solid #324262;
  }
  .code-dots {
    display: inline-flex;
    align-items: center;
    gap: 7px;
  }
  .code-dots i {
    display: inline-block;
    width: 9px;
    height: 9px;
    border-radius: 50%%;
  }
  .code-dots i:nth-child(1) { background: #f9a8d4; }
  .code-dots i:nth-child(2) { background: #fde68a; }
  .code-dots i:nth-child(3) { background: #7dd3fc; }
  .code-lang {
    font-family: "Cascadia Mono", Consolas, "WenQuanYi Zen Hei Mono", ui-monospace, monospace;
    font-size: 13px;
    color: #bae6fd;
    letter-spacing: 0.6px;
    text-transform: lowercase;
  }
  pre {
    margin: 0;
    padding: 15px 18px;
    color: #eef4ff;
    font-family: "Cascadia Mono", Consolas, "WenQuanYi Zen Hei Mono", ui-monospace, monospace;
    font-size: 16px;
    line-height: 1.65;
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
    border: 1px solid #d5e6f8;
    border-radius: 14px;
    overflow: hidden;
    table-layout: fixed;
    font-size: 17.5px;
    line-height: 1.58;
  }
  th, td {
    padding: 10px 13px;
    text-align: left;
    vertical-align: top;
    overflow-wrap: anywhere;
    border-bottom: 1px solid #e6f0fa;
  }
  th + th, td + td { border-left: 1px solid #e6f0fa; }
  tbody tr:last-child td { border-bottom: 0; }
  th {
    background: #eef6ff;
    color: #162a45;
    font-weight: 700;
  }
  tbody tr:nth-child(even) td { background: #f9fcff; }
  .colophon {
    display: flex;
    align-items: center;
    justify-content: space-between;
    margin-top: 24px;
    padding-top: 14px;
    border-top: 1.5px dashed #dbe8f8;
    font-size: 13.5px;
    color: #7c93b2;
    letter-spacing: 0.5px;
  }
  .colophon-right {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    color: #60a5fa;
    font-weight: 600;
  }
</style>
</head>
<body>
<article id="yuki-card">
  <svg class="snow-deco-top" viewBox="0 0 180 180" fill="none" aria-hidden="true">
    <g stroke="#7dd3fc" stroke-width="2" stroke-linecap="round">
      <line x1="90" y1="22" x2="90" y2="158"/>
      <line x1="31" y1="56" x2="149" y2="124"/>
      <line x1="149" y1="56" x2="31" y2="124"/>
      <path d="M78 36L90 48L102 36M78 144L90 132L102 144"/>
      <path d="M40 72L54 68L50 54M140 108L126 112L130 126"/>
      <path d="M130 54L126 68L140 72M50 126L54 112L40 108"/>
    </g>
    <circle cx="90" cy="90" r="10" fill="#fbcfe8" opacity="0.7"/>
  </svg>
  <svg class="snow-deco-bottom" viewBox="0 0 140 140" fill="none" aria-hidden="true">
    <g stroke="#f9a8d4" stroke-width="1.8" stroke-linecap="round">
      <line x1="70" y1="24" x2="70" y2="116"/>
      <line x1="30" y1="47" x2="110" y2="93"/>
      <line x1="110" y1="47" x2="30" y2="93"/>
    </g>
    <circle cx="70" cy="70" r="7" fill="#bae6fd" opacity="0.8"/>
  </svg>
  <div class="sheet">
    <div class="ribbon"></div>
    <div class="sheet-inner">
      <header class="masthead">
        <div class="brand">
          <svg class="emblem" viewBox="0 0 36 36" fill="none" aria-hidden="true">
            <rect x="2" y="2" width="32" height="32" rx="11" fill="#eff8ff" stroke="#bae6fd" stroke-width="1.4"/>
            <g stroke="#38bdf8" stroke-width="1.9" stroke-linecap="round">
              <line x1="18" y1="7" x2="18" y2="29"/>
              <line x1="8.5" y1="12.5" x2="27.5" y2="23.5"/>
              <line x1="27.5" y1="12.5" x2="8.5" y2="23.5"/>
            </g>
            <circle cx="18" cy="18" r="3.4" fill="#f472b6"/>
          </svg>
          <span class="brand-word">YUKI'S NOTE</span>
          <span class="persona-pill">%s · 雪球小笔记</span>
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

func renderMarkdownBody(content string) string {
	var blocks []string
	var para []string
	var listItems []string
	listTag := ""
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
		blocks = append(blocks, "<"+listTag+">"+strings.Join(listItems, "")+"</"+listTag+">")
		listItems = nil
		listTag = ""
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
			if listTag != "" && listTag != "ol" {
				flushList()
			}
			listTag = "ol"
			listItems = append(listItems, "<li>"+renderInline(m[1])+"</li>")
			continue
		}
		if m := mdBulletRe.FindStringSubmatch(clean); m != nil {
			flushTable()
			flushPara()
			if listTag != "" && listTag != "ul" {
				flushList()
			}
			listTag = "ul"
			listItems = append(listItems, "<li>"+renderInline(m[1])+"</li>")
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
