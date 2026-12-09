package tools

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"snowball/internal/core"
	"snowball/internal/llm"
)

// ---------------------------------------------------------------------------
// read_document (PDF via poppler pdftotext + pure-Go DOCX / XLSX / PPTX / HTML / Text)
// ---------------------------------------------------------------------------

type readDocumentTool struct{}

func (*readDocumentTool) ConcurrentSafe() bool { return true }

func (*readDocumentTool) Definition() llm.ToolDefinition {
	return llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        "read_document",
			Description: "直接解析并阅读本地文档或下载下来的群文件（支持 PDF、Word .docx、Excel .xlsx、PPT .pptx、HTML、Markdown、CSV、JSON、YAML、代码与纯文本），支持按页码或字符偏移量分页查看。",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{
						"type":        "string",
						"description": "文档路径（支持绝对路径、~/ 开头，或 workspace 相对路径如 group_files/report.pdf）。",
					},
					"start_page": map[string]any{
						"type":        "integer",
						"description": "可选：PDF / PPT 起始页码（从 1 开始）。",
					},
					"end_page": map[string]any{
						"type":        "integer",
						"description": "可选：PDF / PPT 结束页码（含）。",
					},
					"offset": map[string]any{
						"type":        "integer",
						"description": "可选：字符起始偏移量（用于分页继续阅读超长文档）。",
					},
					"max_chars": map[string]any{
						"type":        "integer",
						"description": "最大返回字符数（默认 12000，最大 24000）。",
					},
				},
				"required": []string{"path"},
			},
		},
	}
}

func (*readDocumentTool) Execute(ctx context.Context, tc *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	var args struct {
		Path      string `json:"path"`
		StartPage int    `json:"start_page"`
		EndPage   int    `json:"end_page"`
		Offset    int    `json:"offset"`
		MaxChars  int    `json:"max_chars"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Path) == "" {
		return core.ToolResult{Output: "path 不能为空。", IsError: true}
	}

	full, err := resolveDocumentPath(tc.Engine.Config.SeedDir, tc.Engine.Config.Maid.WorkspaceDir, args.Path)
	if err != nil {
		return core.ToolResult{Output: err.Error(), IsError: true}
	}

	limit := args.MaxChars
	if limit <= 0 || limit > 24000 {
		limit = 12000
	}
	offset := args.Offset
	if offset < 0 {
		offset = 0
	}

	ext := strings.ToLower(filepath.Ext(full))
	var text string
	switch ext {
	case ".pdf":
		text, err = extractPDFText(ctx, full, args.StartPage, args.EndPage)
	case ".docx":
		text, err = extractDOCXText(full)
	case ".xlsx":
		text, err = extractXLSXText(full)
	case ".pptx":
		text, err = extractPPTXText(full, args.StartPage, args.EndPage)
	case ".html", ".htm":
		b, rerr := readFileBounded(full, 4*1024*1024)
		if rerr != nil {
			err = rerr
		} else {
			text = CleanHTMLToText(string(b))
		}
	default:
		b, rerr := readFileBounded(full, 4*1024*1024)
		if rerr != nil {
			err = rerr
		} else if looksBinary(b) {
			return core.ToolResult{
				Output:  fmt.Sprintf("文件 %s 是二进制格式（%s），无法按纯文本直读。", filepath.Base(full), ext),
				IsError: true,
			}
		} else {
			text = string(b)
		}
	}
	if err != nil {
		return core.ToolResult{Output: "文档解析失败: " + err.Error(), IsError: true}
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return core.ToolResult{Output: "（文档中未提取到可读文字；若是纯扫描版图片 PDF，可先转为图片再查看。）"}
	}

	page, totalRunes, truncated := sliceRunesWindow(text, offset, limit)
	if page == "" && offset > 0 {
		return core.ToolResult{Output: fmt.Sprintf("offset=%d 超出文档总长度（共 %d 字）。", offset, totalRunes)}
	}
	if truncated {
		page += fmt.Sprintf("\n...(文档共 %d 字，当前显示 %d~%d；可传 offset=%d 或 start_page/end_page 继续读)",
			totalRunes, offset, offset+len([]rune(page)), offset+len([]rune(page)))
	}
	tc.ToolFoldNotes = append(tc.ToolFoldNotes, fmt.Sprintf("[阅读文档: %s]", filepath.Base(full)))
	return core.ToolResult{Output: page}
}

func resolveDocumentPath(seedDir, workspaceDir, raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", fmt.Errorf("文件路径不能为空")
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				p = home
			} else {
				p = filepath.Join(home, p[2:])
			}
		}
	}

	var candidates []string
	if filepath.IsAbs(p) {
		candidates = append(candidates, p)
	} else {
		if strings.TrimSpace(workspaceDir) != "" {
			candidates = append(candidates, filepath.Join(workspaceDir, p))
		}
		if strings.TrimSpace(seedDir) != "" {
			base := filepath.Dir(seedDir)
			candidates = append(candidates,
				filepath.Join(base, "workspace", p),
				filepath.Join(base, "workspace", "group_files", p),
				filepath.Join(seedDir, "media_cache", p),
				filepath.Join(base, p),
			)
		}
		candidates = append(candidates, p)
	}

	var resolved string
	for _, cand := range candidates {
		abs, err := filepath.Abs(cand)
		if err != nil {
			continue
		}
		info, err := os.Stat(abs)
		if err == nil && !info.IsDir() {
			resolved = abs
			break
		}
	}
	if resolved == "" {
		return "", fmt.Errorf("未找到可读文件: %s", raw)
	}
	if isBlockedSecretPath(resolved) {
		return "", fmt.Errorf("安全策略禁止通过 read_document 读取敏感密钥文件: %s", filepath.Base(resolved))
	}
	return resolved, nil
}

func isBlockedSecretPath(absPath string) bool {
	norm := filepath.ToSlash(filepath.Clean(absPath))
	lower := strings.ToLower(norm)
	base := strings.ToLower(filepath.Base(absPath))
	if strings.Contains(lower, "/.ssh/") || strings.HasPrefix(lower, "/etc/shadow") || strings.HasPrefix(lower, "/etc/gshadow") {
		return true
	}
	if base == ".env" || strings.HasPrefix(base, ".env.") || base == "config.yaml" || base == "config.local.yaml" {
		return true
	}
	return false
}

func readFileBounded(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxBytes))
}

func looksBinary(b []byte) bool {
	check := b
	if len(check) > 4096 {
		check = check[:4096]
	}
	if len(check) == 0 {
		return false
	}
	nulCount := 0
	for _, c := range check {
		if c == 0 {
			nulCount++
		}
	}
	return nulCount > 0
}

var pdfPagesRe = regexp.MustCompile(`(?m)^Pages:\s+(\d+)`)

func extractPDFText(ctx context.Context, path string, startPage, endPage int) (string, error) {
	if pdftotextBin, err := exec.LookPath("pdftotext"); err == nil {
		return extractPDFViaPoppler(ctx, pdftotextBin, path, startPage, endPage)
	}
	return extractPDFViaPython(ctx, path, startPage, endPage)
}

func extractPDFViaPoppler(ctx context.Context, pdftotextBin, path string, startPage, endPage int) (string, error) {
	totalPages := 0
	if pdfinfoBin, err := exec.LookPath("pdfinfo"); err == nil {
		infoCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		out, ierr := exec.CommandContext(infoCtx, pdfinfoBin, path).Output()
		cancel()
		if ierr == nil {
			if m := pdfPagesRe.FindSubmatch(out); len(m) == 2 {
				totalPages, _ = strconv.Atoi(string(m[1]))
			}
		}
	}

	start := 1
	if startPage > 1 {
		start = startPage
	}
	end := endPage
	if end <= 0 {
		end = start + 14 // default 15 pages per call so huge PDFs don't flood context
	}
	if totalPages > 0 && end > totalPages {
		end = totalPages
	}
	if totalPages > 0 && start > totalPages {
		return fmt.Sprintf("PDF 共 %d 页，请求的起始页 %d 超出范围。", totalPages, start), nil
	}

	runCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	args := []string{"-layout", "-f", strconv.Itoa(start), "-l", strconv.Itoa(end), path, "-"}
	cmd := exec.CommandContext(runCtx, pdftotextBin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("pdftotext 失败: %v (%s)", err, strings.TrimSpace(stderr.String()))
	}

	rawPages := strings.Split(stdout.String(), "\f")
	var out strings.Builder
	if totalPages > 0 {
		out.WriteString(fmt.Sprintf("PDF 共 %d 页（当前第 %d~%d 页）：\n", totalPages, start, end))
	} else {
		out.WriteString(fmt.Sprintf("PDF（当前第 %d~%d 页）：\n", start, end))
	}
	nonEmpty := false
	for i, p := range rawPages {
		pageNum := start + i
		if pageNum > end {
			break
		}
		clean := strings.TrimSpace(p)
		if clean == "" {
			continue
		}
		nonEmpty = true
		out.WriteString(fmt.Sprintf("\n--- 第 %d 页 ---\n%s\n", pageNum, clean))
	}
	if !nonEmpty {
		return "", nil
	}
	return strings.TrimSpace(out.String()), nil
}

func extractPDFViaPython(ctx context.Context, path string, startPage, endPage int) (string, error) {
	py := findDocPython()
	if py == "" {
		return "", fmt.Errorf("未找到 pdftotext 或可用的 python PDF 解析环境")
	}
	script := `import sys
p, sp, ep = sys.argv[1], int(sys.argv[2]), int(sys.argv[3])
try:
    from pypdf import PdfReader
    r = PdfReader(p)
    total = len(r.pages)
    start = max(1, sp) if sp > 0 else 1
    end = min(total, ep) if ep > 0 else min(total, start + 14)
    out = [f"PDF 共 {total} 页（当前第 {start}~{end} 页）："]
    for i in range(start - 1, end):
        t = (r.pages[i].extract_text() or "").strip()
        if t:
            out.append(f"\n--- 第 {i+1} 页 ---\n{t}")
    print("\n".join(out))
except ImportError:
    import fitz
    doc = fitz.open(p)
    total = len(doc)
    start = max(1, sp) if sp > 0 else 1
    end = min(total, ep) if ep > 0 else min(total, start + 14)
    out = [f"PDF 共 {total} 页（当前第 {start}~{end} 页）："]
    for i in range(start - 1, end):
        t = (doc[i].get_text() or "").strip()
        if t:
            out.append(f"\n--- 第 {i+1} 页 ---\n{t}")
    print("\n".join(out))
`
	runCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, py, "-c", script, path, strconv.Itoa(startPage), strconv.Itoa(endPage))
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%v (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func findDocPython() string {
	for _, cand := range []string{"/home/asumi/miniconda3/envs/yuki/bin/python", "python3", "python"} {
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

// extractDOCXText reads paragraphs and tables from word/document.xml using only Go stdlib.
func extractDOCXText(path string) (string, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return "", err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == "word/document.xml" {
			rc, err := f.Open()
			if err != nil {
				return "", err
			}
			defer rc.Close()
			return parseWordXML(rc)
		}
	}
	return "", fmt.Errorf("未找到 word/document.xml")
}

func parseWordXML(r io.Reader) (string, error) {
	dec := xml.NewDecoder(r)
	var lines []string
	var cur strings.Builder
	var rowCells []string
	inTableRow := false
	inTableCell := false

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "tr":
				inTableRow = true
				rowCells = nil
			case "tc":
				inTableCell = true
				cur.Reset()
			case "t":
				var s string
				if err := dec.DecodeElement(&s, &t); err == nil {
					cur.WriteString(s)
				}
			case "tab":
				cur.WriteString("\t")
			case "br":
				cur.WriteString("\n")
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "p":
				if inTableCell {
					if cur.Len() > 0 && !strings.HasSuffix(cur.String(), " ") {
						cur.WriteString(" ")
					}
				} else {
					if line := strings.TrimSpace(cur.String()); line != "" {
						lines = append(lines, line)
					}
					cur.Reset()
				}
			case "tc":
				if inTableCell {
					cellText := strings.TrimSpace(multiSpaceRe.ReplaceAllString(cur.String(), " "))
					rowCells = append(rowCells, cellText)
					cur.Reset()
					inTableCell = false
				}
			case "tr":
				if inTableRow {
					if len(rowCells) > 0 {
						lines = append(lines, "| "+strings.Join(rowCells, " | ")+" |")
					}
					rowCells = nil
					inTableRow = false
				}
			}
		}
	}
	if line := strings.TrimSpace(cur.String()); line != "" {
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n"), nil
}

// extractXLSXText reads workbook sheet names, shared strings, and worksheet rows using only Go stdlib.
func extractXLSXText(path string) (string, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return "", err
	}
	defer zr.Close()

	var shared []string
	var sheetNames []string
	var sheetFiles []*zip.File
	for _, f := range zr.File {
		switch {
		case f.Name == "xl/workbook.xml":
			if rc, err := f.Open(); err == nil {
				sheetNames = parseWorkbookSheetNames(rc)
				_ = rc.Close()
			}
		case f.Name == "xl/sharedStrings.xml":
			if rc, err := f.Open(); err == nil {
				shared = parseSharedStrings(rc)
				_ = rc.Close()
			}
		case strings.HasPrefix(f.Name, "xl/worksheets/sheet") && strings.HasSuffix(f.Name, ".xml"):
			sheetFiles = append(sheetFiles, f)
		}
	}
	sort.Slice(sheetFiles, func(i, j int) bool {
		return extractTrailingInt(sheetFiles[i].Name) < extractTrailingInt(sheetFiles[j].Name)
	})
	if len(sheetFiles) == 0 {
		return "", fmt.Errorf("未找到 Excel 工作表")
	}

	var out strings.Builder
	for idx, sf := range sheetFiles {
		rc, err := sf.Open()
		if err != nil {
			continue
		}
		rows := parseWorksheetXML(rc, shared)
		_ = rc.Close()
		if len(rows) == 0 {
			continue
		}
		title := filepath.Base(sf.Name)
		if idx < len(sheetNames) && sheetNames[idx] != "" {
			title = sheetNames[idx]
		}
		out.WriteString(fmt.Sprintf("=== Sheet %d (%s) ===\n", idx+1, title))
		for _, row := range rows {
			out.WriteString(strings.Join(row, "\t") + "\n")
		}
		out.WriteString("\n")
	}
	return out.String(), nil
}

func extractTrailingInt(name string) int {
	base := strings.TrimSuffix(filepath.Base(name), filepath.Ext(name))
	i := len(base)
	for i > 0 && base[i-1] >= '0' && base[i-1] <= '9' {
		i--
	}
	n, _ := strconv.Atoi(base[i:])
	return n
}

func parseWorkbookSheetNames(r io.Reader) []string {
	var doc struct {
		Sheets []struct {
			Name string `xml:"name,attr"`
		} `xml:"sheets>sheet"`
	}
	_ = xml.NewDecoder(r).Decode(&doc)
	names := make([]string, 0, len(doc.Sheets))
	for _, s := range doc.Sheets {
		names = append(names, strings.TrimSpace(s.Name))
	}
	return names
}

func parseSharedStrings(r io.Reader) []string {
	var doc struct {
		SI []struct {
			T string `xml:"t"`
			R []struct {
				T string `xml:"t"`
			} `xml:"r"`
		} `xml:"si"`
	}
	_ = xml.NewDecoder(r).Decode(&doc)
	out := make([]string, 0, len(doc.SI))
	for _, item := range doc.SI {
		if item.T != "" {
			out = append(out, item.T)
			continue
		}
		var b strings.Builder
		for _, run := range item.R {
			b.WriteString(run.T)
		}
		out = append(out, b.String())
	}
	return out
}

func parseWorksheetXML(r io.Reader, shared []string) [][]string {
	var doc struct {
		Rows []struct {
			Cells []struct {
				Type   string `xml:"t,attr"`
				Value  string `xml:"v"`
				Inline struct {
					T string `xml:"t"`
				} `xml:"is"`
			} `xml:"c"`
		} `xml:"sheetData>row"`
	}
	if err := xml.NewDecoder(r).Decode(&doc); err != nil {
		return nil
	}
	var rows [][]string
	for _, r := range doc.Rows {
		var vals []string
		hasNonEmpty := false
		for _, c := range r.Cells {
			v := c.Value
			switch c.Type {
			case "s":
				if idx, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && idx >= 0 && idx < len(shared) {
					v = shared[idx]
				}
			case "inlineStr":
				v = c.Inline.T
			}
			v = strings.TrimSpace(strings.ReplaceAll(v, "\n", " "))
			if v != "" {
				hasNonEmpty = true
			}
			vals = append(vals, v)
		}
		if hasNonEmpty {
			rows = append(rows, vals)
		}
	}
	return rows
}

// extractPPTXText extracts slide text from ppt/slides/slide*.xml using only Go stdlib.
func extractPPTXText(path string, startPage, endPage int) (string, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return "", err
	}
	defer zr.Close()

	type slideFile struct {
		num int
		f   *zip.File
	}
	var slides []slideFile
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "ppt/slides/slide") && strings.HasSuffix(f.Name, ".xml") {
			numStr := strings.TrimSuffix(strings.TrimPrefix(f.Name, "ppt/slides/slide"), ".xml")
			if n, err := strconv.Atoi(numStr); err == nil {
				slides = append(slides, slideFile{num: n, f: f})
			}
		}
	}
	sort.Slice(slides, func(i, j int) bool { return slides[i].num < slides[j].num })
	if len(slides) == 0 {
		return "", fmt.Errorf("未找到 PPT 幻灯片")
	}
	start := 1
	if startPage > 1 {
		start = startPage
	}
	end := len(slides)
	if endPage > 0 && endPage < end {
		end = endPage
	}
	var out strings.Builder
	out.WriteString(fmt.Sprintf("PPT 共 %d 页（当前第 %d~%d 页）：\n", len(slides), start, end))
	for _, s := range slides {
		if s.num < start || s.num > end {
			continue
		}
		rc, err := s.f.Open()
		if err != nil {
			continue
		}
		txt := extractDrawingTextXML(rc)
		_ = rc.Close()
		out.WriteString(fmt.Sprintf("\n--- 第 %d 页 ---\n%s\n", s.num, txt))
	}
	return out.String(), nil
}

func extractDrawingTextXML(r io.Reader) string {
	dec := xml.NewDecoder(r)
	var lines []string
	var cur strings.Builder
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "t" {
				var s string
				if err := dec.DecodeElement(&s, &t); err == nil {
					cur.WriteString(s)
				}
			}
		case xml.EndElement:
			if t.Name.Local == "p" {
				if line := strings.TrimSpace(cur.String()); line != "" {
					lines = append(lines, line)
				}
				cur.Reset()
			}
		}
	}
	if line := strings.TrimSpace(cur.String()); line != "" {
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}
