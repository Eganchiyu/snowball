package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"snowball/internal/config"
	"snowball/internal/core"
	"snowball/internal/llm"
)

var (
	tavilySearchURL = "https://api.tavily.com/search"
	githubAPIBase   = "https://api.github.com"
	githubRawBase   = "https://raw.githubusercontent.com"
	ddgHTMLBase     = "https://html.duckduckgo.com/html/"

	htmlCommentRe = regexp.MustCompile(`(?is)<!--.*?-->`)
	scriptStyleRe = regexp.MustCompile(`(?is)<(script|style|noscript|svg)[^>]*>.*?</(script|style|noscript|svg)>`)
	blockBreakRe  = regexp.MustCompile(`(?i)</?(p|div|br|li|tr|h[1-6]|section|article|header|footer|blockquote|pre|hr)[^>]*>`)
	htmlTagRe     = regexp.MustCompile(`<[^>]+>`)
	multiSpaceRe  = regexp.MustCompile(`[ \t\r]+`)
	multiNewline  = regexp.MustCompile(`\n{3,}`)
	githubRepoRe  = regexp.MustCompile(`^https?://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/?$`)
	ddgLinkRe     = regexp.MustCompile(`(?is)<a[^>]*class="[^"]*result__a[^"]*"[^>]*href="([^"]+)"[^>]*>(.*?)</a>`)
	ddgSnippetRe  = regexp.MustCompile(`(?is)<a[^>]*class="[^"]*result__snippet[^"]*"[^>]*>(.*?)</a>|<div[^>]*class="[^"]*result__snippet[^"]*"[^>]*>(.*?)</div>`)
)

func buildWebHTTPClient(cfg config.WebConfig) *http.Client {
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if proxyStr := strings.TrimSpace(cfg.ProxyURL); proxyStr != "" {
		if pu, err := url.Parse(proxyStr); err == nil {
			tr.Proxy = http.ProxyURL(pu)
		}
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}
}

// ---------------------------------------------------------------------------
// web_search (Tavily primary -> SearXNG JSON -> DuckDuckGo HTML fallback)
// ---------------------------------------------------------------------------

type webSearchTool struct{}

func (*webSearchTool) ConcurrentSafe() bool { return true }

func (*webSearchTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "web_search",
			Description: "在互联网上实时搜索最新资讯、资料、文档或事实，返回快速摘要、标题、链接与正文片段。支持单条 query，或用 queries 一次并发搜索最多 4 个关键词。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{
						"type":        "string",
						"description": "单条搜索关键词（与 queries 二选一）。",
					},
					"queries": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "可选：一次并发搜索多个关键词（最多 4 条），比连续多轮搜快得多。",
					},
					"topic": map[string]any{
						"type":        "string",
						"enum":        []string{"general", "news"},
						"description": "可选：搜索主题，general（默认综合）或 news（近期新闻）。",
					},
					"days": map[string]any{
						"type":        "integer",
						"description": "可选：topic=news 时限定最近 N 天（如 3、7）。",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "每条搜索返回结果条数（默认 6，最大 10）。",
					},
				},
			},
		},
	}
}

type searchHit struct {
	Title   string
	URL     string
	Snippet string
}

func (*webSearchTool) Execute(ctx context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	var args struct {
		Query   string   `json:"query"`
		Queries []string `json:"queries"`
		Topic   string   `json:"topic"`
		Days    int      `json:"days"`
		Limit   int      `json:"limit"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}

	var qs []string
	if q := strings.TrimSpace(args.Query); q != "" {
		qs = append(qs, q)
	}
	for _, q := range args.Queries {
		if q = strings.TrimSpace(q); q != "" {
			qs = append(qs, q)
		}
	}
	if len(qs) == 0 {
		return core.ToolResult{Output: "query 或 queries 不能为空。", IsError: true}
	}
	if len(qs) > 4 {
		qs = qs[:4]
	}

	limit := args.Limit
	if limit <= 0 || limit > 10 {
		limit = 6
	}
	topic := strings.ToLower(strings.TrimSpace(args.Topic))
	if topic != "news" {
		topic = "general"
	}

	webCfg := tc.Engine.Config.Web
	client := buildWebHTTPClient(webCfg)
	reqCtx, cancel := context.WithTimeout(ctx, client.Timeout+5*time.Second)
	defer cancel()

	runOne := func(q string) (string, []searchHit, string, error) {
		var errs []string
		if key := strings.TrimSpace(webCfg.TavilyAPIKey); key != "" {
			ans, hits, err := searchTavily(reqCtx, client, key, q, topic, args.Days, limit)
			if err == nil {
				return ans, hits, "tavily", nil
			}
			errs = append(errs, "tavily: "+err.Error())
		}
		if ep := strings.TrimSpace(webCfg.SearchEndpoint); ep != "" {
			hits, err := searchSearXNG(reqCtx, client, ep, q, limit)
			if err == nil {
				return "", hits, "searxng", nil
			}
			errs = append(errs, "searxng: "+err.Error())
		}
		hits, err := searchDuckDuckGoHTML(reqCtx, client, q, limit)
		if err == nil {
			return "", hits, "duckduckgo", nil
		}
		errs = append(errs, "duckduckgo: "+err.Error())
		return "", nil, "", fmt.Errorf("%s", strings.Join(errs, "; "))
	}

	formatResult := func(answer string, hits []searchHit, engine string) string {
		var lines []string
		if strings.TrimSpace(answer) != "" {
			lines = append(lines, "【快速摘要】"+strings.TrimSpace(answer))
		}
		for i, h := range hits {
			entry := fmt.Sprintf("%d. %s\n   %s", i+1, h.Title, h.URL)
			if h.Snippet != "" {
				entry += "\n   " + h.Snippet
			}
			lines = append(lines, entry)
		}
		if len(lines) == 0 {
			return fmt.Sprintf("（%s）没有搜到直接匹配的结果，可以换个关键词试试。", engine)
		}
		return strings.Join(lines, "\n")
	}

	if len(qs) == 1 {
		ans, hits, engName, err := runOne(qs[0])
		if err != nil {
			return core.ToolResult{Output: "搜索失败: " + err.Error(), IsError: true}
		}
		tc.ToolFoldNotes = append(tc.ToolFoldNotes, fmt.Sprintf("[联网搜索(%s): %s]", engName, qs[0]))
		return core.ToolResult{Output: formatResult(ans, hits, engName)}
	}

	sections := make([]string, len(qs))
	var wg sync.WaitGroup
	for i, q := range qs {
		idx, query := i, q
		wg.Add(1)
		go func() {
			defer wg.Done()
			ans, hits, engName, err := runOne(query)
			if err != nil {
				sections[idx] = fmt.Sprintf("### 搜索：%s\n搜索失败: %v", query, err)
				return
			}
			sections[idx] = fmt.Sprintf("### 搜索：%s\n%s", query, formatResult(ans, hits, engName))
		}()
	}
	wg.Wait()
	tc.ToolFoldNotes = append(tc.ToolFoldNotes, fmt.Sprintf("[并发联网搜索 %d 条: %s]", len(qs), strings.Join(qs, " / ")))
	return core.ToolResult{Output: strings.Join(sections, "\n\n")}
}

func searchTavily(ctx context.Context, client *http.Client, apiKey, query, topic string, days, limit int) (string, []searchHit, error) {
	if limit <= 0 {
		limit = 6
	}
	if limit > 10 {
		limit = 10
	}
	reqBody := map[string]any{
		"api_key":        apiKey,
		"query":          query,
		"topic":          topic,
		"search_depth":   "basic",
		"max_results":    limit,
		"include_answer": true,
	}
	if topic == "news" && days > 0 {
		reqBody["days"] = days
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return "", nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tavilySearchURL, bytes.NewReader(payload))
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var doc struct {
		Answer  string `json:"answer"`
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&doc); err != nil {
		return "", nil, err
	}
	hits := make([]searchHit, 0, len(doc.Results))
	for _, r := range doc.Results {
		if len(hits) >= limit {
			break
		}
		snippet := strings.TrimSpace(multiSpaceRe.ReplaceAllString(r.Content, " "))
		if rs := []rune(snippet); len(rs) > 500 {
			snippet = string(rs[:500]) + "…"
		}
		hits = append(hits, searchHit{
			Title:   strings.TrimSpace(r.Title),
			URL:     strings.TrimSpace(r.URL),
			Snippet: snippet,
		})
	}
	answer := strings.TrimSpace(multiSpaceRe.ReplaceAllString(doc.Answer, " "))
	return answer, hits, nil
}

func searchSearXNG(ctx context.Context, client *http.Client, endpoint, query string, limit int) ([]searchHit, error) {
	u := strings.TrimRight(endpoint, "/") + "/search?format=json&q=" + url.QueryEscape(query)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var doc struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&doc); err != nil {
		return nil, err
	}
	hits := make([]searchHit, 0, len(doc.Results))
	for _, r := range doc.Results {
		if len(hits) >= limit {
			break
		}
		hits = append(hits, searchHit{
			Title:   strings.TrimSpace(r.Title),
			URL:     strings.TrimSpace(r.URL),
			Snippet: strings.TrimSpace(multiSpaceRe.ReplaceAllString(r.Content, " ")),
		})
	}
	return hits, nil
}

func searchDuckDuckGoHTML(ctx context.Context, client *http.Client, query string, limit int) ([]searchHit, error) {
	u := ddgHTMLBase + "?q=" + url.QueryEscape(query)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return nil, err
	}
	return ParseDuckDuckGoHTML(string(raw), limit), nil
}

// ParseDuckDuckGoHTML extracts search results from DuckDuckGo's HTML search page.
func ParseDuckDuckGoHTML(page string, limit int) []searchHit {
	linkMatches := ddgLinkRe.FindAllStringSubmatch(page, limit)
	snipMatches := ddgSnippetRe.FindAllStringSubmatch(page, limit)
	hits := make([]searchHit, 0, len(linkMatches))
	for i, m := range linkMatches {
		href := html.UnescapeString(m[1])
		if parsed, err := url.Parse(href); err == nil {
			if uddg := parsed.Query().Get("uddg"); uddg != "" {
				href = uddg
			}
		}
		title := stripHTMLInline(m[2])
		snippet := ""
		if i < len(snipMatches) {
			rawSnip := snipMatches[i][1]
			if rawSnip == "" {
				rawSnip = snipMatches[i][2]
			}
			snippet = stripHTMLInline(rawSnip)
		}
		if title != "" && href != "" {
			hits = append(hits, searchHit{Title: title, URL: href, Snippet: snippet})
		}
	}
	return hits
}

func stripHTMLInline(s string) string {
	s = htmlTagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	return strings.TrimSpace(multiSpaceRe.ReplaceAllString(s, " "))
}

// CleanHTMLToText strips scripts/styles/comments and extracts readable line-structured text.
func CleanHTMLToText(raw string) string {
	s := htmlCommentRe.ReplaceAllString(raw, " ")
	s = scriptStyleRe.ReplaceAllString(s, " ")
	s = blockBreakRe.ReplaceAllString(s, "\n")
	s = htmlTagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	lines := strings.Split(s, "\n")
	var cleaned []string
	for _, line := range lines {
		line = strings.TrimSpace(multiSpaceRe.ReplaceAllString(line, " "))
		if line != "" {
			cleaned = append(cleaned, line)
		}
	}
	out := strings.Join(cleaned, "\n")
	out = multiNewline.ReplaceAllString(out, "\n\n")
	return strings.TrimSpace(out)
}

// ---------------------------------------------------------------------------
// web_fetch (Fast-path GitHub repo metadata+README / general HTML & API text)
// ---------------------------------------------------------------------------

type webFetchTool struct{}

func (*webFetchTool) ConcurrentSafe() bool { return true }

func (*webFetchTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "web_fetch",
			Description: "直接抓取一个网页或 API 的文本内容（自动清理 HTML 脚本和标签，GitHub 仓库链接走元数据+README 快速通道；适合读文章、看文档、查接口）。若目标网页依赖前端动态渲染，可改用 browser 工具组。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"url": map[string]any{
						"type":        "string",
						"description": "http:// 或 https:// 网址。",
					},
					"max_chars": map[string]any{
						"type":        "integer",
						"description": "最大返回字符数（默认 12000，最大 24000）。",
					},
					"offset": map[string]any{
						"type":        "integer",
						"description": "可选：字符起始偏移量（用于分页继续阅读长网页）。",
					},
				},
				"required": []string{"url"},
			},
		},
	}
}

func (*webFetchTool) Execute(ctx context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	var args struct {
		URL      string `json:"url"`
		MaxChars int    `json:"max_chars"`
		Offset   int    `json:"offset"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return core.ToolResult{Output: "参数解析失败: " + err.Error(), IsError: true}
	}
	u := strings.TrimSpace(args.URL)
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return core.ToolResult{Output: "仅支持 http:// 或 https:// 网址。", IsError: true}
	}
	limit := args.MaxChars
	if limit <= 0 || limit > 24000 {
		limit = 12000
	}
	offset := args.Offset
	if offset < 0 {
		offset = 0
	}

	client := buildWebHTTPClient(tc.Engine.Config.Web)
	if m := githubRepoRe.FindStringSubmatch(u); len(m) == 3 {
		if out, ok := fetchGitHubRepoFast(ctx, client, m[1], strings.TrimSuffix(m[2], ".git"), offset, limit); ok {
			tc.ToolFoldNotes = append(tc.ToolFoldNotes, fmt.Sprintf("[读取 GitHub: %s/%s]", m[1], strings.TrimSuffix(m[2], ".git")))
			return core.ToolResult{Output: out}
		}
	}

	reqCtx, cancel := context.WithTimeout(ctx, client.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return core.ToolResult{Output: "构造请求失败: " + err.Error(), IsError: true}
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/json,text/plain;q=0.9,*/*;q=0.8")
	resp, err := client.Do(req)
	if err != nil {
		return core.ToolResult{Output: "抓取失败: " + err.Error(), IsError: true}
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if err != nil {
		return core.ToolResult{Output: "读取响应失败: " + err.Error(), IsError: true}
	}
	text := string(bodyBytes)
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	prefix := strings.ToLower(text[:min(len(text), 256)])
	isHTML := strings.Contains(ct, "text/html") || strings.Contains(prefix, "<!doctype html") || strings.Contains(prefix, "<html")
	if isHTML {
		text = CleanHTMLToText(text)
	} else {
		text = strings.TrimSpace(text)
	}

	page, totalRunes, truncated := sliceRunesWindow(text, offset, limit)
	var out strings.Builder
	out.WriteString(fmt.Sprintf("HTTP %d | %s\n", resp.StatusCode, u))
	out.WriteString(page)
	if truncated {
		out.WriteString(fmt.Sprintf("\n...(共 %d 字，当前显示 %d~%d；可传 offset=%d 继续读)",
			totalRunes, offset, offset+len([]rune(page)), offset+len([]rune(page))))
	}
	if isHTML && resp.StatusCode >= 200 && resp.StatusCode < 300 && totalRunes < 80 {
		out.WriteString("\n（提示：页面静态正文很少，可能是前端 JS 渲染站点；如需查看完整内容可调用 load_tools(groups=[\"browser\"]) 用真实浏览器打开。）")
	}
	tc.ToolFoldNotes = append(tc.ToolFoldNotes, fmt.Sprintf("[抓取网页: %s]", u))
	return core.ToolResult{Output: out.String()}
}

func fetchGitHubRepoFast(ctx context.Context, client *http.Client, owner, repo string, offset, limit int) (string, bool) {
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	var metaSummary string
	var readmeText string
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, fmt.Sprintf("%s/repos/%s/%s", githubAPIBase, owner, repo), nil)
		if err != nil {
			return
		}
		req.Header.Set("User-Agent", "Snowball/1.0")
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := client.Do(req)
		if err != nil || resp.StatusCode >= 400 {
			if resp != nil {
				resp.Body.Close()
			}
			return
		}
		defer resp.Body.Close()
		var meta struct {
			FullName    string   `json:"full_name"`
			Description string   `json:"description"`
			Language    string   `json:"language"`
			Stars       int      `json:"stargazers_count"`
			Topics      []string `json:"topics"`
			PushedAt    string   `json:"pushed_at"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 128*1024)).Decode(&meta) == nil && meta.FullName != "" {
			metaSummary = fmt.Sprintf("GitHub Repo: %s | Stars: %d | Language: %s | Updated: %s\nDescription: %s",
				meta.FullName, meta.Stars, meta.Language, meta.PushedAt, meta.Description)
			if len(meta.Topics) > 0 {
				metaSummary += "\nTopics: " + strings.Join(meta.Topics, ", ")
			}
		}
	}()
	go func() {
		defer wg.Done()
		for _, fname := range []string{"README.md", "readme.md"} {
			req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, fmt.Sprintf("%s/%s/%s/HEAD/%s", githubRawBase, owner, repo, fname), nil)
			if err != nil {
				continue
			}
			req.Header.Set("User-Agent", "Snowball/1.0")
			resp, err := client.Do(req)
			if err != nil {
				continue
			}
			raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
			resp.Body.Close()
			if rerr == nil && resp.StatusCode == http.StatusOK && len(raw) > 0 {
				readmeText = strings.TrimSpace(string(raw))
				return
			}
		}
	}()
	wg.Wait()

	if metaSummary == "" && readmeText == "" {
		return "", false
	}
	var combined strings.Builder
	if metaSummary != "" {
		combined.WriteString(metaSummary)
	}
	if readmeText != "" {
		if combined.Len() > 0 {
			combined.WriteString("\n\n--- README ---\n")
		}
		combined.WriteString(readmeText)
	}
	page, totalRunes, truncated := sliceRunesWindow(combined.String(), offset, limit)
	if truncated {
		page += fmt.Sprintf("\n...(共 %d 字，当前显示 %d~%d；可传 offset=%d 继续读)",
			totalRunes, offset, offset+len([]rune(page)), offset+len([]rune(page)))
	}
	return page, true
}

func sliceRunesWindow(s string, offset, limit int) (chunk string, total int, truncated bool) {
	rs := []rune(s)
	total = len(rs)
	if offset >= total {
		return "", total, false
	}
	end := offset + limit
	if end < total {
		return string(rs[offset:end]), total, true
	}
	return string(rs[offset:]), total, false
}
