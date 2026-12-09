package art

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"time"

	"snowball/internal/config"
)

const (
	maxReferenceImages = 4
	maxRefFileBytes    = 15 * 1024 * 1024
)

// GenerateRequest holds parameters for one OpenAI-compatible image generation or reference-guided edit.
type GenerateRequest struct {
	Prompt         string
	ReferencePaths []string
	Size           string
	AspectRatio    string
	Quality        string
	Background     string
	InputFidelity  string
	OutputFormat   string
}

// GenerateResult returns the saved local image path and applied metadata.
type GenerateResult struct {
	FilePath string
	Size     string
	Model    string
	Bytes    int
}

// Generator calls OpenAI-compatible /images/generations and /images/edits endpoints directly in Go.
type Generator struct {
	cfg        config.ArtConfig
	httpClient *http.Client
}

// NewGenerator creates a Generator from ArtConfig.
func NewGenerator(cfg config.ArtConfig) *Generator {
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 150 * time.Second
	}
	return &Generator{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: timeout},
	}
}

// ResolveImageSize maps aspect_ratio / size inputs to standard OpenAI WIDTHxHEIGHT strings.
func ResolveImageSize(size, aspectRatio string) string {
	ar := strings.TrimSpace(strings.ToLower(aspectRatio))
	switch ar {
	case "1:1", "square":
		return "1024x1024"
	case "2:3", "3:4", "9:16", "portrait", "vertical":
		return "1024x1536"
	case "3:2", "4:3", "16:9", "landscape", "horizontal":
		return "1536x1024"
	}
	s := strings.TrimSpace(strings.ToLower(size))
	s = strings.ReplaceAll(s, "*", "x")
	if s == "" {
		return "1024x1024"
	}
	return s
}

type imageAttempt struct {
	size              string
	useResponseFormat bool
	extras            map[string]string
}

func buildAttempts(size, model string, hasRefs bool, quality, background, inputFidelity, outputFormat string) []imageAttempt {
	isGPTImage := strings.Contains(strings.ToLower(model), "gpt-image")
	q := strings.ToLower(strings.TrimSpace(quality))
	if q != "low" && q != "medium" && q != "high" && q != "auto" {
		if isGPTImage {
			q = "high"
		} else {
			q = ""
		}
	}
	bg := strings.ToLower(strings.TrimSpace(background))
	if bg != "opaque" && bg != "transparent" && bg != "auto" {
		if isGPTImage {
			bg = "opaque"
		} else {
			bg = ""
		}
	}
	fid := strings.ToLower(strings.TrimSpace(inputFidelity))
	if !hasRefs || (fid != "low" && fid != "high") {
		if hasRefs && isGPTImage {
			fid = "high"
		} else {
			fid = ""
		}
	}
	fmtVal := strings.ToLower(strings.TrimSpace(outputFormat))
	if fmtVal != "png" && fmtVal != "webp" && fmtVal != "jpeg" {
		if bg == "transparent" {
			fmtVal = "png"
		} else {
			fmtVal = ""
		}
	}

	full := map[string]string{}
	if q != "" {
		full["quality"] = q
	}
	if bg != "" {
		full["background"] = bg
	}
	if fid != "" {
		full["input_fidelity"] = fid
	}
	if fmtVal != "" {
		full["output_format"] = fmtVal
	}

	var out []imageAttempt
	add := func(sz string, rf bool, ex map[string]string) {
		cp := make(map[string]string, len(ex))
		for k, v := range ex {
			cp[k] = v
		}
		out = append(out, imageAttempt{size: sz, useResponseFormat: rf, extras: cp})
	}

	// Tier 1: full options, then strip input_fidelity/output_format, then quality only, then bare.
	if len(full) > 0 {
		add(size, true, full)
		add(size, false, full)
	}
	if q != "" {
		mid := map[string]string{"quality": q}
		if bg == "transparent" {
			mid["background"] = "transparent"
		}
		add(size, true, mid)
		add(size, false, mid)
	}
	add(size, true, nil)
	add(size, false, nil)
	if size != "1024x1024" {
		add("1024x1024", true, nil)
		add("1024x1024", false, nil)
	}
	return out
}

// Generate creates an image and writes it to cfg.OutputDir.
func (g *Generator) Generate(ctx context.Context, req GenerateRequest) (GenerateResult, error) {
	if !g.cfg.Enabled {
		return GenerateResult{}, fmt.Errorf("画图功能未启用（art.enabled=false）")
	}
	if strings.TrimSpace(g.cfg.BaseURL) == "" || strings.TrimSpace(g.cfg.APIKey) == "" || strings.TrimSpace(g.cfg.Model) == "" {
		return GenerateResult{}, fmt.Errorf("画图配置不完整（需配置 art.base_url / api_key / model）")
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return GenerateResult{}, fmt.Errorf("prompt 不能为空")
	}
	if len(req.ReferencePaths) > maxReferenceImages {
		return GenerateResult{}, fmt.Errorf("参考图最多支持 %d 张", maxReferenceImages)
	}

	size := ResolveImageSize(req.Size, req.AspectRatio)
	attempts := buildAttempts(size, g.cfg.Model, len(req.ReferencePaths) > 0, req.Quality, req.Background, req.InputFidelity, req.OutputFormat)

	var lastErr error
	var imgBytes []byte
	var usedSize string

	for i, att := range attempts {
		var status int
		var data []byte
		var err error
		if len(req.ReferencePaths) == 0 {
			status, data, err = g.callGenerations(ctx, prompt, att)
		} else {
			status, data, err = g.callEdits(ctx, prompt, req.ReferencePaths, att)
		}
		if err == nil {
			imgBytes = data
			usedSize = att.size
			break
		}
		lastErr = err
		if status == http.StatusBadRequest && i+1 < len(attempts) {
			continue
		}
		return GenerateResult{}, err
	}
	if len(imgBytes) == 0 {
		if lastErr == nil {
			lastErr = fmt.Errorf("图像接口未返回有效图片数据")
		}
		return GenerateResult{}, lastErr
	}

	outDir := g.cfg.OutputDir
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return GenerateResult{}, err
	}
	ext := detectExt(imgBytes)
	fname := fmt.Sprintf("yuki_art_%s_%04x%s", time.Now().Format("20060102_150405"), rand.Intn(0xffff), ext)
	dst := filepath.Join(outDir, fname)
	if err := os.WriteFile(dst, imgBytes, 0o644); err != nil {
		return GenerateResult{}, err
	}
	absPath, _ := filepath.Abs(dst)
	return GenerateResult{
		FilePath: absPath,
		Size:     usedSize,
		Model:    g.cfg.Model,
		Bytes:    len(imgBytes),
	}, nil
}

func (g *Generator) callGenerations(ctx context.Context, prompt string, att imageAttempt) (int, []byte, error) {
	payload := map[string]any{
		"model":  g.cfg.Model,
		"prompt": prompt,
		"n":      1,
		"size":   att.size,
	}
	if att.useResponseFormat {
		payload["response_format"] = "b64_json"
	}
	for k, v := range att.extras {
		payload[k] = v
	}
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, g.cfg.BaseURL+"/images/generations", bytes.NewReader(rawBody))
	if err != nil {
		return 0, nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+g.cfg.APIKey)
	return g.executeAndDecode(ctx, httpReq)
}

func (g *Generator) callEdits(ctx context.Context, prompt string, refPaths []string, att imageAttempt) (int, []byte, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	_ = mw.WriteField("model", g.cfg.Model)
	_ = mw.WriteField("prompt", prompt)
	_ = mw.WriteField("n", "1")
	_ = mw.WriteField("size", att.size)
	if att.useResponseFormat {
		_ = mw.WriteField("response_format", "b64_json")
	}
	for k, v := range att.extras {
		_ = mw.WriteField(k, v)
	}

	fieldName := "image"
	if len(refPaths) > 1 {
		fieldName = "image[]"
	}
	for _, p := range refPaths {
		raw, err := os.ReadFile(p)
		if err != nil {
			return 0, nil, fmt.Errorf("读取参考图失败 %s: %w", p, err)
		}
		if len(raw) == 0 || len(raw) > maxRefFileBytes {
			return 0, nil, fmt.Errorf("参考图体积异常: %s", p)
		}
		mime := http.DetectContentType(raw)
		if !strings.HasPrefix(mime, "image/") {
			mime = "image/png"
		}
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, fieldName, filepath.Base(p)))
		h.Set("Content-Type", mime)
		pw, err := mw.CreatePart(h)
		if err != nil {
			return 0, nil, err
		}
		if _, err := pw.Write(raw); err != nil {
			return 0, nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return 0, nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, g.cfg.BaseURL+"/images/edits", &body)
	if err != nil {
		return 0, nil, err
	}
	httpReq.Header.Set("Content-Type", mw.FormDataContentType())
	httpReq.Header.Set("Authorization", "Bearer "+g.cfg.APIKey)
	return g.executeAndDecode(ctx, httpReq)
}

func (g *Generator) executeAndDecode(ctx context.Context, httpReq *http.Request) (int, []byte, error) {
	resp, err := g.httpClient.Do(httpReq)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 40*1024*1024))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 400 {
			msg = msg[:400] + "..."
		}
		return resp.StatusCode, nil, fmt.Errorf("images API HTTP %d: %s", resp.StatusCode, msg)
	}

	var parsed struct {
		Data []struct {
			B64JSON string `json:"b64_json"`
			URL     string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Data) == 0 {
		return resp.StatusCode, nil, fmt.Errorf("图像接口返回格式异常: %s", strings.TrimSpace(string(raw[:min(300, len(raw))])))
	}
	item := parsed.Data[0]
	if s := strings.TrimSpace(item.B64JSON); s != "" {
		dec, derr := base64.StdEncoding.DecodeString(s)
		if derr != nil {
			return resp.StatusCode, nil, fmt.Errorf("解码 b64_json 失败: %w", derr)
		}
		return resp.StatusCode, dec, nil
	}
	if u := strings.TrimSpace(item.URL); u != "" {
		dlReq, derr := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if derr != nil {
			return resp.StatusCode, nil, derr
		}
		dlResp, derr := g.httpClient.Do(dlReq)
		if derr != nil {
			return resp.StatusCode, nil, fmt.Errorf("下载生成图失败: %w", derr)
		}
		defer dlResp.Body.Close()
		if dlResp.StatusCode < 200 || dlResp.StatusCode >= 300 {
			return dlResp.StatusCode, nil, fmt.Errorf("下载生成图 HTTP %d", dlResp.StatusCode)
		}
		imgBytes, derr := io.ReadAll(io.LimitReader(dlResp.Body, 30*1024*1024))
		if derr != nil {
			return dlResp.StatusCode, nil, derr
		}
		return resp.StatusCode, imgBytes, nil
	}
	return resp.StatusCode, nil, fmt.Errorf("图像接口未返回 b64_json 或 url")
}

func detectExt(raw []byte) string {
	switch http.DetectContentType(raw) {
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	default:
		return ".png"
	}
}
