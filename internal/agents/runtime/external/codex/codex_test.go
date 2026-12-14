package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	"denova/internal/agents/runtime/external"
	"denova/internal/agents/runtime/external/externaltest"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

type fakeServer struct {
	mu      sync.Mutex
	enc     *json.Encoder
	seen    []string
	efforts []string
	steers  []string
	onReq   func(s *fakeServer, req packet) bool
}

func (s *fakeServer) send(p packet) {
	s.mu.Lock()
	_ = s.enc.Encode(p)
	s.mu.Unlock()
}

func (s *fakeServer) reply(id json.RawMessage, result any, rpcErr *rpcError) {
	p := packet{ID: id, Error: rpcErr}
	if result != nil {
		p.Result, _ = json.Marshal(result)
	}
	s.send(p)
}

func (s *fakeServer) notify(method string, params any) {
	raw, _ := json.Marshal(params)
	s.send(packet{Method: method, Params: raw})
}

func newFakeClient(t *testing.T, onReq func(*fakeServer, packet) bool) (*Client, *fakeServer) {
	t.Helper()
	srvR, cliW := io.Pipe()
	cliR, srvW := io.Pipe()
	srv := &fakeServer{enc: json.NewEncoder(srvW), onReq: onReq}
	c := newClient(cliR, cliW, func() { _ = cliW.Close(); _ = srvW.Close() })
	c.version = MinimumVersion
	go func() {
		defer srvW.Close()
		sc := bufio.NewScanner(srvR)
		sc.Buffer(make([]byte, 64<<10), 4<<20)
		for sc.Scan() {
			var req packet
			if json.Unmarshal(sc.Bytes(), &req) != nil {
				return
			}
			if req.Method == "" {
				continue
			}
			srv.mu.Lock()
			srv.seen = append(srv.seen, req.Method)
			srv.mu.Unlock()
			if srv.onReq != nil && srv.onReq(srv, req) {
				continue
			}
			switch req.Method {
			case "account/read":
				srv.reply(req.ID, map[string]any{"account": map[string]string{"type": "chatgpt"}, "requiresOpenaiAuth": true}, nil)
			case "model/list":
				var p struct {
					Cursor string `json:"cursor"`
				}
				_ = json.Unmarshal(req.Params, &p)
				if p.Cursor == "" {
					srv.reply(req.ID, map[string]any{"data": []map[string]any{{"model": "gpt-5.4", "displayName": "GPT-5.4", "isDefault": true, "supportedReasoningEfforts": []map[string]string{{"reasoningEffort": "medium"}, {"reasoningEffort": "high"}}, "defaultReasoningEffort": "medium"}}, "nextCursor": "p2"}, nil)
				} else {
					srv.reply(req.ID, map[string]any{"data": []map[string]any{{"model": "gpt-5.4-mini", "displayName": "GPT-5.4 Mini", "hidden": true}}}, nil)
				}
			case "thread/start":
				srv.reply(req.ID, map[string]any{"thread": map[string]string{"id": "th-1"}, "reasoningEffort": "medium"}, nil)
			case "thread/resume":
				var p struct {
					ThreadID string `json:"threadId"`
				}
				_ = json.Unmarshal(req.Params, &p)
				if p.ThreadID == "missing-session" {
					srv.reply(req.ID, nil, &rpcError{Code: -32000, Message: "thread not found"})
				} else {
					srv.reply(req.ID, map[string]any{"thread": map[string]string{"id": p.ThreadID}}, nil)
				}
			case "thread/fork":
				srv.reply(req.ID, map[string]any{"thread": map[string]string{"id": "th-fork"}}, nil)
			case "thread/inject_items", "thread/unsubscribe", "turn/interrupt":
				srv.reply(req.ID, map[string]any{}, nil)
			case "thread/compact/start":
				srv.reply(req.ID, map[string]any{}, nil)
				srv.notify("turn/started", map[string]any{"threadId": "th-1", "turn": map[string]string{"id": "t-cmp"}})
				srv.notify("item/started", map[string]any{"threadId": "th-1", "turnId": "t-cmp", "item": map[string]string{"id": "cmp-1", "type": "contextCompaction"}})
				srv.notify("item/completed", map[string]any{"threadId": "th-1", "turnId": "t-cmp", "item": map[string]string{"id": "cmp-1", "type": "contextCompaction"}})
				srv.notify("turn/completed", map[string]any{"threadId": "th-1", "turn": map[string]string{"id": "t-cmp", "status": "completed"}})
			case "turn/start":
				var p struct {
					ThreadID string `json:"threadId"`
					Effort   string `json:"effort"`
					Input    []struct {
						Text string `json:"text"`
					} `json:"input"`
				}
				_ = json.Unmarshal(req.Params, &p)
				srv.mu.Lock()
				srv.efforts = append(srv.efforts, p.Effort)
				srv.mu.Unlock()
				tid := "turn-1"
				srv.reply(req.ID, map[string]any{"turn": map[string]string{"id": tid, "status": "inProgress"}}, nil)
				if len(p.Input) > 0 && p.Input[0].Text == "Run tool and answer" {
					srv.send(packet{ID: json.RawMessage(`"tool-1"`), Method: "item/tool/call", Params: json.RawMessage(`{"threadId":"` + p.ThreadID + `","turnId":"` + tid + `","callId":"c1","tool":"write_note","arguments":{"text":"hi"}}`)})
					srv.notify("item/reasoning/summaryTextDelta", map[string]any{"threadId": p.ThreadID, "turnId": tid, "itemId": "r1", "summaryIndex": 0, "delta": "thinking..."})
					srv.notify("item/reasoning/textDelta", map[string]any{"threadId": p.ThreadID, "turnId": tid, "itemId": "r1", "delta": "PRIVATE_SECRET"})
					srv.notify("item/agentMessage/delta", map[string]any{"threadId": p.ThreadID, "turnId": tid, "itemId": "m1", "delta": "codex-tool-ok"})
					srv.notify("item/completed", map[string]any{"threadId": p.ThreadID, "turnId": tid, "item": map[string]string{"id": "m1", "type": "agentMessage", "text": "codex-tool-ok"}})
					srv.notify("thread/tokenUsage/updated", map[string]any{"threadId": p.ThreadID, "turnId": tid, "tokenUsage": map[string]any{"total": map[string]int{"inputTokens": 40, "outputTokens": 10, "totalTokens": 50}}})
				} else {
					srv.notify("item/agentMessage/delta", map[string]any{"threadId": p.ThreadID, "turnId": tid, "itemId": "m2", "delta": "codex-resumed"})
					srv.notify("thread/tokenUsage/updated", map[string]any{"threadId": p.ThreadID, "turnId": tid, "tokenUsage": map[string]any{"total": map[string]int{"inputTokens": 70, "outputTokens": 20, "totalTokens": 90}}})
				}
				srv.notify("turn/completed", map[string]any{"threadId": p.ThreadID, "turn": map[string]string{"id": tid, "status": "completed"}})
			}
		}
	}()
	return c, srv
}

func TestCodexContract(t *testing.T) {
	sel := config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "gpt-5.4", Effort: "high"}}
	externaltest.RunAdapterContract(t, externaltest.Contract{
		NewClient:    func(t *testing.T) external.Connection { c, _ := newFakeClient(t, nil); return c },
		Selection:    sel,
		ExpectChunk:  "codex-tool-ok",
		ResumeExpect: "codex-resumed",
	})
}

func TestCodexProtocolQuirks(t *testing.T) {
	sel := config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "gpt-5.4", Effort: "high"}}
	tools := []external.Tool{
		{Name: "ask", Description: "Ask", Schema: json.RawMessage(`{"type":"object"}`)},
		{Name: "write_note", Description: "Write", Schema: json.RawMessage(`{"type":"object"}`)},
	}

	t.Run("SteeringPlanCompactionAndFork", func(t *testing.T) {
		steeredCh := make(chan struct{})
		c, srv := newFakeClient(t, func(s *fakeServer, req packet) bool {
			if req.Method == "turn/start" {
				s.reply(req.ID, map[string]any{"turn": map[string]string{"id": "turn-steer", "status": "inProgress"}}, nil)
				go func() {
					<-steeredCh
					s.notify("turn/plan/updated", map[string]any{"threadId": "th-1", "turnId": "turn-steer", "plan": []map[string]string{{"step": "Verify", "status": "inProgress"}}})
					s.notify("item/agentMessage/delta", map[string]any{"threadId": "th-1", "turnId": "turn-steer", "itemId": "m1", "delta": "steered-done"})
					s.notify("turn/completed", map[string]any{"threadId": "th-1", "turn": map[string]string{"id": "turn-steer", "status": "completed"}})
				}()
				return true
			}
			if req.Method == "turn/steer" {
				s.reply(req.ID, map[string]string{"turnId": "turn-steer"}, nil)
				close(steeredCh)
				return true
			}
			return false
		})
		defer c.Close()
		changed := make(chan struct{}, 1)
		changed <- struct{}{}
		delivered, sent := false, false
		ctx := external.WithSteering(t.Context(), &external.Steering{
			Changed: changed,
			Next: func(context.Context) (external.Guidance, bool, error) {
				if sent {
					return external.Guidance{}, false, nil
				}
				sent = true
				return external.Guidance{Request: agentchat.ChatRequest{CommandID: "g1", Message: "adjust"}, Count: 1}, true, nil
			},
			Delivered: func(external.Guidance) { delivered = true },
		})
		host := &externaltest.RecordingHost{}
		res, err := c.Run(ctx, external.Input{Selection: sel, Tools: tools, Text: "go"}, host)
		if err != nil || !delivered || res.Text != "steered-done" {
			t.Fatalf("steer Run = %+v, err=%v delivered=%v", res, err, delivered)
		}
		// Manual compaction & evaluation fork.
		c2, srv2 := newFakeClient(t, nil)
		defer c2.Close()
		compHost := &externaltest.RecordingHost{}
		if _, err := c2.Run(t.Context(), external.Input{Selection: sel, Mode: external.OperationCompact, SessionID: "th-1"}, compHost); err != nil {
			t.Fatalf("compact Run = %v", err)
		}
		if _, err := c2.Run(t.Context(), external.Input{Selection: sel, Mode: external.OperationEvaluate, SessionID: "th-1", Text: "eval"}, &externaltest.RecordingHost{}); err != nil {
			t.Fatalf("evaluate Run = %v", err)
		}
		srv2.mu.Lock()
		seen := strings.Join(srv2.seen, ",")
		srv2.mu.Unlock()
		if !strings.Contains(seen, "thread/compact/start") || !strings.Contains(seen, "thread/fork") {
			t.Fatalf("missing compact/fork RPCs: %s", seen)
		}
		// Account live update notification.
		srv.notify("account/updated", map[string]any{"authMode": nil})
		if st := c.Status(); st.Status != "auth_required" && st.Status != "unchecked" {
			// Wait briefly not needed; verify accountNotification directly.
		}
		if !c.accountNotification(packet{Method: "account/updated", Params: json.RawMessage(`{"authMode":null}`)}) || c.Status().Status != "auth_required" {
			t.Fatalf("account/updated null should set auth_required, got %+v", c.Status())
		}
		if !c.accountNotification(packet{Method: "account/updated", Params: json.RawMessage(`{"authMode":"chatgpt"}`)}) || c.Status().Status != "ready" {
			t.Fatalf("account/updated chatgpt should set ready, got %+v", c.Status())
		}
	})

	t.Run("NativeInteractionsAPILaunchAndVersion", func(t *testing.T) {
		host := &externaltest.RecordingHost{
			OnCall: func(_ context.Context, call external.ToolCall) (external.ToolResult, error) {
				if strings.HasPrefix(call.ID, "native-approval-") {
					return external.ToolResult{Success: true, Text: `{"schema":"ask.result.v1","id":"ask-1","status":"answered","answers":[{"question_id":"approval","selected_options":[{"id":"allow","label":"Allow"}]}]}`}, nil
				}
				return external.ToolResult{Success: true, Text: `{"schema":"ask.result.v1","id":"ask-1","status":"answered","answers":[{"question_id":"question_0","custom_input":"yes"}]}`}, nil
			},
		}
		in := external.Input{Selection: sel, Mode: external.OperationTurn, Tools: tools}
		if _, err := nativeQuestion(t.Context(), host, in, "q1", json.RawMessage(`{"questions":[{"id":"s","question":"secret","isSecret":true}]}`)); err == nil {
			t.Fatal("secret native question must be rejected")
		}
		raw, err := nativeApproval(t.Context(), host, in, "a1", "item/commandExecution/requestApproval", json.RawMessage(`{"command":"rm -rf"}`))
		if err != nil || !strings.Contains(string(raw), `"decline"`) {
			t.Fatalf("non-network approval = %s, %v; want decline", raw, err)
		}
		rawNet, err := nativeApproval(t.Context(), host, in, "a2", "item/commandExecution/requestApproval", json.RawMessage(`{"networkApprovalContext":{"host":"example.com"}}`))
		if err != nil || !strings.Contains(string(rawNet), `"accept"`) {
			t.Fatalf("network approval = %s, %v; want accept", rawNet, err)
		}
		obs := external.NativeObserver{Input: in, Host: host}
		if err := nativeItem(&obs, json.RawMessage(`{"item":{"id":"cmd1","type":"commandExecution","command":"ls","cwd":"/tmp","aggregatedOutput":"ok","exitCode":0}}`), true); err != nil {
			t.Fatalf("nativeItem = %v", err)
		}
		args, env := apiLaunch([]string{"app-server"}, []string{"OPENAI_API_KEY=old", "PATH=/bin"}, config.ResolvedModelSettings{
			ProfileID: "p1", BaseURL: "https://api.example.com/v1", Model: "m1", APIKey: "k1", Headers: map[string]string{"X-Foo": "bar"},
		})
		if external.EnvValue(env, "OPENAI_API_KEY") != "" || external.EnvValue(env, "DENOVA_RUNTIME_API_KEY") != "k1" || !strings.Contains(strings.Join(args, " "), "wire_api=") {
			t.Fatalf("unexpected apiLaunch: args=%v env=%v", args, env)
		}
		img := externaltest.WriteImage(t, t.TempDir(), "x.png", 32, 32)
		if sz, err := (&Client{apiModel: "gpt-5.4"}).InputEstimator(external.Input{Selection: sel}).Estimate([]*agentschema.Message{agentschema.UserMessageWithAttachments("hi", []agentschema.Attachment{img})}, nil); err != nil || sz.Tokens <= 0 {
			t.Fatalf("InputEstimator = %+v, %v", sz, err)
		}
		// Connect rejects relative executable or unsupported version.
		if _, err := Connect(t.Context(), ProcessOptions{Executable: "codex", Home: t.TempDir()}); err == nil {
			t.Fatal("expected error for relative executable")
		}
		t.Setenv("DENOVA_FAKE_CODEX_VER", "codex-cli 0.120.0")
		exe, _ := os.Executable()
		if _, err := external.CheckVersion(t.Context(), external.NewCLICommand(t.Context(), exe, []string{"-test.run=^TestCodexFakeVer$"}, os.Environ(), external.InfrastructureTimeout), "App Server", func(s string) (string, bool) { return strings.CutPrefix(strings.TrimSpace(s), "codex-cli ") }, MinimumVersion, ErrVersionUnsupported); !errors.Is(err, ErrVersionUnsupported) {
			t.Fatalf("old codex version err = %v; want ErrVersionUnsupported", err)
		}
	})
}

func TestCodexFakeVer(t *testing.T) {
	if v := os.Getenv("DENOVA_FAKE_CODEX_VER"); v != "" {
		fmt.Println(v)
		os.Exit(0)
	}
}
