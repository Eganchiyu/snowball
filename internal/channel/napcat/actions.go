package napcat

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"snowball/internal/core"
	"snowball/internal/memory"
)

type memberEntry struct {
	UserID   string
	Nickname string
	Card     string
	Role     string
}

func (m memberEntry) DisplayName() string {
	if s := strings.TrimSpace(m.Card); s != "" {
		return s
	}
	if s := strings.TrimSpace(m.Nickname); s != "" {
		return s
	}
	return m.UserID
}

type groupMembersSnapshot struct {
	members   []memberEntry
	fetchedAt time.Time
}

const memberCacheTTL = 10 * time.Minute

func (a *Adapter) getGroupMembersCached(ctx context.Context, gid string) ([]memberEntry, error) {
	gid = strings.TrimSpace(gid)
	if gid == "" {
		return nil, fmt.Errorf("empty group_id")
	}
	a.memberMu.RLock()
	if snap, ok := a.memberCache[gid]; ok && time.Since(snap.fetchedAt) < memberCacheTTL {
		out := append([]memberEntry(nil), snap.members...)
		a.memberMu.RUnlock()
		return out, nil
	}
	a.memberMu.RUnlock()

	gidNum, err := strconv.ParseInt(gid, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid group_id %q", gid)
	}
	data, err := a.CallAction(ctx, "get_group_member_list", map[string]any{"group_id": gidNum})
	if err != nil {
		return nil, err
	}
	var rawList []struct {
		UserID   json.Number `json:"user_id"`
		Nickname string      `json:"nickname"`
		Card     string      `json:"card"`
		Role     string      `json:"role"`
	}
	if err := json.Unmarshal(data, &rawList); err != nil {
		return nil, err
	}
	members := make([]memberEntry, 0, len(rawList))
	for _, r := range rawList {
		members = append(members, memberEntry{
			UserID:   r.UserID.String(),
			Nickname: strings.TrimSpace(r.Nickname),
			Card:     strings.TrimSpace(r.Card),
			Role:     strings.TrimSpace(r.Role),
		})
	}
	a.memberMu.Lock()
	a.memberCache[gid] = groupMembersSnapshot{members: members, fetchedAt: time.Now()}
	a.memberMu.Unlock()
	return members, nil
}

// ResolveUserName resolves a QQ user's display name in a group (or stranger nickname in private).
func (a *Adapter) ResolveUserName(ctx context.Context, gid, uid string) string {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return ""
	}
	if gid != "" && gid != "0" {
		if members, err := a.getGroupMembersCached(ctx, gid); err == nil {
			for _, m := range members {
				if m.UserID == uid {
					return m.DisplayName()
				}
			}
		}
	}
	if uidNum, err := strconv.ParseInt(uid, 10, 64); err == nil {
		if data, err := a.CallAction(ctx, "get_stranger_info", map[string]any{"user_id": uidNum}); err == nil {
			var info struct {
				Nickname string `json:"nickname"`
			}
			if json.Unmarshal(data, &info) == nil && strings.TrimSpace(info.Nickname) != "" {
				return strings.TrimSpace(info.Nickname)
			}
		}
	}
	return uid
}

// ResolveUserID resolves a numeric QQ ID or group nickname/card into a concrete QQ user_id.
func (a *Adapter) ResolveUserID(ctx context.Context, channel, target string) (string, error) {
	t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(target), "@"))
	if t == "" {
		return "", fmt.Errorf("empty target")
	}
	if _, err := strconv.ParseInt(t, 10, 64); err == nil {
		return t, nil
	}
	if strings.HasPrefix(channel, "qq:group:") {
		gid := strings.TrimPrefix(channel, "qq:group:")
		members, err := a.getGroupMembersCached(ctx, gid)
		if err != nil {
			return "", err
		}
		lower := strings.ToLower(t)
		// Exact match first, then substring match.
		for _, m := range members {
			if strings.ToLower(m.Card) == lower || strings.ToLower(m.Nickname) == lower {
				return m.UserID, nil
			}
		}
		for _, m := range members {
			if strings.Contains(strings.ToLower(m.Card), lower) || strings.Contains(strings.ToLower(m.Nickname), lower) {
				return m.UserID, nil
			}
		}
		return "", fmt.Errorf("未在群 %s 中找到匹配 %q 的成员", gid, t)
	}
	if strings.HasPrefix(channel, "qq:private:") {
		return strings.TrimPrefix(channel, "qq:private:"), nil
	}
	return "", fmt.Errorf("无法解析目标 %q 的 QQ 号", t)
}

// SendImageFile sends a regular (non-sticker) QQ image from a local file path or URL.
func (a *Adapter) SendImageFile(ctx context.Context, channel, pathOrURL string) error {
	pathOrURL = strings.TrimSpace(pathOrURL)
	if pathOrURL == "" {
		return fmt.Errorf("empty image path")
	}
	fileParam := pathOrURL
	if !strings.HasPrefix(pathOrURL, "http://") && !strings.HasPrefix(pathOrURL, "https://") && !strings.HasPrefix(pathOrURL, "base64://") {
		raw, err := os.ReadFile(pathOrURL)
		if err != nil {
			return fmt.Errorf("read image %s: %w", pathOrURL, err)
		}
		fileParam = "base64://" + base64.StdEncoding.EncodeToString(raw)
	}
	segs := []map[string]any{
		{
			"type": "image",
			"data": map[string]any{
				"file": fileParam,
			},
		},
	}
	return a.sendSegments(ctx, channel, segs)
}

// UploadFile uploads a local file via NapCat's upload_group_file / upload_private_file actions.
func (a *Adapter) UploadFile(ctx context.Context, channel, localPath, displayName string) error {
	absPath, err := filepath.Abs(strings.TrimSpace(localPath))
	if err != nil {
		return err
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return fmt.Errorf("file not accessible: %w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("cannot upload directory: %s", absPath)
	}
	name := strings.TrimSpace(displayName)
	if name == "" {
		name = filepath.Base(absPath)
	}
	uploadCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	if strings.HasPrefix(channel, "qq:group:") {
		gid, err := strconv.ParseInt(strings.TrimPrefix(channel, "qq:group:"), 10, 64)
		if err != nil {
			return err
		}
		_, err = a.CallAction(uploadCtx, "upload_group_file", map[string]any{
			"group_id": gid,
			"file":     absPath,
			"name":     name,
		})
		return err
	}
	if strings.HasPrefix(channel, "qq:private:") {
		uid, err := strconv.ParseInt(strings.TrimPrefix(channel, "qq:private:"), 10, 64)
		if err != nil {
			return err
		}
		_, err = a.CallAction(uploadCtx, "upload_private_file", map[string]any{
			"user_id": uid,
			"file":    absPath,
			"name":    name,
		})
		return err
	}
	return fmt.Errorf("unsupported channel for file upload: %s", channel)
}

// SendMasterPrivate sends a private QQ message (and optional images) to Master's primary QQ
// and records it into Master's private channel history for continuity.
func (a *Adapter) SendMasterPrivate(ctx context.Context, text string, images []string) error {
	masterID := strings.TrimSpace(a.cfg.MasterID)
	if masterID == "" && len(a.cfg.NapCat.MasterIDs) > 0 {
		masterID = strings.TrimSpace(a.cfg.NapCat.MasterIDs[0])
	}
	if masterID == "" {
		return fmt.Errorf("master_id is not configured")
	}
	ch := "qq:private:" + masterID
	var bubbles []string
	if s := strings.TrimSpace(text); s != "" {
		bubbles = append(bubbles, s)
	}
	if err := a.Send(ctx, core.OutboundMessage{
		Channel: ch,
		Bubbles: bubbles,
		Images:  images,
	}); err != nil {
		return err
	}
	content := strings.TrimSpace(text)
	if len(images) > 0 {
		if content != "" {
			content += "\n"
		}
		content += fmt.Sprintf("[发送了 %d 张图片]", len(images))
	}
	if content != "" && a.runtime != nil && a.runtime.Engine != nil {
		_, _ = a.runtime.Engine.Store.AppendEvent(memory.HistoryEvent{
			ID:        fmt.Sprintf("asst-priv-%d", time.Now().UnixNano()),
			Source:    "qq",
			Channel:   ch,
			Role:      "assistant",
			ActorName: a.cfg.Name,
			Kind:      "message",
			Content:   content,
			Timestamp: time.Now().UTC(),
		})
	}
	return nil
}

// ExecuteQQAction handles native QQ/NapCat queries and light operations for the qq_action tool.
func (a *Adapter) ExecuteQQAction(ctx context.Context, action string, params map[string]any) (string, error) {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "group_members":
		gid := strVal(params["group_id"])
		query := strings.ToLower(strings.TrimSpace(strVal(params["query"])))
		members, err := a.getGroupMembersCached(ctx, gid)
		if err != nil {
			return "", err
		}
		var lines []string
		for _, m := range members {
			if query != "" {
				if !strings.Contains(strings.ToLower(m.Card), query) &&
					!strings.Contains(strings.ToLower(m.Nickname), query) &&
					!strings.Contains(m.UserID, query) {
					continue
				}
			}
			roleTag := ""
			if m.Role == "owner" {
				roleTag = " [群主]"
			} else if m.Role == "admin" {
				roleTag = " [管理]"
			}
			extra := ""
			if m.Card != "" && m.Nickname != "" && m.Card != m.Nickname {
				extra = fmt.Sprintf(" (昵称:%s)", m.Nickname)
			}
			lines = append(lines, fmt.Sprintf("- %s%s QQ:%s%s", m.DisplayName(), extra, m.UserID, roleTag))
			if len(lines) >= 60 {
				lines = append(lines, fmt.Sprintf("...（共 %d 人，请用 query 关键词缩小范围）", len(members)))
				break
			}
		}
		if len(lines) == 0 {
			return "未找到匹配的群成员。", nil
		}
		return fmt.Sprintf("群 %s 成员（显示 %d 项）：\n%s", gid, len(lines), strings.Join(lines, "\n")), nil

	case "user_info":
		gid := strVal(params["group_id"])
		uidStr := strVal(params["user_id"])
		if uidStr == "" {
			return "", fmt.Errorf("缺少 user_id")
		}
		uidNum, err := strconv.ParseInt(uidStr, 10, 64)
		if err != nil {
			return "", fmt.Errorf("无效 user_id: %s", uidStr)
		}
		if gid != "" {
			if gidNum, gerr := strconv.ParseInt(gid, 10, 64); gerr == nil {
				if data, cerr := a.CallAction(ctx, "get_group_member_info", map[string]any{
					"group_id": gidNum,
					"user_id":  uidNum,
					"no_cache": false,
				}); cerr == nil {
					var info struct {
						Nickname string `json:"nickname"`
						Card     string `json:"card"`
						Sex      string `json:"sex"`
						Role     string `json:"role"`
						Title    string `json:"title"`
						Level    string `json:"level"`
					}
					if json.Unmarshal(data, &info) == nil {
						return fmt.Sprintf("QQ:%s | 群名片:%s | 昵称:%s | 身份:%s | 头衔:%s | 等级:%s",
							uidStr, info.Card, info.Nickname, info.Role, info.Title, info.Level), nil
					}
				}
			}
		}
		data, err := a.CallAction(ctx, "get_stranger_info", map[string]any{"user_id": uidNum})
		if err != nil {
			return "", err
		}
		var info struct {
			Nickname string `json:"nickname"`
			Sex      string `json:"sex"`
			Age      int    `json:"age"`
		}
		_ = json.Unmarshal(data, &info)
		return fmt.Sprintf("QQ:%s | 昵称:%s | 性别:%s | 年龄:%d", uidStr, info.Nickname, info.Sex, info.Age), nil

	case "group_files":
		gid := strVal(params["group_id"])
		gidNum, err := strconv.ParseInt(gid, 10, 64)
		if err != nil {
			return "", fmt.Errorf("无效 group_id: %s", gid)
		}
		folderID := strings.TrimSpace(strVal(params["folder_id"]))
		actionName := "get_group_root_files"
		reqParams := map[string]any{"group_id": gidNum}
		if folderID != "" {
			actionName = "get_group_files_by_folder"
			reqParams["folder_id"] = folderID
		}
		data, err := a.CallAction(ctx, actionName, reqParams)
		if err != nil {
			return "", err
		}
		var resp struct {
			Files []struct {
				FileID   string      `json:"file_id"`
				FileName string      `json:"file_name"`
				BusID    json.Number `json:"busid"`
				FileSize int64       `json:"file_size"`
				Uploader string      `json:"uploader_name"`
			} `json:"files"`
			Folders []struct {
				FolderID   string `json:"folder_id"`
				FolderName string `json:"folder_name"`
				TotalCount int    `json:"total_file_count"`
			} `json:"folders"`
		}
		if err := json.Unmarshal(data, &resp); err != nil {
			return "", err
		}
		var lines []string
		for _, fl := range resp.Folders {
			lines = append(lines, fmt.Sprintf("📁 %s (folder_id=%s, %d个文件)", fl.FolderName, fl.FolderID, fl.TotalCount))
		}
		for i, f := range resp.Files {
			if i >= 40 {
				lines = append(lines, fmt.Sprintf("...（共 %d 个文件）", len(resp.Files)))
				break
			}
			lines = append(lines, fmt.Sprintf("📄 %s (%dB, 上传:%s, file_id=%s, busid=%s)",
				f.FileName, f.FileSize, f.Uploader, f.FileID, f.BusID.String()))
		}
		if len(lines) == 0 {
			return "群文件目录为空。", nil
		}
		return strings.Join(lines, "\n"), nil

	case "download_group_file":
		gid := strVal(params["group_id"])
		fileID := strings.TrimSpace(strVal(params["file_id"]))
		if fileID == "" {
			return "", fmt.Errorf("缺少 file_id")
		}
		gidNum, err := strconv.ParseInt(gid, 10, 64)
		if err != nil {
			return "", fmt.Errorf("无效 group_id: %s", gid)
		}
		reqParams := map[string]any{"group_id": gidNum, "file_id": fileID}
		if b := strings.TrimSpace(strVal(params["busid"])); b != "" {
			if bn, berr := strconv.ParseInt(b, 10, 64); berr == nil {
				reqParams["busid"] = bn
			}
		}
		data, err := a.CallAction(ctx, "get_group_file_url", reqParams)
		if err != nil {
			return "", err
		}
		var resp struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(data, &resp); err != nil || strings.TrimSpace(resp.URL) == "" {
			return "", fmt.Errorf("未能获取群文件下载直链")
		}
		wsDir := a.cfg.Maid.WorkspaceDir
		if wsDir == "" {
			wsDir = filepath.Join(filepath.Dir(a.cfg.SeedDir), "workspace")
		}
		outDir := filepath.Join(wsDir, "group_files")
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return "", err
		}
		fname := sanitizeFileName(strVal(params["file_name"]))
		if fname == "" {
			fname = fmt.Sprintf("group_file_%d.bin", time.Now().Unix())
		}
		dst := filepath.Join(outDir, fname)
		dlCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, resp.URL, nil)
		if err != nil {
			return "", err
		}
		hresp, err := a.mediaHTTP.Do(req)
		if err != nil {
			return "", err
		}
		defer hresp.Body.Close()
		if hresp.StatusCode < 200 || hresp.StatusCode >= 300 {
			return "", fmt.Errorf("下载失败 HTTP %d", hresp.StatusCode)
		}
		raw, err := io.ReadAll(io.LimitReader(hresp.Body, 50*1024*1024))
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(dst, raw, 0o644); err != nil {
			return "", err
		}
		return fmt.Sprintf("群文件已下载到 %s（%d 字节）", dst, len(raw)), nil

	case "group_history":
		gid := strVal(params["group_id"])
		gidNum, err := strconv.ParseInt(gid, 10, 64)
		if err != nil {
			return "", fmt.Errorf("无效 group_id: %s", gid)
		}
		count := 15
		if c, ok := params["count"].(float64); ok && c > 0 {
			count = int(c)
		}
		if count > 30 {
			count = 30
		}
		data, err := a.CallAction(ctx, "get_group_msg_history", map[string]any{
			"group_id": gidNum,
			"count":    count,
		})
		if err != nil {
			return "", err
		}
		var resp struct {
			Messages []struct {
				Time    int64           `json:"time"`
				Sender  struct {
					Card     string `json:"card"`
					Nickname string `json:"nickname"`
				} `json:"sender"`
				Message json.RawMessage `json:"message"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(data, &resp); err != nil {
			return "", err
		}
		loc := a.cfg.Location()
		var lines []string
		for _, m := range resp.Messages {
			who := firstNonEmpty(m.Sender.Card, m.Sender.Nickname, "群友")
			t, media, _, _, _ := a.parseSegments(ctx, m.Message, a.cfg.NapCat.SelfID, gid, 1)
			for _, md := range media {
				if md.Kind == "sticker" && md.Caption != "" {
					t += " [表情:" + md.Caption + "]"
				} else {
					t += " [" + md.Kind + "]"
				}
			}
			ts := time.Unix(m.Time, 0).In(loc).Format("15:04")
			lines = append(lines, fmt.Sprintf("[%s] %s: %s", ts, who, truncateStr(t, 120)))
		}
		if len(lines) == 0 {
			return "未获取到近期群历史消息。", nil
		}
		return strings.Join(lines, "\n"), nil

	case "send_like":
		uidStr := strVal(params["user_id"])
		uidNum, err := strconv.ParseInt(uidStr, 10, 64)
		if err != nil {
			return "", fmt.Errorf("无效 user_id: %s", uidStr)
		}
		times := 1
		if t, ok := params["times"].(float64); ok && t >= 1 {
			times = int(t)
		}
		if times > 10 {
			times = 10
		}
		_, err = a.CallAction(ctx, "send_like", map[string]any{"user_id": uidNum, "times": times})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("已给 QQ:%s 点了 %d 个赞～", uidStr, times), nil

	default:
		return "", fmt.Errorf("不支持的 qq_action: %q", action)
	}
}

func sanitizeFileName(name string) string {
	name = filepath.Base(strings.TrimSpace(name))
	if name == "." || name == "/" || name == "" {
		return ""
	}
	replacer := strings.NewReplacer("/", "_", "\\", "_", "..", "_", "\x00", "")
	return replacer.Replace(name)
}
