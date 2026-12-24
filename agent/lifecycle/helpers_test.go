package lifecycle

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentengine "github.com/alfredxw/denova/agent/engine"
	"github.com/alfredxw/denova/agent/internal/testkit"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agenttool "github.com/alfredxw/denova/agent/tool"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

func newTestAgent(t *testing.T, src agentengine.Source, opts ...Option) *Agent {
	t.Helper()
	owner := testkit.Must(New(context.Background(), src, opts...))(t)
	t.Cleanup(func() { _ = owner.Close(context.Background()) })
	return owner
}

func openSession(t *testing.T, owner *Agent, key agentsession.Key) *Session {
	t.Helper()
	return testkit.Must(owner.Session(context.Background(), key))(t)
}

func reopenSession(t *testing.T, prev *Agent, src agentengine.Source, store agentsession.Store, key agentsession.Key) (*Agent, *Session) {
	t.Helper()
	if prev != nil {
		_ = prev.Close(context.Background())
	}
	o := newTestAgent(t, src, WithSessionStore(store))
	return o, openSession(t, o, key)
}

func runAndWait(t *testing.T, s *Session, input agentschema.Input) (*Run, agentschema.Result) {
	t.Helper()
	run := testkit.Must(s.Run(context.Background(), input))(t)
	res, err := run.Wait(context.Background())
	if err != nil {
		t.Fatalf("run wait: %v (result=%+v)", err, res)
	}
	return run, res
}

func testFollowUpRun(s *Session, input agentschema.Input) (*Run, error) {
	receipt, err := s.FollowUp(context.Background(), input)
	if err != nil {
		return nil, err
	}
	run, _, err := s.AttachRun(context.Background(), receipt.RunID)
	return run, err
}

func mustStaticTools(t testing.TB, defs ...agenttool.ToolDefinition) agenttool.Toolset {
	t.Helper()
	set, err := agenttool.StaticTools(defs...)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func mustStaticToolsIdentified(t testing.TB, id agentschema.CapabilityIdentity, defs ...agenttool.ToolDefinition) agenttool.Toolset {
	t.Helper()
	set, err := agenttool.StaticToolsIdentified(id, defs...)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// gatedModel blocks on the first model call until release is closed or ctx is cancelled.
type gatedModel struct {
	started, release chan struct{}
	once             sync.Once
	calls            atomic.Int32
}

func newGatedModel() *gatedModel {
	return &gatedModel{started: make(chan struct{}), release: make(chan struct{})}
}

func (m *gatedModel) wait(ctx context.Context) (*agentschema.Message, error) {
	m.calls.Add(1)
	m.once.Do(func() { close(m.started) })
	select {
	case <-m.release:
		return agentschema.AssistantMessage("done", nil), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (m *gatedModel) Generate(ctx context.Context, _ []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
	return m.wait(ctx)
}
func (m *gatedModel) Stream(ctx context.Context, _ []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	msg, err := m.wait(ctx)
	if err != nil {
		return nil, err
	}
	return agentstream.StreamReaderFromArray([]*agentschema.Message{msg}), nil
}
func (m *gatedModel) callCount() int { return int(m.calls.Load()) }

type observingSessionStore struct {
	agentsession.Store
	mu    sync.Mutex
	kinds []string
}

func newObservingSessionStore() *observingSessionStore {
	return &observingSessionStore{Store: agentsession.Memory()}
}

func (s *observingSessionStore) Open(ctx context.Context, key agentsession.Key) (agentsession.Log, error) {
	log, err := s.Store.Open(ctx, key)
	if err != nil {
		return nil, err
	}
	return &observingSessionLog{Log: log, store: s}, nil
}

func (s *observingSessionStore) count(kind string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, k := range s.kinds {
		if k == kind {
			n++
		}
	}
	return n
}

type observingSessionLog struct {
	agentsession.Log
	store *observingSessionStore
}

func (l *observingSessionLog) Append(ctx context.Context, expected agentsession.Revision, records ...agentsession.Record) (agentsession.Revision, error) {
	rev, err := l.Log.Append(ctx, expected, records...)
	if err == nil {
		l.store.mu.Lock()
		for _, r := range records {
			l.store.kinds = append(l.store.kinds, r.Kind)
		}
		l.store.mu.Unlock()
	}
	return rev, err
}

type canonicalMessageTestStore struct{ agentsession.Store }

func (s canonicalMessageTestStore) Open(ctx context.Context, key agentsession.Key) (agentsession.Log, error) {
	log, err := s.Store.Open(ctx, key)
	if err != nil {
		return nil, err
	}
	return canonicalMessageTestLog{Log: log}, nil
}

type canonicalMessageTestLog struct{ agentsession.Log }

func (canonicalMessageTestLog) CanonicalMessages() bool { return true }

// journalTranscript mirrors serialized engine checkpoint fields for test assertions.
type journalTranscript struct {
	HistoryHead      agentcanonical.CanonicalHistoryHead `json:"history_head,omitempty"`
	Version          uint16                              `json:"version"`
	PreparationStage string                              `json:"preparation_stage,omitempty"`
	PreparedContext  *journalPreparedContext             `json:"prepared_context,omitempty"`
	Archive          *agenthistory.HistoryArchive        `json:"archive,omitempty"`
	Messages         []*agentschema.Message              `json:"messages,omitempty"`
	ActiveModelUser  *agentschema.Message                `json:"active_model_user,omitempty"`
	ActiveUserIndex  int                                 `json:"active_user_index,omitempty"`
}

type journalPreparedContext struct {
	Version   uint16                        `json:"version"`
	Fragments []agentschema.ContextFragment `json:"fragments,omitempty"`
}

func decodeJournalTranscript(raw json.RawMessage) (journalTranscript, error) {
	state := journalTranscript{Version: 1}
	if len(raw) == 0 {
		return state, nil
	}
	return state, json.Unmarshal(raw, &state)
}

func testTaskCompletion(id, payload string) agentschema.TaskCompletion {
	msg := agentschema.UserMessage(payload)
	msg.TaskCompletion = &agentschema.TaskCompletionMessageMeta{CompletionID: id, Author: "researcher", Recipient: "parent"}
	return agentschema.TaskCompletion{ID: id, Message: msg}
}

func textModel(replies ...string) *testkit.ScriptedModel {
	steps := make([]testkit.ModelStep, len(replies))
	for i, r := range replies {
		steps[i] = testkit.TextStep(r)
	}
	return testkit.NewScriptedModel(steps...)
}
