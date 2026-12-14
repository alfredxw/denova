package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"denova/config"
	"denova/internal/agents/canonicalstore"
	agentchat "denova/internal/agents/chat"
	agentconversation "denova/internal/agents/conversation"
	agentlifecycle "denova/internal/agents/lifecycle"
	agentprompts "denova/internal/agents/prompts"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	novaskills "denova/internal/agents/skills"
	agenttoolruntime "denova/internal/agents/toolruntime"
	"denova/internal/project"

	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	sdktool "github.com/alfredxw/denova/agent/tool"
)

type scriptedModel struct {
	mu        sync.Mutex
	calls     int
	inputs    [][]*agentschema.Message
	responses []*agentschema.Message
	onCall    func(ctx context.Context, call int, input []*agentschema.Message) (*agentschema.Message, error)
}

func (m *scriptedModel) Generate(ctx context.Context, input []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
	return m.respond(ctx, input)
}

func (m *scriptedModel) Stream(ctx context.Context, input []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	msg, err := m.respond(ctx, input)
	if err != nil {
		return nil, err
	}
	return agentstream.StreamReaderFromArray([]*agentschema.Message{msg}), nil
}

func (m *scriptedModel) respond(ctx context.Context, input []*agentschema.Message) (*agentschema.Message, error) {
	m.mu.Lock()
	m.calls++
	call := m.calls
	cloned := cloneTestMessages(input)
	m.inputs = append(m.inputs, cloned)
	fn := m.onCall
	var resp *agentschema.Message
	if fn == nil && len(m.responses) > 0 {
		resp = m.responses[0].Clone()
		m.responses = m.responses[1:]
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
			PromptTokens: 20, PromptTokenDetails: agentschema.PromptTokenDetails{CachedTokens: 12},
			CompletionTokens: 4, TotalTokens: 24,
		}},
	}, nil
}

func (m *scriptedModel) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *scriptedModel) snapshotInputs() [][]*agentschema.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][]*agentschema.Message(nil), m.inputs...)
}

func newGatedModel(firstReply, secondReply string) (*scriptedModel, chan struct{}, chan struct{}) {
	started, release := make(chan struct{}), make(chan struct{})
	model := &scriptedModel{onCall: func(ctx context.Context, call int, _ []*agentschema.Message) (*agentschema.Message, error) {
		if call == 1 {
			close(started)
			select {
			case <-release:
				return agentschema.AssistantMessage(firstReply, nil), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return agentschema.AssistantMessage(secondReply, nil), nil
	}}
	return model, started, release
}

func newBlockingModel() (*scriptedModel, chan struct{}) {
	started := make(chan struct{})
	model := &scriptedModel{onCall: func(ctx context.Context, _ int, _ []*agentschema.Message) (*agentschema.Message, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	return model, started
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
	if p.canonical == nil {
		return nil, errors.New("test profile has no canonical input boundary")
	}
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
			ContextIdentity:   agentschema.CapabilityIdentity{Kind: "context.public-backend-test-admission", Version: 1},
			CanonicalIdentity: req.Identity,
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
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sess, err := store.GetOrCreate(id)
	if err != nil {
		t.Fatal(err)
	}
	return sess, store
}

type projectTestEnv struct {
	dataDir      string
	workspace    string
	registry     *project.Registry
	record       project.Record
	layout       project.Layout
	productStore *session.Store
	sess         *session.Session
	journalStore agentsession.Store
}

func newProjectTestEnv(t *testing.T, title, sessionID string) *projectTestEnv {
	t.Helper()
	dataDir, workspace := t.TempDir(), t.TempDir()
	registry := project.NewRegistry(dataDir)
	record, err := registry.Add(workspace, project.TypeGeneral, title)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := registry.EnsureStore(record)
	if err != nil {
		t.Fatal(err)
	}
	productStore, err := session.NewStore(layout.SessionsDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = productStore.Close() })
	sess, err := productStore.GetOrCreate(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	journalStore, err := canonicalstore.New(dataDir, registry)
	if err != nil {
		t.Fatal(err)
	}
	return &projectTestEnv{
		dataDir: dataDir, workspace: workspace, registry: registry, record: record,
		layout: layout, productStore: productStore, sess: sess, journalStore: journalStore,
	}
}

func newTestRuntime(t *testing.T, dataDir string, opts ...Option) *Runtime {
	t.Helper()
	if dataDir == "" {
		dataDir = t.TempDir()
	}
	all := append([]Option{WithToolMutationApplier(func(context.Context, agenttoolruntime.CommittedToolMutation) error { return nil })}, opts...)
	rt, err := NewAgentRuntime(context.Background(), dataDir, all...)
	if err != nil {
		t.Fatal(err)
	}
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

func (c *eventCollector) count(eventType string) int {
	n := 0
	for _, ev := range c.snapshot() {
		if ev.Type == eventType {
			n++
		}
	}
	return n
}

func (c *eventCollector) cycles() []map[string]any {
	var out []map[string]any
	for _, ev := range c.snapshot() {
		if ev.Type == "agent_cycle_started" {
			data, _ := ev.Data.(map[string]any)
			out = append(out, data)
		}
	}
	return out
}

func waitOutcomeAsync(ctx context.Context, op *Operation) <-chan agentrun.Outcome {
	ch := make(chan agentrun.Outcome, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				err := fmt.Errorf("operation wait panic: %v", r)
				ch <- agentrun.NewOutcome(agentrun.OutcomeFailed, err, err.Error(), "", "")
			}
		}()
		ch <- op.Wait(ctx)
	}()
	return ch
}

func testReadDescriptor(source sdktool.ToolSource) sdktool.ToolDescriptor {
	return sdktool.ToolDescriptor{
		Source: source, Execution: sdktool.ToolExecutionParallelRead,
		MutationScope: sdktool.ToolMutationNone, PostCheck: sdktool.ToolPostCheckNone,
		Recovery: sdktool.ToolRecoveryReadOnly, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultDeferred, Steering: sdktool.SteeringFinishCurrent, MaxResultBytes: 64 << 10,
	}
}

func testTraceMiddleware(modelName, id string) agentmiddleware.Middleware {
	return agentmiddleware.IdentifyMiddleware(
		agentrun.NewModelInputLoggingMiddleware(
			agentrun.AgentKindIDE,
			providers.ModelConfig{Provider: providers.ProviderOpenAI, Protocol: providers.ProtocolOpenAIResponses, Model: modelName},
			0, 0, agentprompts.SystemPromptComposition{},
		),
		agentschema.CapabilityIdentity{Kind: id, Version: 1},
	)
}

func agentchatRequest(commandID, message string) agentchat.ChatRequest {
	return agentchat.ChatRequest{CommandID: commandID, Message: message, Locale: "en-US"}
}

func cloneTestMessages(values []*agentschema.Message) []*agentschema.Message {
	result := make([]*agentschema.Message, len(values))
	for i, v := range values {
		if v != nil {
			result[i] = v.Clone()
		}
	}
	return result
}

func lastTestUserContent(messages []*agentschema.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i] != nil && messages[i].Role == agentschema.User {
			return messages[i].Content
		}
	}
	return ""
}

func writeTestSkillFixture(t *testing.T, root, name, body string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "---\nname: " + name + "\ndescription: " + name + "\nagent: " + config.AgentKindIDE + "\n---\n\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, novaskills.SkillFileName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func skillEventNames(events []agentrun.Event) []string {
	var result []string
	for _, ev := range events {
		if (ev.Type != "tool_call" && ev.Type != "tool_result") || ev.DataString("name") != "skill" {
			continue
		}
		name := ""
		if ev.Type == "tool_call" {
			var args struct{ Name string `json:"name"` }
			_ = json.Unmarshal([]byte(ev.DataString("args")), &args)
			name = args.Name
		} else {
			name = strings.TrimPrefix(strings.SplitN(ev.DataString("content"), "\n", 2)[0], "# Skill: ")
		}
		result = append(result, ev.Type+":"+name)
	}
	return result
}

func persistedSkillNames(history []session.HistoryEntry) []string {
	var result []string
	for _, entry := range history {
		if entry.Role != "tool_call" || entry.Name != "skill" {
			continue
		}
		var args struct{ Name string `json:"name"` }
		_ = json.Unmarshal([]byte(entry.Args), &args)
		result = append(result, args.Name)
	}
	return result
}

func copyMemoryStore(t *testing.T, ctx context.Context, src agentsession.Store) agentsession.Store {
	t.Helper()
	dstStore := agentsession.Memory()
	keys, err := src.List(ctx, agentsession.Selector{All: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		reader, err := src.(agentsession.ReaderStore).OpenReader(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		var records []agentsession.Record
		if _, err := reader.Replay(ctx, func(rec agentsession.Record) error {
			records = append(records, rec)
			return nil
		}); err != nil {
			_ = reader.Close()
			t.Fatal(err)
		}
		_ = reader.Close()
		dst, err := dstStore.Open(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dst.Append(ctx, 0, records...); err != nil {
			_ = dst.Close()
			t.Fatal(err)
		}
		if err := dst.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return dstStore
}
