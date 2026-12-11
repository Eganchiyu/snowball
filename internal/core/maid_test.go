package core_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"snowball/internal/config"
	"snowball/internal/core"
	"snowball/internal/llm"
	"snowball/internal/memory"
	"snowball/internal/tools"
)

type stubMaidService struct {
	dispatched []core.MaidRequest
	replied    []string
	stopped    int
	summary    string
}

func (s *stubMaidService) Dispatch(req core.MaidRequest) (*core.MaidTaskView, error) {
	s.dispatched = append(s.dispatched, req)
	return &core.MaidTaskView{Seq: len(s.dispatched), Channel: req.Channel, Goal: req.Goal, Status: "queued"}, nil
}
func (s *stubMaidService) Reply(channel string, taskSeq int, keyword, message string) (*core.MaidTaskView, error) {
	s.replied = append(s.replied, message)
	return &core.MaidTaskView{Seq: 1, Channel: channel, Status: "waiting_input"}, nil
}
func (s *stubMaidService) Peek(string, int, string) (string, error)   { return "Mio #1 [running]", nil }
func (s *stubMaidService) Detail(string, int, string) (string, error) { return "detail report", nil }
func (s *stubMaidService) Stop(string, int, string) []string {
	s.stopped++
	return []string{"#1「任务」"}
}
func (s *stubMaidService) ActiveSummary(string, time.Time) string { return s.summary }
func (s *stubMaidService) ActiveCount() int                       { return 1 }
func (s *stubMaidService) Close() error                           { return nil }

func TestMaidToolsContractAndLayer2Summary(t *testing.T) {
	dir := t.TempDir()
	seed, _ := memory.OpenSeed(dir)
	st, _ := memory.OpenStore(dir, memory.NoopEmbedder{})
	defer st.Close()

	stub := &stubMaidService{summary: "【Mio 后台任务进行中】\n- #1「测试」[等待确认]"}
	eng := core.NewEngine(config.Default(), seed, st, nil, &scriptedLLM{}, &recordedSender{})
	eng.Maid = stub
	tools.RegisterBuiltin(eng)

	// Layer 0 static prompt must mention Mio and maid_dispatch without changing dynamically.
	sys := eng.BuildStaticSystemPrompt("qq:group:100")
	if !strings.Contains(sys, "Mio") || !strings.Contains(sys, "maid_dispatch") {
		t.Fatalf("expected Mio instructions in Layer 0, got: %s", sys)
	}

	// Layer 2 tail must surface ActiveSummary from MaidService.
	msgs := eng.BuildEpochMessages("qq:group:100", nil, []core.Event{{
		Channel: "qq:group:100",
		Actor:   core.Actor{ID: "737337230", Name: "哥哥", IsMaster: true},
		Content: "进度咋样",
	}}, nil, "", time.Now())
	lastText, _ := msgs[len(msgs)-1].Content.(string)
	if !strings.Contains(lastText, "Mio 后台任务进行中") {
		t.Fatalf("expected Layer 2 maid summary, got: %s", lastText)
	}

	// Verify maid_dispatch forwards RecentImages and maid_reply / maid_control route cleanly.
	tc := &core.TurnContext{
		Engine:       eng,
		Channel:      "qq:group:100",
		ActorName:    "哥哥",
		ActorID:      "737337230",
		IsMaster:     true,
		LoadedGroups: map[string]bool{},
		RecentImages: []string{"/tmp/sample.png"},
	}
	res := eng.Tools.ExecuteBatch(context.Background(), tc, []llm.ToolCall{
		{ID: "1", Name: "maid_dispatch", Arguments: []byte(`{"goal":"修 bug","workdir":"/tmp"}`)},
		{ID: "2", Name: "maid_reply", Arguments: []byte(`{"task_id":1,"message":"选方案A"}`)},
		{ID: "3", Name: "maid_control", Arguments: []byte(`{"action":"stop","task_id":1}`)},
	}, nil)
	if len(stub.dispatched) != 1 || len(stub.dispatched[0].RecentImages) != 1 || stub.dispatched[0].RecentImages[0] != "/tmp/sample.png" {
		t.Fatalf("expected maid_dispatch to forward RecentImages, got %+v", stub.dispatched)
	}
	if len(stub.replied) != 1 || stub.replied[0] != "选方案A" || stub.stopped != 1 {
		t.Fatalf("unexpected reply/stop state: replied=%v stopped=%d res=%+v", stub.replied, stub.stopped, res)
	}
}
