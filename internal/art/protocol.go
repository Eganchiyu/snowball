package art

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

var optionRE = regexp.MustCompile(`^[a-z_]{1,32}$`)

// Only an identified parameter rejection is safe to retry. In particular, never
// retry moderation, busy, ambiguous, download, timeout, or transport failures.
func (e *rejected) rejects(key string) bool {
	if e.status != 400 && e.status != 422 {
		return false
	}
	if e.param != "" {
		return e.param == key
	}
	mentions := regexp.MustCompile(`\b` + key + `\b`).MatchString(e.detail)
	if !mentions {
		return false
	}
	for _, signal := range []string{"unsupported", "not supported", "unknown parameter", "unrecognized", "extra inputs", "invalid parameter", "invalid value", "not permitted", "not allowed"} {
		if strings.Contains(e.detail, signal) {
			return true
		}
	}
	return false
}

func (g *Generator) callOpenAI(ctx context.Context, req GenerateRequest, prompt string, refs []upload, mask *upload) ([]imageItem, []string, error) {
	fields := map[string]string{"model": g.cfg.Model, "prompt": prompt, "n": strconv.Itoa(req.Count), "size": g.targetSize(req)}
	droppable := map[string]bool{}
	gpt := strings.Contains(normalize(g.cfg.Model), "gpt-image")
	if !gpt && !g.isMagpie() {
		fields["response_format"] = "b64_json"
		droppable["response_format"] = true
	}
	for _, f := range []struct{ key, value, def string }{
		{"quality", req.Quality, "high"}, {"background", req.Background, "opaque"}, {"input_fidelity", req.InputFidelity, "high"}, {"output_format", req.OutputFormat, ""},
	} {
		if f.key == "input_fidelity" && len(refs) == 0 {
			continue
		}
		if f.value != "" {
			fields[f.key] = f.value
		} else if gpt && f.def != "" {
			fields[f.key] = f.def
			droppable[f.key] = true
		}
	}
	if req.Background == "transparent" && req.OutputFormat == "" {
		fields["output_format"] = "png"
		droppable["output_format"] = true
	}
	if req.Seed != nil {
		fields["seed"] = strconv.FormatInt(*req.Seed, 10)
	}
	if req.Size == "" && req.AspectRatio == "" {
		droppable["size"] = true
	}
	var warnings []string
	for {
		var resp struct {
			Data []imageItem `json:"data"`
		}
		var err error
		if len(refs) == 0 {
			var body []byte
			body, err = json.Marshal(intFields(fields))
			if err == nil {
				err = g.post(ctx, g.cfg.BaseURL+"/images/generations", "application/json", bytes.NewReader(body), int64(len(body)), &resp)
			}
		} else {
			err = g.multipart(ctx, fields, refs, mask, &resp)
		}
		if err == nil {
			return resp.Data, warnings, nil
		}
		api, ok := err.(*rejected)
		if !ok || ctx.Err() != nil {
			return nil, warnings, err
		}
		var next string
		for _, key := range []string{"response_format", "input_fidelity", "output_format", "background", "quality", "size"} {
			if _, present := fields[key]; present && droppable[key] && api.rejects(key) {
				next = key
				break
			}
		}
		if next == "" {
			return nil, warnings, err
		}
		delete(fields, next)
		if next != "response_format" {
			warnings = append(warnings, fmt.Sprintf("端点不接受默认参数 %s，已交由端点决定", next))
		}
	}
}

func (g *Generator) callDashScope(ctx context.Context, req GenerateRequest, prompt string, refs []upload) ([]imageItem, error) {
	base := strings.TrimSuffix(g.cfg.BaseURL, "/compatible-mode/v1")
	endpoint := base + "/api/v1/services/aigc/multimodal-generation/generation"
	contents := make([]map[string]string, 0, len(refs)+1)
	for _, u := range refs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var data strings.Builder
		data.Grow(base64.StdEncoding.EncodedLen(int(u.size)) + 32)
		data.WriteString("data:image/" + u.info.format + ";base64,")
		enc := base64.NewEncoder(base64.StdEncoding, &data)
		if _, err := io.Copy(enc, u.reader()); err != nil {
			return nil, err
		}
		if err := enc.Close(); err != nil {
			return nil, err
		}
		contents = append(contents, map[string]string{"image": data.String()})
	}
	contents = append(contents, map[string]string{"text": prompt})
	params := map[string]any{"n": req.Count}
	if size := g.targetSize(req); size != "auto" {
		params["size"] = strings.ReplaceAll(size, "x", "*")
	}
	if req.Seed != nil {
		params["seed"] = *req.Seed
	}
	payload := map[string]any{"model": g.cfg.Model, "input": map[string]any{"messages": []any{map[string]any{"role": "user", "content": contents}}}, "parameters": params}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Output struct {
			Choices []struct {
				Message struct {
					Content []struct {
						Image string `json:"image"`
					} `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		} `json:"output"`
	}
	if err := g.post(ctx, endpoint, "application/json", bytes.NewReader(body), int64(len(body)), &resp); err != nil {
		return nil, err
	}
	var items []imageItem
	for _, c := range resp.Output.Choices {
		for _, part := range c.Message.Content {
			if part.Image != "" {
				items = append(items, imageItem{URL: part.Image})
			}
		}
	}
	return items, nil
}
