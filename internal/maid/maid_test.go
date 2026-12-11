package maid_test

import (
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"snowball/internal/config"
	"snowball/internal/core"
	"snowball/internal/llm"
	"snowball/internal/maid"
	"snowball/internal/memory"
	"snowball/internal/tools"
)

func TestInputGuardBase64AndBudgetProtection(t *testing.T) {
	// 1. Massive embedded data-URI base64 and raw base64 blob MUST be folded before reaching LLM.
	hugeB64 := strings.Repeat("iVBORw0KGgoAAAANSUhEUgAA", 8000) // ~192KB base64
	raw := "日志头\nimg: data:image/png;base64," + hugeB64 + "\nrawBlob: " + strings.Repeat("AbCdEf0123456789+/", 300) + "\n尾行"
	sanitized, count := maid.SanitizeText(raw)
	if count < 2 {
		t.Fatalf("expected both data-URI and raw base64 blob redacted, count=%d", count)
	}
	if len(sanitized) > 1000 {
		t.Fatalf("expected sanitized text compact (<1000 bytes), got %d bytes", len(sanitized))
	}
	if !strings.Contains(sanitized, "已折叠") || !strings.Contains(sanitized, "尾行") {
		t.Fatalf("unexpected sanitized output: %s", sanitized)
	}

	// 2. Oversized normal output spills cleanly to disk and stays bounded.
	spillDir := t.TempDir()
	guard := maid.NewInputGuard(1200, 5000, 9000, 2)
	longLog := strings.Repeat("line output text 1234567890\n", 400)
	bounded := guard.BoundToolOutput(longLog, spillDir, 3, "bash")
	if len([]rune(bounded)) > 1500 {
		t.Fatalf("expected bounded output <= 1500 runes, got %d", len([]rune(bounded)))
	}
	if !strings.Contains(bounded, "step03_bash.txt") {
		t.Fatalf("expected spill file path in output, got: %s", bounded)
	}
	if _, err := os.Stat(filepath.Join(spillDir, "step03_bash.txt")); err != nil {
		t.Fatalf("spill file missing on disk: %v", err)
	}

	// 3. Below SoftContextRunes, EnforceContextBudget makes ZERO mutations (protects DeepSeek KV Cache).
	msgs := []llm.Message{
		{Role: "user", Content: "任务简报"},
		{Role: "tool", Content: strings.Repeat("a", 2000)},
		{Role: "user", Content: "继续"},
	}
	orig := msgs[1].Content.(string)
	st := guard.EnforceContextBudget("sys", msgs)
	if st.PrunedOldTools != 0 || st.HardCapped || msgs[1].Content.(string) != orig {
		t.Fatalf("expected zero mutation below SoftContextRunes, got %+v", st)
	}

	// 4. Above HardContextRunes, EnforceContextBudget hard-caps runaway inputs.
	hugeMsgs := []llm.Message{
		{Role: "user", Content: "简报"},
		{Role: "tool", Content: strings.Repeat("x", 6000)},
		{Role: "tool", Content: strings.Repeat("y", 6000)},
		{Role: "tool", Content: strings.Repeat("z", 6000)},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: "next"},
	}
	st2 := guard.EnforceContextBudget("sys", hugeMsgs)
	if !st2.HardCapped || st2.EstimatedRunes > guard.HardContextRunes {
		t.Fatalf("expected hard cap <= %d runes, got %+v", guard.HardContextRunes, st2)
	}
}

func TestReadFileImageAndBinaryGuard(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "chart.png")
	f, err := os.Create(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	img.Set(1, 1, color.RGBA{R: 255, A: 255})
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	// Non-vision provider: never returns image bytes or mounts image path.
	rNoVis := maid.ReadFileSafely(imgPath, dir, 0, 0, false)
	if rNoVis.ImagePath != "" || !strings.Contains(rNoVis.Text, "64x48") || strings.Contains(rNoVis.Text, "PNG") {
		t.Fatalf("unexpected non-vision image read: %+v", rNoVis)
	}
	// Vision provider: mounts local path safely via ImagePath without dumping raw bytes into text.
	rVis := maid.ReadFileSafely(imgPath, dir, 0, 0, true)
	if rVis.ImagePath != imgPath || !strings.Contains(rVis.Text, "64x48") {
		t.Fatalf("unexpected vision image read: %+v", rVis)
	}

	// Binary file with NUL bytes is hard-rejected.
	binPath := filepath.Join(dir, "blob.bin")
	_ = os.WriteFile(binPath, []byte{0x7f, 'E', 'L', 'F', 0x00, 0x01, 0x02, 0x03}, 0o644)
	rBin := maid.ReadFileSafely(binPath, dir, 0, 0, true)
	if !rBin.IsError || !strings.Contains(rBin.Text, "二进制文件已拦截") {
		t.Fatalf("expected binary file rejected, got: %+v", rBin)
	}
}

func TestPersistentBashAndTerminalHub(t *testing.T) {
	dir := t.TempDir()
	subDir := filepath.Join(dir, "sub")
	_ = os.MkdirAll(subDir, 0o755)

	pb := maid.NewPersistentBash(dir, filepath.Join(dir, "tmp"))
	defer pb.Close()

	ctx := context.Background()
	// Call 1: cd + export env var + multiline shell syntax with quotes & Chinese text.
	res1, err := pb.Exec(ctx, "cd "+subDir+"\nexport MIO_TOKEN='雪球_42'\necho \"hello 'mio'\"", 10*time.Second, false)
	if err != nil || res1.ExitCode != 0 {
		t.Fatalf("bash call 1 failed: err=%v res=%+v", err, res1)
	}
	if !strings.Contains(res1.Output, "hello 'mio'") || res1.CWD != subDir {
		t.Fatalf("unexpected bash call 1 output/cwd: %+v", res1)
	}

	// Call 2: verify cwd and exported variable persisted across calls.
	res2, err := pb.Exec(ctx, "pwd && printf '%s' \"$MIO_TOKEN\"", 10*time.Second, false)
	if err != nil || res2.ExitCode != 0 {
		t.Fatalf("bash call 2 failed: err=%v res=%+v", err, res2)
	}
	if !strings.Contains(res2.Output, subDir) || !strings.Contains(res2.Output, "雪球_42") {
		t.Fatalf("expected persistent cwd & env var, got: %+v", res2)
	}

	// TerminalHub interactive open -> send -> signal -> close.
	hub := maid.NewTerminalHub(dir)
	defer hub.CloseAll()
	openMsg, err := hub.Open("demo", dir)
	if err != nil || !strings.Contains(openMsg, "t1") {
		t.Fatalf("terminal open failed: err=%v msg=%s", err, openMsg)
	}
	out, err := hub.Send(ctx, "t1", "echo TERMINAL_OK", true, 1200)
	if err != nil || !strings.Contains(out, "TERMINAL_OK") {
		t.Fatalf("terminal send failed: err=%v out=%s", err, out)
	}
	if _, err := hub.Close("t1"); err != nil {
		t.Fatalf("terminal close failed: %v", err)
	}
}

func TestFSToolsAndTwoLayerMemory(t *testing.T) {
	repoDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(repoDir, ".git"), 0o755)
	seedDir := t.TempDir()
	userMD := filepath.Join(t.TempDir(), "USER.md")
	_ = os.WriteFile(userMD, []byte("# Global User\n- Host: linux2go\n"), 0o644)

	// Write -> Read -> Edit -> Glob -> Grep
	target := filepath.Join(repoDir, "demo.txt")
	if _, err := maid.WriteFileAtomic(target, repoDir, "alpha\nbeta\nbeta\ngamma\n", false); err != nil {
		t.Fatal(err)
	}
	// Ambiguous edit must fail cleanly unless replace_all=true.
	if _, err := maid.EditFileExact(target, repoDir, "beta", "BETA", false); err == nil {
		t.Fatalf("expected error on non-unique edit target")
	}
	if _, err := maid.EditFileExact(target, repoDir, "alpha\nbeta", "alpha\nBETA_1", false); err != nil {
		t.Fatalf("unique edit failed: %v", err)
	}
	grepOut, err := maid.GrepSearch("BETA_1", repoDir, repoDir, "*.txt", false)
	if err != nil || !strings.Contains(grepOut, "Line 2: BETA_1") {
		t.Fatalf("unexpected grep output: err=%v out=%s", err, grepOut)
	}

	// Two-layer memory: PERSONA.md + GLOBAL.md + read-only USER.md + <repo>/.dsh/MEMORY.md.
	ms, err := maid.OpenMemoryStore(seedDir, userMD)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ms.ReadPersona(), "Mio") {
		t.Fatalf("expected default Mio persona")
	}
	if !strings.Contains(ms.ReadSharedUserMemory(), "linux2go") {
		t.Fatalf("expected read-only USER.md loaded")
	}
	if _, err := ms.UpdateGlobal("# Mio Global\n- 记录一条新经验"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ms.ReadGlobal(), "记录一条新经验") {
		t.Fatalf("expected updated GLOBAL.md")
	}
	if _, err := ms.UpdateProject(repoDir, "# Repo Memory\n- build: go test ./..."); err != nil {
		t.Fatal(err)
	}
	projRaw, err := os.ReadFile(filepath.Join(repoDir, ".dsh", "MEMORY.md"))
	if err != nil || !strings.Contains(string(projRaw), "go test ./...") {
		t.Fatalf("expected project memory synced to <repo>/.dsh/MEMORY.md, err=%v content=%q", err, string(projRaw))
	}
}

type scriptedMioLLM struct {
	mu           sync.Mutex
	calls        int
	seenSys      []string
	seenToolLens []int
	seenMsgs     [][]llm.Message
	deliverImg   string
	blockOnStep  int
	startedCh    chan struct{}
	releaseCh    chan struct{}
}

func (s *scriptedMioLLM) Chat(ctx context.Context, req llm.ChatRequest) (llm.ChatResponse, error) {
	s.mu.Lock()
	s.calls++
	step := s.calls
	s.seenSys = append(s.seenSys, req.SystemPrompt)
	s.seenToolLens = append(s.seenToolLens, len(req.Tools))
	cp := append([]llm.Message(nil), req.Messages...)
	s.seenMsgs = append(s.seenMsgs, cp)
	blockStep := s.blockOnStep
	started := s.startedCh
	release := s.releaseCh
	deliverImg := s.deliverImg
	s.mu.Unlock()

	// Hard invariant: Mio must NEVER receive outbound or personal memory write tools.
	for _, td := range req.Tools {
		switch td.Function.Name {
		case "send_message", "send_master_private", "maid_dispatch", "memory_write":
			panic("forbidden tool exposed to Mio: " + td.Function.Name)
		}
	}

	if blockStep > 0 && step == blockStep {
		if started != nil {
			select {
			case started <- struct{}{}:
			default:
			}
		}
		if release != nil {
			select {
			case <-ctx.Done():
				return llm.ChatResponse{}, ctx.Err()
			case <-release:
			}
		}
	}

	switch step {
	case 1:
		args, _ := json.Marshal(map[string]any{
			"question": "……小姐，要导出 PNG 还是 SVG？",
			"options":  []string{"PNG（推荐）", "SVG"},
		})
		return llm.ChatResponse{
			ToolCalls: []llm.ToolCall{{ID: "c1", Name: "ask_yuki", Arguments: args}},
			Usage:     llm.Usage{PromptTokens: 2000, PromptCacheHit: 1600},
		}, nil
	case 2:
		args, _ := json.Marshal(map[string]any{
			"summary":         "……做好了。按小姐要的 PNG 导出了。",
			"deliverables":    []string{deliverImg},
			"detail_markdown": "# 详单\n已通过校验。",
		})
		return llm.ChatResponse{
			ToolCalls: []llm.ToolCall{{ID: "c2", Name: "finish_task", Arguments: args}},
			Usage:     llm.Usage{PromptTokens: 2400, PromptCacheHit: 2100},
		}, nil
	default:
		return llm.ChatResponse{Content: "完成。"}, nil
	}
}

func TestMioAskReplyTrayKVCacheAndSilentStop(t *testing.T) {
	dir := t.TempDir()
	seed, err := memory.OpenSeed(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := memory.OpenStore(dir, memory.NoopEmbedder{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Seed recent dialogue history to verify Context Briefing Assembler picks it up.
	_, _ = st.AppendEvent(memory.HistoryEvent{
		ID:        "h1",
		Source:    "qq",
		Channel:   "qq:group:999",
		Role:      "user",
		ActorID:   "737337230",
		ActorName: "哥哥",
		Content:   "帮我把昨天那个实验结果做成图",
		Timestamp: time.Now().UTC(),
	})

	// Create a valid PNG deliverable to test auto [img:XXX] Tray registration.
	outImg := filepath.Join(dir, "result.png")
	f, _ := os.Create(outImg)
	_ = png.Encode(f, image.NewRGBA(image.Rect(0, 0, 32, 32)))
	_ = f.Close()

	cfg := config.Default()
	cfg.SeedDir = dir
	cfg.Maid.WorkspaceDir = filepath.Join(dir, "ws")
	cfg.Maid.TimeoutSeconds = 30
	cfg.Maid.AskTimeoutSeconds = 30

	mock := &scriptedMioLLM{deliverImg: outImg}
	eng := core.NewEngine(cfg, seed, st, nil, mock, nil)
	events := make(chan core.Event, 8)
	mgr, err := maid.NewManager(eng, func(ev core.Event) { events <- ev }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	eng.Maid = mgr
	tools.RegisterBuiltin(eng)

	// 1. Dispatch #1 -> Mio pauses on ask_yuki -> Yuki replies -> Mio delivers Tray with [img:001].
	v1, err := mgr.Dispatch(core.MaidRequest{
		Channel:   "qq:group:999",
		ActorName: "哥哥",
		ActorID:   "737337230",
		IsMaster:  true,
		Goal:      "把哥哥刚才说的实验结果出张图",
	})
	if err != nil || v1.Seq != 1 {
		t.Fatalf("Dispatch #1 failed: err=%v view=%+v", err, v1)
	}

	// Wait for maid_ask knock event.
	select {
	case ev := <-events:
		if ev.Kind != "maid_ask" || !strings.Contains(ev.Content, "PNG 还是 SVG") {
			t.Fatalf("expected maid_ask event, got: %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for maid_ask")
	}

	// Layer-2 status bar should show waiting_input question.
	if sum := mgr.ActiveSummary("qq:group:999", time.Now()); !strings.Contains(sum, "等你拍板") {
		t.Fatalf("expected waiting_input in ActiveSummary, got: %s", sum)
	}

	// Yuki answers Mio -> resumes from exact checkpoint.
	if _, err := mgr.Reply("qq:group:999", 1, "", "选 PNG，越清晰越好"); err != nil {
		t.Fatalf("Reply #1 failed: %v", err)
	}

	select {
	case ev := <-events:
		if ev.Kind != "job_done" || !strings.Contains(ev.Content, "[img:001]") || !strings.Contains(ev.Content, "report.md") {
			t.Fatalf("expected Tray job_done with [img:001] and report.md, got: %+v", ev)
		}
		if !strings.Contains(ev.HistorySummary, "Mio #1") {
			t.Fatalf("expected compact HistorySummary, got: %q", ev.HistorySummary)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for job_done")
	}

	// Verify KV-Cache prefix stability & Context Briefing injection.
	mock.mu.Lock()
	if len(mock.seenSys) != 2 || mock.seenSys[0] != mock.seenSys[1] {
		t.Fatalf("KV cache violation: system prompt changed between step 1 and step 2")
	}
	if mock.seenToolLens[0] != mock.seenToolLens[1] {
		t.Fatalf("KV cache violation: tool list changed unexpectedly")
	}
	firstBrief, _ := mock.seenMsgs[0][0].Content.(string)
	if !strings.Contains(firstBrief, "帮我把昨天那个实验结果做成图") {
		t.Fatalf("expected channel dialogue briefing in turn 1, got: %s", firstBrief)
	}
	mock.mu.Unlock()

	// Verify Detail drawer reads report.md.
	detail, err := mgr.Detail("qq:group:999", 1, "")
	if err != nil || !strings.Contains(detail, "已通过校验") {
		t.Fatalf("unexpected Detail output: err=%v out=%s", err, detail)
	}

	// 2. Cancelled task #2 stops silently and NEVER emits an event.
	mock.mu.Lock()
	mock.calls = 0
	mock.blockOnStep = 1
	mock.startedCh = make(chan struct{}, 1)
	mock.releaseCh = make(chan struct{})
	mock.mu.Unlock()

	v2, err := mgr.Dispatch(core.MaidRequest{Channel: "qq:group:999", Goal: "超长扫描"})
	if err != nil || v2.Seq != 2 {
		t.Fatalf("Dispatch #2 failed: %v %+v", err, v2)
	}
	<-mock.startedCh

	stopped := mgr.Stop("qq:group:999", 2, "")
	if len(stopped) != 1 || !strings.Contains(stopped[0], "#2") {
		t.Fatalf("expected #2 stopped, got %v", stopped)
	}
	select {
	case ev := <-events:
		t.Fatalf("cancelled job must NEVER report back, got: %+v", ev)
	case <-time.After(150 * time.Millisecond):
	}
}
