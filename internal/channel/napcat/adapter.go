package napcat

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"snowball/internal/config"
	"snowball/internal/core"
	"snowball/internal/llm"
)

// Adapter connects Snowball to a NapCat OneBot v11 WebSocket server.
type Adapter struct {
	cfg     *config.Config
	runtime *core.Runtime
	llm     *llm.Client
	logger  *slog.Logger

	connMu  sync.Mutex
	conn    *websocket.Conn
	writeMu sync.Mutex

	echoSeq   atomic.Uint64
	pendingMu sync.Mutex
	pending   map[string]chan actionResponse
}

type actionResponse struct {
	Status  string          `json:"status"`
	Retcode int             `json:"retcode"`
	Data    json.RawMessage `json:"data"`
	Echo    string          `json:"echo"`
}

// NewAdapter constructs a NapCat OneBot v11 adapter.
func NewAdapter(cfg *config.Config, rt *core.Runtime, llmClient *llm.Client, logger *slog.Logger) *Adapter {
	if logger == nil {
		logger = slog.Default()
	}
	return &Adapter{
		cfg:     cfg,
		runtime: rt,
		llm:     llmClient,
		logger:  logger,
		pending: make(map[string]chan actionResponse),
	}
}

// Run maintains a persistent WebSocket connection with exponential backoff reconnect until ctx cancels.
func (a *Adapter) Run(ctx context.Context) error {
	backoff := 2 * time.Second
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := a.connectAndServe(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		a.logger.Warn("napcat ws disconnected, reconnecting", "err", err, "backoff", backoff)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (a *Adapter) connectAndServe(ctx context.Context) error {
	hdr := http.Header{}
	if tok := strings.TrimSpace(a.cfg.NapCat.AccessToken); tok != "" {
		hdr.Set("Authorization", "Bearer "+tok)
	}
	dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	conn, _, err := dialer.DialContext(ctx, a.cfg.NapCat.WSURL, hdr)
	if err != nil {
		return err
	}
	conn.SetReadLimit(64 * 1024 * 1024) // support large base64/forward payloads

	a.connMu.Lock()
	a.conn = conn
	a.connMu.Unlock()
	defer func() {
		a.connMu.Lock()
		if a.conn == conn {
			a.conn = nil
		}
		a.connMu.Unlock()
		_ = conn.Close()
	}()

	a.logger.Info("napcat ws connected", "url", a.cfg.NapCat.WSURL)

	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		a.dispatchFrame(ctx, data)
	}
}

func (a *Adapter) dispatchFrame(ctx context.Context, raw []byte) {
	var env struct {
		Echo        string          `json:"echo"`
		Status      string          `json:"status"`
		Retcode     int             `json:"retcode"`
		Data        json.RawMessage `json:"data"`
		PostType    string          `json:"post_type"`
		MessageType string          `json:"message_type"`
		NoticeType  string          `json:"notice_type"`
		SubType     string          `json:"sub_type"`
		SelfID      json.Number     `json:"self_id"`
		UserID      json.Number     `json:"user_id"`
		TargetID    json.Number     `json:"target_id"`
		GroupID     json.Number     `json:"group_id"`
		MessageID   json.Number     `json:"message_id"`
		RawMessage  string          `json:"raw_message"`
		Message     json.RawMessage `json:"message"`
		Sender      struct {
			Nickname string `json:"nickname"`
			Card     string `json:"card"`
		} `json:"sender"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return
	}

	// 1. Action response matching pending echo.
	if env.Echo != "" {
		a.pendingMu.Lock()
		ch := a.pending[env.Echo]
		delete(a.pending, env.Echo)
		a.pendingMu.Unlock()
		if ch != nil {
			ch <- actionResponse{
				Status:  env.Status,
				Retcode: env.Retcode,
				Data:    env.Data,
				Echo:    env.Echo,
			}
		}
		return
	}

	selfID := env.SelfID.String()
	if selfID == "" {
		selfID = a.cfg.NapCat.SelfID
	}

	// 2. Poke notice.
	if env.PostType == "notice" && env.NoticeType == "notify" && env.SubType == "poke" {
		if env.TargetID.String() != selfID || env.UserID.String() == selfID {
			return
		}
		uid := env.UserID.String()
		ch := "qq:private:" + uid
		if gid := env.GroupID.String(); gid != "" && gid != "0" {
			if !a.isAllowedGroup(gid) {
				return
			}
			ch = "qq:group:" + gid
		}
		a.runtime.Submit(core.Event{
			ID:              fmt.Sprintf("poke-%d", time.Now().UnixNano()),
			Source:          "qq",
			Channel:         ch,
			Actor:           core.Actor{ID: uid, Name: uid, IsMaster: a.cfg.IsMasterID(uid), IsBot: a.cfg.IsKnownBotID(uid)},
			Kind:            "poke",
			Content:         "（戳了戳你）",
			AddressedToSelf: true,
			Timestamp:       time.Now().UTC(),
		})
		return
	}

	if env.PostType != "message" {
		return
	}

	uid := env.UserID.String()
	if uid == "" || uid == selfID {
		return
	}
	isMaster := a.cfg.IsMasterID(uid)
	isBot := a.cfg.IsKnownBotID(uid)
	actorName := strings.TrimSpace(env.Sender.Card)
	if actorName == "" {
		actorName = strings.TrimSpace(env.Sender.Nickname)
	}
	if actorName == "" {
		actorName = uid
	}

	var channel string
	isGroup := env.MessageType == "group"
	gid := env.GroupID.String()
	if isGroup {
		if !a.isAllowedGroup(gid) {
			return
		}
		channel = "qq:group:" + gid
	} else {
		if !a.cfg.NapCat.AllowAllPrivate && !isMaster {
			return
		}
		channel = "qq:private:" + uid
	}

	// Parse message segments asynchronously if forward/reply expansion needs WS round-trips.
	go func() {
		text, media, addressedSelf, addressedOther, replySummary := a.parseSegments(ctx, env.Message, selfID, 0)
		if text == "" && len(media) == 0 && strings.TrimSpace(env.RawMessage) != "" {
			text = strings.TrimSpace(env.RawMessage)
		}
		if !isGroup {
			addressedSelf = true
		}

		// Zero-LLM fast-path for Yuki control commands (/开启 /关闭 /切换 /查询 /刷新 /日记 /整理).
		if a.tryHandleCommand(ctx, channel, gid, isGroup, isMaster, text) {
			return
		}

		a.runtime.Submit(core.Event{
			ID:               "qq-" + env.MessageID.String(),
			Source:           "qq",
			Channel:          channel,
			Actor:            core.Actor{ID: uid, Name: actorName, IsMaster: isMaster, IsBot: isBot},
			Kind:             "message",
			Content:          text,
			Media:            media,
			PlatformMsgID:    env.MessageID.String(),
			ReplyToSummary:   replySummary,
			AddressedToSelf:  addressedSelf,
			AddressedToOther: addressedOther,
			Timestamp:        time.Now().UTC(),
		})
	}()
}

// CallAction sends a OneBot v11 WS action and waits for its matching echo response.
func (a *Adapter) CallAction(ctx context.Context, action string, params map[string]any) (json.RawMessage, error) {
	a.connMu.Lock()
	conn := a.conn
	a.connMu.Unlock()
	if conn == nil {
		return nil, fmt.Errorf("napcat ws not connected")
	}

	echo := fmt.Sprintf("sb-%d", a.echoSeq.Add(1))
	ch := make(chan actionResponse, 1)
	a.pendingMu.Lock()
	a.pending[echo] = ch
	a.pendingMu.Unlock()
	defer func() {
		a.pendingMu.Lock()
		delete(a.pending, echo)
		a.pendingMu.Unlock()
	}()

	payload := map[string]any{
		"action": action,
		"params": params,
		"echo":   echo,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	a.writeMu.Lock()
	err = conn.WriteMessage(websocket.TextMessage, raw)
	a.writeMu.Unlock()
	if err != nil {
		return nil, err
	}

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(15 * time.Second):
		return nil, fmt.Errorf("napcat action %s timeout", action)
	case resp := <-ch:
		if resp.Retcode != 0 && resp.Status != "ok" {
			return resp.Data, fmt.Errorf("napcat action %s failed (retcode=%d)", action, resp.Retcode)
		}
		return resp.Data, nil
	}
}

var memeTagRe = regexp.MustCompile(`\[MEME:([^\]]+)\]`)

// Send implements core.Sender: delivers multi-bubble text with human-like pacing and optional stickers.
// Supports both explicit msg.Meme and inline [MEME:xxx] tags inside bubbles (sent with sub_type=1).
func (a *Adapter) Send(ctx context.Context, msg core.OutboundMessage) error {
	gap := time.Duration(a.cfg.NapCat.BubbleGapMs) * time.Millisecond
	replyCtx := strings.Join(msg.Bubbles, " ")
	sentTextCount := 0
	sentMemeCount := 0

	for _, rawBubble := range msg.Bubbles {
		rawBubble = strings.TrimSpace(rawBubble)
		if rawBubble == "" {
			continue
		}
		matches := memeTagRe.FindAllStringSubmatchIndex(rawBubble, -1)
		if len(matches) == 0 {
			if err := a.sendOneTextBubble(ctx, msg, rawBubble, sentTextCount, gap); err != nil {
				return err
			}
			sentTextCount++
			continue
		}
		cursor := 0
		for _, loc := range matches {
			if textPart := strings.TrimSpace(rawBubble[cursor:loc[0]]); textPart != "" {
				if err := a.sendOneTextBubble(ctx, msg, textPart, sentTextCount, gap); err != nil {
					return err
				}
				sentTextCount++
			}
			memeQuery := strings.TrimSpace(rawBubble[loc[2]:loc[3]])
			if memeQuery != "" && sentMemeCount < 2 {
				if sentTextCount > 0 || sentMemeCount > 0 {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(gap):
					}
				}
				a.deliverSticker(ctx, msg.Channel, memeQuery, replyCtx)
				sentMemeCount++
			}
			cursor = loc[1]
		}
		if tailPart := strings.TrimSpace(rawBubble[cursor:]); tailPart != "" {
			if err := a.sendOneTextBubble(ctx, msg, tailPart, sentTextCount, gap); err != nil {
				return err
			}
			sentTextCount++
		}
	}

	if meme := strings.TrimSpace(msg.Meme); meme != "" && sentMemeCount < 2 {
		if sentTextCount > 0 || sentMemeCount > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(gap):
			}
		}
		a.deliverSticker(ctx, msg.Channel, meme, replyCtx)
	}
	return nil
}

func (a *Adapter) sendOneTextBubble(ctx context.Context, msg core.OutboundMessage, text string, index int, gap time.Duration) error {
	if index > 0 && gap > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(gap):
		}
	}
	segs := []map[string]any{{"type": "text", "data": map[string]any{"text": text}}}
	if index == 0 && msg.ReplyTo != "" {
		segs = append([]map[string]any{{"type": "reply", "data": map[string]any{"id": msg.ReplyTo}}}, segs...)
	}
	if err := a.sendSegments(ctx, msg.Channel, segs); err != nil {
		a.logger.Error("[SEND] failed", "ch", msg.Channel, "err", err)
		return err
	}
	return nil
}

func (a *Adapter) deliverSticker(ctx context.Context, channel, memeQuery, replyCtx string) {
	if absPath, st, ok := a.runtime.Engine.Store.PickSticker(ctx, a.runtime.Engine.Seed.Dir, memeQuery, replyCtx); ok {
		if err := a.sendStickerFile(ctx, channel, absPath); err != nil {
			a.logger.Error("[MEME] send failed", "ch", channel, "meme", memeQuery, "file", st.Filename, "err", err)
		} else {
			a.logger.Info("[MEME] sent", "ch", channel, "query", memeQuery, "emotion", st.Emotion, "file", st.Filename)
		}
		return
	}
	if path := a.pickStickerFile(memeQuery); path != "" {
		_ = a.sendStickerFile(ctx, channel, path)
	}
}

func (a *Adapter) sendStickerFile(ctx context.Context, channel, absPath string) error {
	raw, err := os.ReadFile(absPath)
	if err != nil {
		return err
	}
	b64 := "base64://" + base64.StdEncoding.EncodeToString(raw)
	// sub_type=1 / subType=1 tells NapCat/QQ to render the image as a sticker instead of a regular photo.
	segs := []map[string]any{
		{
			"type": "image",
			"data": map[string]any{
				"file":     b64,
				"sub_type": 1,
				"subType":  1,
			},
		},
	}
	return a.sendSegments(ctx, channel, segs)
}

// SendText is a convenience helper for direct command replies.
func (a *Adapter) SendText(ctx context.Context, channel, text string) error {
	return a.Send(ctx, core.OutboundMessage{Channel: channel, Bubbles: []string{text}})
}

func (a *Adapter) sendSegments(ctx context.Context, channel string, segs []map[string]any) error {
	if strings.HasPrefix(channel, "qq:group:") {
		gid, err := strconv.ParseInt(strings.TrimPrefix(channel, "qq:group:"), 10, 64)
		if err != nil {
			return err
		}
		_, err = a.CallAction(ctx, "send_group_msg", map[string]any{
			"group_id": gid,
			"message":  segs,
		})
		return err
	}
	if strings.HasPrefix(channel, "qq:private:") {
		uid, err := strconv.ParseInt(strings.TrimPrefix(channel, "qq:private:"), 10, 64)
		if err != nil {
			return err
		}
		_, err = a.CallAction(ctx, "send_private_msg", map[string]any{
			"user_id": uid,
			"message": segs,
		})
		return err
	}
	return fmt.Errorf("unsupported napcat channel %q", channel)
}

// Poke sends a QQ poke in group or private chat.
func (a *Adapter) Poke(ctx context.Context, channel, targetUserID string) error {
	uid, err := strconv.ParseInt(strings.TrimSpace(targetUserID), 10, 64)
	if err != nil {
		return fmt.Errorf("invalid user_id %q", targetUserID)
	}
	if strings.HasPrefix(channel, "qq:group:") {
		gid, err := strconv.ParseInt(strings.TrimPrefix(channel, "qq:group:"), 10, 64)
		if err != nil {
			return err
		}
		_, err = a.CallAction(ctx, "group_poke", map[string]any{"group_id": gid, "user_id": uid})
		return err
	}
	_, err = a.CallAction(ctx, "friend_poke", map[string]any{"user_id": uid})
	return err
}

func (a *Adapter) tryHandleCommand(ctx context.Context, channel, gid string, isGroup, isMaster bool, text string) bool {
	cmd := strings.TrimSpace(text)
	if !strings.HasPrefix(cmd, "/") {
		return false
	}
	fields := strings.Fields(cmd)
	head := strings.ToLower(fields[0])
	arg := strings.TrimSpace(strings.TrimPrefix(cmd, fields[0]))

	switch head {
	case "/查询", "/状态", "/status":
		a.logger.Info("[CMD]", "ch", channel, "cmd", head, "master", isMaster)
		line := a.runtime.Guard.StatusLine(channel, isMaster, a.llm.ActiveSummary(), a.runtime.Uptime(), time.Now())
		_ = a.SendText(ctx, channel, line)
		return true
	case "/开启":
		if !isGroup || !isMaster {
			return false
		}
		a.logger.Info("[CMD] group on", "ch", channel)
		updated := a.runtime.Guard.SetGroupActive(gid, true)
		_ = a.runtime.Engine.Store.SaveGroupState(updated)
		_ = a.SendText(ctx, channel, "Yuki 醒过来啦～本群应答已开启。")
		return true
	case "/关闭":
		if !isGroup || !isMaster {
			return false
		}
		a.logger.Info("[CMD] group off", "ch", channel)
		updated := a.runtime.Guard.SetGroupActive(gid, false)
		_ = a.runtime.Engine.Store.SaveGroupState(updated)
		a.runtime.CancelPending(channel)
		_ = a.SendText(ctx, channel, "好哒，人家先在本群眯一会儿～（已休眠）")
		return true
	case "/刷新":
		if !isMaster {
			return false
		}
		a.llm.ResetRouteState()
		_ = a.SendText(ctx, channel, "已清空线路熔断状态："+a.llm.ActiveSummary())
		return true
	case "/切换":
		if !isMaster {
			return false
		}
		p, err := a.llm.Switch(arg)
		if err != nil {
			_ = a.SendText(ctx, channel, "切换失败："+err.Error())
		} else {
			_ = a.SendText(ctx, channel, fmt.Sprintf("已切换主线路 -> %s (%s)", p.Name, p.Model))
		}
		return true
	case "/日记":
		if !isMaster {
			return false
		}
		n, err := a.runtime.Engine.ArchiveChannelDiaries(ctx, channel, true)
		if err != nil {
			_ = a.SendText(ctx, channel, "写日记失败："+err.Error())
		} else {
			_ = a.SendText(ctx, channel, fmt.Sprintf("已增量写好 %d 则微日记啦。", n))
		}
		return true
	case "/整理":
		if !isMaster {
			return false
		}
		rep, err := a.runtime.Engine.RunDailyConsolidation(ctx, 24*time.Hour)
		if err != nil {
			_ = a.SendText(ctx, channel, "静默整理失败："+err.Error())
		} else if rep.SkippedReason != "" {
			_ = a.SendText(ctx, channel, "整理跳过："+rep.SkippedReason)
		} else {
			_ = a.SendText(ctx, channel, fmt.Sprintf("整理完成（审阅 %d 篇日记，更新工具 %v）", rep.DiariesReviewed, rep.ToolCalls))
		}
		return true
	}
	return false
}

func (a *Adapter) isAllowedGroup(gid string) bool {
	if len(a.cfg.NapCat.TargetGroups) == 0 {
		return true
	}
	for _, g := range a.cfg.NapCat.TargetGroups {
		if strings.TrimSpace(g) == gid {
			return true
		}
	}
	return false
}

type oneBotSeg struct {
	Type string         `json:"type"`
	Data map[string]any `json:"data"`
}

func (a *Adapter) parseSegments(ctx context.Context, raw json.RawMessage, selfID string, depth int) (text string, media []core.MediaAttachment, addressedSelf bool, addressedOther bool, replySummary string) {
	var segs []oneBotSeg
	if err := json.Unmarshal(raw, &segs); err != nil {
		return "", nil, false, false, ""
	}
	var parts []string
	for _, seg := range segs {
		switch seg.Type {
		case "text":
			if t := strVal(seg.Data["text"]); strings.TrimSpace(t) != "" {
				parts = append(parts, t)
			}
		case "at":
			qq := strVal(seg.Data["qq"])
			if qq == selfID {
				addressedSelf = true
			} else if qq != "" && qq != "all" {
				addressedOther = true
				parts = append(parts, "@"+qq)
			}
		case "reply":
			if id := strVal(seg.Data["id"]); id != "" && depth == 0 {
				replySummary, addressedSelf = a.resolveReplySummary(ctx, id, selfID, addressedSelf)
			}
		case "image":
			subType := strVal(seg.Data["sub_type"])
			url := strVal(seg.Data["url"])
			file := strVal(seg.Data["file"])
			summary := strVal(seg.Data["summary"])
			kind := "image"
			if subType == "1" || strings.Contains(summary, "动画表情") {
				kind = "sticker"
			}
			caption := ""
			if kind == "sticker" {
				if c, ok := a.runtime.Engine.Store.GetStickerCaption(file); ok {
					caption = c
				} else if c, ok := a.runtime.Engine.Store.GetStickerCaption("url:" + url); ok {
					caption = c
				} else {
					caption = strings.Trim(summary, "[]")
				}
			}
			media = append(media, core.MediaAttachment{
				Kind:    kind,
				Path:    url,
				Name:    file,
				Caption: caption,
			})
		case "mface":
			summary := strings.Trim(strVal(seg.Data["summary"]), "[]")
			media = append(media, core.MediaAttachment{
				Kind:    "sticker",
				Caption: summary,
			})
		case "forward":
			if depth < 4 {
				if id := strVal(seg.Data["id"]); id != "" {
					if expanded := a.expandForward(ctx, id, selfID, depth+1); expanded != "" {
						parts = append(parts, "[合并转发]\n"+expanded)
					}
				}
			}
		}
	}
	return strings.TrimSpace(strings.Join(parts, " ")), media, addressedSelf, addressedOther, replySummary
}

func (a *Adapter) resolveReplySummary(ctx context.Context, msgID, selfID string, curAddressed bool) (string, bool) {
	idNum, err := strconv.ParseInt(msgID, 10, 64)
	if err != nil {
		return "", curAddressed
	}
	data, err := a.CallAction(ctx, "get_msg", map[string]any{"message_id": idNum})
	if err != nil {
		return "", curAddressed
	}
	var resp struct {
		Sender struct {
			UserID   json.Number `json:"user_id"`
			Nickname string      `json:"nickname"`
		} `json:"sender"`
		RawMessage string `json:"raw_message"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return "", curAddressed
	}
	if resp.Sender.UserID.String() == selfID {
		curAddressed = true
	}
	body := strings.TrimSpace(resp.RawMessage)
	if rs := []rune(body); len(rs) > 60 {
		body = string(rs[:60]) + "..."
	}
	return fmt.Sprintf("%s:%s", resp.Sender.Nickname, body), curAddressed
}

func (a *Adapter) expandForward(ctx context.Context, fwdID, selfID string, depth int) string {
	data, err := a.CallAction(ctx, "get_forward_msg", map[string]any{"id": fwdID})
	if err != nil {
		return ""
	}
	var resp struct {
		Messages []struct {
			Sender struct {
				Nickname string `json:"nickname"`
			} `json:"sender"`
			Content json.RawMessage `json:"content"`
			Message json.RawMessage `json:"message"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return ""
	}
	var lines []string
	for i, m := range resp.Messages {
		if i >= 12 {
			lines = append(lines, fmt.Sprintf("...（共 %d 条）", len(resp.Messages)))
			break
		}
		raw := m.Message
		if len(raw) == 0 {
			raw = m.Content
		}
		t, _, _, _, _ := a.parseSegments(ctx, raw, selfID, depth)
		if t != "" {
			lines = append(lines, fmt.Sprintf("  %s: %s", m.Sender.Nickname, t))
		}
	}
	return strings.Join(lines, "\n")
}

func (a *Adapter) pickStickerFile(emotion string) string {
	dir := filepath.Join(a.runtime.Engine.Seed.Dir, "assets", "stickers")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var candidates []string
	target := strings.ToLower(strings.TrimSpace(emotion))
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := strings.ToLower(ent.Name())
		base := strings.TrimSuffix(name, filepath.Ext(name))
		if base == target || strings.HasPrefix(base, target+"__") {
			candidates = append(candidates, filepath.Join(dir, ent.Name()))
		}
	}
	if len(candidates) == 0 {
		return ""
	}
	return candidates[rand.Intn(len(candidates))]
}

func strVal(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case json.Number:
		return x.String()
	default:
		return fmt.Sprintf("%v", x)
	}
}
