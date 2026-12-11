package maid

import (
	"bytes"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"snowball/internal/llm"
)

const (
	defaultMaxToolOutputRunes = 10000
	defaultSoftContextRunes   = 64000
	defaultHardContextRunes   = 100000
	defaultMaxVisionImages    = 2
	equivRunesPerVisionImage  = 2000
)

var (
	dataURIBase64Re = regexp.MustCompile(`data:[a-zA-Z0-9.+/-]+(?:;[a-zA-Z0-9=.+-]+)*;base64,[A-Za-z0-9+/=\r\n\s]{128,}`)
	ansiEscapeRe    = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]`)
)

// InputGuard enforces multi-layer input protection against runaway base64/binary blobs,
// handles spill-to-disk for oversized tool results, and preserves DeepSeek KV Cache via
// append-only execution with one-shot Epoch pruning only when SoftContextRunes is hit.
type InputGuard struct {
	MaxToolOutputRunes int
	SoftContextRunes   int
	HardContextRunes   int
	MaxVisionImages    int
}

// NewInputGuard creates an InputGuard with safe lower/upper defaults.
func NewInputGuard(maxToolOut, softCtx, hardCtx, maxImgs int) *InputGuard {
	if maxToolOut <= 0 {
		maxToolOut = defaultMaxToolOutputRunes
	}
	if softCtx <= 0 {
		softCtx = defaultSoftContextRunes
	}
	if hardCtx <= 0 {
		hardCtx = defaultHardContextRunes
	}
	if hardCtx < softCtx+4000 {
		hardCtx = softCtx + 4000
	}
	if maxImgs <= 0 {
		maxImgs = defaultMaxVisionImages
	}
	return &InputGuard{
		MaxToolOutputRunes: maxToolOut,
		SoftContextRunes:   softCtx,
		HardContextRunes:   hardCtx,
		MaxVisionImages:    maxImgs,
	}
}

// StripANSI removes terminal escape sequences and normalizes CR/LF noise so shell output
// stays crisp and token-efficient.
func StripANSI(s string) string {
	if !strings.ContainsAny(s, "\x1b\r") {
		return s
	}
	s = ansiEscapeRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return s
}

// SanitizeText redacts embedded data-URI base64 blobs and giant raw base64/hex/opaque runs
// so a single embedded image or binary dump can NEVER inflate the LLM context to millions of tokens.
func SanitizeText(s string) (string, int) {
	if s == "" {
		return "", 0
	}
	redacted := 0
	if strings.Contains(s, ";base64,") {
		s = dataURIBase64Re.ReplaceAllStringFunc(s, func(match string) string {
			redacted++
			prefixEnd := strings.Index(match, ";base64,")
			header := "data:unknown"
			if prefixEnd > 0 {
				header = match[:prefixEnd]
			}
			kb := float64(len(match)) / 1024.0
			return fmt.Sprintf("[已折叠 %s base64 数据块: %.1f KB]", header, kb)
		})
	}
	// Secondary linear scan: fold any contiguous non-whitespace base64/opaque blob >= 1024 bytes.
	if len(s) >= 1024 {
		s2, extra := foldOpaqueBlobs(s, 1024)
		s = s2
		redacted += extra
	}
	return s, redacted
}

func foldOpaqueBlobs(s string, minLen int) (string, int) {
	var out strings.Builder
	n := len(s)
	i := 0
	folded := 0
	copied := 0
	for i < n {
		if !isBase64LikeByte(s[i]) {
			i++
			continue
		}
		j := i
		for j < n && isBase64LikeByte(s[j]) {
			j++
		}
		runLen := j - i
		if runLen >= minLen && looksLikeEncodedBlob(s[i:j]) {
			if out.Cap() == 0 {
				out.Grow(len(s) / 2)
			}
			out.WriteString(s[copied:i])
			preview := s[i : i+64]
			out.WriteString(fmt.Sprintf("%s…[已折叠超长编码/二进制文本块: %d chars / %.1f KB]", preview, runLen, float64(runLen)/1024.0))
			copied = j
			folded++
		}
		i = j
	}
	if folded == 0 {
		return s, 0
	}
	out.WriteString(s[copied:])
	return out.String(), folded
}

func isBase64LikeByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') ||
		(b >= 'a' && b <= 'z') ||
		(b >= '0' && b <= '9') ||
		b == '+' || b == '/' || b == '=' || b == '_' || b == '-'
}

// looksLikeEncodedBlob distinguishes genuine base64/hex payloads from long URLs or normal identifiers.
func looksLikeEncodedBlob(chunk string) bool {
	if strings.Contains(chunk, "http") || strings.Count(chunk, "/") > len(chunk)/12 && strings.Contains(chunk, "-") {
		// Still fold if truly gigantic (>4KB without whitespace).
		if len(chunk) < 4096 {
			return false
		}
	}
	var digits, upper, lower, sym int
	for i := 0; i < len(chunk); i++ {
		c := chunk[i]
		switch {
		case c >= '0' && c <= '9':
			digits++
		case c >= 'A' && c <= 'Z':
			upper++
		case c >= 'a' && c <= 'z':
			lower++
		default:
			sym++
		}
	}
	// Pure hex or mixed high-entropy base64 has substantial digits + letters.
	if digits == 0 && sym == 0 {
		return len(chunk) >= 4096
	}
	return (digits+upper+lower) > len(chunk)*85/100 && (digits >= len(chunk)/20 || sym >= 4)
}

// FileKind classifies a local file before reading so binary/image files never leak raw bytes.
type FileKind string

const (
	FileKindText   FileKind = "text"
	FileKindImage  FileKind = "image"
	FileKindBinary FileKind = "binary"
)

// FileProbe holds safe metadata discovered by sniffing the file header.
type FileProbe struct {
	Kind   FileKind
	Mime   string
	Size   int64
	Width  int
	Height int
	Format string
}

// InspectFile sniffs the first 8KB of path to classify text vs image vs binary.
func InspectFile(path string) (FileProbe, error) {
	st, err := os.Stat(path)
	if err != nil {
		return FileProbe{}, err
	}
	if st.IsDir() {
		return FileProbe{}, fmt.Errorf("path is a directory")
	}
	f, err := os.Open(path)
	if err != nil {
		return FileProbe{}, err
	}
	defer f.Close()

	head := make([]byte, 8192)
	n, _ := f.Read(head)
	head = head[:n]

	ext := strings.ToLower(filepath.Ext(path))
	mime := "text/plain"
	if n > 0 {
		mime = http.DetectContentType(head)
	}

	isImgExt := ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".webp" || ext == ".gif" || ext == ".bmp" || ext == ".ico"
	if strings.HasPrefix(mime, "image/") || (isImgExt && n > 0 && bytes.IndexByte(head, 0) >= 0) {
		probe := FileProbe{Kind: FileKindImage, Mime: mime, Size: st.Size()}
		if _, err := f.Seek(0, 0); err == nil {
			if cfg, format, derr := image.DecodeConfig(f); derr == nil {
				probe.Width = cfg.Width
				probe.Height = cfg.Height
				probe.Format = format
			}
		}
		return probe, nil
	}

	// Detect NUL bytes or non-UTF8 binary formats (ELF/ZIP/PDF/SQLite/video/audio).
	if bytes.IndexByte(head, 0) >= 0 ||
		strings.HasPrefix(mime, "application/pdf") ||
		strings.HasPrefix(mime, "application/zip") ||
		strings.HasPrefix(mime, "application/gzip") ||
		strings.HasPrefix(mime, "application/octet-stream") && !isValidTextChunk(head) ||
		strings.HasPrefix(mime, "video/") ||
		strings.HasPrefix(mime, "audio/") {
		return FileProbe{Kind: FileKindBinary, Mime: mime, Size: st.Size()}, nil
	}

	return FileProbe{Kind: FileKindText, Mime: mime, Size: st.Size()}, nil
}

func isValidTextChunk(b []byte) bool {
	if len(b) == 0 {
		return true
	}
	// Trim up to 3 trailing bytes in case the 8KB read split a UTF-8 rune.
	for trim := 0; trim <= 3 && len(b)-trim > 0; trim++ {
		if utf8.Valid(b[:len(b)-trim]) {
			return true
		}
	}
	return false
}

// BoundToolOutput runs Base64 redaction + spill-to-disk truncation at insertion time so that
// once appended to the conversation history, a tool result stays byte-stable for KV Cache hits.
func (g *InputGuard) BoundToolOutput(raw string, spillDir string, step int, toolName string) string {
	cleaned := StripANSI(raw)
	cleaned, _ = SanitizeText(cleaned)
	rs := []rune(cleaned)
	if len(rs) <= g.MaxToolOutputRunes {
		return cleaned
	}

	spillPath := ""
	if strings.TrimSpace(spillDir) != "" {
		if err := os.MkdirAll(spillDir, 0o755); err == nil {
			safeTool := sanitizeFilename(toolName)
			p := filepath.Join(spillDir, fmt.Sprintf("step%02d_%s.txt", step, safeTool))
			if err := os.WriteFile(p, []byte(raw), 0o644); err == nil {
				spillPath = p
			}
		}
	}

	headN := g.MaxToolOutputRunes * 60 / 100
	tailN := g.MaxToolOutputRunes * 20 / 100
	if headN < 400 {
		headN = 400
	}
	if tailN < 200 {
		tailN = 200
	}
	if headN+tailN >= len(rs) {
		return cleaned
	}

	var notice string
	if spillPath != "" {
		notice = fmt.Sprintf(
			"\n\n... [输出过长已自动落盘，原始共 %d 字符；完整文件：%s，可用 read_file/grep_search 精准查看] ...\n\n",
			len(rs), spillPath,
		)
	} else {
		notice = fmt.Sprintf("\n\n... [输出过长已自动截断，原始共 %d 字符] ...\n\n", len(rs))
	}
	return string(rs[:headN]) + notice + string(rs[len(rs)-tailN:])
}

// BudgetStats summarizes pre-flight message size and whether Epoch pruning/hard capping fired.
type BudgetStats struct {
	EstimatedRunes int
	ImageCount     int
	PrunedOldTools int
	PrunedImages   int
	HardCapped     bool
}

// EnforceContextBudget protects against runaway bills while preserving DeepSeek Prompt Cache:
//   - Below SoftContextRunes (and <= MaxVisionImages): ZERO mutations to history (100% prefix stability).
//   - At or above SoftContextRunes: one-shot Epoch prune of older verbose tool results (skipping last 4 messages).
//   - At or above HardContextRunes: absolute pre-flight hard truncation so a single LLM call can NEVER explode.
func (g *InputGuard) EnforceContextBudget(systemPrompt string, msgs []llm.Message) BudgetStats {
	var st BudgetStats
	// 1. Keep inline vision count bounded (only mutates when image count exceeds MaxVisionImages)
	// and defensively redact any stray base64 blobs inside text parts before flight.
	for i := range msgs {
		if parts, ok := msgs[i].Content.([]llm.ContentPart); ok {
			for j := range parts {
				if parts[j].Type == "text" && strings.Contains(parts[j].Text, ";base64,") {
					parts[j].Text, _ = SanitizeText(parts[j].Text)
				}
			}
		}
	}
	st.PrunedImages = pruneExcessImages(msgs, g.MaxVisionImages)

	// 2. Measure total size (including system prompt).
	totalRunes, imgCount := estimateContextRunes(systemPrompt, msgs)
	st.EstimatedRunes = totalRunes
	st.ImageCount = imgCount
	if totalRunes < g.SoftContextRunes {
		return st
	}

	// 3. One-shot Epoch prune of older tool outputs (leave last 4 messages untouched).
	keepTail := 4
	cutoff := len(msgs) - keepTail
	if cutoff > 1 {
		for i := 1; i < cutoff; i++ {
			if msgs[i].Role != "tool" {
				continue
			}
			s, ok := msgs[i].Content.(string)
			if !ok {
				continue
			}
			rs := []rune(s)
			if len(rs) <= 1400 {
				continue
			}
			msgs[i].Content = string(rs[:800]) +
				fmt.Sprintf("\n... [历史步骤输出已折叠，原 %d 字符] ...\n", len(rs)) +
				string(rs[len(rs)-350:])
			st.PrunedOldTools++
		}
	}

	totalRunes, imgCount = estimateContextRunes(systemPrompt, msgs)
	st.EstimatedRunes = totalRunes
	st.ImageCount = imgCount
	if totalRunes <= g.HardContextRunes {
		return st
	}

	// 4. Absolute hard ceiling: drop remaining inline images first, then shrink oldest messages.
	st.HardCapped = true
	st.PrunedImages += pruneExcessImages(msgs, 0)
	for i := 1; i < len(msgs); i++ {
		totalRunes, imgCount = estimateContextRunes(systemPrompt, msgs)
		if totalRunes <= g.HardContextRunes {
			break
		}
		if s, ok := msgs[i].Content.(string); ok {
			rs := []rune(s)
			if len(rs) > 600 {
				msgs[i].Content = string(rs[:400]) + "\n... [触发输入预算硬熔断已截断] ..."
			}
		}
	}
	st.EstimatedRunes, st.ImageCount = estimateContextRunes(systemPrompt, msgs)
	return st
}

func estimateContextRunes(systemPrompt string, msgs []llm.Message) (int, int) {
	total := utf8.RuneCountInString(systemPrompt)
	imgs := 0
	for _, m := range msgs {
		switch v := m.Content.(type) {
		case string:
			total += utf8.RuneCountInString(v)
		case []llm.ContentPart:
			for _, pt := range v {
				if pt.Type == "text" {
					total += utf8.RuneCountInString(pt.Text)
				} else if pt.Type == "image_url" && pt.ImageURL != nil {
					imgs++
					total += equivRunesPerVisionImage
				}
			}
		}
		for _, tc := range m.ToolCalls {
			total += utf8.RuneCountInString(tc.Function.Name) + utf8.RuneCountInString(tc.Function.Arguments)
		}
	}
	return total, imgs
}

func pruneExcessImages(msgs []llm.Message, keepLast int) int {
	if keepLast < 0 {
		keepLast = 0
	}
	type ref struct {
		msgIdx int
	}
	var imgMsgs []ref
	for i, m := range msgs {
		parts, ok := m.Content.([]llm.ContentPart)
		if !ok {
			continue
		}
		for _, pt := range parts {
			if pt.Type == "image_url" && pt.ImageURL != nil {
				imgMsgs = append(imgMsgs, ref{msgIdx: i})
				break
			}
		}
	}
	if len(imgMsgs) <= keepLast {
		return 0
	}
	pruned := 0
	toDrop := len(imgMsgs) - keepLast
	for k := 0; k < toDrop; k++ {
		idx := imgMsgs[k].msgIdx
		parts, ok := msgs[idx].Content.([]llm.ContentPart)
		if !ok {
			continue
		}
		var textLines []string
		for _, pt := range parts {
			if pt.Type == "text" && strings.TrimSpace(pt.Text) != "" {
				textLines = append(textLines, pt.Text)
			} else if pt.Type == "image_url" {
				pruned++
			}
		}
		textLines = append(textLines, "（较早步骤图片已自动折叠以节省输入预算）")
		msgs[idx].Content = strings.Join(textLines, "\n")
	}
	return pruned
}

func sanitizeFilename(name string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(name) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "tool"
	}
	return b.String()
}
