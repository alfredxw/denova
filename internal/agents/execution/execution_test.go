package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"denova/config"
	"denova/internal/agents/agentprofile"
	"denova/internal/agents/canonicalstore"
	agentchat "denova/internal/agents/chat"
	agentstructural "denova/internal/agents/context/structural"
	agentconversation "denova/internal/agents/conversation"
	agentdelegation "denova/internal/agents/delegation"
	agentlifecycle "denova/internal/agents/lifecycle"
	agentprompts "denova/internal/agents/prompts"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	novaskills "denova/internal/agents/skills"
	agenttool "denova/internal/agents/tool"
	agenttoolruntime "denova/internal/agents/toolruntime"
	"denova/internal/book"
	"denova/internal/book/versions"
	"denova/internal/project"

	"github.com/alfredxw/denova/agent"
	agentcontext "github.com/alfredxw/denova/agent/context"
	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	sdktool "github.com/alfredxw/denova/agent/tool"
	publictools "github.com/alfredxw/denova/agent/tool/builtin"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
)

const testAskArgs = `{"questions":[{"id":"scope","prompt":"Choose","options":[{"value":"minimal","label":"Min","recommended":true},{"value":"full","label":"Full"}]}]}`

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func capID(kind string) agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: kind, Version: 1}
}

type scriptedModel struct {
	mu        sync.Mutex
	calls     int
	inputs    [][]*agentschema.Message
	responses []*agentschema.Message
	onCall    func(context.Context, int, []*agentschema.Message) (*agentschema.Message, error)
}

func (m *scriptedModel) Generate(ctx context.Context, in []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
	m.mu.Lock()
	m.calls++
	call, cloned, fn := m.calls, agentschema.CloneMessages(in), m.onCall
	m.inputs = append(m.inputs, cloned)
	var resp *agentschema.Message
	if fn == nil && len(m.responses) > 0 {
		resp, m.responses = m.responses[0].Clone(), m.responses[1:]
	}
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, call, cloned)
	}
	if resp != nil {
		return resp, nil
	}
	return &agentschema.Message{
		Role: agentschema.Assistant, Content: "public runtime answer",
		ResponseMeta: &agentschema.ResponseMeta{FinishReason: "stop", Usage: &agentschema.TokenUsage{
			PromptTokens: 20, PromptTokenDetails: agentschema.PromptTokenDetails{CachedTokens: 12}, CompletionTokens: 4, TotalTokens: 24,
		}},
	}, nil
}

func (m *scriptedModel) Stream(ctx context.Context, in []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	msg, err := m.Generate(ctx, in, opts...)
	if err != nil {
		return nil, err
	}
	return agentstream.StreamReaderFromArray([]*agentschema.Message{msg}), nil
}

func (m *scriptedModel) callCount() int { m.mu.Lock(); defer m.mu.Unlock(); return m.calls }
func (m *scriptedModel) snapshotInputs() [][]*agentschema.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][]*agentschema.Message(nil), m.inputs...)
}

func newGatedModel(first, second string) (*scriptedModel, chan struct{}, chan struct{}) {
	started, release := make(chan struct{}), make(chan struct{})
	return &scriptedModel{onCall: func(ctx context.Context, call int, _ []*agentschema.Message) (*agentschema.Message, error) {
		if call != 1 {
			return agentschema.AssistantMessage(second, nil), nil
		}
		close(started)
		select {
		case <-release:
			return agentschema.AssistantMessage(first, nil), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}, started, release
}

type testProfile struct {
	id        ProfileID
	prepare   func(context.Context, CycleRestoreRequest) (Cycle, error)
	canonical func(context.Context, CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error)
}

func (p testProfile) ID() ProfileID {
	if p.id != "" {
		return p.id
	}
	return ProfileWriting
}
func (p testProfile) PrepareCycle(ctx context.Context, req CycleRestoreRequest) (Cycle, error) {
	return p.prepare(ctx, req)
}
func (p testProfile) CanonicalInput(ctx context.Context, req CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error) {
	return p.canonical(ctx, req)
}

func sessionCanonicalAdapter(sess *session.Session) func(context.Context, CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error) {
	return func(_ context.Context, req CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error) {
		conv := agentconversation.NewSessionConversationForAgent(sess, nil, req.Options.AgentKind)
		committer, err := agentlifecycle.NewSessionConversationCommitter(agentlifecycle.SessionCommitterConfig{
			Conversation: conv, Session: sess, Options: req.Options, Request: req.Request, InputEffect: req.Options.InputCommitEffect,
		})
		if err != nil {
			return nil, err
		}
		boundary, err := agentlifecycle.NewConversationBoundary(agentlifecycle.ConversationBoundaryConfig{
			Conversation: conv, Request: req.Request, Options: req.Options, Committer: committer,
			ContextIdentity: capID("context.test-admission"), CanonicalIdentity: req.Identity,
		})
		if err != nil {
			return nil, err
		}
		return boundary.CanonicalAdapter(), nil
	}
}

func newTestSession(t *testing.T, id string) (*session.Session, *session.Store) {
	t.Helper()
	store, err := session.NewStore(t.TempDir())
	noErr(t, err)
	t.Cleanup(func() { _ = store.Close() })
	sess, err := store.GetOrCreate(id)
	noErr(t, err)
	return sess, store
}

type projectTestEnv struct {
	dataDir, workspace string
	registry           *project.Registry
	record             project.Record
	layout             project.Layout
	productStore       *session.Store
	sess               *session.Session
	journalStore       agentsession.Store
}

func newProjectTestEnv(t *testing.T, title, sessionID string) *projectTestEnv {
	t.Helper()
	dataDir, ws := t.TempDir(), t.TempDir()
	reg := project.NewRegistry(dataDir)
	rec, err := reg.Add(ws, project.TypeGeneral, title)
	noErr(t, err)
	layout, err := reg.EnsureStore(rec)
	noErr(t, err)
	ps, err := session.NewStore(layout.SessionsDir())
	noErr(t, err)
	t.Cleanup(func() { _ = ps.Close() })
	sess, err := ps.GetOrCreate(sessionID)
	noErr(t, err)
	js, err := canonicalstore.New(dataDir, reg)
	noErr(t, err)
	return &projectTestEnv{dataDir, ws, reg, rec, layout, ps, sess, js}
}

func newTestRuntime(t *testing.T, dataDir string, opts ...Option) *Runtime {
	t.Helper()
	if dataDir == "" {
		dataDir = t.TempDir()
	}
	rt, err := NewAgentRuntime(context.Background(), dataDir, append([]Option{WithToolMutationApplier(func(context.Context, agenttoolruntime.CommittedToolMutation) error { return nil })}, opts...)...)
	noErr(t, err)
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	return rt
}

type eventCollector struct {
	mu     sync.Mutex
	events []agentrun.Event
}

func (c *eventCollector) emit(ev agentrun.Event) {
	c.mu.Lock()
	c.events = append(c.events, ev)
	c.mu.Unlock()
}
func (c *eventCollector) snapshot() []agentrun.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]agentrun.Event(nil), c.events...)
}
func (c *eventCollector) count(typ string) (n int) {
	for _, ev := range c.snapshot() {
		if ev.Type == typ {
			n++
		}
	}
	return n
}
func (c *eventCollector) cycles() (out []map[string]any) {
	for _, ev := range c.snapshot() {
		if ev.Type == "agent_cycle_started" {
			data, _ := ev.Data.(map[string]any)
			out = append(out, data)
		}
	}
	return out
}

func waitAsync(ctx context.Context, op *Operation) <-chan agentrun.Outcome {
	ch := make(chan agentrun.Outcome, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				ch <- agentrun.NewOutcome(agentrun.OutcomeFailed, fmt.Errorf("%v", r), fmt.Sprint(r), "", "")
			}
		}()
		ch <- op.Wait(ctx)
	}()
	return ch
}

func readDesc(src sdktool.ToolSource) sdktool.ToolDescriptor {
	return sdktool.ToolDescriptor{
		Source: src, Execution: sdktool.ToolExecutionParallelRead, MutationScope: sdktool.ToolMutationNone,
		PostCheck: sdktool.ToolPostCheckNone, Recovery: sdktool.ToolRecoveryReadOnly,
		ResultProjection: agentschema.ToolResultBoundedModelContext, ResultRetention: agentschema.ToolResultDeferred,
		Steering: sdktool.SteeringFinishCurrent, MaxResultBytes: 64 << 10,
	}
}

func traceMW(modelName, id string) agentmiddleware.Middleware {
	return agentmiddleware.IdentifyMiddleware(
		agentrun.NewModelInputLoggingMiddleware(agentrun.AgentKindIDE, providers.ModelConfig{Provider: providers.ProviderOpenAI, Protocol: providers.ProtocolOpenAIResponses, Model: modelName}, 0, 0, agentprompts.SystemPromptComposition{}),
		capID(id),
	)
}

func chatReq(cmdID, msg string) agentchat.ChatRequest {
	return agentchat.ChatRequest{CommandID: cmdID, Message: msg, Locale: "en-US"}
}

func ideOpts(sessID, ws string) agentrun.Options {
	return agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: "project-test", SessionID: sessID, Workspace: ws, TaskID: "task", RootAgentName: "root"}
}

func toolCall(id, name, args string) *agentschema.Message {
	return agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: id, Type: "function", Function: agentschema.FunctionCall{Name: name, Arguments: args}}})
}

func newTestCatalog(t *testing.T, par int, children ...agentdelegation.Child) *agentdelegation.Catalog {
	t.Helper()
	cat, err := agentdelegation.NewCatalog(nil, agentdelegation.Config{
		Capability: "test.del", MaxResultBytes: 64 << 10, Parallelism: par,
		ValidationIdentity: capID("test.v"), Validate: func(context.Context, []sdktool.ToolDefinition) error { return nil },
	}, children...)
	noErr(t, err)
	return cat
}

func copyMemoryStore(t *testing.T, ctx context.Context, src agentsession.Store) agentsession.Store {
	t.Helper()
	dst := agentsession.Memory()
	keys, err := src.List(ctx, agentsession.Selector{All: true})
	noErr(t, err)
	for _, k := range keys {
		r, err := src.(agentsession.ReaderStore).OpenReader(ctx, k)
		noErr(t, err)
		var recs []agentsession.Record
		_, err = r.Replay(ctx, func(rec agentsession.Record) error { recs = append(recs, rec); return nil })
		_ = r.Close()
		noErr(t, err)
		w, err := dst.Open(ctx, k)
		noErr(t, err)
		_, err = w.Append(ctx, 0, recs...)
		noErr(t, errors.Join(err, w.Close()))
	}
	return dst
}

func waitForRun(t *testing.T, rt *Runtime, runID string) {
	t.Helper()
	rt.mu.RLock()
	h := rt.runs[runID]
	rt.mu.RUnlock()
	if h == nil {
		return
	}
	select {
	case <-h.done:
	case <-time.After(3 * time.Second):
		t.Fatal("child trace did not settle")
	}
}

func TestRuntimeMutationsMalformedArgsAndDiffScope(t *testing.T) {
	ctx, ws := context.Background(), t.TempDir()
	sess, _ := newTestSession(t, "mutation")
	desc := sdktool.ToolDescriptor{
		Source: sdktool.ToolSourceWrite, Execution: sdktool.ToolExecutionWorkspaceExclusive, MutationScope: sdktool.ToolMutationWorkspace,
		PostCheck: sdktool.ToolPostCheckWorkspaceChange, Recovery: sdktool.ToolRecoveryReconcilable,
		ResultProjection: agentschema.ToolResultBoundedModelContext, ResultRetention: agentschema.ToolResultProtected,
		Steering: sdktool.SteeringFinishCurrent, MaxResultBytes: 64 << 10,
	}
	eff, ok, err := agenttoolruntime.AgentToolMutationEffect(agenttool.ExecutionRecord{
		ToolName: "write", ExecutionID: "w1", Status: "success", Workspace: ws, Target: "chapter.md",
		ChangeGroupID: "g", ChangeSetID: "c", MutationReceiptSchema: agenttool.MutationReceiptWorkspaceChange, Descriptor: desc,
	})
	if err != nil || !ok {
		t.Fatalf("effect ok=%v err=%v", ok, err)
	}
	wTool, _ := sdktool.InferTool("write", "write", func(context.Context, struct{}) (agentschema.ToolResult, error) {
		return agentschema.ToolResult{ModelContent: "written", DisplayContent: "written", Status: agentschema.ToolResultSuccess, Effects: []agentschema.Effect{eff}}, nil
	})
	ts, _ := sdktool.StaticToolsIdentified(capID("tools.mut"), sdktool.ToolDefinition{Tool: wTool, Descriptor: desc})
	hostEffects := 0
	rt := newTestRuntime(t, "", WithToolMutationApplier(func(context.Context, agenttoolruntime.CommittedToolMutation) error { hostEffects++; return nil }))
	var verified []agenttool.Mutation
	var ver agenttool.Verification
	var col eventCollector
	opts := ideOpts(sess.ID, ws)
	opts.OnMutationsVerified = func(_ context.Context, m []agenttool.Mutation, v agenttool.Verification) { verified, ver = m, v }
	op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
		Definition: agent.Definition{Key: "mut", Name: "root", Model: &scriptedModel{responses: []*agentschema.Message{toolCall("pw", "write", `{}`), agentschema.AssistantMessage("finished", nil)}},
			ModelIdentity: capID("m.mut"), Permission: agentpermission.FullAccess(), Tools: ts},
		Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE), Request: chatReq("mut-cmd", "change"), Options: opts,
	}, Emit: col.emit})
	noErr(t, err)
	if out := op.Wait(ctx); out.Status != agentrun.OutcomeCompleted || hostEffects != 1 || len(verified) != 1 || ver.Mutations != 1 {
		t.Fatalf("out=%+v host=%d verified=%d ver=%+v", out, hostEffects, len(verified), ver)
	}
	tr, err := agentrun.ReadRunTrace(agentrun.TraceLocation{Workspace: ws}, string(op.Receipt().OperationID))
	noErr(t, err)
	if tr.Summary.ToolCalls != 1 || tr.Summary.ToolSuccesses != 1 || tr.Summary.LLMCalls != 2 || tr.Summary.Status != "success" {
		t.Fatalf("trace=%+v", tr.Summary)
	}
	vIdx, dIdx := -1, -1
	for i, ev := range col.snapshot() {
		if ev.Type == "verification" {
			vIdx = i
		} else if ev.Type == "done" {
			dIdx = i
		}
	}
	if vIdx < 0 || dIdx < 0 || vIdx >= dIdx {
		t.Fatalf("verification must precede done")
	}

	// Malformed JSON arguments commit as recoverable context.
	sess2, _ := newTestSession(t, "malformed")
	execs := 0
	rTool, _ := sdktool.InferTool("typed_retry", "retry", func(context.Context, struct {
		Value int `json:"value"`
	}) (string, error) { execs++; return "ok", nil })
	ts2, _ := sdktool.StaticToolsIdentified(capID("tools.bad"), sdktool.ToolDefinition{Tool: rTool, Descriptor: readDesc(sdktool.ToolSourceRead)})
	op2, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
		Definition: agent.Definition{Key: "bad", Name: "root", Model: &scriptedModel{responses: []*agentschema.Message{toolCall("bad", "typed_retry", `[`), toolCall("good", "typed_retry", `{"value":7}`), agentschema.AssistantMessage("done", nil)}},
			ModelIdentity: capID("m.bad"), Permission: agentpermission.FullAccess(), Tools: ts2},
		Conversation: agentconversation.NewSessionConversationForAgent(sess2, nil, agentrun.AgentKindIDE), Request: chatReq("bad-cmd", "continue"), Options: ideOpts(sess2.ID, t.TempDir()),
	}})
	noErr(t, err)
	if out := op2.Wait(ctx); out.Status != agentrun.OutcomeCompleted || execs != 1 {
		t.Fatalf("out=%+v execs=%d", out, execs)
	}
	snap, _ := sess2.SnapshotContext()
	foundMalformed := false
	for i, m := range snap.EffectiveMessages {
		if m != nil && m.Role == agentschema.Assistant && len(m.ToolCalls) == 1 && m.ToolCalls[0].ID == "bad" && m.ToolCalls[0].Function.Arguments == `{}` && i+1 < len(snap.EffectiveMessages) {
			r := snap.EffectiveMessages[i+1]
			foundMalformed = r.ToolResult != nil && r.ToolResult.SyntheticReason == agentschema.ToolSyntheticInvalidArguments && strings.Contains(r.Content, `"received_arguments":"["`)
		}
	}
	if !foundMalformed {
		t.Fatal("malformed call exchange missing")
	}

	// Workspace write/edit/delete mutations retain diff review scope.
	ws3 := t.TempDir()
	noErr(t, os.WriteFile(filepath.Join(ws3, "edited.md"), []byte("before edit\n"), 0o644))
	noErr(t, os.WriteFile(filepath.Join(ws3, "deleted.md"), []byte("before delete\n"), 0o644))
	sess3, _ := newTestSession(t, "diff")
	defs, _ := agenttoolruntime.NewCatalog(&config.Config{Workspace: ws3}).Workspace(config.ResolvedAgentToolSettings{config.AgentToolWorkspaceWrite: true})
	ts3, _ := sdktool.StaticToolsIdentified(capID("tools.diff"), defs...)
	vSvc := versions.NewService(ws3, filepath.Join(t.TempDir(), "repo"))
	vh, err := vSvc.BeginTurnCheckpoint(ctx, "diff-run", sess3.ID)
	noErr(t, err)
	op3, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
		Definition: agent.Definition{Key: "diff", Name: "root", Permission: agentpermission.FullAccess(), Tools: ts3, ModelIdentity: capID("m.diff"),
			Model: &scriptedModel{responses: []*agentschema.Message{
				agentschema.AssistantMessage("", []agentschema.ToolCall{
					{ID: "w", Type: "function", Function: agentschema.FunctionCall{Name: "write", Arguments: `{"path":"created.md","content":"created\n"}`}},
					{ID: "e", Type: "function", Function: agentschema.FunctionCall{Name: "edit", Arguments: `{"path":"edited.md","edits":[{"old_string":"before edit","new_string":"after edit"}]}`}},
					{ID: "d", Type: "function", Function: agentschema.FunctionCall{Name: "edit", Arguments: `{"path":"deleted.md","operation":"delete"}`}},
				}),
				agentschema.AssistantMessage("finished", nil),
			}}},
		Conversation: agentconversation.NewSessionConversationForAgent(sess3, nil, agentrun.AgentKindIDE), Request: chatReq("diff-cmd", "mutate"), Options: ideOpts(sess3.ID, ws3),
	}})
	noErr(t, err)
	if out := op3.Wait(ctx); out.Status != agentrun.OutcomeCompleted {
		t.Fatalf("diff=%+v", out)
	}
	if entry, err := vSvc.FinishTurnCheckpoint(ctx, vh, []string{"created.md", "edited.md", "deleted.md"}); err != nil || entry == nil {
		t.Fatalf("finish checkpoint err=%v", err)
	}
	diff, _ := vSvc.Diff(vh.RunID, versions.VersionDiffOptions{Comparison: versions.VersionDiffComparisonParent})
	byPath := map[string]versions.VersionFileDiff{}
	for _, f := range diff.Files {
		byPath[f.Path] = f
	}
	if byPath["created.md"].Status != "added" || byPath["edited.md"].Modified != "after edit\n" || byPath["deleted.md"].Status != "deleted" {
		t.Fatalf("diff=%#v", byPath)
	}
}

func TestRuntimeCommitTraceExplicitSkillsAndPlanAsk(t *testing.T) {
	ctx, ws := context.Background(), t.TempDir()
	sess, _ := newTestSession(t, "commit-trace")
	inputCB := 0
	var col eventCollector
	rt := newTestRuntime(t, "")
	opts := ideOpts(sess.ID, ws)
	opts.InputCommitEffect = agentrun.InputCommitEffectFuncs{ApplyFunc: func(context.Context, agentrun.InputCommitEffectRequest) error { inputCB++; return nil }}
	model := &scriptedModel{responses: []*agentschema.Message{{
		Role: agentschema.Assistant, Content: "traced answer", Extra: map[string]any{"openai-request-id": "req-1"},
		ResponseMeta: &agentschema.ResponseMeta{FinishReason: "stop", Usage: &agentschema.TokenUsage{
			PromptTokens: 20, PromptTokenDetails: agentschema.PromptTokenDetails{CachedTokens: 12}, CompletionTokens: 4, TotalTokens: 24,
		}},
	}}}
	op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
		Definition:   agent.Definition{Key: "trace", Name: "root", Instructions: "answer", Model: model, ModelIdentity: capID("m.trace"), Middlewares: []agentmiddleware.Middleware{traceMW("test-model", "mw.trace")}},
		Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE), Request: chatReq("trace-cmd", "hello"), Options: opts,
	}, Emit: col.emit})
	noErr(t, err)
	if out := op.Wait(ctx); out.Status != agentrun.OutcomeCompleted || out.Content != "traced answer" || inputCB != 1 || len(sess.GetMessages()) != 2 || col.count("chunk") == 0 || col.count("token_usage") == 0 || col.count("done") == 0 {
		t.Fatalf("out=%+v cb=%d msgs=%d", out, inputCB, len(sess.GetMessages()))
	}
	rt.mu.RLock()
	resident := len(rt.runs) + len(rt.cycles) + len(rt.registrations)
	rt.mu.RUnlock()
	tr, err := agentrun.ReadRunTrace(agentrun.TraceLocation{Workspace: ws}, string(op.Receipt().OperationID))
	noErr(t, err)
	foundReq := false
	for _, rec := range tr.Records {
		if rec.Type == "llm_call" {
			if a, _ := rec.Data["attrs"].(map[string]any); a["provider_request_id"] == "req-1" && a["model"] == "test-model" {
				foundReq = true
			}
		}
	}
	if resident != 0 || !strings.HasPrefix(tr.Summary.ID, "run-") || tr.Summary.LLMCalls != 1 || tr.Summary.CachedPromptTokens != 12 || tr.Summary.UncachedPromptTokens != 8 || !foundReq {
		t.Fatalf("resident=%d trace=%+v req=%v", resident, tr.Summary, foundReq)
	}

	// Explicit skills load once before first model call and persist cards.
	skillsDir := t.TempDir()
	for name, body := range map[string]string{"alpha": "ALPHA_BODY", "beta": "BETA_BODY"} {
		dir := filepath.Join(skillsDir, name)
		noErr(t, os.MkdirAll(dir, 0o755))
		noErr(t, os.WriteFile(filepath.Join(dir, novaskills.SkillFileName), []byte("---\nname: "+name+"\ndescription: "+name+"\nagent: "+config.AgentKindIDE+"\n---\n\n"+body+"\n"), 0o644))
	}
	sessSkill, _ := newTestSession(t, "skills")
	var sc eventCollector
	var firstEvents []agentrun.Event
	sm := &scriptedModel{onCall: func(_ context.Context, call int, _ []*agentschema.Message) (*agentschema.Message, error) {
		if call == 1 {
			firstEvents = sc.snapshot()
		}
		return agentschema.AssistantMessage("done", nil), nil
	}}
	opS, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
		Definition:   agent.Definition{Key: "skills", Name: "root", Model: sm, ModelIdentity: capID("m.skills")},
		Conversation: agentconversation.NewSessionConversationForAgent(sessSkill, &config.Config{SkillsDir: skillsDir, Workspace: ws, DenovaDir: t.TempDir()}, agentrun.AgentKindIDE),
		Request:      chatReq("sk-cmd", "Use /alpha then /beta and /alpha."), Options: ideOpts(sessSkill.ID, ws),
	}, Emit: sc.emit})
	noErr(t, err)
	if out := opS.Wait(ctx); out.Status != agentrun.OutcomeCompleted {
		t.Fatalf("skills=%+v", out)
	}
	inMsgs := sm.snapshotInputs()[0]
	userMsg := inMsgs[len(inMsgs)-1].Content
	var evNames, persisted []string
	for _, ev := range firstEvents {
		if ev.DataString("name") != "skill" {
			continue
		}
		if ev.Type == "tool_call" {
			var a struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal([]byte(ev.DataString("args")), &a)
			evNames = append(evNames, "call:"+a.Name)
		} else if ev.Type == "tool_result" {
			evNames = append(evNames, "res:"+strings.TrimPrefix(strings.SplitN(ev.DataString("content"), "\n", 2)[0], "# Skill: "))
		}
	}
	for _, h := range sessSkill.History() {
		if h.Role == "tool_call" && h.Name == "skill" {
			var a struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal([]byte(h.Args), &a)
			persisted = append(persisted, a.Name)
		}
	}
	if strings.Count(userMsg, "# Skill: alpha") != 1 || !strings.Contains(userMsg, "ALPHA_BODY") || !strings.Contains(userMsg, "BETA_BODY") ||
		strings.Join(evNames, ",") != "call:alpha,res:alpha,call:beta,res:beta" || strings.Join(persisted, ",") != "alpha,beta" {
		t.Fatalf("events=%v persisted=%v", evNames, persisted)
	}

	// Plan mode Ask pauses durably and resumes into proposed_plan.
	sessPlan, _ := newTestSession(t, "plan-ask")
	orch := agenttoolruntime.NewOrchestratorMiddleware(agenttoolruntime.OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, ToolSettings: config.ResolvedAgentToolSettings{config.AgentToolAsk: true}, EnforceToolSettings: true, Workspace: ws})
	planOpts := ideOpts(sessPlan.ID, ws)
	pending := make(chan string, 1)
	var pc eventCollector
	opP, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
		Definition: agent.Definition{Key: "plan", Name: "root", ModelIdentity: capID("m.plan"), Tools: publictools.Ask(),
			Middlewares: []agentmiddleware.Middleware{agentmiddleware.IdentifyMiddleware(orch, capID("mw.plan"))},
			Model:       &scriptedModel{responses: []*agentschema.Message{toolCall("ask-1", "ask", testAskArgs), agentschema.AssistantMessage("<proposed_plan># Plan\n\n1. Apply.</proposed_plan>", nil)}}},
		Conversation: agentconversation.NewSessionConversationForAgent(sessPlan, &config.Config{Workspace: ws}, agentrun.AgentKindIDE),
		Request:      agentchat.ChatRequest{CommandID: "plan-cmd", Message: "Plan refactor", PlanMode: true}, Options: planOpts,
	}, Emit: func(ev agentrun.Event) {
		pc.emit(ev)
		if ev.Type == "ask_pending" {
			pending <- ev.Data.(map[string]any)["id"].(string)
		}
	}})
	noErr(t, err)
	outCh := waitAsync(ctx, opP)
	id := <-pending
	if st, err := rt.RuntimeStatusProjection(ctx, planOpts); err != nil || id == "" || len(st.PendingInteractions) == 0 || st.PendingInteractions[0].ID != id {
		t.Fatalf("status=%+v err=%v", st, err)
	}
	_, err = rt.ResolveAsk(ctx, planOpts, id, session.AskAnswered, []agentconversation.HostAskAnswer{{QuestionID: "scope", SelectedOptionIDs: []string{"minimal"}}}, "")
	noErr(t, err)
	if out := <-outCh; out.Status != agentrun.OutcomeCompleted || pc.count("proposed_plan") == 0 || pc.count("ask_resolved") != 1 || pc.count("done") != 1 {
		t.Fatalf("plan=%+v", out)
	}
}

func TestRuntimeCommandsRestartRecoveryAndIdempotency(t *testing.T) {
	ctx := context.Background()
	setupGated := func(t *testing.T, name string, traced bool) (*Runtime, *session.Session, *scriptedModel, chan struct{}, *Operation, agentrun.Options, *eventCollector, *[]CycleRestoreRequest, string) {
		ws := t.TempDir()
		sess, _ := newTestSession(t, name)
		model, started, release := newGatedModel("first answer", "second answer")
		def := agent.Definition{Key: name, Name: "root", Model: model, ModelIdentity: capID("m." + name)}
		if traced {
			def.Middlewares = []agentmiddleware.Middleware{traceMW(name, "mw."+name)}
		}
		opts := ideOpts(sess.ID, ws)
		var mu sync.Mutex
		var prepared []CycleRestoreRequest
		rt := newTestRuntime(t, "", WithProfiles(testProfile{
			prepare: func(_ context.Context, req CycleRestoreRequest) (Cycle, error) {
				mu.Lock()
				prepared = append(prepared, req)
				mu.Unlock()
				return Cycle{Definition: def, Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE), Request: req.Request, Options: req.Options}, nil
			},
			canonical: sessionCanonicalAdapter(sess),
		}))
		var col eventCollector
		op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{Definition: def, Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE), Request: chatReq(name+"-start", "first"), Options: opts}, Emit: col.emit})
		noErr(t, err)
		<-started
		return rt, sess, model, release, op, opts, &col, &prepared, ws
	}

	t.Run("steer_followup_cancel_nextturn", func(t *testing.T) {
		// Steer
		rt, sess, model, rel, op, opts, col, prep, ws := setupGated(t, "steer", true)
		r, err := rt.SubmitCommand(ctx, CommandRequest{Kind: CommandSteer, CommandID: "steer-cmd", OperationID: op.Receipt().OperationID, Request: chatReq("steer-cmd", "new"), Options: opts, Emit: col.emit})
		noErr(t, err)
		close(rel)
		if out := op.Wait(ctx); out.Status != agentrun.OutcomeCompleted || out.Content != "second answer" || r.OperationID != op.Receipt().OperationID || model.callCount() != 2 || len(*prep) != 1 || (*prep)[0].Kind != CommandSteer || len(sess.GetMessages()) != 3 || len(col.cycles()) != 2 || col.cycles()[1]["delivery"] != "steer" {
			t.Fatalf("steer failed out=%+v", out)
		}
		if tr, err := agentrun.ReadRunTrace(agentrun.TraceLocation{Workspace: ws}, string(op.Receipt().OperationID)); err != nil || tr.Summary.LLMCalls != 2 {
			t.Fatalf("steer trace=%+v err=%v", tr, err)
		}
		// Follow-up
		rt, sess, _, rel, op, opts, col, prep, ws = setupGated(t, "follow", true)
		r, err = rt.SubmitCommand(ctx, CommandRequest{Kind: CommandFollowUp, CommandID: "follow-cmd", OperationID: op.Receipt().OperationID, Request: chatReq("", "second"), Options: opts, Emit: col.emit})
		noErr(t, err)
		close(rel)
		if out := op.Wait(ctx); out.Status != agentrun.OutcomeCompleted || out.Content != "second answer" || r.CommandID != "follow-cmd" || len(*prep) != 1 || len(sess.GetMessages()) != 4 || col.count("done") != 1 {
			t.Fatalf("follow failed out=%+v", out)
		}
		if tr, err := agentrun.ReadRunTrace(agentrun.TraceLocation{Workspace: ws}, string(op.Receipt().OperationID)); err != nil || tr.Summary.LLMCalls != 2 {
			t.Fatalf("follow trace=%+v err=%v", tr, err)
		}
		// Cancel queued + idempotent retry + conflict
		rt, sess, model, rel, op, opts, _, _, _ = setupGated(t, "cancelq", false)
		q, err := rt.SubmitCommand(ctx, CommandRequest{Kind: CommandFollowUp, CommandID: "q-target", OperationID: op.Receipt().OperationID, Request: chatReq("q-target", "skip"), Options: opts})
		noErr(t, err)
		_, err = rt.SubmitCommand(ctx, CommandRequest{Kind: CommandCancelQueued, CommandID: "q-cancel", OperationID: op.Receipt().OperationID, TargetCommandID: q.CommandID, Reason: "changed", Options: opts})
		noErr(t, err)
		if retried, err := rt.SubmitCommand(ctx, CommandRequest{Kind: CommandFollowUp, CommandID: "q-target", OperationID: op.Receipt().OperationID, Request: chatReq("q-target", "skip"), Options: opts}); err != nil || retried != q {
			t.Fatalf("retry=%+v err=%v", retried, err)
		}
		if _, err := rt.SubmitCommand(ctx, CommandRequest{Kind: CommandCancelQueued, CommandID: "q-cancel-2", OperationID: op.Receipt().OperationID, TargetCommandID: q.CommandID, Options: opts}); !errors.Is(err, agentrun.ErrQueueConflict) {
			t.Fatalf("conflict err=%v", err)
		}
		close(rel)
		if out := op.Wait(ctx); out.Status != agentrun.OutcomeCompleted || out.Content != "first answer" || model.callCount() != 1 || len(sess.GetMessages()) != 2 {
			t.Fatalf("cancelq out=%+v", out)
		}
		// Next turn
		rt, sess, _, rel, op, opts, col, _, _ = setupGated(t, "next", false)
		r, err = rt.SubmitCommand(ctx, CommandRequest{Kind: CommandNextTurn, CommandID: "next-cmd", AfterOperationID: op.Receipt().OperationID, Request: chatReq("next-cmd", "second"), Options: opts, Emit: col.emit})
		noErr(t, err)
		close(rel)
		if out := op.Wait(ctx); out.Status != agentrun.OutcomeCompleted || out.Content != "second answer" || r.OperationID == op.Receipt().OperationID || len(sess.GetMessages()) != 4 || col.count("done") != 1 || len(col.cycles()) != 2 || col.cycles()[1]["delivery"] != "next_turn" {
			t.Fatalf("next failed out=%+v", out)
		}
	})

	// Restart replay, cold recovery suspension, display cancel, idempotency races.
	ws, dataDir := t.TempDir(), t.TempDir()
	sess, _ := newTestSession(t, "replay")
	m := &scriptedModel{}
	cycle := Cycle{Definition: agent.Definition{Key: "replay", Name: "root", Model: m, ModelIdentity: capID("m.replay")}, Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE), Request: chatReq("r1", "once"), Options: ideOpts(sess.ID, ws)}
	rt1 := newTestRuntime(t, dataDir)
	op1, err := rt1.Start(ctx, StartRequest{Cycle: cycle})
	if err != nil || op1.Wait(ctx).Status != agentrun.OutcomeCompleted {
		t.Fatalf("first err=%v", err)
	}
	noErr(t, rt1.Close(ctx))
	cycle.Request = chatReq("r2", "again")
	var col eventCollector
	rt2 := newTestRuntime(t, dataDir)
	if op2, err := rt2.Start(ctx, StartRequest{Cycle: cycle, Emit: col.emit}); err != nil || op2.Wait(ctx).Status != agentrun.OutcomeCompleted || m.callCount() != 2 || col.count("done") != 1 {
		t.Fatalf("second err=%v calls=%d", err, m.callCount())
	}

	sessC, _ := newTestSession(t, "cold")
	started := make(chan struct{})
	blocking := &scriptedModel{onCall: func(ctx context.Context, _ int, _ []*agentschema.Message) (*agentschema.Message, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	optsC := ideOpts(sessC.ID, t.TempDir())
	liveStore := agentsession.Memory()
	rtLive := newTestRuntime(t, "", WithSessionStore(liveStore))
	opC, err := rtLive.Start(ctx, StartRequest{Cycle: Cycle{Definition: agent.Definition{Key: "cold", Name: "root", Model: blocking, ModelIdentity: capID("m.cold")}, Conversation: agentconversation.NewSessionConversationForAgent(sessC, nil, agentrun.AgentKindIDE), Request: chatReq("cold-1", "uncertain"), Options: optsC}})
	noErr(t, err)
	<-started
	recModel := &scriptedModel{responses: []*agentschema.Message{agentschema.AssistantMessage("recovered", nil)}}
	rtRec := newTestRuntime(t, "", WithSessionStore(copyMemoryStore(t, ctx, liveStore)), WithProfiles(testProfile{
		prepare: func(_ context.Context, req CycleRestoreRequest) (Cycle, error) {
			return Cycle{Definition: agent.Definition{Key: "cold", Name: "root", Model: recModel, ModelIdentity: capID("m.cold")}, Conversation: agentconversation.NewSessionConversationForAgent(sessC, nil, agentrun.AgentKindIDE), Request: req.Request, Options: req.Options}, nil
		},
		canonical: sessionCanonicalAdapter(sessC),
	}))
	obs, err := rtRec.OpenRecoveryObservation(ctx, optsC)
	noErr(t, err)
	defer obs.Close()
	actions := RuntimeRecoveryActions(obs.InitialStatus())
	if obs.InitialStatus().Phase != agentrun.RunPhaseSuspended || len(actions) != 2 || actions[0].Kind != RuntimeRecoveryResume || recModel.callCount() != 0 {
		t.Fatalf("cold=%+v actions=%+v", obs.InitialStatus(), actions)
	}
	_, err = obs.Resume(ctx, actions[0], "rec-disp", nil)
	noErr(t, err)
	if out := obs.Wait(ctx, nil); out.Status != agentrun.OutcomeCompleted || len(sessC.GetMessages()) != 2 {
		t.Fatalf("resume=%+v", out)
	}
	waitCtx, cancel := context.WithCancel(ctx)
	cancel()
	if out := opC.Wait(waitCtx); out.Status != agentrun.OutcomeAborted {
		t.Fatalf("cancel=%+v", out)
	}
	if st, err := rtLive.RuntimeStatusProjection(ctx, optsC); err != nil || st.Phase != agentrun.RunPhaseIdle || st.LastOperation == nil || st.LastOperation.Status != agentrun.OperationAborted {
		t.Fatalf("post-cancel=%+v err=%v", st, err)
	}

	// Idempotency conflicts & concurrent race.
	rtR, _, _, gRel, opR, optsR, _, _, _ := setupGated(t, "idemp", false)
	invalid := StartRequest{Cycle: Cycle{Definition: agent.Definition{Name: "reg", Model: &scriptedModel{}}, Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE), Request: chatReq("inv", ""), Options: ideOpts(sess.ID, t.TempDir())}}
	if _, err := rtR.Start(ctx, invalid); err == nil {
		t.Fatal("expected empty input error")
	}
	key, _ := agentrun.AgentSessionKeyForOptions(optsR)
	acceptedReg := rtR.registration(key, "idemp-start")
	if _, err := rtR.SubmitCommand(ctx, CommandRequest{Kind: CommandFollowUp, CommandID: "idemp-start", OperationID: opR.Receipt().OperationID, Request: chatReq("idemp-start", "conflict"), Options: optsR}); !errors.Is(err, agent.ErrIdempotencyConflict) || rtR.registration(key, "idemp-start") != acceptedReg {
		t.Fatalf("conflict err=%v", err)
	}
	type adm struct {
		msg     string
		receipt agentrun.CommandReceipt
		err     error
	}
	resCh := make(chan adm, 6)
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			msg := fmt.Sprintf("cand %d", idx%2)
			r, err := rtR.SubmitCommand(ctx, CommandRequest{Kind: CommandFollowUp, CommandID: "conc", OperationID: opR.Receipt().OperationID, Request: chatReq("conc", msg), Options: optsR})
			resCh <- adm{msg, r, err}
		}(i)
	}
	wg.Wait()
	close(resCh)
	var winner adm
	for r := range resCh {
		if r.err != nil {
			if !errors.Is(r.err, agent.ErrIdempotencyConflict) {
				t.Fatalf("conc err=%v", r.err)
			}
			continue
		}
		if winner.msg != "" && (r.msg != winner.msg || r.receipt != winner.receipt) {
			t.Fatal("accepted conflicting concurrent inputs")
		}
		winner = r
	}
	if route := rtR.registration(key, "conc"); winner.msg == "" || route == nil || route.request.Message != winner.msg {
		t.Fatal("route mismatch")
	}
	_, err = rtR.SubmitCommand(ctx, CommandRequest{Kind: CommandCancelQueued, CommandID: "cancel-conc", OperationID: opR.Receipt().OperationID, TargetCommandID: winner.receipt.CommandID, Options: optsR})
	noErr(t, err)
	close(gRel)
	if out := opR.Wait(ctx); out.Status != agentrun.OutcomeCompleted {
		t.Fatalf("out=%+v", out)
	}
	if _, err := rtR.SubmitCommand(ctx, CommandRequest{Kind: CommandSteer, CommandID: "late", OperationID: opR.Receipt().OperationID, Request: chatReq("late", "late"), Options: optsR}); !errors.Is(err, agentschema.ErrRunSettled) {
		t.Fatalf("late steer err=%v", err)
	}
}

type invalidHistoryConv struct {
	agentchat.Conversation
	messages []*agentschema.Message
}

func (c invalidHistoryConv) CanonicalMessages(context.Context) ([]*agentschema.Message, error) {
	return c.messages, nil
}

func TestInvalidHistoryIsolationAndNativeGoalTurnContext(t *testing.T) {
	for _, kind := range []string{agentrun.AgentKindIDE, agentrun.AgentKindInteractiveStory} {
		t.Run("history/"+kind, func(t *testing.T) {
			ctx := t.Context()
			rt := NewEphemeralRuntime()
			defer rt.Close(context.Background())
			broken, store := newTestSession(t, "broken")
			healthy, _ := store.GetOrCreate("healthy")
			model := &scriptedModel{}
			opts := agentrun.Options{AgentKind: kind, ProjectID: "hist", Workspace: t.TempDir(), SessionID: broken.ID, RootAgentName: "root"}
			if kind == agentrun.AgentKindInteractiveStory {
				opts.SessionID, opts.StoryID, opts.BranchID = "", "story", "broken-branch"
			}
			msgs := []*agentschema.Message{
				agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "a", Function: agentschema.FunctionCall{Name: "read", Arguments: `{}`}}, {ID: "b", Function: agentschema.FunctionCall{Name: "read", Arguments: `{}`}}}),
				agentschema.ToolMessage(agentschema.TextToolResult("ra"), "a"), agentschema.UserMessage("continue"),
			}
			orig := agentschema.CloneMessages(msgs)
			cycle := Cycle{Definition: agent.Definition{Name: "root", Model: model, ModelIdentity: capID("m.hist")}, Conversation: invalidHistoryConv{agentconversation.NewSessionConversationForAgent(broken, nil, kind), msgs}, Request: chatReq("bad", "continue"), Options: opts}
			if op, err := rt.Start(ctx, StartRequest{Cycle: cycle}); op != nil || !errors.Is(err, agentcanonical.ErrInvalidCanonicalMessages) {
				t.Fatalf("start invalid=%v %v", op, err)
			}
			if _, err := rt.Inspect(ctx, cycle); !errors.Is(err, agentcanonical.ErrInvalidCanonicalMessages) || !reflect.DeepEqual(msgs, orig) || model.callCount() != 0 {
				t.Fatalf("inspect err=%v calls=%d", err, model.callCount())
			}
			cycle.Conversation, cycle.Request = agentconversation.NewSessionConversationForAgent(healthy, nil, kind), chatReq("ok", "valid")
			if kind == agentrun.AgentKindInteractiveStory {
				cycle.Options.BranchID = "healthy-branch"
			} else {
				cycle.Options.SessionID = healthy.ID
			}
			if op, err := rt.Start(ctx, StartRequest{Cycle: cycle}); err != nil || op.Wait(ctx).Status != agentrun.OutcomeCompleted {
				t.Fatalf("healthy sibling failed: %v", err)
			}
		})
	}

	for _, kind := range []string{config.AgentKindIDE, config.AgentKindGeneral} {
		t.Run("goal/"+kind, func(t *testing.T) {
			ctx := t.Context()
			sess, _ := newTestSession(t, "goal")
			rt := NewEphemeralRuntime()
			defer rt.Close(context.Background())
			contract, _ := config.AgentContractForRuntimeKind(kind)
			cfg := &config.Config{ActiveCustomAgentID: "editor", CustomAgents: []config.CustomAgentConfig{{
				ID: "editor", Name: "Editor", Contract: contract.ID,
				ContextBindings: []config.AgentContextBinding{{ID: "style", Slot: config.AgentContextSlotTurn, Purpose: "style", Content: "Use short sentences.", HardLimitBytes: 1024}},
			}}}
			model := &scriptedModel{responses: []*agentschema.Message{agentschema.AssistantMessage("Verified.", nil), agentschema.AssistantMessage(`{"verdict":"complete","reason":"Checked.","next_instruction":""}`, nil)}}
			cycle := Cycle{
				Definition:   agent.Definition{Key: "ed", Name: "Editor", Model: model, ModelIdentity: capID("m.goal"), Goal: agentlifecycle.NewGoalManager(), Context: agentprofile.ContextSource(cfg, kind)},
				Conversation: agentconversation.NewSessionConversationForAgent(sess, cfg, kind), Request: chatReq("goal-cmd", "Read the final scene."),
				Options: agentrun.Options{ProjectID: "p", SessionID: sess.ID, AgentKind: kind, Workspace: t.TempDir(), Mode: "agent_chat"},
			}
			_, err := rt.UpdateGoal(ctx, cycle.Options, agentschema.GoalMutation{Kind: agentschema.GoalSet, Objective: "Verify the ending."})
			noErr(t, err)
			insp, err := rt.Inspect(ctx, cycle)
			noErr(t, err)
			op, err := rt.Start(ctx, StartRequest{Cycle: cycle})
			if err != nil || op.Wait(ctx).Status != agentrun.OutcomeCompleted || model.callCount() != 2 {
				t.Fatalf("goal run err=%v calls=%d", err, model.callCount())
			}
			for _, msgs := range [][]*agentschema.Message{insp.ModelRequest.Messages, model.snapshotInputs()[0]} {
				text := msgs[len(msgs)-1].Content
				if strings.Index(text, "Use short sentences.") < 0 || strings.Index(text, "Use short sentences.") > strings.Index(text, "Verify the ending.") || !strings.HasSuffix(text, "Read the final scene.") {
					t.Fatalf("turn context=%q", text)
				}
			}
			if g, _, err := rt.Goal(ctx, cycle.Options); err != nil || g.Status != agentgoal.GoalCompleted {
				t.Fatalf("goal=%+v err=%v", g, err)
			}
		})
	}
}

func TestApprovalsPauseResumeAndChildEffectVerification(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// 3 consecutive tool approvals.
	sess, _ := newTestSession(t, "consec")
	var execs atomic.Int32
	tool, _ := sdktool.InferTool("approved_tool", "approve", func(context.Context, struct{}) (string, error) { execs.Add(1); return "ok", nil })
	ts, _ := sdktool.StaticToolsIdentified(capID("tools.consec"), sdktool.ToolDefinition{Tool: tool, Descriptor: readDesc(sdktool.ToolSourceShell)})
	rt := newTestRuntime(t, "")
	opts := ideOpts(sess.ID, t.TempDir())
	pending := make(chan string, 3)
	op, err := rt.Start(ctx, StartRequest{Cycle: Cycle{
		Definition:   agent.Definition{Key: "consec", Name: "root", Model: &scriptedModel{responses: []*agentschema.Message{toolCall("c0", "approved_tool", `{}`), toolCall("c1", "approved_tool", `{}`), toolCall("c2", "approved_tool", `{}`), agentschema.AssistantMessage("done", nil)}}, ModelIdentity: capID("m.consec"), Tools: ts},
		Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, agentrun.AgentKindIDE), Request: chatReq("perm-cmd", "run 3"), Options: opts,
	}, Emit: func(ev agentrun.Event) {
		if ev.Type == "ask_pending" {
			pending <- ev.Data.(map[string]any)["id"].(string)
		}
	}})
	noErr(t, err)
	outCh := waitAsync(ctx, op)
	for i := range 3 {
		id := <-pending
		if execs.Load() != int32(i) {
			t.Fatalf("execs=%d want=%d", execs.Load(), i)
		}
		_, err := rt.ResolveAsk(ctx, opts, id, session.AskAnswered, []agentconversation.HostAskAnswer{{QuestionID: "tool-approval", SelectedOptionIDs: []string{session.ToolApprovalAllowOnceOptionID}}}, "")
		noErr(t, err)
	}
	if out := <-outCh; out.Status != agentrun.OutcomeCompleted || execs.Load() != 3 {
		t.Fatalf("out=%+v execs=%d", out, execs.Load())
	}

	// Approval survives context file changes (chapter.md & AGENTS.md, allow & deny).
	for _, file := range []string{"chapter.md", "AGENTS.md"} {
		for _, choice := range []string{session.ToolApprovalAllowOnceOptionID, session.ToolApprovalDenyOptionID} {
			t.Run(file+"/"+choice, func(t *testing.T) {
				subCtx, subCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer subCancel()
				subRT, ws := newTestRuntime(t, ""), t.TempDir()
				path := filepath.Join(ws, file)
				noErr(t, os.WriteFile(path, []byte("Original"), 0o600))
				s, _ := newTestSession(t, "survive")
				req := chatReq("survive-cmd", "Revise")
				var cs agentcontext.ContextSource
				if file == "AGENTS.md" {
					cs, err = agentlifecycle.NewProjectInstructionsContextSource(nil, agentrun.AgentKindIDE, book.NewState(ws))
					noErr(t, err)
				} else {
					req.References = []string{file}
				}
				var hits atomic.Int32
				pt, _ := sdktool.InferTool("pwsh", "inspect", func(context.Context, struct {
					Command string `json:"command"`
				}) (string, error) { hits.Add(1); return "ok", nil })
				pts, _ := sdktool.StaticTools(sdktool.ToolDefinition{Tool: pt, Descriptor: readDesc(sdktool.ToolSourceShell)})
				pol, _ := agentlifecycle.NewPermissionPolicy(agentlifecycle.PermissionConfig{Mode: config.AgentApprovalWrite, AgentKind: agentrun.AgentKindIDE, ProjectID: "p", Workspace: ws, GOOS: "windows"})
				cmd := `{"command":"$f='chapter.md'; Get-Content $f"}`
				pOpts := agentrun.Options{AgentKind: agentrun.AgentKindIDE, Mode: "ide", ProjectID: "p", SessionID: s.ID, Workspace: ws}
				pPend := make(chan string, 2)
				pOp, err := subRT.Start(subCtx, StartRequest{Cycle: Cycle{
					Definition:   agent.Definition{Key: "surv", Name: "writer", Model: &scriptedModel{responses: []*agentschema.Message{toolCall("p0", "pwsh", cmd), toolCall("p1", "pwsh", cmd), agentschema.AssistantMessage("done", nil)}}, ModelIdentity: capID("m.surv"), Tools: pts, Context: cs, Permission: pol},
					Conversation: agentconversation.NewSessionConversationForAgent(s, nil, agentrun.AgentKindIDE), Request: req, BookService: book.NewService(ws), Options: pOpts,
				}, Emit: func(ev agentrun.Event) {
					if ev.Type == "ask_pending" {
						pPend <- ev.Data.(map[string]any)["id"].(string)
					}
				}})
				noErr(t, err)
				pOut := waitAsync(subCtx, pOp)
				for i := range 2 {
					var id string
					select {
					case id = <-pPend:
					case out := <-pOut:
						t.Fatalf("ended early at %d: %+v", i, out)
					case <-subCtx.Done():
						t.Fatal("timeout")
					}
					opt := session.ToolApprovalAllowOnceOptionID
					if i == 1 {
						noErr(t, os.WriteFile(path, []byte("Revised"), 0o600))
						opt = choice
					}
					for range 2 {
						if res, err := subRT.ResolveAsk(subCtx, pOpts, id, session.AskAnswered, []agentconversation.HostAskAnswer{{QuestionID: "tool-approval", SelectedOptionIDs: []string{opt}}}, ""); err != nil || res.Status != session.AskAnswered {
							t.Fatalf("resolve=%+v err=%v", res, err)
						}
					}
				}
				want := int32(2)
				if choice == session.ToolApprovalDenyOptionID {
					want = 1
				}
				if out := <-pOut; out.Status != agentrun.OutcomeCompleted || hits.Load() != want {
					t.Fatalf("out=%+v hits=%d want=%d", out, hits.Load(), want)
				}
			})
		}
	}

	// Canonical pause/answer/cold-resume preserves original accepted context.
	for _, tc := range []struct{ kind, file string }{
		{agentrun.AgentKindIDE, "AGENTS.md"}, {agentrun.AgentKindIDE, "chapter.md"}, {agentrun.AgentKindGeneral, "CREATOR.md"},
	} {
		t.Run("pause/"+tc.kind+"/"+tc.file, func(t *testing.T) {
			pCtx, pCancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer pCancel()
			env := newProjectTestEnv(t, "Pause", "pause")
			const origCtx, updCtx = "Original accepted context", "Updated next context"
			noErr(t, os.WriteFile(filepath.Join(env.workspace, tc.file), []byte(origCtx), 0o600))
			cs, _ := agentlifecycle.NewProjectInstructionsContextSource(nil, tc.kind, book.NewState(env.workspace))
			sess, model := env.sess, &scriptedModel{responses: []*agentschema.Message{toolCall("ask-1", "ask", testAskArgs)}}
			pOpts := agentrun.Options{ProjectID: env.record.ID, AgentKind: tc.kind, Workspace: env.workspace, StateRoot: env.layout.StoreRoot, SessionID: sess.ID}
			pid := ProfileWriting
			if tc.kind == agentrun.AgentKindGeneral {
				pOpts.Mode, pid = agentrun.ModeAgentChat, ProfileAgentChat
			}
			newCycle := func(req agentchat.ChatRequest) Cycle {
				return Cycle{Definition: agent.Definition{Key: "pause", Name: "writer", Model: model, Tools: publictools.Ask(), Context: cs, ModelIdentity: capID("m.pause")},
					Conversation: agentconversation.NewSessionConversationForAgent(sess, nil, tc.kind), BookService: book.NewService(env.workspace), Request: req, Options: pOpts}
			}
			openRT := func() *Runtime {
				js, _ := canonicalstore.New(env.dataDir, env.registry)
				return newTestRuntime(t, env.dataDir, WithSessionStore(js), WithProfiles(testProfile{id: pid,
					prepare: func(_ context.Context, req CycleRestoreRequest) (Cycle, error) { return newCycle(req.Request), nil }, canonical: sessionCanonicalAdapter(sess)}))
			}
			pRT := openRT()
			pend := make(chan string, 1)
			req := chatReq("orig-cmd", "Keep original")
			if tc.file == "chapter.md" {
				req.References = []string{tc.file}
			}
			pOp, err := pRT.Start(pCtx, StartRequest{Cycle: newCycle(req), Emit: func(ev agentrun.Event) {
				if ev.Type == "ask_pending" {
					pend <- ev.Data.(map[string]any)["id"].(string)
				}
			}})
			noErr(t, err)
			pOut := waitAsync(pCtx, pOp)
			var askID string
			select {
			case askID = <-pend:
			case out := <-pOut:
				t.Fatalf("ended before ask_pending: %+v", out)
			case <-pCtx.Done():
				t.Fatal("timeout")
			}
			_, err = pRT.SubmitCommand(pCtx, CommandRequest{Kind: CommandSuspend, CommandID: "pause", OperationID: pOp.Receipt().OperationID, Options: pOpts})
			noErr(t, err)
			if out := <-pOut; out.Status != agentrun.OutcomeSuspended {
				t.Fatalf("suspend=%+v", out)
			}
			noErr(t, pRT.Close(pCtx))
			noErr(t, env.productStore.Close())
			ps, _ := session.NewStore(env.layout.SessionsDir())
			t.Cleanup(func() { _ = ps.Close() })
			sess, _ = ps.Get("pause")
			noErr(t, os.WriteFile(filepath.Join(env.workspace, tc.file), []byte(updCtx), 0o600))
			model = &scriptedModel{responses: []*agentschema.Message{agentschema.AssistantMessage("Finished once", nil), agentschema.AssistantMessage("Next finished", nil)}}
			pRT = openRT()
			for range 2 {
				if res, err := pRT.ResolveAsk(pCtx, pOpts, askID, session.AskAnswered, []agentconversation.HostAskAnswer{{QuestionID: "scope", SelectedOptionIDs: []string{"minimal"}}}, ""); err != nil || res.Status != session.AskAnswered {
					t.Fatalf("resolve=%+v err=%v", res, err)
				}
			}
			obs, err := pRT.OpenRecoveryObservation(pCtx, pOpts)
			noErr(t, err)
			defer obs.Close()
			if obs.InitialStatus().Phase != agentrun.RunPhaseSuspended || model.callCount() != 0 {
				t.Fatalf("status=%+v", obs.InitialStatus())
			}
			_, err = obs.Resume(pCtx, RuntimeRecoveryActions(obs.InitialStatus())[0], "disp", nil)
			noErr(t, err)
			if out := obs.Wait(pCtx, nil); out.Status != agentrun.OutcomeCompleted {
				t.Fatalf("resume=%+v", out)
			}
			join := func(list []*agentschema.Message) string {
				var b strings.Builder
				for _, m := range list {
					b.WriteString(m.Content + "\n")
				}
				return b.String()
			}
			if r := join(model.snapshotInputs()[0]); !strings.Contains(r, origCtx) || strings.Contains(r, updCtx) {
				t.Fatalf("resumed context=%s", r)
			}
			next := chatReq("next-cmd", "Read latest")
			next.References = req.References
			if op2, err := pRT.Start(pCtx, StartRequest{Cycle: newCycle(next)}); err != nil || op2.Wait(pCtx).Status != agentrun.OutcomeCompleted || !strings.Contains(join(model.snapshotInputs()[1]), updCtx) {
				t.Fatalf("next cycle failed err=%v", err)
			}
		})
	}

	// Child unconfirmed effect verification after root completion.
	for _, tc := range []struct{ kind, action string }{
		{agentrun.AgentKindIDE, "executed"}, {agentrun.AgentKindInteractiveStory, "task_aborted"},
	} {
		t.Run("effect/"+tc.kind+"/"+tc.action, func(t *testing.T) {
			store := agentsession.Memory()
			var effects atomic.Int32
			et, _ := sdktool.InferTool("ext_write", "ext", func(context.Context, struct{}) (agentschema.ToolResult, error) {
				effects.Add(1)
				return agentschema.ToolResult{Status: agentschema.ToolResultSuccess, ModelContent: "applied"}, nil
			})
			ets, _ := sdktool.StaticTools(sdktool.ToolDefinition{Tool: et, Descriptor: sdktool.ToolDescriptor{
				Source: sdktool.ToolSourceWrite, Execution: sdktool.ToolExecutionSessionExclusive, MutationScope: sdktool.ToolMutationExternal,
				PostCheck: sdktool.ToolPostCheckExternalReceipt, Recovery: sdktool.ToolRecoveryNonIdempotent,
				ResultProjection: agentschema.ToolResultBoundedModelContext, ResultRetention: agentschema.ToolResultDeferred,
				Steering: sdktool.SteeringFinishCurrent, MaxResultBytes: 1 << 20,
			}})
			def := agent.Definition{Name: "test", Tools: ets, Permission: agentpermission.FullAccess(),
				Model: &scriptedModel{responses: []*agentschema.Message{agentschema.AssistantMessage("root done", nil), toolCall("c1", "ext_write", `{}`)}}}
			owner, _ := agent.New(ctx, def, agent.WithSessionStore(unconfirmedEffectStore{store}))
			eOpts := agentrun.Options{AgentKind: tc.kind, ProjectID: "p", Workspace: t.TempDir(), SessionID: "s", StoryID: "st", BranchID: "main"}
			eRT := &Runtime{agent: owner}
			root, _, _ := eRT.openSession(ctx, eOpts)
			rr, _ := root.Run(ctx, agent.Text("delegate"))
			_, _ = rr.Wait(ctx)
			childKey := agentsession.Named("child")
			childKey.Attributes, _ = agent.ChildSessionAttributes(root.Key())
			child, _ := owner.Session(ctx, childKey)
			cr, _ := child.Run(ctx, agent.Text("apply"))
			if res, err := cr.Wait(ctx); !errors.Is(err, agentsession.ErrCommitUnknown) || res.Status != agentschema.ResultSuspended {
				t.Fatalf("child=%+v err=%v", res, err)
			}
			_ = owner.Close(ctx)
			coldModel := &scriptedModel{responses: []*agentschema.Message{agentschema.AssistantMessage("cont", nil)}}
			def.Model = coldModel
			owner, _ = agent.New(ctx, def, agent.WithSessionStore(store))
			t.Cleanup(func() { _ = owner.Close(context.Background()) })
			eRT = &Runtime{agent: owner}
			if err := eRT.ReleaseIdleForEngineSwitch(ctx, eOpts); !errors.Is(err, agentschema.ErrSessionBusy) {
				t.Fatalf("switch err=%v", err)
			}
			status, err := eRT.RuntimeStatusProjection(ctx, eOpts)
			if err != nil || status.Phase != agentrun.RunPhaseIdle || len(status.PendingInteractions) != 1 || status.PendingInteractions[0].Verification == nil {
				t.Fatalf("status=%+v err=%v", status, err)
			}
			id := status.PendingInteractions[0].ID
			if res, err := eRT.ResolveAsk(ctx, eOpts, id, session.AskAnswered, []agentconversation.HostAskAnswer{{QuestionID: "effect", SelectedOptionIDs: []string{"unknown"}}}, ""); err != nil || res.Status != session.AskPending {
				t.Fatalf("unknown=%+v err=%v", res, err)
			}
			if res, err := eRT.ResolveAsk(ctx, eOpts, id, session.AskCancelled, nil, "user_cancelled"); err != nil || res.Status != session.AskPending {
				t.Fatalf("cancel=%+v err=%v", res, err)
			}
			st, reason, ans := session.AskAnswered, "", []agentconversation.HostAskAnswer{{QuestionID: "effect", SelectedOptionIDs: []string{"executed"}}}
			if tc.action == "task_aborted" {
				st, reason, ans = session.AskCancelled, tc.action, nil
			}
			for range 2 {
				if res, err := eRT.ResolveAsk(ctx, eOpts, id, st, ans, reason); err != nil || res.Status != st {
					t.Fatalf("answer=%+v err=%v", res, err)
				}
			}
			if status, err = eRT.RuntimeStatusProjection(ctx, eOpts); err != nil || len(status.PendingInteractions) != 0 || effects.Load() != 1 || coldModel.callCount() != 0 {
				t.Fatalf("post pending=%v effects=%d calls=%d", status.PendingInteractions, effects.Load(), coldModel.callCount())
			}
		})
	}
}

type unconfirmedEffectStore struct{ agentsession.Store }
type unconfirmedEffectLog struct{ agentsession.Log }

func (s unconfirmedEffectStore) Open(ctx context.Context, k agentsession.Key) (agentsession.Log, error) {
	l, err := s.Store.Open(ctx, k)
	return unconfirmedEffectLog{l}, err
}
func (l unconfirmedEffectLog) Append(ctx context.Context, rev agentsession.Revision, recs ...agentsession.Record) (agentsession.Revision, error) {
	for _, r := range recs {
		if r.Kind == "turn.tool" {
			var f struct {
				Result *agentschema.ToolResult `json:"result"`
			}
			if err := json.Unmarshal(r.Data, &f); err != nil {
				return rev, err
			}
			if f.Result != nil {
				return rev, agentsession.ErrCommitUnknown
			}
		}
	}
	return l.Log.Append(ctx, rev, recs...)
}

type statusCountingStore struct {
	agentsession.Store
	lists, readers, writers int
}

func (s *statusCountingStore) List(ctx context.Context, sel agentsession.Selector) ([]agentsession.Key, error) {
	s.lists++
	return s.Store.List(ctx, sel)
}
func (s *statusCountingStore) Open(ctx context.Context, k agentsession.Key) (agentsession.Log, error) {
	s.writers++
	return s.Store.Open(ctx, k)
}
func (s *statusCountingStore) OpenReader(ctx context.Context, k agentsession.Key) (agentsession.Log, error) {
	s.readers++
	return s.Store.(agentsession.ReaderStore).OpenReader(ctx, k)
}

type structuralTestCompaction struct{ t *testing.T }

func (structuralTestCompaction) Identity() agentschema.CapabilityIdentity {
	return capID("test.compact")
}
func (structuralTestCompaction) SummaryLimitBytes() int { return 64 << 10 }
func (structuralTestCompaction) Plan(_ context.Context, req agentcompaction.CompactionPlanRequest) (agentcompaction.CompactionPlan, error) {
	if !req.Force || len(req.Groups) == 0 {
		return agentcompaction.CompactionPlan{Action: agentcompaction.CompactionNone}, nil
	}
	return agentcompaction.CompactionPlan{Action: agentcompaction.CompactionCreate, GroupCount: len(req.Groups), Validation: agentcompaction.CompactionValidationPolicy{HardLimitBytes: 4 << 20}}, nil
}
func (m structuralTestCompaction) Compact(_ context.Context, req agentcompaction.CompactionCompactRequest) (agentcompaction.CompactionCheckpoint, error) {
	for _, tool := range req.ModelSnapshot.ResolvedOptions().Tools {
		if tool.Name == "send" {
			return agentcompaction.CompactionCheckpoint{Summary: "Preserved."}, nil
		}
	}
	m.t.Fatal("structural preparation omitted delegated tool schemas")
	return agentcompaction.CompactionCheckpoint{}, nil
}

func TestStatusChildrenStructuralAndDelegation(t *testing.T) {
	ctx := t.Context()

	// Status reads only pending children (zero list/writer, 3 readers).
	env := newProjectTestEnv(t, "Status", "status-root")
	noErr(t, env.productStore.Close())
	binding := agentrun.RuntimeBinding{AgentKind: agentrun.AgentKindIDE, ProjectID: env.record.ID, SessionID: env.sess.ID}
	key, _ := binding.AgentSessionKey()
	attrs, _ := agent.ChildSessionAttributes(key)
	pending := map[string]agent.ChildTask{}
	for i := range 52 {
		child := agentsession.Key{Namespace: "task.status", ID: fmt.Sprintf("c-%d", i), Attributes: attrs}
		l, _ := env.journalStore.Open(ctx, child)
		_ = l.Close()
		if i < 2 {
			ck, _ := agentsession.CanonicalKey(child)
			pending[ck] = agent.ChildTask{Key: child}
		}
	}
	l, _ := env.journalStore.Open(ctx, key)
	cp, _ := json.Marshal(map[string]any{"initialized": true, "pending": pending})
	_, err := l.Append(ctx, 0, agentsession.Record{Kind: "session.child_tasks", Version: 1, Data: cp})
	_ = l.Close()
	noErr(t, err)
	counted := &statusCountingStore{Store: env.journalStore}
	owner, _ := agent.New(ctx, agent.SourceFunc(func(context.Context, agent.PrepareRequest) (agent.Definition, error) {
		return agent.Definition{}, errors.New("unexpected prepare")
	}), agent.WithSessionStore(counted))
	defer owner.Close(context.Background())
	rt := &Runtime{agent: owner}
	opts := agentrun.Options{AgentKind: binding.AgentKind, ProjectID: binding.ProjectID, SessionID: env.sess.ID, Workspace: env.workspace}
	for range 2 {
		counted.lists, counted.readers, counted.writers = 0, 0, 0
		if st, err := rt.RuntimeStatusProjection(ctx, opts); err != nil || st.Phase != agentrun.RunPhaseIdle || counted.lists != 0 || counted.writers != 0 || counted.readers != 3 {
			t.Fatalf("phase=%s l=%d r=%d w=%d err=%v", st.Phase, counted.lists, counted.readers, counted.writers, err)
		}
	}

	// Structural compaction validation & round-trip.
	ephem := NewEphemeralRuntime()
	defer ephem.Close(context.Background())
	for _, bad := range []agentstructural.Spec{{Action: agentstructural.Compact}, {Action: agentstructural.Compact, CommandID: strings.Repeat("x", 4<<10+1)}, {Action: "future", CommandID: "ok"}} {
		if _, err := ephem.ExecuteStructuralOperation(ctx, Cycle{}, bad); !errors.Is(err, agentschema.ErrInvalidInput) {
			t.Fatalf("spec %+v err=%v", bad, err)
		}
	}
	for _, scenario := range []string{"existing_history", "restart"} {
		t.Run("structural/"+scenario, func(t *testing.T) {
			sEnv := newProjectTestEnv(t, "Maint", "maint")
			rich := strings.Repeat("Earlier chapter details. ", 200)
			for _, msg := range []*agentschema.Message{agentschema.UserMessage(rich), agentschema.AssistantMessage("Earlier.", nil), agentschema.UserMessage("Recent."), agentschema.AssistantMessage("Recent.", nil)} {
				noErr(t, sEnv.sess.Append(msg))
			}
			m := &scriptedModel{}
			cat := newTestCatalog(t, 1, agentdelegation.Child{Name: "writer", Definition: agent.Definition{Model: m}, Identity: capID("test.w")})
			newCycle := func() Cycle {
				return Cycle{Definition: agent.Definition{Key: "maint", Name: "writer", Model: m, ModelIdentity: capID("m.maint"), Compaction: structuralTestCompaction{t}, Tools: cat},
					Conversation: agentconversation.NewSessionConversationForAgent(sEnv.sess, &config.Config{Workspace: sEnv.workspace}, agentrun.AgentKindIDE),
					Options:      agentrun.Options{ProjectID: sEnv.record.ID, AgentKind: agentrun.AgentKindIDE, Workspace: sEnv.workspace, StateRoot: sEnv.layout.StoreRoot, SessionID: sEnv.sess.ID, RootAgentName: "writer"}}
			}
			sRT := newTestRuntime(t, sEnv.dataDir, WithSessionStore(sEnv.journalStore))
			if scenario == "restart" {
				c := newCycle()
				c.Request = chatReq("pre", "Continue")
				if op, err := sRT.Start(ctx, StartRequest{Cycle: c}); err != nil || op.Wait(ctx).Status != agentrun.OutcomeCompleted {
					t.Fatalf("pre err=%v", err)
				}
				_ = sRT.Close(ctx)
				sRT = newTestRuntime(t, sEnv.dataDir, WithSessionStore(sEnv.journalStore))
			}
			before, _ := sEnv.sess.ReadCanonicalMessages(ctx)
			res, err := sRT.ExecuteStructuralOperation(ctx, newCycle(), agentstructural.Spec{Action: agentstructural.Compact, CommandID: "compact-1", Ref: agentrun.ContextCompactionRef{Force: true}})
			if err != nil || !res.Compaction.Triggered {
				t.Fatalf("compact=%+v err=%v", res, err)
			}
			if after, _ := sEnv.sess.ReadCanonicalMessages(ctx); !reflect.DeepEqual(before, after) {
				t.Fatal("compaction altered canonical messages")
			}
			_ = sRT.Close(ctx)
			sRT = newTestRuntime(t, sEnv.dataDir, WithSessionStore(sEnv.journalStore))
			if res, err := sRT.ExecuteStructuralOperation(ctx, newCycle(), agentstructural.Spec{Action: agentstructural.Remove, CommandID: "remove-1"}); err != nil || !res.Removed {
				t.Fatalf("remove=%+v err=%v", res, err)
			}
			c := newCycle()
			c.Request = chatReq("post", "After")
			if op, err := sRT.Start(ctx, StartRequest{Cycle: c}); err != nil || op.Wait(ctx).Status != agentrun.OutcomeCompleted {
				t.Fatalf("post err=%v", err)
			}
			inputs := m.snapshotInputs()
			restored := false
			for _, msg := range inputs[len(inputs)-1] {
				restored = restored || strings.Contains(msg.Content, rich)
			}
			if !restored {
				t.Fatal("checkpoint removal did not restore history")
			}
		})
	}

	// Delegation workspace mutations, child traces, cold reopen, and independent parallel children.
	agentrun.SetTraceContentCaptureEnabled(true)
	t.Cleanup(func() { agentrun.SetTraceContentCaptureEnabled(false) })
	dEnv := newProjectTestEnv(t, "Delegated", "del-writing")
	defs, _ := agenttoolruntime.NewCatalog(&config.Config{Workspace: dEnv.workspace}).Workspace(config.ResolvedAgentToolSettings{config.AgentToolWorkspaceWrite: true})
	ts, _ := sdktool.StaticTools(defs...)
	childModel := &scriptedModel{responses: []*agentschema.Message{
		toolCall("w", "write", `{"path":"chapter.md","content":"Draft chapter.\n"}`),
		toolCall("e", "edit", `{"path":"chapter.md","edits":[{"old_string":"Draft","new_string":"Finished"}]}`),
		agentschema.AssistantMessage("Chapter saved.", nil),
	}}
	childDef := agent.Definition{
		Key: "test.child", Name: "writer", Model: childModel, AttachmentRoot: dEnv.layout.StoreRoot, ModelIdentity: capID("m.child"), Tools: ts, Permission: agentpermission.FullAccess(),
		Middlewares: []agentmiddleware.Middleware{agentmiddleware.IdentifyMiddleware(agenttoolruntime.NewOrchestratorMiddleware(agenttoolruntime.OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, Workspace: dEnv.workspace}), capID("mw.child")), traceMW("child", "mw.ct")},
	}
	cat := newTestCatalog(t, 1, agentdelegation.Child{Name: "writer", Description: "Writes", Definition: childDef, Identity: capID("c.writer")})
	var committed []agenttoolruntime.CommittedToolMutation
	rtOpts := []Option{
		WithSessionStore(dEnv.journalStore),
		WithToolMutationApplier(func(_ context.Context, m agenttoolruntime.CommittedToolMutation) error {
			committed = append(committed, m)
			return nil
		}),
		WithChildDefinitionResolver(ChildDefinitionResolverFunc(func(_ context.Context, req ChildDefinitionRequest) (ChildDefinition, error) {
			d, err := agentdelegation.ChildDefinition(agent.Definition{Tools: cat}, req.Child)
			return ChildDefinition{Definition: d, Workspace: dEnv.workspace}, err
		})),
	}
	dRT := newTestRuntime(t, dEnv.dataDir, rtOpts...)
	var verified []agenttool.Mutation
	dOpts := agentrun.Options{
		AgentKind: agentrun.AgentKindIDE, ProjectID: dEnv.record.ID, SessionID: dEnv.sess.ID, Workspace: dEnv.workspace, StateRoot: dEnv.layout.StoreRoot, TaskID: "pt", RootAgentName: "root",
		OnMutationsVerified: func(_ context.Context, m []agenttool.Mutation, _ agenttool.Verification) { verified = m },
	}
	op, err := dRT.Start(ctx, StartRequest{Cycle: Cycle{
		Definition: agent.Definition{Key: "test.parent", Name: "root", Tools: cat, Permission: agentpermission.FullAccess(), ModelIdentity: capID("m.parent"),
			Model: &scriptedModel{responses: []*agentschema.Message{toolCall("d1", "send", `{"items":[{"action":"delegate","message":"Write chapter.","agent":"writer","idempotency_key":"ch-once"}]}`), agentschema.AssistantMessage("Delegated done.", nil)}}},
		Conversation: agentconversation.NewSessionConversationForAgent(dEnv.sess, nil, agentrun.AgentKindIDE), Request: chatReq("p-cmd", "Delegate"), Options: dOpts,
	}})
	if err != nil || op.Wait(ctx).Status != agentrun.OutcomeCompleted {
		t.Fatalf("parent err=%v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dEnv.workspace, "chapter.md")); string(b) != "Finished chapter.\n" || len(committed) != 2 || len(verified) != 2 {
		t.Fatalf("content=%q committed=%d verified=%d", b, len(committed), len(verified))
	}
	childRunID := string(committed[0].RuntimeOperation)
	waitForRun(t, dRT, childRunID)
	loc := agentrun.TraceLocation{Workspace: dEnv.workspace, StateRoot: dEnv.layout.StoreRoot}
	if ct, err := agentrun.ReadRunTrace(loc, childRunID); err != nil || ct.Summary.LLMCalls != 3 || ct.Summary.ToolCalls != 2 || ct.Summary.ParentRunID != string(op.Receipt().OperationID) || !ct.Summary.ContentCaptured {
		t.Fatalf("childTrace=%+v err=%v", ct, err)
	}
	if pt, err := agentrun.ReadRunTrace(loc, string(op.Receipt().OperationID)); err != nil || len(pt.Children) != 1 || pt.Children[0].ID != childRunID {
		t.Fatalf("parentTrace=%+v err=%v", pt, err)
	}
	noErr(t, dRT.Close(ctx))
	reopened := newTestRuntime(t, dEnv.dataDir, rtOpts...)
	if view, found, err := reopened.OperationProjection(ctx, dOpts, childRunID); err != nil || !found || view.Outcome == nil || view.Outcome.Status != agentrun.OutcomeCompleted {
		t.Fatalf("reopened view=%+v found=%v err=%v", view, found, err)
	}
	keys, _ := reopened.agent.ListSessions(ctx, agentsession.Selector{All: true})
	var childKey agentsession.Key
	for _, k := range keys {
		if strings.HasPrefix(k.Namespace, "task.") {
			childKey = k
		}
	}
	childSess, _ := reopened.agent.Session(ctx, childKey)
	accepted, _, _ := childSess.RunInput(ctx, childRunID)
	childModel.responses = []*agentschema.Message{toolCall("cr", "edit", `{"path":"chapter.md","edits":[{"old_string":"Finished","new_string":"Final"}]}`), agentschema.AssistantMessage("Cold saved.", nil)}
	coldRun, err := childSess.Run(ctx, agent.Input{Text: "Revise.", IdempotencyKey: "cold-rev", HostData: accepted.HostData})
	noErr(t, err)
	if res, err := coldRun.Wait(ctx); err != nil || res.Status != agentschema.ResultCompleted {
		t.Fatalf("cold=%+v err=%v", res, err)
	}
	waitForRun(t, reopened, coldRun.ID())
	if b, _ := os.ReadFile(filepath.Join(dEnv.workspace, "chapter.md")); string(b) != "Final chapter.\n" || len(committed) != 3 {
		t.Fatalf("cold content=%q committed=%d", b, len(committed))
	}

	// Parallel children remain independent after parent stops.
	for _, kind := range []string{agentrun.AgentKindIDE, agentrun.AgentKindInteractiveStory} {
		t.Run("independent/"+kind, func(t *testing.T) {
			ws, sr := t.TempDir(), t.TempDir()
			conv, _ := newTestSession(t, "ind-parent")
			startedCh, releaseCh := map[string]chan struct{}{}, map[string]chan struct{}{}
			var children []agentdelegation.Child
			for _, name := range []string{"writer", "reviewer"} {
				m, s, r := newGatedModel("first", "second")
				startedCh[name], releaseCh[name] = s, r
				children = append(children, agentdelegation.Child{Name: name, Description: name, Identity: capID("c." + name),
					Definition: agent.Definition{Name: name, Model: m, AttachmentRoot: sr, ModelIdentity: capID("m." + name), Middlewares: []agentmiddleware.Middleware{traceMW(name, "t."+name)}}})
			}
			cCat := newTestCatalog(t, 2, children...)
			iRT := newTestRuntime(t, "", WithChildDefinitionResolver(ChildDefinitionResolverFunc(func(_ context.Context, req ChildDefinitionRequest) (ChildDefinition, error) {
				d, err := agentdelegation.ChildDefinition(agent.Definition{Tools: cCat}, req.Child)
				return ChildDefinition{Definition: d, Workspace: ws}, err
			})))
			iOp, err := iRT.Start(ctx, StartRequest{Cycle: Cycle{
				Definition: agent.Definition{Name: "root", Tools: cCat, Permission: agentpermission.FullAccess(), ModelIdentity: capID("m.p"),
					Model: &scriptedModel{responses: []*agentschema.Message{toolCall("both", "send", `{"items":[{"action":"delegate","message":"W","agent":"writer"},{"action":"delegate","message":"R","agent":"reviewer"}]}`), agentschema.AssistantMessage("ok", nil)}}},
				Conversation: agentconversation.NewSessionConversationForAgent(conv, nil, kind), Request: chatReq("par", "Delegate"),
				Options: agentrun.Options{AgentKind: kind, ProjectID: "p", SessionID: conv.ID, StoryID: "s", BranchID: "main", Workspace: ws, StateRoot: sr},
			}})
			noErr(t, err)
			for _, ch := range startedCh {
				<-ch
			}
			_, err = iOp.handle.run.Abort(ctx, agentevent.AbortRequest{Reason: "stop parent"})
			noErr(t, err)
			if out := iOp.Wait(ctx); out.Status != agentrun.OutcomeAborted {
				t.Fatalf("parent=%+v", out)
			}
			handles := map[string]*runHandle{}
			iRT.mu.RLock()
			for _, h := range iRT.runs {
				if h != iOp.handle {
					handles[h.registration.options.RootAgentName] = h
				}
			}
			iRT.mu.RUnlock()
			_, err = handles["writer"].session.Queue(ctx, agent.Text("more"))
			noErr(t, err)
			close(releaseCh["writer"])
			_, err = handles["reviewer"].run.Abort(ctx, agentevent.AbortRequest{Reason: "cancel"})
			noErr(t, err)
			iLoc := agentrun.TraceLocation{Workspace: ws, StateRoot: sr}
			for name, h := range handles {
				waitForRun(t, iRT, h.run.ID())
				if tr, err := agentrun.ReadRunTrace(iLoc, h.run.ID()); err != nil || tr.Summary.ParentRunID != iOp.handle.run.ID() || (name == "writer" && (tr.Summary.Status != "success" || tr.Summary.LLMCalls != 2)) || (name == "reviewer" && tr.Summary.Status != "aborted") {
					t.Fatalf("child %s trace=%+v err=%v", name, tr, err)
				}
			}
		})
	}
}
