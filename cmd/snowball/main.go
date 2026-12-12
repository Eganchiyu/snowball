package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"snowball/internal/art"
	"snowball/internal/channel/napcat"
	"snowball/internal/config"
	"snowball/internal/core"
	"snowball/internal/inbound"
	"snowball/internal/jargon"
	"snowball/internal/llm"
	"snowball/internal/maid"
	"snowball/internal/mcp"
	"snowball/internal/memory"
	"snowball/internal/tools"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}

	switch os.Args[1] {
	case "stats":
		runStats(os.Args[2:])
	case "search":
		runSearch(os.Args[2:])
	case "chat":
		runChat(os.Args[2:])
	case "run":
		runDaemon(os.Args[2:])
	case "emit":
		runEmit(os.Args[2:])
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Println("Snowball CLI (v0.4)")
	fmt.Println("  snowball run    [-config ./config.yaml]")
	fmt.Println("  snowball emit   [-addr http://127.0.0.1:18782] [-channel qq:group:123] [-sub daily-diary-poster] [-require-active] [-preload art,poster] [-content '...']")
	fmt.Println("  snowball chat   [-config ./config.yaml] [-seed ./seed] [-channel cli:master] [-thought]")
	fmt.Println("  snowball stats  [-seed ./seed]")
	fmt.Println("  snowball search [-seed ./seed] [-embed http://127.0.0.1:18781] [-chat <gid>] [-k 5] <query>")
}

func runStats(args []string) {
	fs := flag.NewFlagSet("stats", flag.ExitOnError)
	seedDir := fs.String("seed", "./seed", "path to snowball seed directory")
	_ = fs.Parse(args)

	seed, err := memory.OpenSeed(*seedDir)
	if err != nil {
		fatal(err)
	}
	t0 := time.Now()
	st, err := memory.OpenStore(seed.Dir, memory.NoopEmbedder{})
	if err != nil {
		fatal(err)
	}
	defer st.Close()
	loadDur := time.Since(t0)

	diaries, vecs, jargonsCount, stickers, err := st.Stats()
	if err != nil {
		fatal(err)
	}
	jm, _ := jargon.NewMatcher(st.DB())
	activeJargons := 0
	if jm != nil {
		activeJargons = jm.Count()
	}

	fmt.Printf("Seed: %s (loaded %d vectors into RAM in %v)\n", seed.Dir, vecs, loadDur.Round(time.Millisecond))
	fmt.Printf("  - diaries      : %d (with vectors: %d)\n", diaries, vecs)
	fmt.Printf("  - jargons      : %d total (%d active)\n", jargonsCount, activeJargons)
	fmt.Printf("  - sticker_cache: %d\n", stickers)
	fmt.Printf("  - markdown     : %v\n", seed.ListNotes())
}

func runSearch(args []string) {
	fs := flag.NewFlagSet("search", flag.ExitOnError)
	seedDir := fs.String("seed", "./seed", "path to snowball seed directory")
	embedURL := fs.String("embed", "http://127.0.0.1:18781", "local ONNX embedder URL (empty for pure FTS5)")
	chatID := fs.String("chat", "", "optional current chat_id for relative boost")
	limit := fs.Int("k", 5, "number of diaries to return")
	_ = fs.Parse(args)

	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if query == "" {
		fatal(fmt.Errorf("query text is required"))
	}

	var emb memory.Embedder = memory.NoopEmbedder{}
	if strings.TrimSpace(*embedURL) != "" {
		emb = memory.NewHTTPEmbedder(*embedURL, 2*time.Second)
	}

	st, err := memory.OpenStore(*seedDir, emb)
	if err != nil {
		fatal(err)
	}
	defer st.Close()

	t0 := time.Now()
	hits, err := st.SearchDiaries(context.Background(), query, memory.SearchOptions{
		ChatID: *chatID,
		Limit:  *limit,
	})
	dur := time.Since(t0)
	if err != nil {
		fatal(err)
	}

	fmt.Printf("Query: %q | hits=%d | elapsed=%v\n\n", query, len(hits), dur.Round(100*time.Microsecond))
	for i, h := range hits {
		preview := strings.ReplaceAll(h.Entry.Content, "\n", " ")
		if rs := []rune(preview); len(rs) > 120 {
			preview = string(rs[:120]) + "..."
		}
		fmt.Printf("#%d %s\n   %s\n\n", i+1, h.Debug, preview)
	}
}

type cliSender struct {
	name string
}

func (c *cliSender) Send(_ context.Context, msg core.OutboundMessage) error {
	for _, b := range msg.Bubbles {
		fmt.Printf("\n%s: %s\n", c.name, b)
	}
	if msg.Meme != "" {
		fmt.Printf("%s: [表情包:%s]\n", c.name, msg.Meme)
	}
	for _, sp := range msg.StickerFiles {
		fmt.Printf("%s: [表情包文件:%s]\n", c.name, sp)
	}
	return nil
}

func runChat(args []string) {
	fs := flag.NewFlagSet("chat", flag.ExitOnError)
	cfgPath := fs.String("config", "./config.yaml", "path to config.yaml")
	seedOverride := fs.String("seed", "", "optional seed directory override")
	channel := fs.String("channel", "cli:master", "channel id (e.g. cli:master or qq:group:1057020972)")
	showThought := fs.Bool("thought", false, "print internal thought before reply")
	_ = fs.Parse(args)

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fatal(fmt.Errorf("加载配置失败（可复制 config.example.yaml 为 config.yaml）: %w", err))
	}
	if strings.TrimSpace(*seedOverride) != "" {
		cfg.SeedDir = *seedOverride
	}
	if len(cfg.Providers) == 0 {
		fatal(fmt.Errorf("config.yaml 中未配置任何 providers"))
	}

	seed, err := memory.OpenSeed(cfg.SeedDir)
	if err != nil {
		fatal(err)
	}
	var emb memory.Embedder = memory.NoopEmbedder{}
	if strings.TrimSpace(cfg.Memory.EmbedURL) != "" {
		emb = memory.NewHTTPEmbedder(cfg.Memory.EmbedURL, time.Duration(cfg.Memory.EmbedTimeoutMs)*time.Millisecond)
	}
	st, err := memory.OpenStore(seed.Dir, emb)
	if err != nil {
		fatal(err)
	}
	defer st.Close()

	jm, _ := jargon.NewMatcher(st.DB())
	llmClient := llm.NewClient(cfg.Providers, cfg.LLM)
	eng := core.NewEngine(cfg, seed, st, jm, llmClient, &cliSender{name: cfg.Name})
	if cfg.Maid.IsEnabled() {
		maidMgr, merr := maid.NewManager(eng, func(ev core.Event) {
			fmt.Printf("\n[%s 汇报]\n%s\n%s> ", cfg.Maid.Name, ev.Content, cfg.MasterName)
		}, slog.Default())
		if merr != nil {
			fatal(merr)
		}
		defer maidMgr.Close()
		eng.Maid = maidMgr
	}
	tools.RegisterBuiltin(eng)
	mcpClients := mountMCPServers(context.Background(), cfg.MCP, eng.Tools, slog.Default())
	defer closeMCPClients(mcpClients)

	fmt.Printf("Snowball 终端试聊已启动 | 频道=%s | 线路=%s | 指令: /状态 /切换 [目标] /日记 /整理 /退出\n",
		*channel, llmClient.ActiveSummary())

	scanner := bufio.NewScanner(os.Stdin)
	for {
		fmt.Printf("\n%s> ", cfg.MasterName)
		if !scanner.Scan() {
			break
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		switch {
		case line == "/退出" || line == "/exit" || line == "/quit":
			return
		case line == "/状态" || line == "/查询":
			diaries, vecs, _, _, _ := st.Stats()
			ep, _ := st.GetChannelEpoch(*channel)
			fmt.Printf("线路: %s | 日记: %d (向量:%d) | EpochStartSeq=%d | LastDiarySeq=%d\n",
				llmClient.ActiveSummary(), diaries, vecs, ep.EpochStartSeq, ep.LastDiaryEventSeq)
			continue
		case strings.HasPrefix(line, "/切换"):
			target := strings.TrimSpace(strings.TrimPrefix(line, "/切换"))
			p, serr := llmClient.Switch(target)
			if serr != nil {
				fmt.Printf("切换失败: %v\n", serr)
			} else {
				fmt.Printf("已切换主线路 -> %s (%s)\n", p.Name, p.Model)
			}
			continue
		case line == "/日记":
			n, derr := eng.ArchiveChannelDiaries(context.Background(), *channel, true)
			if derr != nil {
				fmt.Printf("写日记失败: %v\n", derr)
			} else {
				fmt.Printf("已增量生成 %d 则微切片日记。\n", n)
			}
			continue
		case line == "/整理":
			rep, cerr := eng.RunDailyConsolidation(context.Background(), 24*time.Hour)
			if cerr != nil {
				fmt.Printf("整理失败: %v\n", cerr)
			} else if rep.SkippedReason != "" {
				fmt.Printf("整理跳过: %s\n", rep.SkippedReason)
			} else {
				fmt.Printf("凌晨静默整理完成 | 审阅日记=%d | 工具=%v | 摘要=%s\n",
					rep.DiariesReviewed, rep.ToolCalls, rep.Summary)
			}
			continue
		}

		rep, err := eng.ProcessTurn(context.Background(), []core.Event{{
			ID:              fmt.Sprintf("cli-%d", time.Now().UnixNano()),
			Source:          "cli",
			Channel:         *channel,
			Actor:           core.Actor{ID: cfg.MasterID, Name: cfg.MasterName, IsMaster: true},
			Kind:            "message",
			Content:         line,
			AddressedToSelf: true,
			Timestamp:       time.Now().UTC(),
		}})
		if err != nil {
			fmt.Printf("调用失败: %v\n", err)
			continue
		}
		if *showThought && rep.Thought != "" {
			fmt.Printf("[思考] %s\n", rep.Thought)
		}
		hitRate := 0.0
		if rep.PromptTokens > 0 {
			hitRate = float64(rep.CachedTokens) * 100.0 / float64(rep.PromptTokens)
		}
		fmt.Printf("[meta] 线路=%s(%s) | 耗时=%v | 召回=%d | Prompt=%d (Cache=%d / %.1f%%) | 工具=%v",
			rep.ProviderName, rep.Model, rep.Elapsed.Round(time.Millisecond),
			rep.RecalledCount, rep.PromptTokens, rep.CachedTokens, hitRate, rep.CalledTools)
		if rep.ArchivedCount > 0 {
			fmt.Printf(" | 自动归档微日记=%d", rep.ArchivedCount)
		}
		fmt.Println()
	}
}

func runDaemon(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	cfgPath := fs.String("config", "./config.yaml", "path to config.yaml")
	logPath := fs.String("log", "./logs/snowball.log", "path to persistent log file (empty for stdout only)")
	_ = fs.Parse(args)

	var logWriter io.Writer = os.Stdout
	if p := strings.TrimSpace(*logPath); p != "" {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			fatal(err)
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			fatal(err)
		}
		defer f.Close()
		logWriter = io.MultiWriter(os.Stdout, f)
	}
	logger := slog.New(slog.NewTextHandler(logWriter, &slog.HandlerOptions{
		Level: slog.LevelInfo,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				if t, ok := a.Value.Any().(time.Time); ok {
					return slog.String("t", t.Format("01-02 15:04:05"))
				}
			}
			return a
		},
	}))
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fatal(err)
	}
	if len(cfg.Providers) == 0 {
		fatal(fmt.Errorf("config.yaml 中未配置任何 providers"))
	}

	seed, err := memory.OpenSeed(cfg.SeedDir)
	if err != nil {
		fatal(err)
	}
	var emb memory.Embedder = memory.NoopEmbedder{}
	if strings.TrimSpace(cfg.Memory.EmbedURL) != "" {
		emb = memory.NewHTTPEmbedder(cfg.Memory.EmbedURL, time.Duration(cfg.Memory.EmbedTimeoutMs)*time.Millisecond)
	}
	st, err := memory.OpenStore(seed.Dir, emb)
	if err != nil {
		fatal(err)
	}
	defer st.Close()

	groupState, err := st.LoadGroupState()
	if err != nil {
		fatal(err)
	}
	// Ensure all configured target groups exist in persisted state (defaulting to false / dormant).
	changed := false
	for _, gid := range cfg.NapCat.TargetGroups {
		if _, ok := groupState[gid]; !ok {
			groupState[gid] = false
			changed = true
		}
	}
	if changed {
		_ = st.SaveGroupState(groupState)
	}

	jm, _ := jargon.NewMatcher(st.DB())
	llmClient := llm.NewClient(cfg.Providers, cfg.LLM)
	eng := core.NewEngine(cfg, seed, st, jm, llmClient, nil)
	if cfg.Jargon.MiningEnabled && jm != nil {
		miner := jargon.NewMiner(jm, llmClient)
		eng.OnJargonMine = miner.MineAsync
	}
	guard := core.NewRhythmGuard(cfg, groupState)
	rt := core.NewRuntime(eng, guard, logger)
	if cfg.Maid.IsEnabled() {
		maidMgr, merr := maid.NewManager(eng, rt.Submit, logger)
		if merr != nil {
			fatal(merr)
		}
		defer maidMgr.Close()
		eng.Maid = maidMgr
	}

	var adapter *napcat.Adapter
	if cfg.NapCat.Enabled {
		adapter = napcat.NewAdapter(cfg, rt, llmClient, logger)
		eng.Sender = adapter
	}
	var artPool *art.JobPool
	if cfg.Art.Enabled {
		artPool = art.NewJobPool(art.NewGenerator(cfg.Art), eng.Sender, rt.Submit, logger)
		defer artPool.Close()
	}
	tools.RegisterBuiltinWithArtPool(eng, artPool)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	mcpClients := mountMCPServers(ctx, cfg.MCP, eng.Tools, logger)
	defer closeMCPClients(mcpClients)
	eng.Tools.SetGroupGuide("browser", func() string {
		return "【浏览器操作指南】已展开 mcp_browser_open / mcp_browser_action / mcp_browser_close（复用宿主机 Chrome 登录态，用完自动关闭）。\n" +
			"- 保持 Yuki 可爱灵巧的少女语气和主见，别写客服腔或机械流水账。\n" +
			"- 连贯动作优先放进 `mcp_browser_action(steps=[...])` 一次性批量执行；支持 `#编号`/`e编号`/`css:选择器`/`\"x,y\"` 定位与 `extract` 批量提取。\n" +
			"- 逛完请调 `mcp_browser_close` 收起浏览器；想发截图给群友直接把返回路径放进 `send_message(images=[path])`。"
	})

	diaries, vecs, _, _, _ := st.Stats()
	logger.Info("snowball initialized",
		"seed", seed.Dir,
		"diaries", diaries,
		"vectors", vecs,
		"stickers", st.StickerCount(),
		"provider", llmClient.ActiveSummary(),
		"napcat", cfg.NapCat.Enabled,
	)

	if adapter != nil {
		go func() {
			if err := adapter.Run(ctx); err != nil && ctx.Err() == nil {
				logger.Error("napcat adapter stopped", "err", err)
			}
		}()
	}

	bus := inbound.NewBus(rt, cfg, logger)
	go bus.RunScheduler(ctx)
	if strings.TrimSpace(cfg.Inbound.WebhookAddr) != "" {
		go func() {
			if err := bus.RunWebhook(ctx); err != nil && ctx.Err() == nil {
				logger.Error("inbound webhook stopped", "err", err)
			}
		}()
	}

	if err := rt.Run(ctx); err != nil && ctx.Err() == nil {
		fatal(err)
	}
	logger.Info("snowball shutdown cleanly")
}

func runEmit(args []string) {
	fs := flag.NewFlagSet("emit", flag.ExitOnError)
	addr := fs.String("addr", "http://127.0.0.1:18782", "Snowball inbound webhook base URL")
	token := fs.String("token", "", "optional X-Snowball-Token")
	channel := fs.String("channel", "", "target channel (e.g. qq:group:1057020972 or qq:private:737337230)")
	subID := fs.String("sub", "", "optional subscription ID to trigger (e.g. daily-diary-poster)")
	source := fs.String("source", "cli_emit", "event source label")
	kind := fs.String("kind", "subscription", "event kind")
	actorName := fs.String("actor", "外部订阅", "actor display name")
	content := fs.String("content", "", "inbound message content")
	summary := fs.String("summary", "", "optional compact Layer-1 history_summary")
	preload := fs.String("preload", "", "comma-separated deferred tool groups to preload (e.g. art,poster)")
	requireActive := fs.Bool("require-active", true, "skip dormant QQ groups with 0 LLM cost")
	_ = fs.Parse(args)

	if strings.TrimSpace(*content) == "" && len(fs.Args()) > 0 {
		*content = strings.Join(fs.Args(), " ")
	}
	var preloadList []string
	for _, g := range strings.Split(*preload, ",") {
		if g = strings.TrimSpace(g); g != "" {
			preloadList = append(preloadList, g)
		}
	}

	payload := inbound.WebhookEventRequest{
		TriggerSubscription: strings.TrimSpace(*subID),
		Channel:             strings.TrimSpace(*channel),
		Source:              strings.TrimSpace(*source),
		Kind:                strings.TrimSpace(*kind),
		ActorName:           strings.TrimSpace(*actorName),
		Content:             strings.TrimSpace(*content),
		HistorySummary:      strings.TrimSpace(*summary),
		RequireActive:       *requireActive,
		PreloadGroups:       preloadList,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		fatal(err)
	}
	endpoint := strings.TrimRight(strings.TrimSpace(*addr), "/") + "/event"
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if t := strings.TrimSpace(*token); t != "" {
		req.Header.Set("X-Snowball-Token", t)
	}

	client := &http.Client{
		Timeout:   30 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}
	resp, err := client.Do(req)
	if err != nil {
		fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	fmt.Printf("HTTP %d\n%s\n", resp.StatusCode, strings.TrimSpace(string(body)))
	if resp.StatusCode >= 400 {
		os.Exit(1)
	}
}

func mountMCPServers(ctx context.Context, servers []config.MCPServerConfig, reg *core.ToolRegistry, logger *slog.Logger) []*mcp.Client {
	var clients []*mcp.Client
	for _, sc := range servers {
		if strings.TrimSpace(sc.Name) == "" {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		client, err := mcp.Connect(cctx, sc)
		if err != nil {
			cancel()
			logger.Warn("mcp server unavailable (skipped)", "name", sc.Name, "err", err)
			continue
		}
		n, err := client.RegisterTools(cctx, reg)
		cancel()
		if err != nil {
			logger.Warn("mcp tools/list failed (skipped)", "name", sc.Name, "err", err)
			_ = client.Close()
			continue
		}
		logger.Info("mcp server mounted", "name", sc.Name, "tools", n, "eager", sc.Eager)
		clients = append(clients, client)
	}
	return clients
}

func closeMCPClients(clients []*mcp.Client) {
	for _, c := range clients {
		_ = c.Close()
	}
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "error: %v\n", err)
	os.Exit(1)
}
