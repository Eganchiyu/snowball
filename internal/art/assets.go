package art

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Asset describes one character/style reference entry persisted in seed/art_assets.json.
type Asset struct {
	Key         string   `json:"key"`
	Owner       string   `json:"owner"`
	Description string   `json:"description"`
	Reference   string   `json:"reference"` // relative to seedDir or absolute path
	Tags        []string `json:"tags"`
	Aliases     []string `json:"aliases"`
	UpdatedAt   string   `json:"updated_at"`
}

// Label renders a compact "key（owner）：description" string for multi-reference legends.
func (a Asset) Label() string {
	head := a.Key
	if a.Owner != "" && a.Owner != a.Key {
		head = fmt.Sprintf("%s（%s）", a.Key, a.Owner)
	}
	if desc := strings.TrimSpace(a.Description); desc != "" {
		return head + "：" + desc
	}
	return head
}

type assetsFile struct {
	Version int     `json:"version"`
	Assets  []Asset `json:"assets"`
}

// AssetStore manages Yuki's character reference library under <seed>/art_assets.json.
type AssetStore struct {
	mu      sync.RWMutex
	seedDir string
	path    string
}

// NewAssetStore creates an AssetStore anchored at seedDir.
func NewAssetStore(seedDir string) *AssetStore {
	return &AssetStore{
		seedDir: seedDir,
		path:    filepath.Join(seedDir, "art_assets.json"),
	}
}

func (s *AssetStore) loadLocked() ([]Asset, error) {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var af assetsFile
	if err := json.Unmarshal(raw, &af); err != nil {
		return nil, err
	}
	return af.Assets, nil
}

func (s *AssetStore) saveLocked(assets []Asset) error {
	raw, err := json.MarshalIndent(assetsFile{Version: 1, Assets: assets}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// List returns all registered art assets.
func (s *AssetStore) List() ([]Asset, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.loadLocked()
}

// FormatSummary returns a compact overview of registered character references for prompts/tools.
func (s *AssetStore) FormatSummary() string {
	assets, err := s.List()
	if err != nil || len(assets) == 0 {
		return "（暂无登记角色立绘资产）"
	}
	var lines []string
	for _, a := range assets {
		refPath := s.absRefPath(a.Reference)
		mark := "✓"
		if _, err := os.Stat(refPath); err != nil {
			mark = "缺图"
		}
		lines = append(lines, fmt.Sprintf("- %s（%s）[%s]：%s", a.Key, a.Owner, mark, a.Description))
	}
	return strings.Join(lines, "\n")
}

func (s *AssetStore) absRefPath(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	if filepath.IsAbs(ref) {
		return ref
	}
	return filepath.Join(s.seedDir, ref)
}

// Find looks up an asset by key, owner, or alias (case-insensitive).
func (s *AssetStore) Find(query string) (Asset, string, bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return Asset{}, "", false
	}
	assets, err := s.List()
	if err != nil {
		return Asset{}, "", false
	}
	// Exact match first.
	for _, a := range assets {
		if strings.ToLower(a.Key) == q || strings.ToLower(a.Owner) == q {
			return a, s.absRefPath(a.Reference), true
		}
		for _, al := range a.Aliases {
			if strings.ToLower(strings.TrimSpace(al)) == q {
				return a, s.absRefPath(a.Reference), true
			}
		}
	}
	// Substring match fallback.
	for _, a := range assets {
		if strings.Contains(strings.ToLower(a.Key), q) || strings.Contains(strings.ToLower(a.Owner), q) {
			return a, s.absRefPath(a.Reference), true
		}
	}
	return Asset{}, "", false
}

// ResolveReference resolves either a registered character name/alias or a local image file path.
func (s *AssetStore) ResolveReference(ref string) (absPath string, matchedAsset *Asset, err error) {
	clean := strings.TrimSpace(strings.Trim(ref, "`'\""))
	if clean == "" {
		return "", nil, fmt.Errorf("空参考图引用")
	}
	if a, p, ok := s.Find(clean); ok {
		if _, serr := os.Stat(p); serr != nil {
			return "", nil, fmt.Errorf("角色 %q 的立绘文件缺失: %s", a.Key, p)
		}
		cp := a
		return p, &cp, nil
	}
	cand := clean
	if !filepath.IsAbs(cand) {
		if _, serr := os.Stat(filepath.Join(s.seedDir, cand)); serr == nil {
			cand = filepath.Join(s.seedDir, cand)
		}
	}
	info, serr := os.Stat(cand)
	if serr != nil || info.IsDir() {
		return "", nil, fmt.Errorf("未找到参考图或角色 %q", clean)
	}
	return cand, nil, nil
}

// Save upserts a character reference asset; if srcImagePath is provided, copies it into seed/assets/character/.
func (s *AssetStore) Save(key, owner, description, srcImagePath string, tags, aliases []string) (Asset, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return Asset{}, fmt.Errorf("key 不能为空")
	}
	if strings.TrimSpace(owner) == "" {
		owner = key
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	assets, err := s.loadLocked()
	if err != nil {
		return Asset{}, err
	}

	var relRef string
	if src := strings.TrimSpace(srcImagePath); src != "" {
		ext := strings.ToLower(filepath.Ext(src))
		if ext == "" {
			ext = ".png"
		}
		charDir := filepath.Join(s.seedDir, "assets", "character")
		if err := os.MkdirAll(charDir, 0o755); err != nil {
			return Asset{}, err
		}
		safeKey := strings.NewReplacer("/", "_", "\\", "_", "..", "_", " ", "_").Replace(key)
		dstName := safeKey + "_reference" + ext
		dstPath := filepath.Join(charDir, dstName)
		if absSrc, _ := filepath.Abs(src); absSrc != dstPath {
			if err := copyFile(src, dstPath); err != nil {
				return Asset{}, fmt.Errorf("复制参考图失败: %w", err)
			}
		}
		relRef = filepath.ToSlash(filepath.Join("assets", "character", dstName))
	}

	nowStr := time.Now().Format("2006-01-02 15:04")
	updated := false
	var saved Asset
	for i := range assets {
		if strings.EqualFold(assets[i].Key, key) {
			assets[i].Owner = owner
			if strings.TrimSpace(description) != "" {
				assets[i].Description = strings.TrimSpace(description)
			}
			if relRef != "" {
				assets[i].Reference = relRef
			}
			if len(tags) > 0 {
				assets[i].Tags = tags
			}
			if len(aliases) > 0 {
				assets[i].Aliases = aliases
			}
			assets[i].UpdatedAt = nowStr
			saved = assets[i]
			updated = true
			break
		}
	}
	if !updated {
		if relRef == "" {
			return Asset{}, fmt.Errorf("首次登记角色 %q 需要提供有效 image_path", key)
		}
		saved = Asset{
			Key:         key,
			Owner:       owner,
			Description: strings.TrimSpace(description),
			Reference:   relRef,
			Tags:        tags,
			Aliases:     aliases,
			UpdatedAt:   nowStr,
		}
		assets = append(assets, saved)
	}
	if err := s.saveLocked(assets); err != nil {
		return Asset{}, err
	}
	return saved, nil
}

// Delete removes a non-builtin asset by key.
func (s *AssetStore) Delete(key string) (bool, error) {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "yuki" || k == "master" {
		return false, fmt.Errorf("核心人设 %q 不允许删除", key)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	assets, err := s.loadLocked()
	if err != nil {
		return false, err
	}
	var kept []Asset
	removed := false
	for _, a := range assets {
		if strings.ToLower(a.Key) == k {
			removed = true
			continue
		}
		kept = append(kept, a)
	}
	if !removed {
		return false, nil
	}
	return true, s.saveLocked(kept)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}
