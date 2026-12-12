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

	"snowball/internal/art"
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

	inboundMu       sync.Mutex
	inboundTail     map[string]chan struct{}
	mediaHTTP       *http.Client
	workersOnce     sync.Once
	memberMu        sync.RWMutex
	memberCache     map[string]groupMembersSnapshot
	captionMu       sync.Mutex
	captionInFlight map[string]bool
	captionCh       chan captionJob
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
		cfg:             cfg,
		runtime:         rt,
		llm:             llmClient,
		logger:          logger,
		pending:         make(map[string]chan actionResponse),
		inboundTail:     make(map[string]chan struct{}),
		mediaHTTP:       newDirectHTTPClient(20 * time.Second),
		memberCache:     make(map[string]groupMembersSnapshot),
		captionInFlight: make(map[string]bool),
		captionCh:       make(chan captionJob, 32),
	}
}

// Run maintains a persistent WebSocket connection with exponential backoff reconnect until ctx cancels.
func (a *Adapter) Run(ctx context.Context) error {
	a.workersOnce.Do(func() { a.runBackgroundWorkers(ctx) })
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

	receivedAt := time.Now().UTC()
	selfID := env.SelfID.String()
	if selfID == "" {
		selfID = a.cfg.NapCat.SelfID
	}

	// 2. Poke notice.
	if env.PostType == "notice" && env.NoticeType == "notify" && env.SubType == "poke" {
		if env.TargetID.String() != selfID || env.UserID.String() == selfID || env.UserID.String() == "" {
			return
		}
		uid := env.UserID.String()
		gid := env.GroupID.String()
		ch := "qq:private:" + uid
		if gid != "" && gid != "0" {
			if !a.isAllowedGroup(gid) {
				return
			}
			ch = "qq:group:" + gid
		} else if !a.cfg.NapCat.AllowAllPrivate && !a.cfg.IsMasterID(uid) {
			return
		}
		a.orderedInbound(ch, func() func() {
			lookupCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			defer cancel()
			name := a.ResolveUserName(lookupCtx, gid, uid)
			isBot := a.cfg.IsBotSender(uid, name)
			ev := core.Event{
				ID:      fmt.Sprintf("poke-%d", receivedAt.UnixNano()),
				Source:  "qq",
				Channel: ch,
				Actor: core.Actor{
					ID:               uid,
					Name:             name,
					IsMaster:         a.cfg.IsMasterID(uid),
					IsBot:            isBot,
					IsWhitelistedBot: isBot && a.cfg.IsWhitelistedBotID(uid),
				},
				Kind:            "poke",
				Content:         "（戳了戳你）",
				AddressedToSelf: !isBot,
				Timestamp:       receivedAt,
			}
			return func() { a.runtime.Submit(ev) }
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
	actorName := strings.TrimSpace(env.Sender.Card)
	if actorName == "" {
		actorName = strings.TrimSpace(env.Sender.Nickname)
	}
	if actorName == "" {
		actorName = uid
	}
	isBot := a.cfg.IsBotSender(uid, actorName)
	isWhitelistedBot := isBot && a.cfg.IsWhitelistedBotID(uid)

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

	if isGroup && !isMaster && actorName == a.cfg.MasterName {
		actorName += "(冒充)"
	}

	// Keep action responses on the WS reader and parse inbound segments off it.
	a.orderedInbound(channel, func() func() {
		text, media, addressedSelf, addressedOther, replySummary := a.parseSegments(ctx, env.Message, selfID, gid, 0)
		if text == "" && len(media) == 0 && strings.TrimSpace(env.RawMessage) != "" {
			text = strings.TrimSpace(env.RawMessage)
		}
		if !isGroup {
			addressedSelf = true
		}

		// Zero-LLM fast-path for Yuki control commands (/开启 /关闭 /切换 /查询 /刷新 /日记 /整理 /抽图).
		actor := core.Actor{
			ID:               uid,
			Name:             actorName,
			IsMaster:         isMaster,
			IsBot:            isBot,
			IsWhitelistedBot: isWhitelistedBot,
		}
		id := "qq-" + env.MessageID.String()
		if env.MessageID.String() == "" {
			id = fmt.Sprintf("qq-received-%d", receivedAt.UnixNano())
		}
		ev := core.Event{
			ID:               id,
			Source:           "qq",
			Channel:          channel,
			Actor:            actor,
			Kind:             "message",
			Content:          text,
			Media:            media,
			PlatformMsgID:    env.MessageID.String(),
			ReplyToSummary:   replySummary,
			AddressedToSelf:  addressedSelf,
			AddressedToOther: addressedOther,
			Timestamp:        receivedAt,
		}
		return func() {
			if err := a.runtime.Engine.RecordIncoming(&ev); err != nil {
				a.logger.Error("[IN] history write failed", "err", err)
			}
			if !a.tryHandleCommand(ctx, gid, isGroup, ev) {
				a.runtime.Submit(ev)
			}
		}
	})
}

// orderedInbound overlaps parsing but commits same-channel events in WS order.
// In particular a fast poke cannot pass a message waiting for get_msg or media.
func (a *Adapter) orderedInbound(channel string, prepare func() func()) {
	release := a.runtime.BeginInbound(channel)
	done := make(chan struct{})
	a.inboundMu.Lock()
	previous := a.inboundTail[channel]
	a.inboundTail[channel] = done
	a.inboundMu.Unlock()
	go func() {
		commit := prepare()
		if previous != nil {
			<-previous
		}
		commit()
		release()
		a.inboundMu.Lock()
		if a.inboundTail[channel] == done {
			delete(a.inboundTail, channel)
		}
		close(done)
		a.inboundMu.Unlock()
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

	timeout := 15 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem > timeout {
			timeout = rem
		}
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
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
		// Rich Markdown (code blocks, tables, headings, lists) or long text -> Yuki Note Card PNG + merged forward.
		if a.cfg.NapCat.LongTextMode != "off" {
			cleanCardText, inlineMemes := extractInlineMemes(rawBubble)
			if ShouldRenderAsCard(cleanCardText) {
				if err := a.sendLongTextBubble(ctx, msg, cleanCardText, sentTextCount, gap); err != nil {
					return err
				}
				sentTextCount++
				for _, mq := range inlineMemes {
					if sentMemeCount >= 2 {
						break
					}
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(gap):
					}
					a.deliverSticker(ctx, msg.Channel, mq, replyCtx)
					sentMemeCount++
				}
				continue
			}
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
		sentMemeCount++
	}

	// Send explicit local sticker files (sub_type=1), e.g., empty-reply easter egg.
	for _, stickerPath := range msg.StickerFiles {
		stickerPath = strings.TrimSpace(stickerPath)
		if stickerPath == "" {
			continue
		}
		if sentTextCount > 0 || sentMemeCount > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(gap):
			}
		}
		if err := a.sendStickerFile(ctx, msg.Channel, stickerPath); err != nil {
			a.logger.Error("[STICKER] send failed", "ch", msg.Channel, "path", stickerPath, "err", err)
			return err
		}
		a.logger.Info("[STICKER] sent", "ch", msg.Channel, "file", filepath.Base(stickerPath))
		sentMemeCount++
	}

	// Send regular full-resolution QQ images (generated art, screenshots, photos).
	sentImageCount := 0
	for _, imgPath := range msg.Images {
		imgPath = strings.TrimSpace(imgPath)
		if imgPath == "" {
			continue
		}
		if sentTextCount > 0 || sentMemeCount > 0 || sentImageCount > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(gap):
			}
		}
		if err := a.SendImageFile(ctx, msg.Channel, imgPath); err != nil {
			a.logger.Error("[IMAGE] send failed", "ch", msg.Channel, "path", imgPath, "err", err)
			return err
		}
		a.logger.Info("[IMAGE] sent", "ch", msg.Channel, "path", filepath.Base(imgPath))
		sentImageCount++
	}

	// Upload local files via upload_group_file / upload_private_file.
	sentFileCount := 0
	for _, filePath := range msg.Files {
		filePath = strings.TrimSpace(filePath)
		if filePath == "" {
			continue
		}
		if sentTextCount > 0 || sentMemeCount > 0 || sentImageCount > 0 || sentFileCount > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(gap):
			}
		}
		if err := a.UploadFile(ctx, msg.Channel, filePath, ""); err != nil {
			a.logger.Error("[FILE] upload failed", "ch", msg.Channel, "path", filePath, "err", err)
			return err
		}
		a.logger.Info("[FILE] uploaded", "ch", msg.Channel, "name", filepath.Base(filePath))
		sentFileCount++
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
	var segs []map[string]any
	if index == 0 && strings.TrimSpace(msg.ReplyTo) != "" {
		segs = append(segs, map[string]any{"type": "reply", "data": map[string]any{"id": strings.TrimSpace(msg.ReplyTo)}})
	}
	if index == 0 && len(msg.AtIDs) > 0 && strings.HasPrefix(msg.Channel, "qq:group:") {
		for _, rawTarget := range msg.AtIDs {
			uid, err := a.ResolveUserID(ctx, msg.Channel, rawTarget)
			if err != nil || uid == "" {
				continue
			}
			segs = append(segs,
				map[string]any{"type": "at", "data": map[string]any{"qq": uid}},
				map[string]any{"type": "text", "data": map[string]any{"text": " "}},
			)
		}
	}
	segs = append(segs, map[string]any{"type": "text", "data": map[string]any{"text": text}})
	if err := a.sendSegments(ctx, msg.Channel, segs); err != nil {
		a.logger.Error("[SEND] failed", "ch", msg.Channel, "err", err)
		return err
	}
	return nil
}

func extractInlineMemes(s string) (clean string, memes []string) {
	matches := memeTagRe.FindAllStringSubmatch(s, -1)
	if len(matches) == 0 {
		return strings.TrimSpace(s), nil
	}
	for _, m := range matches {
		if q := strings.TrimSpace(m[1]); q != "" {
			memes = append(memes, q)
		}
	}
	clean = strings.TrimSpace(memeTagRe.ReplaceAllString(s, ""))
	return clean, memes
}

func (a *Adapter) sendLongTextBubble(ctx context.Context, msg core.OutboundMessage, text string, index int, gap time.Duration) error {
	if index > 0 && gap > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(gap):
		}
	}

	sentCard := false
	if a.cfg.NapCat.LongTextMode == "card_and_forward" {
		now := time.Now().In(a.cfg.Location())
		pngBytes, err := RenderYukiCardPNG(ctx, a.cfg.NapCat.CardPython, a.cfg.Name, text, now)
		if err == nil && len(pngBytes) > 0 {
			var segs []map[string]any
			if index == 0 && strings.TrimSpace(msg.ReplyTo) != "" {
				segs = append(segs, map[string]any{"type": "reply", "data": map[string]any{"id": strings.TrimSpace(msg.ReplyTo)}})
			}
			if index == 0 && len(msg.AtIDs) > 0 && strings.HasPrefix(msg.Channel, "qq:group:") {
				for _, rawTarget := range msg.AtIDs {
					uid, uerr := a.ResolveUserID(ctx, msg.Channel, rawTarget)
					if uerr != nil || uid == "" {
						continue
					}
					segs = append(segs, map[string]any{"type": "at", "data": map[string]any{"qq": uid}})
				}
			}
			segs = append(segs, map[string]any{
				"type": "image",
				"data": map[string]any{"file": "base64://" + base64.StdEncoding.EncodeToString(pngBytes)},
			})
			if serr := a.sendSegments(ctx, msg.Channel, segs); serr != nil {
				return serr
			}
			sentCard = true
			a.logger.Info("[CARD] sent", "ch", msg.Channel, "runes", len([]rune(text)), "png_bytes", len(pngBytes))
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(600 * time.Millisecond):
			}
		} else if err != nil {
			a.logger.Warn("[CARD] render failed, falling back to forward message", "ch", msg.Channel, "err", err)
		}
	}

	if err := a.sendForwardText(ctx, msg.Channel, text); err != nil {
		if sentCard {
			a.logger.Warn("[FORWARD] failed after card sent", "ch", msg.Channel, "err", err)
			return nil
		}
		a.logger.Warn("[FORWARD] failed, falling back to plain text bubble", "ch", msg.Channel, "err", err)
		return a.sendOneTextBubble(ctx, msg, text, 0, 0)
	}
	a.logger.Info("[FORWARD] sent", "ch", msg.Channel, "runes", len([]rune(text)))
	return nil
}

func (a *Adapter) sendForwardText(ctx context.Context, channel, text string) error {
	uin := strings.TrimSpace(a.cfg.NapCat.SelfID)
	if uin == "" {
		uin = "10000"
	}
	nickname := strings.TrimSpace(a.cfg.Name)
	if nickname == "" {
		nickname = "Yuki"
	}
	parts := SplitForwardNodes(text, forwardNodeMaxRunes)
	nodes := make([]map[string]any, 0, len(parts))
	for _, part := range parts {
		nodes = append(nodes, map[string]any{
			"type": "node",
			"data": map[string]any{
				"uin":      uin,
				"nickname": nickname,
				"content": []map[string]any{
					{"type": "text", "data": map[string]any{"text": part}},
				},
			},
		})
	}
	if strings.HasPrefix(channel, "qq:group:") {
		gid, err := strconv.ParseInt(strings.TrimPrefix(channel, "qq:group:"), 10, 64)
		if err != nil {
			return err
		}
		_, err = a.CallAction(ctx, "send_group_forward_msg", map[string]any{
			"group_id": gid,
			"messages": nodes,
		})
		return err
	}
	if strings.HasPrefix(channel, "qq:private:") {
		uid, err := strconv.ParseInt(strings.TrimPrefix(channel, "qq:private:"), 10, 64)
		if err != nil {
			return err
		}
		_, err = a.CallAction(ctx, "send_private_forward_msg", map[string]any{
			"user_id":  uid,
			"messages": nodes,
		})
		return err
	}
	return fmt.Errorf("unsupported napcat channel %q for forward", channel)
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

func (a *Adapter) tryHandleCommand(ctx context.Context, gid string, isGroup bool, ev core.Event) bool {
	channel, actor := ev.Channel, ev.Actor
	cmd := strings.TrimSpace(ev.Content)
	if !strings.HasPrefix(cmd, "/") {
		return false
	}
	isMaster := actor.IsMaster
	fields := strings.Fields(cmd)
	head := strings.ToLower(fields[0])
	arg := strings.TrimSpace(strings.TrimPrefix(cmd, fields[0]))

	switch head {
	case "/抽图":
		if isGroup && !a.runtime.Guard.IsGroupActive(gid) {
			return true
		}
		if !a.cfg.Art.Enabled {
			_ = a.SendText(ctx, channel, "画图功能还没开启哦～")
			return true
		}
		gacha := art.NewGacha(a.runtime.Engine.Seed.Dir, a.cfg.Art)
		draw := gacha.Draw()
		assets := art.NewAssetStore(a.runtime.Engine.Seed.Dir)
		freshFocus := true
		if a.runtime.Engine.Focus != nil {
			freshFocus = a.runtime.Engine.Focus.Enter(channel, "art", 4)
		}
		a.logger.Info("[CMD] /抽图", "ch", channel, "who", actor.Name, "source", draw.Source, "rating", draw.Rating, "fresh", freshFocus, "note", arg)

		var promptText strings.Builder
		if freshFocus {
			promptText.WriteString(art.BuildArtStartGuide(assets))
			promptText.WriteString("\n\n")
		}
		promptText.WriteString(fmt.Sprintf("【系统直达 /抽图 指令】已为你自动完成抽卡（来源:%s / 分级:%s）：\n%s\n", draw.Source, draw.Rating, draw.Prompt))
		if arg != "" {
			promptText.WriteString(fmt.Sprintf("对方附带自定义要求：「%s」（请务必优先满足该要求，选用指定角色立绘/人物/动作，并将上方抽卡灵感融入风格与场景）。\n", arg))
		} else {
			promptText.WriteString("请把上方灵感卡改写为完整的四段式画面描述（默认未指定角色时画 Yuki 自己，assets=[\"yuki\"]）。\n")
		}
		promptText.WriteString("请立即调用 `art_draw` 提交后台绘画（无需干等，提交后自然回一句即可；**先不要调 `art_finish`**，保持创作模式方便继续抽图或精修）。")

		histSummary := "/抽图"
		if arg != "" {
			histSummary = "/抽图 " + arg
		}

		ev.Content = promptText.String()
		ev.HistorySummary = histSummary
		ev.AddressedToSelf = true
		ev.PreloadGroups = []string{"art"}
		a.runtime.Submit(ev)
		return true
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

func (a *Adapter) shouldCaptionStickers(gid string) bool {
	if gid == "" || gid == "0" {
		return true
	}
	if a.runtime == nil || a.runtime.Guard == nil {
		return false
	}
	return a.runtime.Guard.IsGroupActive(gid)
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

func (a *Adapter) parseSegments(ctx context.Context, raw json.RawMessage, selfID, gid string, depth int) (text string, media []core.MediaAttachment, addressedSelf bool, addressedOther bool, replySummary string) {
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
		case "face":
			parts = append(parts, QQFaceLabel(strVal(seg.Data["id"])))
		case "at":
			qq := strVal(seg.Data["qq"])
			if qq == selfID {
				addressedSelf = true
			} else if qq != "" && qq != "all" {
				addressedOther = true
				label := qq
				if depth == 0 && gid != "" {
					if name := a.ResolveUserName(ctx, gid, qq); name != "" && name != qq {
						label = name
					}
				}
				parts = append(parts, "@"+label)
			} else if qq == "all" {
				parts = append(parts, "@全体成员")
			}
		case "reply":
			if id := strVal(seg.Data["id"]); id != "" && depth == 0 {
				replySummary, addressedSelf = a.resolveReplySummary(ctx, id, selfID, gid, addressedSelf)
			}
		case "image":
			subType := strVal(seg.Data["sub_type"])
			if subType == "" {
				subType = strVal(seg.Data["subType"])
			}
			url := strVal(seg.Data["url"])
			file := strVal(seg.Data["file"])
			summary := strVal(seg.Data["summary"])
			kind := "image"
			if subType == "1" || strings.Contains(summary, "动画表情") {
				kind = "sticker"
			}
			localPath := url
			caption := ""
			if kind == "sticker" {
				if c, ok := a.runtime.Engine.Store.GetStickerCaption(file); ok {
					caption = c
				} else if url != "" {
					if c, ok := a.runtime.Engine.Store.GetStickerCaption("url:" + url); ok {
						caption = c
					}
				}
				if caption == "" && depth == 0 && url != "" && a.shouldCaptionStickers(gid) {
					if dlPath, hashHex, err := a.downloadMedia(ctx, url); err == nil {
						localPath = dlPath
						if c, ok := a.runtime.Engine.Store.GetStickerCaption("sha256:" + hashHex); ok {
							caption = c
						} else {
							a.enqueueStickerCaption(dlPath, file, "sha256:"+hashHex, "url:"+url)
						}
					}
				}
				if caption == "" {
					caption = strings.Trim(summary, "[]")
				}
			} else if depth == 0 && url != "" {
				// Download regular images locally so OpenAI-compatible vision providers get reliable data URIs.
				if dlPath, _, err := a.downloadMedia(ctx, url); err == nil {
					localPath = dlPath
				}
			}
			media = append(media, core.MediaAttachment{
				Kind:    kind,
				Path:    localPath,
				Name:    file,
				Caption: caption,
			})
		case "mface":
			summary := strings.Trim(strVal(seg.Data["summary"]), "[]")
			url := strVal(seg.Data["url"])
			emojiID := strVal(seg.Data["emoji_id"])
			caption := ""
			if emojiID != "" {
				if c, ok := a.runtime.Engine.Store.GetStickerCaption("mface:" + emojiID); ok {
					caption = c
				}
			}
			if caption == "" {
				caption = summary
			}
			if caption == "" && depth == 0 && url != "" && a.shouldCaptionStickers(gid) {
				if dlPath, hashHex, err := a.downloadMedia(ctx, url); err == nil {
					if c, ok := a.runtime.Engine.Store.GetStickerCaption("sha256:" + hashHex); ok {
						caption = c
					} else {
						a.enqueueStickerCaption(dlPath, "mface:"+emojiID, "sha256:"+hashHex)
					}
				}
			}
			media = append(media, core.MediaAttachment{
				Kind:    "sticker",
				Path:    url,
				Name:    emojiID,
				Caption: caption,
			})
		case "file":
			name := firstNonEmpty(strVal(seg.Data["file"]), strVal(seg.Data["name"]))
			fileID := firstNonEmpty(strVal(seg.Data["file_id"]), strVal(seg.Data["id"]))
			url := strVal(seg.Data["url"])
			var size int64
			if szStr := strVal(seg.Data["file_size"]); szStr != "" {
				size, _ = strconv.ParseInt(szStr, 10, 64)
			}
			media = append(media, core.MediaAttachment{
				Kind:   "file",
				Path:   url,
				Name:   name,
				FileID: fileID,
				Size:   size,
			})
		case "video":
			name := firstNonEmpty(strVal(seg.Data["file"]), strVal(seg.Data["name"]))
			url := strVal(seg.Data["url"])
			media = append(media, core.MediaAttachment{
				Kind: "video",
				Path: url,
				Name: name,
			})
		case "record":
			name := strVal(seg.Data["file"])
			url := strVal(seg.Data["url"])
			media = append(media, core.MediaAttachment{
				Kind: "record",
				Path: url,
				Name: name,
			})
		case "json":
			if card := ParseJSONCard(strVal(seg.Data["data"])); card != "" {
				parts = append(parts, card)
			}
		case "xml":
			if card := ParseXMLCard(strVal(seg.Data["data"])); card != "" {
				parts = append(parts, card)
			}
		case "forward":
			if depth < 4 {
				if id := strVal(seg.Data["id"]); id != "" {
					if expanded := a.expandForward(ctx, id, selfID, gid, depth+1); expanded != "" {
						parts = append(parts, "[合并转发]\n"+expanded)
					}
				}
			}
		}
	}
	return strings.TrimSpace(strings.Join(parts, " ")), media, addressedSelf, addressedOther, replySummary
}

func (a *Adapter) resolveReplySummary(ctx context.Context, msgID, selfID, gid string, curAddressed bool) (string, bool) {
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
			Card     string      `json:"card"`
		} `json:"sender"`
		Message    json.RawMessage `json:"message"`
		RawMessage string          `json:"raw_message"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return "", curAddressed
	}
	if resp.Sender.UserID.String() == selfID {
		curAddressed = true
	}
	body := ""
	if len(resp.Message) > 0 {
		t, md, _, _, _ := a.parseSegments(ctx, resp.Message, selfID, gid, 1)
		body = t
		for _, m := range md {
			if m.Kind == "sticker" && m.Caption != "" {
				body += " [表情:" + m.Caption + "]"
			} else if m.Kind == "file" && m.Name != "" {
				body += " [文件:" + m.Name + "]"
			} else {
				body += " [" + m.Kind + "]"
			}
		}
	}
	body = strings.TrimSpace(body)
	if body == "" {
		body = strings.TrimSpace(resp.RawMessage)
	}
	if rs := []rune(body); len(rs) > 60 {
		body = string(rs[:60]) + "..."
	}
	who := firstNonEmpty(resp.Sender.Card, resp.Sender.Nickname, resp.Sender.UserID.String())
	return fmt.Sprintf("%s:%s", who, body), curAddressed
}

func (a *Adapter) expandForward(ctx context.Context, fwdID, selfID, gid string, depth int) string {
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
		t, md, _, _, _ := a.parseSegments(ctx, raw, selfID, gid, depth)
		for _, item := range md {
			if item.Kind == "sticker" && item.Caption != "" {
				t += " [表情:" + item.Caption + "]"
			} else if item.Kind == "file" && item.Name != "" {
				t += " [文件:" + item.Name + "]"
			} else {
				t += " [" + item.Kind + "]"
			}
		}
		t = strings.TrimSpace(t)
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
