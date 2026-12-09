package napcat

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestShouldRenderAsCardAndInlineMemes(t *testing.T) {
	if ShouldRenderAsCard("在的在的哥哥大人～今天吃什么呀") {
		t.Fatalf("ordinary casual bubble must NOT trigger card rendering")
	}
	if ShouldRenderAsCard("- 吃饭\n- 睡觉") {
		t.Fatalf("tiny 2-line casual list must NOT trigger card rendering")
	}
	if !ShouldRenderAsCard("- 第一条\n- 第二条\n- 第三条") {
		t.Fatalf("3-item list should trigger card rendering")
	}
	if !ShouldRenderAsCard("## 结论\n这里有一段总结") {
		t.Fatalf("heading should trigger card rendering")
	}
	if !ShouldRenderAsCard("看这段代码：\n```go\nfmt.Println(\"hi\")\n```") {
		t.Fatalf("fenced code should trigger card rendering")
	}
	if !ShouldRenderAsCard("| 列1 | 列2 |\n| --- | --- |\n| A | B |") {
		t.Fatalf("markdown table should trigger card rendering")
	}
	if !ShouldRenderAsCard(strings.Repeat("雪", 260)) {
		t.Fatalf("text over 240 runes should trigger card rendering")
	}

	clean, memes := extractInlineMemes("## 笔记\n内容 [MEME:开心]")
	if strings.Contains(clean, "[MEME:") || len(memes) != 1 || memes[0] != "开心" {
		t.Fatalf("unexpected inline meme extraction: clean=%q memes=%v", clean, memes)
	}
}

func TestSplitForwardNodes(t *testing.T) {
	lines := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		lines = append(lines, strings.Repeat("a", 60))
	}
	chunks := SplitForwardNodes(strings.Join(lines, "\n"), 200)
	if len(chunks) < 6 {
		t.Fatalf("expected >=6 chunks, got %d", len(chunks))
	}
	for _, c := range chunks {
		if len([]rune(c)) > 200 {
			t.Fatalf("chunk exceeded limit: %d", len([]rune(c)))
		}
	}
}

func TestRenderYukiCardHTML(t *testing.T) {
	md := "# 今日整理\n\n> 哥哥大人交代的要点\n\n- 第一条 **加粗**\n- 第二条 `inline_code`\n\n| 模块 | 状态 |\n| --- | :---: |\n| web_search | 完成 |\n\n```go\npackage main\nfunc main() { println(\"hello yuki\") }\n```"
	htmlOut := RenderYukiCardHTML("Yuki", md, time.Date(2026, 12, 9, 18, 45, 0, 0, time.UTC))

	for _, want := range []string{
		"YUKI'S NOTE",
		"初雪手账",
		"font-size: 20px",
		"<h2>今日整理</h2>",
		"<blockquote>哥哥大人交代的要点</blockquote>",
		"<table><thead>",
		`<figure class="code-block">`,
		`<span class="code-lang">go</span>`,
		"2026.12.09 · 18:45",
	} {
		if !strings.Contains(htmlOut, want) {
			t.Fatalf("rendered HTML missing %q", want)
		}
	}
}

func TestRenderYukiCardPNGSmoke(t *testing.T) {
	if os.Getenv("SNOWBALL_TEST_CARD_PNG") != "1" {
		t.Skip("set SNOWBALL_TEST_CARD_PNG=1 to run Playwright PNG smoke render")
	}
	md := "## 初雪小笔记\n\n哥哥大人，我把 **Snowball** 的联网搜索和文档直读接好啦～\n\n> 平时闲聊还是普通气泡，只有长文或代码块才会变成这张小卡片哦！\n\n| 工具 | 作用 |\n| --- | --- |\n| `web_search` | Tavily 并发联网搜索 |\n| `web_fetch` | 网页与 GitHub README 直读 |\n| `read_document` | PDF / Word / Excel / PPT 阅读 |\n\n```go\npackage snowball\n\nfunc Hello(name string) string {\n    return \"你好呀，\" + name + \"～\"\n}\n```"
	png, err := RenderYukiCardPNG(context.Background(), "", "Yuki", md, time.Now())
	if err != nil {
		t.Fatalf("RenderYukiCardPNG: %v", err)
	}
	if len(png) < 10*1024 || !bytes.HasPrefix(png, []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatalf("invalid PNG output: len=%d", len(png))
	}
}
