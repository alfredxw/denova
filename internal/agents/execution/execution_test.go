package execution

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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

type (
	scriptedModel struct {
		mu        sync.Mutex
		inputs    [][]*agentschema.Message
		responses []*agentschema.Message
		onCall    func(context.Context, int, []*agentschema.Message) (*agentschema.Message, error)
	}
	testProfile struct {
		id        ProfileID
		prepare   func(context.Context, CycleRestoreRequest) (Cycle, error)
		canonical func(context.Context, CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error)
	}
	projectTestEnv struct {
		dataDir, workspace string
		registry           *project.Registry
		record             project.Record
		layout             project.Layout
		productStore       *session.Store
		sess               *session.Session
		journalStore       agentsession.Store
	}
	eventCollector struct {
		mu     sync.Mutex
		events []agentrun.Event
	}
	invalidHistoryConv struct {
		agentchat.Conversation
		messages []*agentschema.Message
	}
	unconfirmedEffectStore   struct{ agentsession.Store }
	unconfirmedEffectLog     struct{ agentsession.Log }
	structuralTestCompaction struct{ t *testing.T }
	statusCountingStore      struct {
		agentsession.Store
		lists, readers, writers int
	}
)

func noErr(t *testing.T, err error) { t.Helper(); check(t, err == nil, "%v", err) }
func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T { t.Helper(); noErr(t, err); return v }
}
func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}
func writeFile(t *testing.T, path, body string) {
	t.Helper()
	noErr(t, errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(body), 0o600)))
}
func capID(kind string) agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: kind, Version: 1}
}
func asst(s string) *agentschema.Message                { return agentschema.AssistantMessage(s, nil) }
func resps(msgs ...*agentschema.Message) *scriptedModel { return &scriptedModel{responses: msgs} }
func fnCall(id, name, args string) agentschema.ToolCall {
	return agentschema.ToolCall{ID: id, Type: "function", Function: agentschema.FunctionCall{Name: name, Arguments: args}}
}
func toolCall(id, name, args string) *agentschema.Message {
	return agentschema.AssistantMessage("", []agentschema.ToolCall{fnCall(id, name, args)})
}
func chatReq(cmdID, msg string) agentchat.ChatRequest {
	return agentchat.ChatRequest{CommandID: cmdID, Message: msg, Locale: "en-US"}
}
func ideOpts(sessID, ws string) agentrun.Options {
	return agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: "project-test", SessionID: sessID, Workspace: ws, TaskID: "task", RootAgentName: "root"}
}
func convFor(sess *session.Session, cfg *config.Config, kind string) *agentconversation.SessionConversation {
	return agentconversation.NewSessionConversationForAgent(sess, cfg, kind)
}
func ideCycle(sess *session.Session, def agent.Definition, req agentchat.ChatRequest, opts agentrun.Options) Cycle {
	return Cycle{Definition: def, Conversation: convFor(sess, nil, agentrun.AgentKindIDE), Request: req, Options: opts}
}
func rootDef(key string, m *scriptedModel, tools sdktool.Toolset, mws ...agentmiddleware.Middleware) agent.Definition {
	return agent.Definition{Key: key, Name: "root", Model: m, ModelIdentity: capID("m." + key), Tools: tools, Middlewares: mws}
}
func fullDef(key string, m *scriptedModel, tools sdktool.Toolset, mws ...agentmiddleware.Middleware) agent.Definition {
	d := rootDef(key, m, tools, mws...)
	d.Permission = agentpermission.FullAccess()
	return d
}
func toolDesc(d sdktool.ToolDescriptor) sdktool.ToolDescriptor {
	d.ResultProjection, d.ResultRetention, d.Steering, d.MaxResultBytes = cmp.Or(d.ResultProjection, agentschema.ToolResultBoundedModelContext), cmp.Or(d.ResultRetention, agentschema.ToolResultDeferred), cmp.Or(d.Steering, sdktool.SteeringFinishCurrent), cmp.Or(d.MaxResultBytes, 64<<10)
	return d
}
func readDesc(src sdktool.ToolSource) sdktool.ToolDescriptor {
	return toolDesc(sdktool.ToolDescriptor{Source: src, Execution: sdktool.ToolExecutionParallelRead, MutationScope: sdktool.ToolMutationNone, PostCheck: sdktool.ToolPostCheckNone, Recovery: sdktool.ToolRecoveryReadOnly})
}
func makeToolset(id string, defs ...sdktool.ToolDefinition) sdktool.Toolset {
	if id != "" {
		ts, _ := sdktool.StaticToolsIdentified(capID(id), defs...)
		return ts
	}
	ts, _ := sdktool.StaticTools(defs...)
	return ts
}
func staticTool[I, O any](id, name string, desc sdktool.ToolDescriptor, fn func(context.Context, I) (O, error)) sdktool.Toolset {
	tl, _ := sdktool.InferTool(name, name, fn)
	return makeToolset(id, sdktool.ToolDefinition{Tool: tl, Descriptor: desc})
}
func wsWriteTools(ws, id string) sdktool.Toolset {
	defs, _ := agenttoolruntime.NewCatalog(&config.Config{Workspace: ws}).Workspace(config.ResolvedAgentToolSettings{config.AgentToolWorkspaceWrite: true})
	return makeToolset(id, defs...)
}
func traceMW(modelName, id string) agentmiddleware.Middleware {
	return agentmiddleware.IdentifyMiddleware(agentrun.NewModelInputLoggingMiddleware(agentrun.AgentKindIDE, providers.ModelConfig{Provider: providers.ProviderOpenAI, Protocol: providers.ProtocolOpenAIResponses, Model: modelName}, 0, 0, agentprompts.SystemPromptComposition{}), capID(id))
}
func (m *scriptedModel) Generate(ctx context.Context, in []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
	m.mu.Lock()
	cloned, fn := agentschema.CloneMessages(in), m.onCall
	m.inputs = append(m.inputs, cloned)
	call := len(m.inputs)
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
	return &agentschema.Message{Role: agentschema.Assistant, Content: "public runtime answer", ResponseMeta: &agentschema.ResponseMeta{FinishReason: "stop", Usage: &agentschema.TokenUsage{PromptTokens: 20, PromptTokenDetails: agentschema.PromptTokenDetails{CachedTokens: 12}, CompletionTokens: 4, TotalTokens: 24}}}, nil
}
func (m *scriptedModel) Stream(ctx context.Context, in []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	msg, err := m.Generate(ctx, in, opts...)
	if err != nil {
		return nil, err
	}
	return agentstream.StreamReaderFromArray([]*agentschema.Message{msg}), nil
}
func (m *scriptedModel) snapshotInputs() [][]*agentschema.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.inputs)
}
func (m *scriptedModel) callCount() int { return len(m.snapshotInputs()) }
func newGatedModel(first, second string) (*scriptedModel, chan struct{}, chan struct{}) {
	started, release := make(chan struct{}), make(chan struct{})
	return &scriptedModel{onCall: func(ctx context.Context, call int, _ []*agentschema.Message) (*agentschema.Message, error) {
		if call != 1 {
			return asst(second), nil
		}
		close(started)
		select {
		case <-release:
			return asst(first), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}, started, release
}
func (p testProfile) ID() ProfileID { return cmp.Or(p.id, ProfileWriting) }
func (p testProfile) PrepareCycle(ctx context.Context, req CycleRestoreRequest) (Cycle, error) {
	return p.prepare(ctx, req)
}
func (p testProfile) CanonicalInput(ctx context.Context, req CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error) {
	return p.canonical(ctx, req)
}
func restoreProfileOpt(id ProfileID, sess *session.Session, prepare func(CycleRestoreRequest) Cycle) Option {
	return WithProfiles(testProfile{
		id: id, prepare: func(_ context.Context, req CycleRestoreRequest) (Cycle, error) { return prepare(req), nil },
		canonical: func(_ context.Context, req CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error) {
			conv := convFor(sess, nil, req.Options.AgentKind)
			cm, err := agentlifecycle.NewSessionConversationCommitter(agentlifecycle.SessionCommitterConfig{Conversation: conv, Session: sess, Options: req.Options, Request: req.Request, InputEffect: req.Options.InputCommitEffect})
			if err != nil {
				return nil, err
			}
			b, err := agentlifecycle.NewConversationBoundary(agentlifecycle.ConversationBoundaryConfig{Conversation: conv, Request: req.Request, Options: req.Options, Committer: cm, ContextIdentity: capID("context.test-admission"), CanonicalIdentity: req.Identity})
			if err != nil {
				return nil, err
			}
			return b.CanonicalAdapter(), nil
		},
	})
}
func newTestSession(t *testing.T, id string) (*session.Session, *session.Store) {
	t.Helper()
	s := must(session.NewStore(t.TempDir()))(t)
	t.Cleanup(func() { _ = s.Close() })
	return must(s.GetOrCreate(id))(t), s
}
func newProjectTestEnv(t *testing.T, title, sessionID string) *projectTestEnv {
	t.Helper()
	dataDir, ws := t.TempDir(), t.TempDir()
	reg := project.NewRegistry(dataDir)
	rec := must(reg.Add(ws, project.TypeGeneral, title))(t)
	layout := must(reg.EnsureStore(rec))(t)
	ps := must(session.NewStore(layout.SessionsDir()))(t)
	t.Cleanup(func() { _ = ps.Close() })
	return &projectTestEnv{dataDir, ws, reg, rec, layout, ps, must(ps.GetOrCreate(sessionID))(t), must(canonicalstore.New(dataDir, reg))(t)}
}
func (e *projectTestEnv) opts(kind string) agentrun.Options {
	return agentrun.Options{ProjectID: e.record.ID, AgentKind: kind, Workspace: e.workspace, StateRoot: e.layout.StoreRoot, SessionID: e.sess.ID}
}
func newTestRuntime(t *testing.T, dataDir string, opts ...Option) *Runtime {
	t.Helper()
	rt := must(NewAgentRuntime(context.Background(), cmp.Or(dataDir, t.TempDir()), append([]Option{WithToolMutationApplier(func(context.Context, agenttoolruntime.CommittedToolMutation) error { return nil })}, opts...)...))(t)
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	return rt
}
func readTrace(t *testing.T, ws, stateRoot, id string) agentrun.RunTrace {
	t.Helper()
	return must(agentrun.ReadRunTrace(agentrun.TraceLocation{Workspace: ws, StateRoot: stateRoot}, id))(t)
}
func (c *eventCollector) emit(ev agentrun.Event) {
	c.mu.Lock()
	c.events = append(c.events, ev)
	c.mu.Unlock()
}
func (c *eventCollector) snapshot() []agentrun.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.events)
}
func (c *eventCollector) count(typ string) (n int) {
	for _, ev := range c.snapshot() {
		if ev.Type == typ {
			n++
		}
	}
	return n
}
func mustStart(t *testing.T, ctx context.Context, rt *Runtime, cycle Cycle, emit func(agentrun.Event)) *Operation {
	t.Helper()
	return must(rt.Start(ctx, StartRequest{Cycle: cycle, Emit: emit}))(t)
}
func mustComplete(t *testing.T, ctx context.Context, rt *Runtime, cycle Cycle, emit func(agentrun.Event)) (*Operation, agentrun.Outcome) {
	t.Helper()
	op := mustStart(t, ctx, rt, cycle, emit)
	out := op.Wait(ctx)
	check(t, out.Status == agentrun.OutcomeCompleted, "unexpected outcome=%+v", out)
	return op, out
}
func startAsk(t *testing.T, ctx context.Context, rt *Runtime, cycle Cycle, next func(agentrun.Event)) (*Operation, <-chan agentrun.Outcome, <-chan string) {
	t.Helper()
	pend, outCh := make(chan string, 4), make(chan agentrun.Outcome, 1)
	op := mustStart(t, ctx, rt, cycle, func(ev agentrun.Event) {
		if next != nil {
			next(ev)
		}
		if ev.Type == "ask_pending" {
			pend <- ev.Data.(map[string]any)["id"].(string)
		}
	})
	go func() { outCh <- op.Wait(ctx) }()
	return op, outCh, pend
}
func waitAskID(t *testing.T, ctx context.Context, pend <-chan string, outCh <-chan agentrun.Outcome) string {
	t.Helper()
	select {
	case id := <-pend:
		return id
	case out := <-outCh:
		t.Fatalf("ended before ask_pending: %+v", out)
	case <-ctx.Done():
		t.Fatal("timeout waiting for ask_pending")
	}
	return ""
}
func answerAsk(t *testing.T, ctx context.Context, rt *Runtime, opts agentrun.Options, id, qid, val string) {
	t.Helper()
	res := must(rt.ResolveAsk(ctx, opts, id, session.AskAnswered, []agentconversation.HostAskAnswer{{QuestionID: qid, SelectedOptionIDs: []string{val}}}, ""))(t)
	check(t, res.Status == session.AskAnswered, "resolve=%+v", res)
}
func childResolverOpt(cat *agentdelegation.Catalog, ws string) Option {
	return WithChildDefinitionResolver(func(_ context.Context, req ChildDefinitionRequest) (ChildDefinition, error) {
		d, err := agentdelegation.ChildDefinition(agent.Definition{Tools: cat}, req.Child)
		return ChildDefinition{d, ws}, err
	})
}
func joinMsgContents(list []*agentschema.Message) string {
	var b strings.Builder
	for _, m := range list {
		b.WriteString(m.Content + "\n")
	}
	return b.String()
}
func newTestCatalog(t *testing.T, par int, children ...agentdelegation.Child) *agentdelegation.Catalog {
	t.Helper()
	return must(agentdelegation.NewCatalog(nil, agentdelegation.Config{Capability: "test.del", MaxResultBytes: 64 << 10, Parallelism: par, ValidationIdentity: capID("test.v"), Validate: func(context.Context, []sdktool.ToolDefinition) error { return nil }}, children...))(t)
}
func waitForRun(t *testing.T, rt *Runtime, runID string) {
	t.Helper()
	if h := rt.runHandle(runID); h != nil {
		select {
		case <-h.done:
		case <-time.After(3 * time.Second):
			t.Fatal("child trace did not settle")
		}
	}
}
func (c invalidHistoryConv) CanonicalMessages(context.Context) ([]*agentschema.Message, error) {
	return c.messages, nil
}
func (s unconfirmedEffectStore) Open(ctx context.Context, k agentsession.Key) (agentsession.Log, error) {
	l, err := s.Store.Open(ctx, k)
	return unconfirmedEffectLog{l}, err
}
func (l unconfirmedEffectLog) Append(ctx context.Context, rev agentsession.Revision, recs ...agentsession.Record) (agentsession.Revision, error) {
	for _, r := range recs {
		if r.Kind == "turn.tool" {
			var f struct{ Result *agentschema.ToolResult }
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
	check(m.t, slices.ContainsFunc(req.ModelSnapshot.ResolvedOptions().Tools, func(t *agentschema.ToolInfo) bool { return t.Name == "send" }), "structural preparation omitted delegated tool schemas")
	return agentcompaction.CompactionCheckpoint{Summary: "Preserved."}, nil
}

func TestRuntimeMutationsMalformedArgsAndDiffScope(t *testing.T) {
	ctx, ws := context.Background(), t.TempDir()
	sess, _ := newTestSession(t, "mutation")
	desc := toolDesc(sdktool.ToolDescriptor{Source: sdktool.ToolSourceWrite, Execution: sdktool.ToolExecutionWorkspaceExclusive, MutationScope: sdktool.ToolMutationWorkspace, PostCheck: sdktool.ToolPostCheckWorkspaceChange, Recovery: sdktool.ToolRecoveryReconcilable, ResultRetention: agentschema.ToolResultProtected})
	eff, ok, err := agenttoolruntime.AgentToolMutationEffect(agenttool.ExecutionRecord{ToolName: "write", ExecutionID: "w1", Status: "success", Workspace: ws, Target: "chapter.md", ChangeGroupID: "g", ChangeSetID: "c", MutationReceiptSchema: agenttool.MutationReceiptWorkspaceChange, Descriptor: desc})
	check(t, err == nil && ok, "effect ok=%v err=%v", ok, err)
	ts := staticTool("tools.mut", "write", desc, func(context.Context, struct{}) (agentschema.ToolResult, error) {
		return agentschema.ToolResult{ModelContent: "written", DisplayContent: "written", Status: agentschema.ToolResultSuccess, Effects: []agentschema.Effect{eff}}, nil
	})
	hostEffects := 0
	rt := newTestRuntime(t, "", WithToolMutationApplier(func(context.Context, agenttoolruntime.CommittedToolMutation) error { hostEffects++; return nil }))
	var verified []agenttool.Mutation
	var ver agenttool.Verification
	var col eventCollector
	opts := ideOpts(sess.ID, ws)
	opts.OnMutationsVerified = func(_ context.Context, m []agenttool.Mutation, v agenttool.Verification) { verified, ver = m, v }
	op, _ := mustComplete(t, ctx, rt, ideCycle(sess, fullDef("mut", resps(toolCall("pw", "write", `{}`), asst("finished")), ts), chatReq("mut-cmd", "change"), opts), col.emit)
	tr, evs := readTrace(t, ws, "", string(op.Receipt().OperationID)), col.snapshot()
	vIdx, dIdx := slices.IndexFunc(evs, func(e agentrun.Event) bool { return e.Type == "verification" }), slices.IndexFunc(evs, func(e agentrun.Event) bool { return e.Type == "done" })
	check(t, hostEffects == 1 && len(verified) == 1 && ver.Mutations == 1 && tr.Summary.ToolCalls == 1 && tr.Summary.ToolSuccesses == 1 && tr.Summary.LLMCalls == 2 && tr.Summary.Status == "success" && vIdx >= 0 && vIdx < dIdx, "mut/trace host=%d ver=%+v tr=%+v", hostEffects, ver, tr.Summary)

	sess2, _ := newTestSession(t, "malformed")
	execs := 0
	ts2 := staticTool("tools.bad", "typed_retry", readDesc(sdktool.ToolSourceRead), func(context.Context, struct {
		Value int `json:"value"`
	}) (string, error) {
		execs++
		return "ok", nil
	})
	mustComplete(t, ctx, rt, ideCycle(sess2, fullDef("bad", resps(toolCall("bad", "typed_retry", `[`), toolCall("good", "typed_retry", `{"value":7}`), asst("done")), ts2), chatReq("bad-cmd", "continue"), ideOpts(sess2.ID, t.TempDir())), nil)
	snap, _ := sess2.SnapshotContext()
	check(t, execs == 1 &&
		slices.ContainsFunc(snap.EffectiveMessages, func(m *agentschema.Message) bool {
			return m != nil && m.ToolResult != nil && m.ToolResult.SyntheticReason == agentschema.ToolSyntheticInvalidArguments && strings.Contains(m.Content, `"received_arguments":"["`)
		}) &&
		slices.ContainsFunc(snap.EffectiveMessages, func(m *agentschema.Message) bool {
			return m != nil && m.Role == agentschema.Assistant && len(m.ToolCalls) == 1 && m.ToolCalls[0].ID == "bad" && m.ToolCalls[0].Function.Arguments == `{}`
		}), "malformed execs=%d", execs)

	ws3 := t.TempDir()
	writeFile(t, filepath.Join(ws3, "edited.md"), "before edit\n")
	writeFile(t, filepath.Join(ws3, "deleted.md"), "before delete\n")
	sess3, _ := newTestSession(t, "diff")
	vSvc := versions.NewService(ws3, filepath.Join(t.TempDir(), "repo"))
	vh := must(vSvc.BeginTurnCheckpoint(ctx, "diff-run", sess3.ID))(t)
	mustComplete(t, ctx, rt, ideCycle(sess3, fullDef("diff", resps(agentschema.AssistantMessage("", []agentschema.ToolCall{
		fnCall("w", "write", `{"path":"created.md","content":"created\n"}`),
		fnCall("e", "edit", `{"path":"edited.md","edits":[{"old_string":"before edit","new_string":"after edit"}]}`),
		fnCall("d", "edit", `{"path":"deleted.md","operation":"delete"}`),
	}), asst("finished")), wsWriteTools(ws3, "tools.diff")), chatReq("diff-cmd", "mutate"), ideOpts(sess3.ID, ws3)), nil)
	check(t, must(vSvc.FinishTurnCheckpoint(ctx, vh, []string{"created.md", "edited.md", "deleted.md"}))(t) != nil, "nil checkpoint entry")
	diff, _ := vSvc.Diff(vh.RunID, versions.VersionDiffOptions{Comparison: versions.VersionDiffComparisonParent})
	byPath := map[string]versions.VersionFileDiff{}
	for _, f := range diff.Files {
		byPath[f.Path] = f
	}
	check(t, byPath["created.md"].Status == "added" && byPath["edited.md"].Modified == "after edit\n" && byPath["deleted.md"].Status == "deleted", "diff=%#v", byPath)
}

func TestRuntimeCommitTraceExplicitSkillsAndPlanAsk(t *testing.T) {
	ctx, ws := context.Background(), t.TempDir()
	sess, _ := newTestSession(t, "commit-trace")
	inputCB, rt := 0, newTestRuntime(t, "")
	var col eventCollector
	opts := ideOpts(sess.ID, ws)
	opts.InputCommitEffect = agentrun.InputCommitEffectFuncs{ApplyFunc: func(context.Context, agentrun.InputCommitEffectRequest) error { inputCB++; return nil }}
	model := resps(&agentschema.Message{Role: agentschema.Assistant, Content: "traced answer", Extra: map[string]any{"openai-request-id": "req-1"}, ResponseMeta: &agentschema.ResponseMeta{FinishReason: "stop", Usage: &agentschema.TokenUsage{PromptTokens: 20, PromptTokenDetails: agentschema.PromptTokenDetails{CachedTokens: 12}, CompletionTokens: 4, TotalTokens: 24}}})
	def := rootDef("trace", model, nil, traceMW("test-model", "mw.trace"))
	def.Instructions = "answer"
	op, out := mustComplete(t, ctx, rt, ideCycle(sess, def, chatReq("trace-cmd", "hello"), opts), col.emit)
	rt.mu.RLock()
	resident := len(rt.runs) + len(rt.cycles) + len(rt.registrations)
	rt.mu.RUnlock()
	tr := readTrace(t, ws, "", string(op.Receipt().OperationID))
	foundReq := slices.ContainsFunc(tr.Records, func(r agentrun.RunTraceRecord) bool {
		a, _ := r.Data["attrs"].(map[string]any)
		return r.Type == "llm_call" && a["provider_request_id"] == "req-1" && a["model"] == "test-model"
	})
	check(t, out.Content == "traced answer" && inputCB == 1 && len(sess.GetMessages()) == 2 && col.count("chunk") > 0 && col.count("token_usage") > 0 && col.count("done") > 0 &&
		resident == 0 && strings.HasPrefix(tr.Summary.ID, "run-") && tr.Summary.LLMCalls == 1 && tr.Summary.CachedPromptTokens == 12 && tr.Summary.UncachedPromptTokens == 8 && foundReq, "commit/trace failed")

	skillsDir := t.TempDir()
	for name, body := range map[string]string{"alpha": "ALPHA_BODY", "beta": "BETA_BODY"} {
		writeFile(t, filepath.Join(skillsDir, name, novaskills.SkillFileName), "---\nname: "+name+"\ndescription: "+name+"\nagent: "+config.AgentKindIDE+"\n---\n\n"+body+"\n")
	}
	sessSkill, _ := newTestSession(t, "skills")
	var sc eventCollector
	var firstEvents []agentrun.Event
	sm := &scriptedModel{onCall: func(_ context.Context, call int, _ []*agentschema.Message) (*agentschema.Message, error) {
		if call == 1 {
			firstEvents = sc.snapshot()
		}
		return asst("done"), nil
	}}
	mustComplete(t, ctx, rt, Cycle{Definition: rootDef("skills", sm, nil), Conversation: convFor(sessSkill, &config.Config{SkillsDir: skillsDir, Workspace: ws, DenovaDir: t.TempDir()}, agentrun.AgentKindIDE), Request: chatReq("sk-cmd", "Use /alpha then /beta and /alpha."), Options: ideOpts(sessSkill.ID, ws)}, sc.emit)
	inMsgs := sm.snapshotInputs()[0]
	unmarshalName := func(raw string) string {
		var a struct{ Name string }
		_ = json.Unmarshal([]byte(raw), &a)
		return a.Name
	}
	var evNames, persisted []string
	for _, ev := range firstEvents {
		if ev.DataString("name") == "skill" && ev.Type == "tool_call" {
			evNames = append(evNames, "call:"+unmarshalName(ev.DataString("args")))
		} else if ev.DataString("name") == "skill" && ev.Type == "tool_result" {
			evNames = append(evNames, "res:"+strings.TrimPrefix(strings.SplitN(ev.DataString("content"), "\n", 2)[0], "# Skill: "))
		}
	}
	for _, h := range sessSkill.History() {
		if h.Role == "tool_call" && h.Name == "skill" {
			persisted = append(persisted, unmarshalName(h.Args))
		}
	}
	userMsg := inMsgs[len(inMsgs)-1].Content
	check(t, strings.Count(userMsg, "# Skill: alpha") == 1 && strings.Contains(userMsg, "ALPHA_BODY") && strings.Contains(userMsg, "BETA_BODY") && strings.Join(evNames, ",") == "call:alpha,res:alpha,call:beta,res:beta" && strings.Join(persisted, ",") == "alpha,beta", "events=%v persisted=%v", evNames, persisted)

	sessPlan, _ := newTestSession(t, "plan-ask")
	orch := agenttoolruntime.NewOrchestratorMiddleware(agenttoolruntime.OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, ToolSettings: config.ResolvedAgentToolSettings{config.AgentToolAsk: true}, EnforceToolSettings: true, Workspace: ws})
	planOpts := ideOpts(sessPlan.ID, ws)
	var pc eventCollector
	_, outCh, pending := startAsk(t, ctx, rt, Cycle{
		Definition:   rootDef("plan", resps(toolCall("ask-1", "ask", testAskArgs), asst("<proposed_plan># Plan\n\n1. Apply.</proposed_plan>")), publictools.Ask(), agentmiddleware.IdentifyMiddleware(orch, capID("mw.plan"))),
		Conversation: convFor(sessPlan, &config.Config{Workspace: ws}, agentrun.AgentKindIDE), Request: agentchat.ChatRequest{CommandID: "plan-cmd", Message: "Plan refactor", PlanMode: true}, Options: planOpts,
	}, pc.emit)
	id := <-pending
	st := must(rt.RuntimeStatusProjection(ctx, planOpts))(t)
	check(t, id != "" && len(st.PendingInteractions) > 0 && st.PendingInteractions[0].ID == id, "status=%+v", st)
	answerAsk(t, ctx, rt, planOpts, id, "scope", "minimal")
	check(t, (<-outCh).Status == agentrun.OutcomeCompleted && pc.count("proposed_plan") > 0 && pc.count("ask_resolved") == 1 && pc.count("done") == 1, "plan ask failed")
}

func TestRuntimeCommandsRestartRecoveryAndIdempotency(t *testing.T) {
	ctx := context.Background()
	type gated struct {
		rt   *Runtime
		sess *session.Session
		m    *scriptedModel
		rel  chan struct{}
		op   *Operation
		opts agentrun.Options
		col  *eventCollector
		prep *[]CycleRestoreRequest
	}
	newGated := func(t *testing.T, name string, traced bool) gated {
		ws := t.TempDir()
		sess, _ := newTestSession(t, name)
		model, started, release := newGatedModel("first answer", "second answer")
		def := rootDef(name, model, nil)
		if traced {
			def.Middlewares = []agentmiddleware.Middleware{traceMW(name, "mw."+name)}
		}
		opts := ideOpts(sess.ID, ws)
		var mu sync.Mutex
		var prepared []CycleRestoreRequest
		rt := newTestRuntime(t, "", restoreProfileOpt(ProfileWriting, sess, func(req CycleRestoreRequest) Cycle {
			mu.Lock()
			prepared = append(prepared, req)
			mu.Unlock()
			return ideCycle(sess, def, req.Request, req.Options)
		}))
		var col eventCollector
		op := mustStart(t, ctx, rt, ideCycle(sess, def, chatReq(name+"-start", "first"), opts), col.emit)
		<-started
		return gated{rt, sess, model, release, op, opts, &col, &prepared}
	}
	submit := func(g gated, kind CommandKind, id, msg string, after bool) (agentrun.CommandReceipt, error) {
		req := CommandRequest{Kind: kind, CommandID: id, Request: chatReq(id, msg), Options: g.opts, Emit: g.col.emit}
		if after {
			req.AfterOperationID = g.op.Receipt().OperationID
		} else {
			req.OperationID = g.op.Receipt().OperationID
		}
		return g.rt.SubmitCommand(ctx, req)
	}

	t.Run("steer_followup_cancel_nextturn", func(t *testing.T) {
		for _, tc := range []struct {
			name, delivery string
			kind           CommandKind
			after, traced  bool
			wantMsgs       int
		}{{"steer", "steer", CommandSteer, false, true, 3}, {"follow", "", CommandFollowUp, false, true, 4}, {"next", "next_turn", CommandNextTurn, true, false, 4}} {
			g := newGated(t, tc.name, tc.traced)
			r := must(submit(g, tc.kind, tc.name+"-cmd", "second", tc.after))(t)
			close(g.rel)
			out := g.op.Wait(ctx)
			var deliveries []string
			for _, ev := range g.col.snapshot() {
				if ev.Type == "agent_cycle_started" {
					deliveries = append(deliveries, ev.DataString("delivery"))
				}
			}
			check(t, out.Status == agentrun.OutcomeCompleted && out.Content == "second answer" && len(g.sess.GetMessages()) == tc.wantMsgs && g.col.count("done") == 1 &&
				(tc.after != (r.OperationID == g.op.Receipt().OperationID)) && (tc.delivery == "" || (len(deliveries) == 2 && deliveries[1] == tc.delivery)) &&
				(!tc.traced || (len(*g.prep) == 1 && (*g.prep)[0].Kind == tc.kind && readTrace(t, g.opts.Workspace, "", string(g.op.Receipt().OperationID)).Summary.LLMCalls == 2)), "%s out=%+v", tc.name, out)
		}
		g := newGated(t, "cancelq", false)
		q := must(submit(g, CommandFollowUp, "q-target", "skip", false))(t)
		_ = must(g.rt.SubmitCommand(ctx, CommandRequest{Kind: CommandCancelQueued, CommandID: "q-cancel", OperationID: g.op.Receipt().OperationID, TargetCommandID: q.CommandID, Reason: "changed", Options: g.opts}))(t)
		_, err := g.rt.SubmitCommand(ctx, CommandRequest{Kind: CommandCancelQueued, CommandID: "q-cancel-2", OperationID: g.op.Receipt().OperationID, TargetCommandID: q.CommandID, Options: g.opts})
		check(t, must(submit(g, CommandFollowUp, "q-target", "skip", false))(t) == q && errors.Is(err, agentrun.ErrQueueConflict), "cancelq err=%v", err)
		close(g.rel)
		out := g.op.Wait(ctx)
		check(t, out.Status == agentrun.OutcomeCompleted && out.Content == "first answer" && g.m.callCount() == 1 && len(g.sess.GetMessages()) == 2, "cancelq out=%+v", out)
	})

	ws, dataDir := t.TempDir(), t.TempDir()
	sess, _ := newTestSession(t, "replay")
	m := &scriptedModel{}
	cycle := ideCycle(sess, rootDef("replay", m, nil), chatReq("r1", "once"), ideOpts(sess.ID, ws))
	rt1 := newTestRuntime(t, dataDir)
	mustComplete(t, ctx, rt1, cycle, nil)
	noErr(t, rt1.Close(ctx))
	cycle.Request = chatReq("r2", "again")
	var col eventCollector
	mustComplete(t, ctx, newTestRuntime(t, dataDir), cycle, col.emit)
	check(t, m.callCount() == 2 && col.count("done") == 1, "calls=%d done=%d", m.callCount(), col.count("done"))

	sessC, _ := newTestSession(t, "cold")
	started := make(chan struct{})
	blocking := &scriptedModel{onCall: func(ctx context.Context, _ int, _ []*agentschema.Message) (*agentschema.Message, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	optsC, liveStore := ideOpts(sessC.ID, t.TempDir()), agentsession.Memory()
	rtLive := newTestRuntime(t, "", WithSessionStore(liveStore))
	opC := mustStart(t, ctx, rtLive, ideCycle(sessC, rootDef("cold", blocking, nil), chatReq("cold-1", "uncertain"), optsC), nil)
	<-started
	snapStore := agentsession.Memory()
	for _, k := range must(liveStore.List(ctx, agentsession.Selector{All: true}))(t) {
		r := must(liveStore.(agentsession.ReaderStore).OpenReader(ctx, k))(t)
		var recs []agentsession.Record
		_, rErr := r.Replay(ctx, func(rec agentsession.Record) error { recs = append(recs, rec); return nil })
		noErr(t, errors.Join(rErr, r.Close()))
		w := must(snapStore.Open(ctx, k))(t)
		_, wErr := w.Append(ctx, 0, recs...)
		noErr(t, errors.Join(wErr, w.Close()))
	}
	recModel := resps(asst("recovered"))
	rtRec := newTestRuntime(t, "", WithSessionStore(snapStore), restoreProfileOpt(ProfileWriting, sessC, func(req CycleRestoreRequest) Cycle {
		return ideCycle(sessC, rootDef("cold", recModel, nil), req.Request, req.Options)
	}))
	obs := must(rtRec.OpenRecoveryObservation(ctx, optsC))(t)
	defer obs.Close()
	actions := RuntimeRecoveryActions(obs.InitialStatus())
	check(t, obs.InitialStatus().Phase == agentrun.RunPhaseSuspended && len(actions) == 2 && actions[0].Kind == RuntimeRecoveryResume && recModel.callCount() == 0, "cold=%+v", obs.InitialStatus())
	_ = must(obs.Resume(ctx, actions[0], "rec-disp", nil))(t)
	check(t, obs.Wait(ctx, nil).Status == agentrun.OutcomeCompleted && len(sessC.GetMessages()) == 2, "resume failed")
	waitCtx, cancel := context.WithCancel(ctx)
	cancel()
	check(t, opC.Wait(waitCtx).Status == agentrun.OutcomeAborted, "expected aborted")
	st := must(rtLive.RuntimeStatusProjection(ctx, optsC))(t)
	check(t, st.Phase == agentrun.RunPhaseIdle && st.LastOperation != nil && st.LastOperation.Status == agentrun.OperationAborted, "post-cancel=%+v", st)

	g := newGated(t, "idemp", false)
	_, err := g.rt.Start(ctx, StartRequest{Cycle: ideCycle(sess, agent.Definition{Name: "reg", Model: &scriptedModel{}}, chatReq("inv", ""), ideOpts(sess.ID, t.TempDir()))})
	key, _ := agentrun.AgentSessionKeyForOptions(g.opts)
	acceptedReg := g.rt.registration(key, "idemp-start")
	_, conflictErr := submit(g, CommandFollowUp, "idemp-start", "conflict", false)
	check(t, err != nil && errors.Is(conflictErr, agent.ErrIdempotencyConflict) && g.rt.registration(key, "idemp-start") == acceptedReg, "idemp err=%v/%v", err, conflictErr)
	var (
		wg     sync.WaitGroup
		winMu  sync.Mutex
		winMsg string
		winRec agentrun.CommandReceipt
	)
	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			msg := fmt.Sprintf("cand %d", idx%2)
			r, subErr := submit(g, CommandFollowUp, "conc", msg, false)
			winMu.Lock()
			defer winMu.Unlock()
			if subErr != nil {
				check(t, errors.Is(subErr, agent.ErrIdempotencyConflict), "conc err=%v", subErr)
			} else {
				check(t, winMsg == "" || (msg == winMsg && r == winRec), "accepted conflicting concurrent inputs")
				winMsg, winRec = msg, r
			}
		}(i)
	}
	wg.Wait()
	route := g.rt.registration(key, "conc")
	check(t, winMsg != "" && route != nil && route.request.Message == winMsg, "route mismatch")
	_ = must(g.rt.SubmitCommand(ctx, CommandRequest{Kind: CommandCancelQueued, CommandID: "cancel-conc", OperationID: g.op.Receipt().OperationID, TargetCommandID: winRec.CommandID, Options: g.opts}))(t)
	close(g.rel)
	check(t, g.op.Wait(ctx).Status == agentrun.OutcomeCompleted, "idemp run failed")
	_, err = submit(g, CommandSteer, "late", "late", false)
	check(t, errors.Is(err, agentschema.ErrRunSettled), "late steer err=%v", err)
}

func TestInvalidHistoryIsolationAndNativeGoalTurnContext(t *testing.T) {
	for _, kind := range []string{agentrun.AgentKindIDE, agentrun.AgentKindInteractiveStory} {
		t.Run("history/"+kind, func(t *testing.T) {
			ctx, rt := t.Context(), newTestRuntime(t, "")
			broken, store := newTestSession(t, "broken")
			healthy, _ := store.GetOrCreate("healthy")
			model, opts := &scriptedModel{}, agentrun.Options{AgentKind: kind, ProjectID: "hist", Workspace: t.TempDir(), SessionID: broken.ID, StoryID: "story", BranchID: "broken-branch", RootAgentName: "root"}
			msgs := []*agentschema.Message{
				agentschema.AssistantMessage("", []agentschema.ToolCall{fnCall("a", "read", `{}`), fnCall("b", "read", `{}`)}),
				agentschema.ToolMessage(agentschema.TextToolResult("ra"), "a"), agentschema.UserMessage("continue"),
			}
			orig, cycle := agentschema.CloneMessages(msgs), Cycle{Definition: rootDef("hist", model, nil), Conversation: invalidHistoryConv{convFor(broken, nil, kind), msgs}, Request: chatReq("bad", "continue"), Options: opts}
			op, err := rt.Start(ctx, StartRequest{Cycle: cycle})
			_, inspErr := rt.Inspect(ctx, cycle)
			check(t, op == nil && errors.Is(err, agentcanonical.ErrInvalidCanonicalMessages) && errors.Is(inspErr, agentcanonical.ErrInvalidCanonicalMessages) && reflect.DeepEqual(msgs, orig) && model.callCount() == 0, "invalid history err=%v/%v calls=%d", err, inspErr, model.callCount())
			cycle.Conversation, cycle.Request, cycle.Options.SessionID, cycle.Options.BranchID = convFor(healthy, nil, kind), chatReq("ok", "valid"), healthy.ID, "healthy-branch"
			mustComplete(t, ctx, rt, cycle, nil)
		})
	}
	for _, kind := range []string{config.AgentKindIDE, config.AgentKindGeneral} {
		t.Run("goal/"+kind, func(t *testing.T) {
			ctx, rt := t.Context(), newTestRuntime(t, "")
			sess, _ := newTestSession(t, "goal")
			contract, _ := config.AgentContractForRuntimeKind(kind)
			cfg := &config.Config{ActiveCustomAgentID: "editor", CustomAgents: []config.CustomAgentConfig{{ID: "editor", Name: "Editor", Contract: contract.ID, ContextBindings: []config.AgentContextBinding{{ID: "style", Slot: config.AgentContextSlotTurn, Purpose: "style", Content: "Use short sentences.", HardLimitBytes: 1024}}}}}
			model := resps(asst("Verified."), asst(`{"verdict":"complete","reason":"Checked.","next_instruction":""}`))
			cycle := Cycle{
				Definition:   agent.Definition{Key: "ed", Name: "Editor", Model: model, ModelIdentity: capID("m.goal"), Goal: agentlifecycle.NewGoalManager(), Context: agentprofile.ContextSource(cfg, kind)},
				Conversation: convFor(sess, cfg, kind), Request: chatReq("goal-cmd", "Read the final scene."), Options: agentrun.Options{ProjectID: "p", SessionID: sess.ID, AgentKind: kind, Workspace: t.TempDir(), Mode: "agent_chat"},
			}
			_ = must(rt.UpdateGoal(ctx, cycle.Options, agentschema.GoalMutation{Kind: agentschema.GoalSet, Objective: "Verify the ending."}))(t)
			insp := must(rt.Inspect(ctx, cycle))(t)
			mustComplete(t, ctx, rt, cycle, nil)
			for _, msgs := range [][]*agentschema.Message{insp.ModelRequest.Messages, model.snapshotInputs()[0]} {
				text := msgs[len(msgs)-1].Content
				check(t, strings.Index(text, "Use short sentences.") >= 0 && strings.Index(text, "Use short sentences.") < strings.Index(text, "Verify the ending.") && strings.HasSuffix(text, "Read the final scene."), "turn context=%q", text)
			}
			g, _, err := rt.Goal(ctx, cycle.Options)
			check(t, err == nil && model.callCount() == 2 && g.Status == agentgoal.GoalCompleted, "goal=%+v calls=%d err=%v", g, model.callCount(), err)
		})
	}
}

func TestApprovalsPauseResumeAndChildEffectVerification(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	sess, _ := newTestSession(t, "consec")
	var execs atomic.Int32
	ts := staticTool("tools.consec", "approved_tool", readDesc(sdktool.ToolSourceShell), func(context.Context, struct{}) (string, error) { execs.Add(1); return "ok", nil })
	rt, opts := newTestRuntime(t, ""), ideOpts(sess.ID, t.TempDir())
	_, outCh, pending := startAsk(t, ctx, rt, ideCycle(sess, rootDef("consec", resps(toolCall("c0", "approved_tool", `{}`), toolCall("c1", "approved_tool", `{}`), toolCall("c2", "approved_tool", `{}`), asst("done")), ts), chatReq("perm-cmd", "run 3"), opts), nil)
	for i := range 3 {
		id := <-pending
		check(t, execs.Load() == int32(i), "execs=%d want=%d", execs.Load(), i)
		answerAsk(t, ctx, rt, opts, id, "tool-approval", session.ToolApprovalAllowOnceOptionID)
	}
	check(t, (<-outCh).Status == agentrun.OutcomeCompleted && execs.Load() == 3, "execs=%d", execs.Load())

	setupCtxFile := func(t *testing.T, kind, ws, file, body string, req *agentchat.ChatRequest) agentcontext.ContextSource {
		writeFile(t, filepath.Join(ws, file), body)
		if file == "chapter.md" {
			req.References = []string{file}
			return nil
		}
		return must(agentlifecycle.NewProjectInstructionsContextSource(nil, kind, book.NewState(ws)))(t)
	}
	for _, file := range []string{"chapter.md", "AGENTS.md"} {
		for _, tc := range []struct {
			choice string
			want   int32
		}{{session.ToolApprovalAllowOnceOptionID, 2}, {session.ToolApprovalDenyOptionID, 1}} {
			t.Run(file+"/"+tc.choice, func(t *testing.T) {
				subRT, ws := newTestRuntime(t, ""), t.TempDir()
				req := chatReq("survive-cmd", "Revise")
				s, _ := newTestSession(t, "survive")
				cs := setupCtxFile(t, agentrun.AgentKindIDE, ws, file, "Original", &req)
				var hits atomic.Int32
				pts := staticTool("", "pwsh", readDesc(sdktool.ToolSourceShell), func(context.Context, struct {
					Command string `json:"command"`
				}) (string, error) {
					hits.Add(1)
					return "ok", nil
				})
				pol, _ := agentlifecycle.NewPermissionPolicy(agentlifecycle.PermissionConfig{Mode: config.AgentApprovalWrite, AgentKind: agentrun.AgentKindIDE, ProjectID: "p", Workspace: ws, GOOS: "windows"})
				cmd, pOpts := `{"command":"$f='chapter.md'; Get-Content $f"}`, agentrun.Options{AgentKind: agentrun.AgentKindIDE, Mode: "ide", ProjectID: "p", SessionID: s.ID, Workspace: ws}
				c := ideCycle(s, agent.Definition{Key: "surv", Name: "writer", ModelIdentity: capID("m.surv"), Tools: pts, Context: cs, Permission: pol, Model: resps(toolCall("p0", "pwsh", cmd), toolCall("p1", "pwsh", cmd), asst("done"))}, req, pOpts)
				c.BookService = book.NewService(ws)
				_, pOut, pPend := startAsk(t, ctx, subRT, c, nil)
				for i := range 2 {
					id, opt := waitAskID(t, ctx, pPend, pOut), session.ToolApprovalAllowOnceOptionID
					if i == 1 {
						writeFile(t, filepath.Join(ws, file), "Revised")
						opt = tc.choice
					}
					for range 2 {
						answerAsk(t, ctx, subRT, pOpts, id, "tool-approval", opt)
					}
				}
				check(t, (<-pOut).Status == agentrun.OutcomeCompleted && hits.Load() == tc.want, "hits=%d want=%d", hits.Load(), tc.want)
			})
		}
	}

	for _, tc := range []struct{ kind, file string }{{agentrun.AgentKindIDE, "AGENTS.md"}, {agentrun.AgentKindIDE, "chapter.md"}, {agentrun.AgentKindGeneral, "CREATOR.md"}} {
		t.Run("pause/"+tc.kind+"/"+tc.file, func(t *testing.T) {
			env := newProjectTestEnv(t, "Pause", "pause")
			const origCtx, updCtx = "Original accepted context", "Updated next context"
			req := chatReq("orig-cmd", "Keep original")
			cs := setupCtxFile(t, tc.kind, env.workspace, tc.file, origCtx, &req)
			sess, model := env.sess, resps(toolCall("ask-1", "ask", testAskArgs))
			pOpts, pid := env.opts(tc.kind), ProfileWriting
			if tc.kind == agentrun.AgentKindGeneral {
				pOpts.Mode, pid = agentrun.ModeAgentChat, ProfileAgentChat
			}
			newCycle := func(req agentchat.ChatRequest) Cycle {
				return Cycle{Definition: agent.Definition{Key: "pause", Name: "writer", Model: model, Tools: publictools.Ask(), Context: cs, ModelIdentity: capID("m.pause")}, Conversation: convFor(sess, nil, tc.kind), BookService: book.NewService(env.workspace), Request: req, Options: pOpts}
			}
			openRT := func() *Runtime {
				js, _ := canonicalstore.New(env.dataDir, env.registry)
				return newTestRuntime(t, env.dataDir, WithSessionStore(js), restoreProfileOpt(pid, sess, func(req CycleRestoreRequest) Cycle { return newCycle(req.Request) }))
			}
			pRT := openRT()
			pOp, pOut, pend := startAsk(t, ctx, pRT, newCycle(req), nil)
			askID := waitAskID(t, ctx, pend, pOut)
			_ = must(pRT.SubmitCommand(ctx, CommandRequest{Kind: CommandSuspend, CommandID: "pause", OperationID: pOp.Receipt().OperationID, Options: pOpts}))(t)
			check(t, (<-pOut).Status == agentrun.OutcomeSuspended, "expected suspended")
			noErr(t, errors.Join(pRT.Close(ctx), env.productStore.Close()))
			st2 := must(session.NewStore(env.layout.SessionsDir()))(t)
			t.Cleanup(func() { _ = st2.Close() })
			sess = must(st2.Get("pause"))(t)
			writeFile(t, filepath.Join(env.workspace, tc.file), updCtx)
			model, pRT = resps(asst("Finished once"), asst("Next finished")), openRT()
			for range 2 {
				answerAsk(t, ctx, pRT, pOpts, askID, "scope", "minimal")
			}
			obs := must(pRT.OpenRecoveryObservation(ctx, pOpts))(t)
			defer obs.Close()
			check(t, obs.InitialStatus().Phase == agentrun.RunPhaseSuspended && model.callCount() == 0, "status=%+v", obs.InitialStatus())
			_ = must(obs.Resume(ctx, RuntimeRecoveryActions(obs.InitialStatus())[0], "disp", nil))(t)
			check(t, obs.Wait(ctx, nil).Status == agentrun.OutcomeCompleted, "resume failed")
			r := joinMsgContents(model.snapshotInputs()[0])
			check(t, strings.Contains(r, origCtx) && !strings.Contains(r, updCtx), "resumed context=%s", r)
			next := chatReq("next-cmd", "Read latest")
			next.References = req.References
			mustComplete(t, ctx, pRT, newCycle(next), nil)
			check(t, strings.Contains(joinMsgContents(model.snapshotInputs()[1]), updCtx), "next cycle missed updated context")
		})
	}

	for _, tc := range []struct{ kind, action string }{{agentrun.AgentKindIDE, "executed"}, {agentrun.AgentKindInteractiveStory, "task_aborted"}} {
		t.Run("effect/"+tc.kind+"/"+tc.action, func(t *testing.T) {
			store := agentsession.Memory()
			var effects atomic.Int32
			ets := staticTool("", "ext_write", toolDesc(sdktool.ToolDescriptor{Source: sdktool.ToolSourceWrite, Execution: sdktool.ToolExecutionSessionExclusive, MutationScope: sdktool.ToolMutationExternal, PostCheck: sdktool.ToolPostCheckExternalReceipt, Recovery: sdktool.ToolRecoveryNonIdempotent, MaxResultBytes: 1 << 20}), func(context.Context, struct{}) (agentschema.ToolResult, error) {
				effects.Add(1)
				return agentschema.ToolResult{Status: agentschema.ToolResultSuccess, ModelContent: "applied"}, nil
			})
			def := agent.Definition{Name: "test", Tools: ets, Permission: agentpermission.FullAccess(), Model: resps(asst("root done"), toolCall("c1", "ext_write", `{}`))}
			owner, _ := agent.New(ctx, def, agent.WithSessionStore(unconfirmedEffectStore{store}))
			eOpts := agentrun.Options{AgentKind: tc.kind, ProjectID: "p", Workspace: t.TempDir(), SessionID: "s", StoryID: "st", BranchID: "main"}
			root, _, _ := (&Runtime{agent: owner}).openSession(ctx, eOpts)
			rr, _ := root.Run(ctx, agent.Text("delegate"))
			_, _ = rr.Wait(ctx)
			childKey := agentsession.Named("child")
			childKey.Attributes, _ = agent.ChildSessionAttributes(root.Key())
			child, _ := owner.Session(ctx, childKey)
			cr, _ := child.Run(ctx, agent.Text("apply"))
			res, err := cr.Wait(ctx)
			check(t, errors.Is(err, agentsession.ErrCommitUnknown) && res.Status == agentschema.ResultSuspended, "child=%+v err=%v", res, err)
			_ = owner.Close(ctx)
			coldModel := resps(asst("cont"))
			def.Model = coldModel
			owner, _ = agent.New(ctx, def, agent.WithSessionStore(store))
			t.Cleanup(func() { _ = owner.Close(context.Background()) })
			eRT := &Runtime{agent: owner}
			check(t, errors.Is(eRT.ReleaseIdleForEngineSwitch(ctx, eOpts), agentschema.ErrSessionBusy), "expected busy")
			status := must(eRT.RuntimeStatusProjection(ctx, eOpts))(t)
			check(t, status.Phase == agentrun.RunPhaseIdle && len(status.PendingInteractions) == 1 && status.PendingInteractions[0].Verification != nil, "status=%+v", status)
			id := status.PendingInteractions[0].ID
			check(t, must(eRT.ResolveAsk(ctx, eOpts, id, session.AskAnswered, []agentconversation.HostAskAnswer{{QuestionID: "effect", SelectedOptionIDs: []string{"unknown"}}}, ""))(t).Status == session.AskPending &&
				must(eRT.ResolveAsk(ctx, eOpts, id, session.AskCancelled, nil, "user_cancelled"))(t).Status == session.AskPending, "invalid resolution should stay pending")
			st, reason, ans := session.AskAnswered, "", []agentconversation.HostAskAnswer{{QuestionID: "effect", SelectedOptionIDs: []string{"executed"}}}
			if tc.action == "task_aborted" {
				st, reason, ans = session.AskCancelled, tc.action, nil
			}
			for range 2 {
				check(t, must(eRT.ResolveAsk(ctx, eOpts, id, st, ans, reason))(t).Status == st, "resolve mismatch")
			}
			status = must(eRT.RuntimeStatusProjection(ctx, eOpts))(t)
			check(t, len(status.PendingInteractions) == 0 && effects.Load() == 1 && coldModel.callCount() == 0, "post pending=%v effects=%d calls=%d", status.PendingInteractions, effects.Load(), coldModel.callCount())
		})
	}
}

func TestStatusChildrenStructuralAndDelegation(t *testing.T) {
	ctx, env := t.Context(), newProjectTestEnv(t, "Status", "status-root")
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
	noErr(t, errors.Join(err, l.Close()))
	counted := &statusCountingStore{Store: env.journalStore}
	owner, _ := agent.New(ctx, agent.SourceFunc(func(context.Context, agent.PrepareRequest) (agent.Definition, error) {
		return agent.Definition{}, errors.New("unexpected prepare")
	}), agent.WithSessionStore(counted))
	defer owner.Close(context.Background())
	rt, opts := &Runtime{agent: owner}, env.opts(binding.AgentKind)
	for range 2 {
		counted.lists, counted.readers, counted.writers = 0, 0, 0
		st := must(rt.RuntimeStatusProjection(ctx, opts))(t)
		check(t, st.Phase == agentrun.RunPhaseIdle && counted.lists == 0 && counted.writers == 0 && counted.readers == 3, "phase=%s l=%d r=%d w=%d", st.Phase, counted.lists, counted.readers, counted.writers)
	}
	ephem := NewEphemeralRuntime()
	t.Cleanup(func() { _ = ephem.Close(context.Background()) })
	for _, bad := range []agentstructural.Spec{{Action: agentstructural.Compact}, {Action: agentstructural.Compact, CommandID: strings.Repeat("x", 4<<10+1)}, {Action: "future", CommandID: "ok"}} {
		_, err := ephem.ExecuteStructuralOperation(ctx, Cycle{}, bad)
		check(t, errors.Is(err, agentschema.ErrInvalidInput), "spec %+v err=%v", bad, err)
	}

	for _, scenario := range []string{"existing_history", "restart"} {
		t.Run("structural/"+scenario, func(t *testing.T) {
			sEnv, rich, m := newProjectTestEnv(t, "Maint", "maint"), strings.Repeat("Earlier chapter details. ", 200), &scriptedModel{}
			for _, msg := range []*agentschema.Message{agentschema.UserMessage(rich), asst("Earlier."), agentschema.UserMessage("Recent."), asst("Recent.")} {
				noErr(t, sEnv.sess.Append(msg))
			}
			cat := newTestCatalog(t, 1, agentdelegation.Child{Name: "writer", Definition: agent.Definition{Model: m}, Identity: capID("test.w")})
			sOpts := sEnv.opts(agentrun.AgentKindIDE)
			sOpts.RootAgentName = "writer"
			newCycle := func(req agentchat.ChatRequest) Cycle {
				return Cycle{Definition: agent.Definition{Key: "maint", Name: "writer", Model: m, ModelIdentity: capID("m.maint"), Compaction: structuralTestCompaction{t}, Tools: cat}, Conversation: convFor(sEnv.sess, &config.Config{Workspace: sEnv.workspace}, agentrun.AgentKindIDE), Request: req, Options: sOpts}
			}
			reopen := func(cur *Runtime) *Runtime {
				if cur != nil {
					_ = cur.Close(ctx)
				}
				return newTestRuntime(t, sEnv.dataDir, WithSessionStore(sEnv.journalStore))
			}
			sRT := reopen(nil)
			if scenario == "restart" {
				mustComplete(t, ctx, sRT, newCycle(chatReq("pre", "Continue")), nil)
				sRT = reopen(sRT)
			}
			before, _ := sEnv.sess.ReadCanonicalMessages(ctx)
			check(t, must(sRT.ExecuteStructuralOperation(ctx, newCycle(agentchat.ChatRequest{}), agentstructural.Spec{Action: agentstructural.Compact, CommandID: "compact-1", Ref: agentrun.ContextCompactionRef{Force: true}}))(t).Compaction.Triggered, "expected compact")
			after, _ := sEnv.sess.ReadCanonicalMessages(ctx)
			sRT = reopen(sRT)
			check(t, reflect.DeepEqual(before, after) && must(sRT.ExecuteStructuralOperation(ctx, newCycle(agentchat.ChatRequest{}), agentstructural.Spec{Action: agentstructural.Remove, CommandID: "remove-1"}))(t).Removed, "compact/remove failed")
			mustComplete(t, ctx, sRT, newCycle(chatReq("post", "After")), nil)
			inputs := m.snapshotInputs()
			check(t, strings.Contains(joinMsgContents(inputs[len(inputs)-1]), rich), "checkpoint removal did not restore history")
		})
	}

	agentrun.SetTraceContentCaptureEnabled(true)
	t.Cleanup(func() { agentrun.SetTraceContentCaptureEnabled(false) })
	dEnv := newProjectTestEnv(t, "Delegated", "del-writing")
	childModel := resps(toolCall("w", "write", `{"path":"chapter.md","content":"Draft chapter.\n"}`), toolCall("e", "edit", `{"path":"chapter.md","edits":[{"old_string":"Draft","new_string":"Finished"}]}`), asst("Chapter saved."))
	childDef := agent.Definition{Key: "test.child", Name: "writer", Model: childModel, AttachmentRoot: dEnv.layout.StoreRoot, ModelIdentity: capID("m.child"), Tools: wsWriteTools(dEnv.workspace, ""), Permission: agentpermission.FullAccess(), Middlewares: []agentmiddleware.Middleware{agentmiddleware.IdentifyMiddleware(agenttoolruntime.NewOrchestratorMiddleware(agenttoolruntime.OrchestratorConfig{AgentKind: agentrun.AgentKindIDE, Workspace: dEnv.workspace}), capID("mw.child")), traceMW("child", "mw.ct")}}
	cat := newTestCatalog(t, 1, agentdelegation.Child{Name: "writer", Description: "Writes", Definition: childDef, Identity: capID("c.writer")})
	var committed []agenttoolruntime.CommittedToolMutation
	var verified []agenttool.Mutation
	rtOpts := []Option{WithSessionStore(dEnv.journalStore), WithToolMutationApplier(func(_ context.Context, m agenttoolruntime.CommittedToolMutation) error {
		committed = append(committed, m)
		return nil
	}), childResolverOpt(cat, dEnv.workspace)}
	dRT, dOpts := newTestRuntime(t, dEnv.dataDir, rtOpts...), dEnv.opts(agentrun.AgentKindIDE)
	dOpts.TaskID, dOpts.RootAgentName, dOpts.OnMutationsVerified = "pt", "root", func(_ context.Context, m []agenttool.Mutation, _ agenttool.Verification) { verified = m }
	op, _ := mustComplete(t, ctx, dRT, ideCycle(dEnv.sess, fullDef("test.parent", resps(toolCall("d1", "send", `{"items":[{"action":"delegate","message":"Write chapter.","agent":"writer","idempotency_key":"ch-once"}]}`), asst("Delegated done.")), cat), chatReq("p-cmd", "Delegate"), dOpts), nil)
	b, _ := os.ReadFile(filepath.Join(dEnv.workspace, "chapter.md"))
	check(t, string(b) == "Finished chapter.\n" && len(committed) == 2 && len(verified) == 2, "content=%q committed=%d verified=%d", b, len(committed), len(verified))
	childRunID := string(committed[0].RuntimeOperation)
	waitForRun(t, dRT, childRunID)
	ct, pt := readTrace(t, dEnv.workspace, dEnv.layout.StoreRoot, childRunID), readTrace(t, dEnv.workspace, dEnv.layout.StoreRoot, string(op.Receipt().OperationID))
	check(t, ct.Summary.LLMCalls == 3 && ct.Summary.ToolCalls == 2 && ct.Summary.ParentRunID == string(op.Receipt().OperationID) && ct.Summary.ContentCaptured && len(pt.Children) == 1 && pt.Children[0].ID == childRunID, "traces child=%+v parent=%+v", ct, pt)
	noErr(t, dRT.Close(ctx))
	reopened := newTestRuntime(t, dEnv.dataDir, rtOpts...)
	keys, _ := reopened.agent.ListSessions(ctx, agentsession.Selector{All: true})
	idx := slices.IndexFunc(keys, func(k agentsession.Key) bool { return strings.HasPrefix(k.Namespace, "task.") })
	childSess, _ := reopened.agent.Session(ctx, keys[idx])
	snap, found, err := childSess.RunSnapshot(ctx, childRunID)
	check(t, err == nil && found && snap.Result != nil && snap.Result.Status == agentschema.ResultCompleted, "reopened snap=%+v found=%v err=%v", snap, found, err)
	accepted, _, _ := childSess.RunInput(ctx, childRunID)
	childModel.responses = []*agentschema.Message{toolCall("cr", "edit", `{"path":"chapter.md","edits":[{"old_string":"Finished","new_string":"Final"}]}`), asst("Cold saved.")}
	coldRun := must(childSess.Run(ctx, agent.Input{Text: "Revise.", IdempotencyKey: "cold-rev", HostData: accepted.HostData}))(t)
	check(t, must(coldRun.Wait(ctx))(t).Status == agentschema.ResultCompleted, "cold child run failed")
	waitForRun(t, reopened, coldRun.ID())
	b, _ = os.ReadFile(filepath.Join(dEnv.workspace, "chapter.md"))
	check(t, string(b) == "Final chapter.\n" && len(committed) == 3, "cold content=%q committed=%d", b, len(committed))

	for _, kind := range []string{agentrun.AgentKindIDE, agentrun.AgentKindInteractiveStory} {
		t.Run("independent/"+kind, func(t *testing.T) {
			ws, sr := t.TempDir(), t.TempDir()
			conv, _ := newTestSession(t, "ind-parent")
			startedCh, releaseCh := map[string]chan struct{}{}, map[string]chan struct{}{}
			var children []agentdelegation.Child
			for _, name := range []string{"writer", "reviewer"} {
				m, s, r := newGatedModel("first", "second")
				startedCh[name], releaseCh[name] = s, r
				children = append(children, agentdelegation.Child{Name: name, Description: name, Identity: capID("c." + name), Definition: agent.Definition{Name: name, Model: m, AttachmentRoot: sr, ModelIdentity: capID("m." + name), Middlewares: []agentmiddleware.Middleware{traceMW(name, "t."+name)}}})
			}
			cCat := newTestCatalog(t, 2, children...)
			iRT := newTestRuntime(t, "", childResolverOpt(cCat, ws))
			iOp := mustStart(t, ctx, iRT, Cycle{
				Definition:   fullDef("p", resps(toolCall("both", "send", `{"items":[{"action":"delegate","message":"W","agent":"writer"},{"action":"delegate","message":"R","agent":"reviewer"}]}`), asst("ok")), cCat),
				Conversation: convFor(conv, nil, kind), Request: chatReq("par", "Delegate"), Options: agentrun.Options{AgentKind: kind, ProjectID: "p", SessionID: conv.ID, StoryID: "s", BranchID: "main", Workspace: ws, StateRoot: sr},
			}, nil)
			for _, ch := range startedCh {
				<-ch
			}
			_ = must(iOp.handle.run.Abort(ctx, agentevent.AbortRequest{Reason: "stop parent"}))(t)
			check(t, iOp.Wait(ctx).Status == agentrun.OutcomeAborted, "expected parent aborted")
			handles := map[string]*runHandle{}
			iRT.mu.RLock()
			for _, h := range iRT.runs {
				if h != iOp.handle {
					handles[h.registration.options.RootAgentName] = h
				}
			}
			iRT.mu.RUnlock()
			_ = must(handles["writer"].session.Queue(ctx, agent.Text("more")))(t)
			close(releaseCh["writer"])
			_ = must(handles["reviewer"].run.Abort(ctx, agentevent.AbortRequest{Reason: "cancel"}))(t)
			for name, h := range handles {
				waitForRun(t, iRT, h.run.ID())
				tr := readTrace(t, ws, sr, h.run.ID())
				check(t, tr.Summary.ParentRunID == iOp.handle.run.ID() && (name != "writer" || (tr.Summary.Status == "success" && tr.Summary.LLMCalls == 2)) && (name != "reviewer" || tr.Summary.Status == "aborted"), "child %s trace=%+v", name, tr)
			}
		})
	}
}
