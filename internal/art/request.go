package art

import (
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const maxOutputs = 4

// Reference keeps the bytes' source and the prompt binding together in upload order.
type Reference struct {
	Path  string
	Label string
}

type GenerateRequest struct {
	Prompt        string
	References    []Reference
	MaskPath      string
	Size          string
	AspectRatio   string
	Quality       string
	Background    string
	InputFidelity string
	OutputFormat  string
	Seed          *int64
	Count         int           // 0 means one image
	inputs        []os.FileInfo // identity captured at submission (references, then optional mask)
}

var sizeRE = regexp.MustCompile(`^([1-9][0-9]{0,3})x([1-9][0-9]{0,3})$`)

var ratios = map[string]string{
	"1:1": "1024x1024", "2:3": "1024x1536", "3:2": "1536x1024",
	"3:4": "1152x1536", "4:3": "1536x1152", "9:16": "864x1536", "16:9": "1536x864",
	"square": "1024x1024", "portrait": "1024x1536", "vertical": "1024x1536",
	"landscape": "1536x1024", "horizontal": "1536x1024",
}

// ResolveImageSize returns the explicit size (if supplied) or the requested ratio preset.
func ResolveImageSize(size, aspectRatio string) string {
	if size = strings.TrimSpace(size); size != "" {
		return strings.ReplaceAll(strings.ToLower(size), "*", "x")
	}
	if aspectRatio = strings.ToLower(strings.TrimSpace(aspectRatio)); aspectRatio != "" {
		return ratios[aspectRatio]
	}
	return "1024x1024"
}

func (g *Generator) isMagpie() bool {
	u, err := url.Parse(g.cfg.BaseURL)
	return err == nil && strings.EqualFold(u.Hostname(), "magpieimage.sualoom.com")
}

func (g *Generator) ReferenceLimit() int {
	if g.cfg.MaxReferences > 0 {
		return min(g.cfg.MaxReferences, 16)
	}
	if g.isMagpie() {
		return 8 // Published limit in the deployed gateway's Studio; not a server-side contract.
	}
	return 4
}

func (g *Generator) protocol() string {
	p := strings.ToLower(strings.TrimSpace(g.cfg.Protocol))
	if p != "" && p != "auto" {
		return p
	}
	if strings.HasPrefix(strings.ToLower(g.cfg.Model), "wan") {
		return "dashscope"
	}
	return "openai"
}

func (g *Generator) editField(refs int) string {
	if f := strings.TrimSpace(g.cfg.EditImageField); f != "" && f != "auto" {
		return f
	}
	if g.isMagpie() || refs == 1 {
		return "image"
	}
	return "image[]"
}

func (g *Generator) targetSize(req GenerateRequest) string {
	if g.isMagpie() && strings.TrimSpace(req.Size) == "" {
		// Match the current gateway's published Studio presets (ratio rounding is reported).
		switch req.AspectRatio {
		case "3:4":
			return "1024x1365"
		case "4:3":
			return "1365x1024"
		case "16:9":
			return "1920x1088"
		case "9:16":
			return "1088x1920"
		}
	}
	return ResolveImageSize(req.Size, req.AspectRatio)
}

func normalize(v string) string { return strings.ToLower(strings.TrimSpace(v)) }

func (g *Generator) validate(req GenerateRequest) (GenerateRequest, error) {
	if !g.cfg.Enabled {
		return req, fmt.Errorf("画图功能未启用（art.enabled=false）")
	}
	u, err := url.Parse(g.cfg.BaseURL)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.RawQuery != "" || u.Fragment != "" || u.User != nil || g.cfg.APIKey == "" || g.cfg.Model == "" {
		return req, fmt.Errorf("画图配置无效，请检查 art.base_url、api_key 和 model")
	}
	req.Prompt = strings.TrimSpace(req.Prompt)
	if req.Prompt == "" {
		return req, fmt.Errorf("prompt 不能为空")
	}
	if len(req.References) > g.ReferenceLimit() {
		return req, fmt.Errorf("参考图最多支持 %d 张（本次 %d 张）", g.ReferenceLimit(), len(req.References))
	}
	req.Size, req.AspectRatio = normalize(req.Size), normalize(req.AspectRatio)
	if req.AspectRatio != "" && ratios[req.AspectRatio] == "" {
		return req, fmt.Errorf("不支持的 aspect_ratio：%q", req.AspectRatio)
	}
	if size := g.targetSize(req); size != "auto" && !sizeRE.MatchString(size) {
		return req, fmt.Errorf("size 需为 WIDTHxHEIGHT（如 1536x1024）或 auto")
	}
	req.Quality, req.Background = normalize(req.Quality), normalize(req.Background)
	req.InputFidelity, req.OutputFormat = normalize(req.InputFidelity), normalize(req.OutputFormat)
	if req.OutputFormat == "jpg" {
		req.OutputFormat = "jpeg"
	}
	for _, field := range []struct{ name, value, allowed string }{
		{"quality", req.Quality, "low medium high auto"},
		{"background", req.Background, "opaque transparent auto"},
		{"input_fidelity", req.InputFidelity, "low high"},
		{"output_format", req.OutputFormat, "png webp jpeg"},
	} {
		if field.value != "" && !slices.Contains(strings.Fields(field.allowed), field.value) {
			return req, fmt.Errorf("%s 不支持值 %q", field.name, field.value)
		}
	}
	if req.Count == 0 {
		req.Count = 1
	}
	if req.Count < 1 || req.Count > maxOutputs {
		return req, fmt.Errorf("n 必须在 1–%d 之间", maxOutputs)
	}
	if len(req.References) == 0 && (req.MaskPath != "" || req.InputFidelity != "") {
		return req, fmt.Errorf("mask_path 与 input_fidelity 仅用于有参考图的编辑")
	}
	if req.Background == "transparent" && req.OutputFormat == "jpeg" {
		return req, fmt.Errorf("透明背景不能使用 JPEG")
	}
	switch g.protocol() {
	case "openai":
		if f := g.editField(len(req.References)); f != "image" && f != "image[]" {
			return req, fmt.Errorf("art.edit_image_field 必须为 auto、image 或 image[]")
		}
		if len(req.References) > 0 && strings.HasPrefix(normalize(g.cfg.Model), "dall-e-3") {
			return req, fmt.Errorf("dall-e-3 不支持参考图编辑")
		}
	case "dashscope":
		if req.MaskPath != "" || req.InputFidelity != "" || req.Background != "" || req.Quality != "" || req.OutputFormat != "" {
			return req, fmt.Errorf("DashScope 此画图协议不支持 mask_path、input_fidelity、background、quality 或 output_format")
		}
	default:
		return req, fmt.Errorf("art.protocol 必须为 auto、openai 或 dashscope")
	}
	return req, nil
}

func dimensions(size string) (int, int) {
	m := sizeRE.FindStringSubmatch(size)
	if m == nil {
		return 0, 0
	}
	w, _ := strconv.Atoi(m[1])
	h, _ := strconv.Atoi(m[2])
	return w, h
}
