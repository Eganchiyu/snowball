package napcat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"snowball/internal/llm"
)

const (
	mediaDownloadMaxBytes = 15 * 1024 * 1024
	mediaCacheMaxAge      = 7 * 24 * time.Hour
	mediaCacheMaxBytes    = 500 * 1024 * 1024
)

type captionJob struct {
	localPath string
	cacheKeys []string
}

func newDirectHTTPClient(timeout time.Duration) *http.Client {
	// Bypass proxy env vars for local/QQ CDN media downloads so unstable proxies never break QQ images.
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}
}

func (a *Adapter) mediaCacheDir() string {
	return filepath.Join(a.runtime.Engine.Seed.Dir, "media_cache")
}

// downloadMedia fetches an inbound QQ image/sticker into seed/media_cache/ and returns
// (localPath, sha256Hex, error). Reuses existing cached files when already present.
func (a *Adapter) downloadMedia(ctx context.Context, rawURL string) (string, string, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return "", "", fmt.Errorf("empty media url")
	}
	cacheDir := a.mediaCacheDir()
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return "", "", err
	}

	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Linux) Snowball/1.0")
	resp, err := a.mediaHTTP.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("http %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, mediaDownloadMaxBytes+1))
	if err != nil {
		return "", "", err
	}
	if len(raw) == 0 || len(raw) > mediaDownloadMaxBytes {
		return "", "", fmt.Errorf("invalid media size %d", len(raw))
	}

	sum := sha256.Sum256(raw)
	hashHex := hex.EncodeToString(sum[:])
	ext := detectImageExt(raw)
	dst := filepath.Join(cacheDir, hashHex[:24]+ext)
	if _, err := os.Stat(dst); err != nil {
		tmp := dst + ".tmp"
		if werr := os.WriteFile(tmp, raw, 0o644); werr != nil {
			return "", "", werr
		}
		if rerr := os.Rename(tmp, dst); rerr != nil {
			_ = os.Remove(tmp)
			return "", "", rerr
		}
	}
	return dst, hashHex, nil
}

func detectImageExt(raw []byte) string {
	ct := http.DetectContentType(raw)
	switch ct {
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/jpeg":
		return ".jpg"
	default:
		return ".bin"
	}
}

// PruneMediaCache deletes expired (>maxAge) or excess (>maxBytes) cached media files.
func PruneMediaCache(dir string, maxAge time.Duration, maxBytes int64, now time.Time) (int, int64) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0
	}
	type fileEntry struct {
		path    string
		size    int64
		modTime time.Time
	}
	var kept []fileEntry
	var totalBytes int64
	removed := 0
	var removedBytes int64

	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			continue
		}
		p := filepath.Join(dir, ent.Name())
		if maxAge > 0 && now.Sub(info.ModTime()) > maxAge {
			if os.Remove(p) == nil {
				removed++
				removedBytes += info.Size()
			}
			continue
		}
		kept = append(kept, fileEntry{path: p, size: info.Size(), modTime: info.ModTime()})
		totalBytes += info.Size()
	}

	if maxBytes > 0 && totalBytes > maxBytes {
		sort.Slice(kept, func(i, j int) bool { return kept[i].modTime.Before(kept[j].modTime) })
		for _, f := range kept {
			if totalBytes <= maxBytes {
				break
			}
			if os.Remove(f.path) == nil {
				totalBytes -= f.size
				removed++
				removedBytes += f.size
			}
		}
	}
	return removed, removedBytes
}

func (a *Adapter) enqueueStickerCaption(localPath string, keys ...string) {
	if localPath == "" || a.llm == nil || !a.llm.HasVisionProvider() {
		return
	}
	var cleanKeys []string
	for _, k := range keys {
		if s := strings.TrimSpace(k); s != "" {
			cleanKeys = append(cleanKeys, s)
		}
	}
	if len(cleanKeys) == 0 {
		return
	}
	dedupKey := cleanKeys[0]
	a.captionMu.Lock()
	if a.captionInFlight[dedupKey] {
		a.captionMu.Unlock()
		return
	}
	a.captionInFlight[dedupKey] = true
	a.captionMu.Unlock()

	select {
	case a.captionCh <- captionJob{localPath: localPath, cacheKeys: cleanKeys}:
	default:
		a.captionMu.Lock()
		delete(a.captionInFlight, dedupKey)
		a.captionMu.Unlock()
	}
}

func (a *Adapter) runBackgroundWorkers(ctx context.Context) {
	// Initial + periodic media cache pruning.
	go func() {
		_, _ = PruneMediaCache(a.mediaCacheDir(), mediaCacheMaxAge, mediaCacheMaxBytes, time.Now())
		t := time.NewTicker(6 * time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				n, b := PruneMediaCache(a.mediaCacheDir(), mediaCacheMaxAge, mediaCacheMaxBytes, time.Now())
				if n > 0 {
					a.logger.Info("[MEDIA] cache pruned", "removed", n, "bytes", b)
				}
			}
		}
	}()

	// Single-worker async sticker captioner (never blocks chat loop).
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case job := <-a.captionCh:
				a.captionOneSticker(ctx, job)
			}
		}
	}()
}

func (a *Adapter) captionOneSticker(ctx context.Context, job captionJob) {
	defer func() {
		if len(job.cacheKeys) > 0 {
			a.captionMu.Lock()
			delete(a.captionInFlight, job.cacheKeys[0])
			a.captionMu.Unlock()
		}
	}()

	dataURI := llm.InlineImageURL(job.localPath, 512)
	if !strings.HasPrefix(dataURI, "data:") {
		return
	}

	reqCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	temp := 0.2
	resp, err := a.llm.Chat(reqCtx, llm.ChatRequest{
		SystemPrompt: "你是表情包识图打标助手。请用 6~18 个简短中文字符描述这张 QQ 表情包的画面、文字与情绪（例如：小猫捂脸害羞写着好尴尬）。只输出一句纯文本描述，不要标点引号或多余解释。",
		Messages: []llm.Message{
			{
				Role: "user",
				Content: []llm.ContentPart{
					{Type: "text", Text: "请简要描述这个表情包："},
					{Type: "image_url", ImageURL: &llm.ImageURL{URL: dataURI}},
				},
			},
		},
		Temperature: &temp,
		MaxTokens:   64,
	})
	if err != nil {
		return
	}
	caption := strings.TrimSpace(strings.Trim(resp.Content, `"'「」[]`))
	if caption == "" {
		return
	}
	if rs := []rune(caption); len(rs) > 36 {
		caption = string(rs[:36])
	}
	for _, k := range job.cacheKeys {
		_ = a.runtime.Engine.Store.SaveStickerCaption(k, caption)
	}
	a.logger.Info("[STICKER] captioned", "key", job.cacheKeys[0], "caption", caption)
}
