package art

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"snowball/internal/config"
)

const (
	maxRefFileBytes      = 15 << 20
	maxRefTotalBytes     = 64 << 20
	maxDashScopeRefTotal = 15 << 20
	maxImageBytes        = 30 << 20
)

type GeneratedImage struct {
	FilePath string
	Size     string
	Format   string
	Bytes    int
}

type GenerateResult struct {
	Images   []GeneratedImage
	Model    string
	Warnings []string
}

// Generator shares a reusable HTTP client. Each call has one deadline, including
// validation, compatibility retries and downloads.
type Generator struct {
	cfg     config.ArtConfig
	client  *http.Client
	timeout time.Duration
}

func NewGenerator(cfg config.ArtConfig) *Generator {
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 150 * time.Second
	}
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.APIKey, cfg.Model = strings.TrimSpace(cfg.APIKey), strings.TrimSpace(cfg.Model)
	if strings.TrimSpace(cfg.OutputDir) == "" {
		cfg.OutputDir = "./workspace/generated"
	}
	return &Generator{cfg: cfg, timeout: timeout, client: &http.Client{CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if via[0].Method != http.MethodGet || len(via) >= 5 || (r.URL.Scheme != "http" && r.URL.Scheme != "https") || r.URL.User != nil {
			return http.ErrUseLastResponse
		}
		return nil
	}}}
}

// Check validates a request before it consumes a worker or queue slot.
func (g *Generator) Check(req GenerateRequest) (string, error) {
	r, err := g.validate(req)
	if err != nil {
		return "", err
	}
	return g.targetSize(r), nil
}

type imageInfo struct {
	width, height int
	format        string
	alpha         bool
}

func inspectImage(r io.Reader) (imageInfo, error) {
	var head [30]byte
	n, err := io.ReadFull(r, head[:])
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return imageInfo{}, err
	}
	if n == len(head) && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP" {
		var info imageInfo
		info.format = "webp"
		switch string(head[12:16]) {
		case "VP8X":
			info.width = 1 + int(head[24]) + int(head[25])<<8 + int(head[26])<<16
			info.height = 1 + int(head[27]) + int(head[28])<<8 + int(head[29])<<16
			info.alpha = head[20]&0x10 != 0
		case "VP8L":
			if head[20] == 0x2f {
				bits := binary.LittleEndian.Uint32(head[21:25])
				info.width = int(bits&0x3fff) + 1
				info.height = int((bits>>14)&0x3fff) + 1
				info.alpha = bits&(1<<28) != 0
			}
		case "VP8 ":
			if bytes.Equal(head[23:26], []byte{0x9d, 0x01, 0x2a}) {
				info.width = int(binary.LittleEndian.Uint16(head[26:28]) & 0x3fff)
				info.height = int(binary.LittleEndian.Uint16(head[28:30]) & 0x3fff)
			}
		}
		if info.width > 0 && info.height > 0 {
			return info, nil
		}
		return imageInfo{}, fmt.Errorf("无效 WebP 数据")
	}
	c, format, err := image.DecodeConfig(io.MultiReader(bytes.NewReader(head[:n]), r))
	if err != nil || (format != "png" && format != "jpeg") || c.Width <= 0 || c.Height <= 0 {
		return imageInfo{}, fmt.Errorf("仅支持有效 PNG、JPEG 或 WebP 图片")
	}
	// DecodeConfig uses RGBAModel for true-color PNG even without alpha.
	alpha := format == "png" && n >= 26 && (head[25] == 4 || head[25] == 6)
	if p, ok := c.ColorModel.(color.Palette); ok {
		for _, entry := range p {
			_, _, _, a := entry.RGBA()
			if a != 0xffff {
				alpha = true
				break
			}
		}
	}
	return imageInfo{c.Width, c.Height, format, alpha}, nil
}

type upload struct {
	file *os.File
	info imageInfo
	size int64
}

func (r *GenerateRequest) pinInputs() error {
	paths := make([]string, 0, len(r.References)+1)
	for _, ref := range r.References {
		paths = append(paths, ref.Path)
	}
	if r.MaskPath != "" {
		paths = append(paths, r.MaskPath)
	}
	r.inputs = make([]os.FileInfo, 0, len(paths))
	for i, path := range paths {
		st, err := os.Stat(path)
		if err != nil || !st.Mode().IsRegular() {
			return fmt.Errorf("输入图 %d 不存在或不是普通文件", i+1)
		}
		r.inputs = append(r.inputs, st)
	}
	return nil
}

func (r GenerateRequest) inputAt(i int) os.FileInfo {
	if i < len(r.inputs) {
		return r.inputs[i]
	}
	return nil
}

func openUpload(path string, maxBytes int64, pinned os.FileInfo) (upload, error) {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return upload{}, fmt.Errorf("图片不存在或不是普通文件")
	}
	f, err := os.Open(path)
	if err != nil {
		return upload{}, fmt.Errorf("无法打开图片")
	}
	st, err = f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > maxBytes {
		f.Close()
		return upload{}, fmt.Errorf("图片须为非空普通文件且不超过 %d MiB", maxBytes>>20)
	}
	if pinned != nil && (!os.SameFile(st, pinned) || st.Size() != pinned.Size() || !st.ModTime().Equal(pinned.ModTime())) {
		f.Close()
		return upload{}, fmt.Errorf("图片在排队期间已被替换，请重新选图")
	}
	info, err := inspectImage(io.NewSectionReader(f, 0, st.Size()))
	if err != nil {
		f.Close()
		return upload{}, err
	}
	return upload{f, info, st.Size()}, nil
}

func (u upload) reader() io.Reader { return io.NewSectionReader(u.file, 0, u.size) }

func (g *Generator) Generate(parent context.Context, req GenerateRequest) (GenerateResult, error) {
	req, err := g.validate(req)
	if err != nil {
		return GenerateResult{}, err
	}
	ctx, cancel := context.WithTimeout(parent, g.timeout)
	defer cancel()
	refs := make([]upload, 0, len(req.References))
	defer func() {
		for _, ref := range refs {
			ref.file.Close()
		}
	}()
	var total int64
	limit := int64(maxRefTotalBytes)
	if g.protocol() == "dashscope" {
		limit = maxDashScopeRefTotal
	}
	for i, ref := range req.References {
		u, err := openUpload(ref.Path, maxRefFileBytes, req.inputAt(i))
		if err != nil {
			return GenerateResult{}, fmt.Errorf("参考图 %d：%w", i+1, err)
		}
		refs = append(refs, u)
		total += u.size
		if total > limit {
			return GenerateResult{}, fmt.Errorf("参考图合计不能超过 %d MiB", limit>>20)
		}
	}
	var mask *upload
	if req.MaskPath != "" {
		u, err := openUpload(req.MaskPath, 4<<20, req.inputAt(len(refs)))
		if err != nil {
			return GenerateResult{}, fmt.Errorf("蒙版：%w", err)
		}
		defer u.file.Close()
		if u.info.format != "png" || !u.info.alpha || u.info.width != refs[0].info.width || u.info.height != refs[0].info.height {
			return GenerateResult{}, fmt.Errorf("蒙版须为与第一张参考图尺寸一致的带透明通道 PNG")
		}
		mask = &u
	}
	prompt := req.Prompt
	if legend := referenceLegend(req.References); legend != "" {
		prompt = legend + "\n\n" + prompt
	}
	res := GenerateResult{Model: g.cfg.Model}
	var items []imageItem
	if g.protocol() == "dashscope" {
		items, err = g.callDashScope(ctx, req, prompt, refs)
	} else {
		items, res.Warnings, err = g.callOpenAI(ctx, req, prompt, refs, mask)
	}
	if err != nil {
		return res, err
	}
	for i, item := range items[:min(len(items), req.Count)] {
		output, warning, err := g.saveImage(ctx, req, item)
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("第 %d 张：%v", i+1, err))
			continue
		}
		res.Images = append(res.Images, output)
		if warning != "" {
			res.Warnings = append(res.Warnings, warning)
		}
	}
	if len(res.Images) == 0 {
		if len(res.Warnings) > 0 {
			return res, fmt.Errorf("没有可交付成图：%s", strings.Join(res.Warnings, "；"))
		}
		return res, fmt.Errorf("模型没有返回成图")
	}
	if len(res.Images) != req.Count {
		res.Warnings = append(res.Warnings, fmt.Sprintf("请求 %d 张，实际交付 %d 张（未自动补扣调用）", req.Count, len(res.Images)))
	}
	return res, nil
}

type imageItem struct {
	B64 string `json:"b64_json"`
	URL string `json:"url"`
}

type rejected struct {
	status        int
	detail, param string
}

func (e *rejected) Error() string {
	if e.param != "" {
		return fmt.Sprintf("生图端点 HTTP %d，拒绝参数 %s", e.status, e.param)
	}
	return fmt.Sprintf("生图端点 HTTP %d", e.status)
}

func (g *Generator) post(ctx context.Context, endpoint, contentType string, body io.Reader, size int64, dest any) error {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return fmt.Errorf("创建生图请求失败")
	}
	r.ContentLength = size
	r.Header.Set("Content-Type", contentType)
	r.Header.Set("Authorization", "Bearer "+g.cfg.APIKey)
	resp, err := g.client.Do(r)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("无法连接生图端点")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		e := &rejected{status: resp.StatusCode, detail: normalize(string(raw))}
		var api struct {
			Error struct {
				Param string `json:"param"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &api) == nil {
			e.param = api.Error.Param
		}
		if r := optionRE.FindString(e.param); r != e.param {
			e.param = ""
		}
		return e
	}
	// Decode as a stream and bound the aggregate for up to four base64 images.
	reader := &io.LimitedReader{R: resp.Body, N: int64(maxOutputs*(base64.StdEncoding.EncodedLen(maxImageBytes)+4096)) + 65536}
	dec := json.NewDecoder(reader)
	if err := dec.Decode(dest); err != nil || reader.N == 0 {
		return fmt.Errorf("图像接口返回不可解析或超限的数据")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF || reader.N == 0 {
		return fmt.Errorf("图像接口返回多余或超限的数据")
	}
	return nil
}

func (g *Generator) saveImage(ctx context.Context, req GenerateRequest, item imageItem) (GeneratedImage, string, error) {
	var stream io.Reader
	if item.B64 != "" {
		if len(item.B64) > base64.StdEncoding.EncodedLen(maxImageBytes) {
			return GeneratedImage{}, "", fmt.Errorf("成图超过 30 MiB")
		}
		stream = base64.NewDecoder(base64.StdEncoding, strings.NewReader(item.B64))
	} else {
		u, err := url.Parse(item.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
			return GeneratedImage{}, "", fmt.Errorf("缺少有效成图数据或下载地址")
		}
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return GeneratedImage{}, "", fmt.Errorf("无效成图下载地址")
		}
		resp, err := g.client.Do(r)
		if err != nil {
			return GeneratedImage{}, "", fmt.Errorf("成图下载失败")
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return GeneratedImage{}, "", fmt.Errorf("成图下载 HTTP %d", resp.StatusCode)
		}
		stream = resp.Body
	}
	dir, err := filepath.Abs(g.cfg.OutputDir)
	if err != nil {
		return GeneratedImage{}, "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return GeneratedImage{}, "", err
	}
	f, err := os.CreateTemp(dir, ".art-*")
	if err != nil {
		return GeneratedImage{}, "", err
	}
	defer func() { f.Close(); os.Remove(f.Name()) }()
	n, err := io.Copy(f, io.LimitReader(stream, maxImageBytes+1))
	if err != nil {
		return GeneratedImage{}, "", fmt.Errorf("读取或存储成图失败")
	}
	if n > maxImageBytes {
		return GeneratedImage{}, "", fmt.Errorf("成图超过 30 MiB")
	}
	info, err := inspectImage(io.NewSectionReader(f, 0, n))
	if err != nil {
		return GeneratedImage{}, "", fmt.Errorf("成图格式异常：%w", err)
	}
	actual := fmt.Sprintf("%dx%d", info.width, info.height)
	if req.OutputFormat != "" && req.OutputFormat != info.format {
		return GeneratedImage{}, "", fmt.Errorf("请求 %s，端点返回 %s", req.OutputFormat, info.format)
	}
	if req.Background == "transparent" && !info.alpha {
		return GeneratedImage{}, "", fmt.Errorf("端点返回的图片不含透明通道")
	}
	if req.Size != "" && req.Size != "auto" && actual != ResolveImageSize(req.Size, "") {
		return GeneratedImage{}, "", fmt.Errorf("请求尺寸 %s，端点实际返回 %s", ResolveImageSize(req.Size, ""), actual)
	}
	var warning string
	if req.Size == "" && req.AspectRatio != "" {
		tw, th := dimensions(ratios[req.AspectRatio])
		a, b := int64(info.width)*int64(th), int64(info.height)*int64(tw)
		if max(a, b)*100 > min(a, b)*102 {
			return GeneratedImage{}, "", fmt.Errorf("请求画幅 %s，端点实际返回 %s", req.AspectRatio, actual)
		}
	} else if req.Size == "" && actual != "1024x1024" {
		warning = fmt.Sprintf("默认 1024x1024，上游实际返回 %s", actual)
	}
	if err := ctx.Err(); err != nil {
		return GeneratedImage{}, "", err
	}
	if err := f.Close(); err != nil {
		return GeneratedImage{}, "", err
	}
	ext := info.format
	if ext == "jpeg" {
		ext = "jpg"
	}
	path := filepath.Join(dir, "yuki_art_"+time.Now().UTC().Format("20060102_150405")+"_"+strings.TrimPrefix(filepath.Base(f.Name()), ".art-")+"."+ext)
	if err := os.Rename(f.Name(), path); err != nil {
		return GeneratedImage{}, "", err
	}
	return GeneratedImage{FilePath: path, Size: actual, Format: info.format, Bytes: int(n)}, warning, nil
}

func (g *Generator) multipart(ctx context.Context, fields map[string]string, refs []upload, mask *upload, dest any) error {
	var headers bytes.Buffer
	mw := multipart.NewWriter(&headers)
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if err := mw.WriteField(k, fields[k]); err != nil {
			return err
		}
	}
	var pieces []io.Reader
	var size int64
	flush := func() {
		data := bytes.Clone(headers.Bytes())
		size += int64(len(data))
		pieces = append(pieces, bytes.NewReader(data))
		headers.Reset()
	}
	add := func(field, name string, u upload) error {
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": field, "filename": name}))
		h.Set("Content-Type", "image/"+u.info.format)
		if _, err := mw.CreatePart(h); err != nil {
			return err
		}
		flush()
		size += u.size
		pieces = append(pieces, u.reader())
		return nil
	}
	for i, u := range refs {
		if err := add(g.editField(len(refs)), fmt.Sprintf("reference-%02d.%s", i+1, u.info.format), u); err != nil {
			return err
		}
	}
	if mask != nil {
		if err := add("mask", "mask.png", *mask); err != nil {
			return err
		}
	}
	if err := mw.Close(); err != nil {
		return err
	}
	flush()
	return g.post(ctx, g.cfg.BaseURL+"/images/edits", mw.FormDataContentType(), io.MultiReader(pieces...), size, dest)
}

func intFields(fields map[string]string) map[string]any {
	payload := make(map[string]any, len(fields))
	for k, v := range fields {
		if k == "n" || k == "seed" {
			payload[k], _ = strconv.ParseInt(v, 10, 64)
		} else {
			payload[k] = v
		}
	}
	return payload
}
