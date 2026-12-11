package maid

import (
	"bufio"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	defaultReadMaxLines = 400
	maxGlobResults      = 100
	maxGrepMatches      = 150
	maxGrepFileBytes    = 4 * 1024 * 1024
	maxGrepLineChars    = 400
)

var defaultSkipDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"__pycache__":  true,
	".venv":        true,
	".pytest_cache": true,
	".mypy_cache":  true,
}

func resolveHostPath(rawPath, baseDir string) string {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return baseDir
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
	if !filepath.IsAbs(p) && baseDir != "" {
		p = filepath.Join(baseDir, p)
	}
	return filepath.Clean(p)
}

// ReadFileResult returns bounded text plus an optional safe local image path for native vision.
type ReadFileResult struct {
	Text      string
	ImagePath string
	IsError   bool
}

// ReadFileSafely reads a text file with 1-based line numbers, lists a directory, or safely
// handles image/binary files without EVER dumping raw base64 or binary bytes as text.
func ReadFileSafely(rawPath, baseDir string, startLine, endLine int, allowVision bool) ReadFileResult {
	abs := resolveHostPath(rawPath, baseDir)
	st, err := os.Stat(abs)
	if err != nil {
		return ReadFileResult{Text: fmt.Sprintf("读取失败: %v", err), IsError: true}
	}
	if st.IsDir() {
		return ReadFileResult{Text: listDirShallow(abs, 120)}
	}

	probe, err := InspectFile(abs)
	if err != nil {
		return ReadFileResult{Text: fmt.Sprintf("探测文件失败: %v", err), IsError: true}
	}
	switch probe.Kind {
	case FileKindImage:
		dim := "未知尺寸"
		if probe.Width > 0 && probe.Height > 0 {
			dim = fmt.Sprintf("%dx%d", probe.Width, probe.Height)
		}
		meta := fmt.Sprintf("[图片文件: %s | 格式=%s | 尺寸=%s | 大小=%.1f KB]", abs, probe.Mime, dim, float64(probe.Size)/1024.0)
		if !allowVision {
			return ReadFileResult{
				Text: meta + "\n（当前线路不支持原生视觉，已拦截图片字节流以防输入膨胀；如需分析请用 python 脚本读取或告知 Yuki。）",
			}
		}
		if probe.Size > 15*1024*1024 {
			return ReadFileResult{
				Text: meta + "\n（图片超过 15MB，已拦截自动识图；请先用 python/PIL 缩放后再查看。）",
			}
		}
		return ReadFileResult{
			Text:      meta + "\n已通过安全缩放视觉通道挂载（绝不倾倒原始 base64 文本）。",
			ImagePath: abs,
		}
	case FileKindBinary:
		return ReadFileResult{
			Text: fmt.Sprintf("[二进制文件已拦截: %s | 类型=%s | 大小=%.1f KB]\n禁止把二进制字节流直接读入上下文。若为 PDF/Word/Excel/PPT 请用 read_document，其余请用 bash/python 解析。", abs, probe.Mime, float64(probe.Size)/1024.0),
			IsError: true,
		}
	}

	// Text file read with line slicing.
	f, err := os.Open(abs)
	if err != nil {
		return ReadFileResult{Text: fmt.Sprintf("打开文件失败: %v", err), IsError: true}
	}
	defer f.Close()

	if startLine < 1 {
		startLine = 1
	}
	maxLines := defaultReadMaxLines
	if endLine >= startLine && endLine-startLine+1 < maxLines {
		maxLines = endLine - startLine + 1
	}
	if endLine <= 0 {
		endLine = startLine + maxLines - 1
	} else if endLine-startLine+1 > defaultReadMaxLines {
		endLine = startLine + defaultReadMaxLines - 1
	}

	var b strings.Builder
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	lineNo := 0
	shown := 0
	for scanner.Scan() {
		lineNo++
		if lineNo < startLine {
			continue
		}
		if lineNo > endLine {
			continue
		}
		line := scanner.Text()
		// Guard against single giant minified/base64 lines right at read time.
		line, _ = SanitizeText(line)
		if rs := []rune(line); len(rs) > 2000 {
			line = string(rs[:2000]) + fmt.Sprintf("…[单行过长共 %d 字符已截断]", len(rs))
		}
		b.WriteString(fmt.Sprintf("%d: %s\n", lineNo, line))
		shown++
	}
	if err := scanner.Err(); err != nil {
		return ReadFileResult{Text: fmt.Sprintf("读取中断: %v", err), IsError: true}
	}
	if lineNo == 0 {
		return ReadFileResult{Text: fmt.Sprintf("文件 %s 为空（0 行）。", abs)}
	}
	header := fmt.Sprintf("文件: %s（第 %d–%d 行 / 共 %d 行）\n", abs, startLine, min(endLine, lineNo), lineNo)
	if endLine < lineNo {
		header += fmt.Sprintf("（后续还有 %d 行，可传 start_line=%d 继续翻页）\n", lineNo-endLine, endLine+1)
	}
	if shown == 0 {
		return ReadFileResult{Text: fmt.Sprintf("文件 %s 共 %d 行，请求的起始行 %d 超出范围。", abs, lineNo, startLine)}
	}
	return ReadFileResult{Text: header + b.String()}
}

func listDirShallow(dir string, limit int) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Sprintf("列出目录失败: %v", err)
	}
	var lines []string
	lines = append(lines, fmt.Sprintf("目录: %s（共 %d 项）", dir, len(entries)))
	for i, ent := range entries {
		if i >= limit {
			lines = append(lines, fmt.Sprintf("... 另有 %d 项未显示", len(entries)-limit))
			break
		}
		name := ent.Name()
		if ent.IsDir() {
			lines = append(lines, "  [dir]  "+name+"/")
		} else {
			sizeStr := ""
			if info, err := ent.Info(); err == nil {
				sizeStr = fmt.Sprintf(" (%s)", humanBytes(info.Size()))
			}
			lines = append(lines, "  [file] "+name+sizeStr)
		}
	}
	return strings.Join(lines, "\n")
}

// WriteFileAtomic creates or overwrites (or appends to) any host file cleanly.
func WriteFileAtomic(rawPath, baseDir, content string, appendMode bool) (string, error) {
	abs := resolveHostPath(rawPath, baseDir)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return "", fmt.Errorf("创建目录失败: %w", err)
	}
	if appendMode {
		f, err := os.OpenFile(abs, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return "", fmt.Errorf("追加打开失败: %w", err)
		}
		n, werr := f.WriteString(content)
		cerr := f.Close()
		if werr != nil {
			return "", werr
		}
		if cerr != nil {
			return "", cerr
		}
		return fmt.Sprintf("已追加 %d 字节到 %s", n, abs), nil
	}
	tmp := fmt.Sprintf("%s.mio.tmp.%d", abs, time.Now().UnixNano())
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return "", fmt.Errorf("写入临时文件失败: %w", err)
	}
	if err := os.Rename(tmp, abs); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("原子落盘失败: %w", err)
	}
	lines := strings.Count(content, "\n") + 1
	if content == "" {
		lines = 0
	}
	return fmt.Sprintf("已写入 %s（%d 行，%s）", abs, lines, humanBytes(int64(len(content)))), nil
}

// EditFileExact applies a literal replacement (DSH str_replace style) with uniqueness protection.
func EditFileExact(rawPath, baseDir, oldStr, newStr string, replaceAll bool) (string, error) {
	if oldStr == "" {
		return "", fmt.Errorf("old_str 不能为空（新建/整写文件请用 write_file）")
	}
	abs := resolveHostPath(rawPath, baseDir)
	raw, err := os.ReadFile(abs)
	if err != nil {
		return "", fmt.Errorf("读取待编辑文件失败: %w", err)
	}
	src := string(raw)
	count := strings.Count(src, oldStr)
	if count == 0 {
		return "", fmt.Errorf("未在 %s 中找到精确匹配的 old_str（请先用 read_file 核对缩进与换行）", abs)
	}
	if count > 1 && !replaceAll {
		// Report matching line numbers so Mio can refine the target block quickly.
		var matchLines []int
		idx := 0
		for {
			pos := strings.Index(src[idx:], oldStr)
			if pos < 0 {
				break
			}
			lineNo := strings.Count(src[:idx+pos], "\n") + 1
			matchLines = append(matchLines, lineNo)
			idx += pos + len(oldStr)
		}
		return "", fmt.Errorf("old_str 在 %s 中匹配了 %d 次（行 %v）；请补充更多上下文行使其唯一，或显式传 replace_all=true", abs, count, matchLines)
	}

	firstPos := strings.Index(src, oldStr)
	startLine := strings.Count(src[:firstPos], "\n") + 1
	var updated string
	if replaceAll {
		updated = strings.ReplaceAll(src, oldStr, newStr)
	} else {
		updated = strings.Replace(src, oldStr, newStr, 1)
	}

	tmp := fmt.Sprintf("%s.mio.tmp.%d", abs, time.Now().UnixNano())
	if err := os.WriteFile(tmp, []byte(updated), 0o644); err != nil {
		return "", fmt.Errorf("写入编辑临时文件失败: %w", err)
	}
	if err := os.Rename(tmp, abs); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("原子替换失败: %w", err)
	}

	oldLines := strings.Count(oldStr, "\n") + 1
	newLines := strings.Count(newStr, "\n") + 1
	applied := 1
	if replaceAll {
		applied = count
	}
	return fmt.Sprintf("已编辑 %s（替换 %d 处，起始行 %d，行数 %d -> %d）", abs, applied, startLine, oldLines, newLines), nil
}

// GlobFiles discovers files matching pattern under rootDir sorted newest-first by ModTime.
func GlobFiles(pattern, rawPath, baseDir string) (string, error) {
	pat := strings.TrimSpace(pattern)
	if pat == "" {
		pat = "*"
	}
	root := resolveHostPath(rawPath, baseDir)
	if _, err := os.Stat(root); err != nil {
		return "", fmt.Errorf("搜索目录不存在: %w", err)
	}

	type item struct {
		path  string
		mtime time.Time
		size  int64
	}
	var hits []item
	hasSlash := strings.Contains(pat, "/")
	patSlash := filepath.ToSlash(pat)

	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && defaultSkipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		matched := false
		if !hasSlash {
			matched, _ = filepath.Match(pat, d.Name())
		} else {
			matched = matchDoublestar(patSlash, relSlash)
		}
		if matched {
			var mt time.Time
			var sz int64
			if info, ierr := d.Info(); ierr == nil {
				mt = info.ModTime()
				sz = info.Size()
			}
			hits = append(hits, item{path: relSlash, mtime: mt, size: sz})
		}
		return nil
	})

	sort.Slice(hits, func(i, j int) bool {
		return hits[i].mtime.After(hits[j].mtime)
	})
	if len(hits) == 0 {
		return fmt.Sprintf("在 %s 中未找到匹配 %q 的文件。", root, pat), nil
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("目录 %s 匹配 %q（共 %d 个，按修改时间倒序）：\n", root, pat, len(hits)))
	limit := min(len(hits), maxGlobResults)
	for i := 0; i < limit; i++ {
		b.WriteString(fmt.Sprintf("- %s (%s)\n", hits[i].path, humanBytes(hits[i].size)))
	}
	if len(hits) > limit {
		b.WriteString(fmt.Sprintf("... 另有 %d 个文件未展开，请缩小 pattern 或 path。", len(hits)-limit))
	}
	return b.String(), nil
}

// GrepSearch searches text files under rootDir (or a single file) using Go regexp,
// grouping results by file as "Line N: <preview>".
func GrepSearch(pattern, rawPath, baseDir, includeGlob string, caseInsensitive bool) (string, error) {
	pat := strings.TrimSpace(pattern)
	if pat == "" {
		return "", fmt.Errorf("pattern 不能为空")
	}
	if caseInsensitive {
		pat = "(?i)" + pat
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return "", fmt.Errorf("正则表达式无效: %w", err)
	}

	root := resolveHostPath(rawPath, baseDir)
	st, err := os.Stat(root)
	if err != nil {
		return "", fmt.Errorf("搜索路径不存在: %w", err)
	}

	var files []string
	if !st.IsDir() {
		files = []string{root}
	} else {
		inc := strings.TrimSpace(includeGlob)
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return nil
			}
			if d.IsDir() {
				if p != root && defaultSkipDirs[d.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if inc != "" {
				ok, _ := filepath.Match(inc, d.Name())
				if !ok {
					return nil
				}
			}
			files = append(files, p)
			return nil
		})
	}

	var out strings.Builder
	totalMatches := 0
	matchedFiles := 0
	truncated := false

	for _, fpath := range files {
		if totalMatches >= maxGrepMatches {
			truncated = true
			break
		}
		info, serr := os.Stat(fpath)
		if serr != nil || info.Size() == 0 || info.Size() > maxGrepFileBytes {
			continue
		}
		probe, perr := InspectFile(fpath)
		if perr != nil || probe.Kind != FileKindText {
			continue
		}
		f, oerr := os.Open(fpath)
		if oerr != nil {
			continue
		}
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 32*1024), 1024*1024)
		lineNo := 0
		var fileLines []string
		for scanner.Scan() {
			lineNo++
			line := scanner.Text()
			if re.MatchString(line) {
				preview, _ := SanitizeText(strings.TrimRight(line, "\r"))
				if rs := []rune(preview); len(rs) > maxGrepLineChars {
					preview = string(rs[:maxGrepLineChars]) + "…"
				}
				fileLines = append(fileLines, fmt.Sprintf("  Line %d: %s", lineNo, preview))
				totalMatches++
				if totalMatches >= maxGrepMatches {
					truncated = true
					break
				}
			}
		}
		_ = f.Close()
		if len(fileLines) > 0 {
			matchedFiles++
			disp := fpath
			if st.IsDir() {
				if rel, rerr := filepath.Rel(root, fpath); rerr == nil {
					disp = filepath.ToSlash(rel)
				}
			}
			out.WriteString(disp + "\n")
			for _, fl := range fileLines {
				out.WriteString(fl + "\n")
			}
		}
	}

	if totalMatches == 0 {
		return fmt.Sprintf("在 %s 中未匹配到 %q。", root, pattern), nil
	}
	header := fmt.Sprintf("搜索 %q 于 %s（命中 %d 处 / %d 个文件）：\n", pattern, root, totalMatches, matchedFiles)
	if truncated {
		return header + out.String() + fmt.Sprintf("\n... 已达 %d 条上限，请缩小目录或使用更精确正则。", maxGrepMatches), nil
	}
	return header + out.String(), nil
}

func matchDoublestar(pattern, target string) bool {
	if !strings.Contains(pattern, "**") {
		ok, _ := filepath.Match(pattern, target)
		return ok
	}
	// Convert glob with ** into a safe anchored regexp.
	var re strings.Builder
	re.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		if i+1 < len(pattern) && pattern[i] == '*' && pattern[i+1] == '*' {
			if i+2 < len(pattern) && pattern[i+2] == '/' {
				re.WriteString("(?:.*/)?")
				i += 2
			} else {
				re.WriteString(".*")
				i++
			}
			continue
		}
		switch pattern[i] {
		case '*':
			re.WriteString("[^/]*")
		case '?':
			re.WriteString("[^/]")
		default:
			re.WriteString(regexp.QuoteMeta(string(pattern[i])))
		}
	}
	re.WriteString("$")
	compiled, err := regexp.Compile(re.String())
	if err != nil {
		return false
	}
	return compiled.MatchString(target)
}

func humanBytes(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
