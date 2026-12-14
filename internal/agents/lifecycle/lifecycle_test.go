package lifecycle

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	agentcontext "denova/internal/agents/context"
	agentconversation "denova/internal/agents/conversation"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	"denova/internal/book"

	"github.com/alfredxw/denova/agent"
	sdkcontext "github.com/alfredxw/denova/agent/context"
	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

type stubConversation struct {
	cycle      agentrun.CycleIdentity
	kind       string
	assemblies int
}

func (c *stubConversation) AssembleModelContext(context.Context, string, agentcontext.ModelContextInput) (agentcontext.ModelContextResult, error) {
	c.assemblies++
	assembled, err := agentcontext.NewAssembler(agentcontext.Budget{}).Assemble(context.Background(), agentcontext.AssembleRequest{
		Messages: []*agentschema.Message{agentschema.UserMessage("精确的 Denova 用户消息 / exact Denova user message")},
		Fragments: []agentcontext.Fragment{
			{ID: "stable", Source: "workspace.stable", Title: "稳定状态", Purpose: "cache prefix", Content: "stable body", Placement: agentcontext.PlacementLeadingMessage, Limit: 1024, Included: true},
			{ID: "turn", Source: "workspace.turn", Purpose: "current state", Content: "turn body", Placement: agentcontext.PlacementAuditOnly, Limit: 1024, Included: true},
		},
	})
	return agentcontext.ModelContextResult{Messages: assembled.Messages, Context: assembled}, err
}
func (*stubConversation) AppendAssistant(string) error                 { return nil }
func (*stubConversation) MarkInterrupted(string, string, string) error { return nil }
func (*stubConversation) PendingInterruption() *session.Interruption   { return nil }
func (*stubConversation) ResolveInterruption(string) error             { return nil }
func (c *stubConversation) BindAgentCycleIdentity(id agentrun.CycleIdentity) {
	c.cycle = id
}
func (c *stubConversation) BindAgentKind(k string) { c.kind = k }

type probeCommitter struct {
	preparedContext, outputPrep agentchat.AgentContextPreparation
	outputReq                   agentcanonical.OutputCommitRequest
}

func (*probeCommitter) MaterializeInput(context.Context, agentcanonical.InputCommitRequest) (agentcanonical.CommitReceipt, error) {
	return agentcanonical.CommitReceipt{Revision: "input:1"}, nil
}
func (p *probeCommitter) ApplyPreparedContext(_ context.Context, prep agentchat.AgentContextPreparation) error {
	p.preparedContext = prep
	return nil
}
func (p *probeCommitter) CommitOutput(_ context.Context, prep agentchat.AgentContextPreparation, req agentcanonical.OutputCommitRequest) (agentcanonical.OutputCommitReceipt, error) {
	p.outputPrep, p.outputReq = prep, req
	return agentcanonical.OutputCommitReceipt{Revision: "output:1"}, nil
}

func TestConversationContextAndBoundaryLifecycle(t *testing.T) {
	// 1. ConversationContextSource rendering, cycle binding, and rejection of inexact cycle identity.
	conv := &stubConversation{}
	preparedCalled := false
	src, err := NewConversationContextSource(ConversationContextConfig{
		Conversation: conv, Request: agentchat.ChatRequest{Message: "raw"},
		Options: agentrun.Options{AgentKind: agentrun.AgentKindIDE, Workspace: "/book"},
		Identity: agentschema.CapabilityIdentity{Kind: "context.test", Version: 1},
		OnPrepared: func(agentchat.AgentContextPreparation) { preparedCalled = true },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Materialize(context.Background(), sdkcontext.ContextRequest{Run: agentschema.RunView{ID: "run-1", Cycle: 1}}); err == nil || !strings.Contains(err.Error(), "exact Agent cycle identity") {
		t.Fatalf("expected inexact cycle error, got %v", err)
	}
	frags, err := src.Materialize(context.Background(), sdkcontext.ContextRequest{
		Run: agentschema.RunView{ID: "run-1", CommandID: "cmd-1", Cycle: 2}, Input: agent.Input{Text: "raw"},
	})
	if err != nil || conv.cycle.CommandID != "cmd-1" || conv.kind != agentrun.AgentKindIDE || !preparedCalled || len(frags) != 3 ||
		!strings.Contains(frags[0].Content, "stable body") || frags[1].Placement != agentschema.ContextAuditOnly ||
		frags[2].Placement != agentschema.ContextFinalUserMessage {
		t.Fatalf("context source failed: frags=%#v err=%v", frags, err)
	}

	// 2. Selects user request before protocol tail.
	state := agentschema.UserMessage("workspace state")
	state.Extra = map[string]any{"agent.context_state": "v1"}
	comp := agentschema.UserMessage("done")
	comp.TaskCompletion = &agentschema.TaskCompletionMessageMeta{CompletionID: "c1", Author: "a", Recipient: "b"}
	req := sdkcontext.ContextRequest{Run: agentschema.RunView{ID: "r1", CommandID: "c1", Cycle: 1}}
	tailFrags, err := projectConversationContext(agentchat.AgentContextPreparation{ModelContext: agentcontext.ModelContextResult{
		Messages: []*agentschema.Message{agentschema.UserMessage("rendered current request"), state, comp},
	}}, req, agentcontext.DefaultBudget())
	if err != nil || len(tailFrags) != 1 || tailFrags[0].Content != "rendered current request" {
		t.Fatalf("tail projection failed: %#v err=%v", tailFrags, err)
	}
	if _, err := projectConversationContext(agentchat.AgentContextPreparation{ModelContext: agentcontext.ModelContextResult{Messages: []*agentschema.Message{state, comp}}}, req, agentcontext.DefaultBudget()); err == nil {
		t.Fatal("expected error without user message")
	}

	// 3. Shared preparation across canonical/context, same-cycle compaction rematerialization, and projected output.
	bConv, committer := &stubConversation{}, &probeCommitter{}
	boundary, err := NewConversationBoundary(ConversationBoundaryConfig{
		Conversation: bConv, Request: agentchat.ChatRequest{Message: "raw"},
		Options: agentrun.Options{AgentKind: agentrun.AgentKindIDE, Workspace: "/book"},
		ContextIdentity: agentschema.CapabilityIdentity{Kind: "ctx.b", Version: 1},
		CanonicalIdentity: agentschema.CapabilityIdentity{Kind: "can.b", Version: 1},
		Committer: committer,
		ProjectOutput: func(out agentcanonical.OutputCommitRequest) (*agentschema.Message, *agentcanonical.OutputProjection) {
			p := out.Message.Clone()
			p.Content = "projected"
			return p, &agentcanonical.OutputProjection{Content: p.Content}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	run := agentschema.RunView{ID: "run-1", CommandID: "cmd-1", Cycle: 1}
	inID := agentcanonical.CommitIdentity{CommandID: run.CommandID, RunID: run.ID, Cycle: run.Cycle, Stage: agentcanonical.CommitInput}
	if _, err := boundary.CanonicalAdapter().MaterializeInput(context.Background(), agentcanonical.InputCommitRequest{Identity: inID, Hash: "h-in", Input: agent.Text("raw")}); err != nil {
		t.Fatal(err)
	}
	ctxReq := sdkcontext.ContextRequest{Run: run, Input: agent.Text("raw")}
	if _, err := boundary.ContextSource().Materialize(context.Background(), ctxReq); err != nil {
		t.Fatal(err)
	}
	if bConv.assemblies != 1 {
		t.Fatalf("assemblies=%d want 1", bConv.assemblies)
	}
	ctxReq.Compaction = &agentcompaction.CompactionState{ID: "cp-1", Revision: 1, Summary: "s", SourceMessageCount: 1}
	if _, err := boundary.ContextSource().Materialize(context.Background(), ctxReq); err != nil || bConv.assemblies != 2 {
		t.Fatalf("same-cycle compaction assemblies=%d err=%v", bConv.assemblies, err)
	}
	outID := inID
	outID.Stage = agentcanonical.CommitOutput
	receipt, err := boundary.CanonicalAdapter().CommitOutput(context.Background(), agentcanonical.OutputCommitRequest{Identity: outID, Hash: "h-out", Message: *agentschema.AssistantMessage("", nil)})
	if err != nil || bConv.assemblies != 2 || committer.outputReq.Message.Content != "projected" || committer.outputReq.Hash != "h-out" || receipt.Transcript == nil || receipt.Transcript.Content != "projected" {
		t.Fatalf("commit output failed: receipt=%#v req=%#v err=%v", receipt, committer.outputReq, err)
	}
}

func TestSessionConversationCommitterIdempotency(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sess, err := store.GetOrCreate("public-boundary")
	if err != nil {
		t.Fatal(err)
	}
	opts := agentrun.Options{AgentKind: agentrun.AgentKindIDE, SessionID: sess.ID, Workspace: "/book", RootAgentName: "DenovaAgent"}
	conv := agentconversation.NewSessionConversationForAgent(sess, nil, opts.AgentKind)
	inputCallbacks := 0
	var gotMsgID, gotRunID string
	var gotCycle int
	att := agentschema.Attachment{ID: "att_0123456789abcdef0123456789abcdef", Name: "ref.png", MediaType: "image/png", Size: 8, Path: "/state/ref.png", SHA256: "digest"}
	chatReq := agentchat.ChatRequest{CommandID: "cmd-1", Message: "first request", AttachedFiles: []agentschema.Attachment{att}}
	committer, err := NewSessionConversationCommitter(SessionCommitterConfig{
		Conversation: conv, Session: sess, Options: opts, Request: chatReq,
		InputEffect:       agentrun.InputCommitEffectFuncs{ApplyFunc: func(context.Context, agentrun.InputCommitEffectRequest) error { inputCallbacks++; return nil }},
		OnOutputCommitted: func(m, r string, c int) { gotMsgID, gotRunID, gotCycle = m, r, c },
	})
	if err != nil {
		t.Fatal(err)
	}
	boundary, err := NewConversationBoundary(ConversationBoundaryConfig{
		Conversation: conv, Request: chatReq, Options: opts,
		ContextIdentity:   agentschema.CapabilityIdentity{Kind: "ctx.s", Version: 1},
		CanonicalIdentity: agentschema.CapabilityIdentity{Kind: "can.s", Version: 1},
		Committer:         committer,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := agentcanonical.CommitIdentity{CommandID: "cmd-1", RunID: "run-1", Cycle: 1, Stage: agentcanonical.CommitInput}
	in := agent.Input{Text: "first request", Attachments: []agentschema.Attachment{att}}
	r1, err := boundary.CanonicalAdapter().MaterializeInput(context.Background(), agentcanonical.InputCommitRequest{Identity: id, Hash: "h1", Input: in})
	r2, err2 := boundary.CanonicalAdapter().MaterializeInput(context.Background(), agentcanonical.InputCommitRequest{Identity: id, Hash: "h1", Input: in})
	if err != nil || err2 != nil || r1.Revision == "" || r1.Revision != r2.Revision || inputCallbacks != 1 {
		t.Fatalf("input idempotency failed: r1=%#v r2=%#v cb=%d err=%v/%v", r1, r2, inputCallbacks, err, err2)
	}
	id.Stage = agentcanonical.CommitOutput
	if outR, err := boundary.CanonicalAdapter().CommitOutput(context.Background(), agentcanonical.OutputCommitRequest{Identity: id, Hash: "h2", Message: *agentschema.AssistantMessage("answer", nil)}); err != nil || outR.Revision == "" {
		t.Fatalf("output commit failed: %#v err=%v", outR, err)
	}
	hist := sess.History()
	if len(hist) != 2 || hist[0].Content != "first request" || hist[1].Content != "answer" || !hist[1].Canonical || gotMsgID != hist[1].ID || gotRunID != "run-1" || gotCycle != 1 {
		t.Fatalf("history=%#v cb=(%s,%s,%d)", hist, gotMsgID, gotRunID, gotCycle)
	}
}

func TestProjectInstructionsContextSource(t *testing.T) {
	ws := t.TempDir()
	state := book.NewState(ws)
	src, err := NewProjectInstructionsContextSource(&config.Config{ProjectID: "p1", Workspace: ws}, config.AgentKindIDE, state)
	if err != nil {
		t.Fatal(err)
	}
	if frags, err := src.Materialize(context.Background(), sdkcontext.ContextRequest{}); err != nil || len(frags) != 0 {
		t.Fatalf("empty workspace frags=%#v err=%v", frags, err)
	}
	_ = os.WriteFile(filepath.Join(ws, book.AgentInstructionsFileName), []byte("Run tests."), 0o644)
	_ = os.WriteFile(filepath.Join(ws, book.CreatorFileName), []byte("Third-person."), 0o644)
	frags, err := src.Materialize(context.Background(), sdkcontext.ContextRequest{})
	if err != nil || len(frags) != 2 || !StandingProjectInstructions(frags[0]) || !StandingProjectInstructions(frags[1]) {
		t.Fatalf("frags=%#v err=%v", frags, err)
	}
	_ = os.WriteFile(filepath.Join(ws, book.CreatorFileName), []byte("First-person."), 0o644)
	next, err := src.Materialize(context.Background(), sdkcontext.ContextRequest{})
	if err != nil || next[0] != frags[0] || next[1].Revision == frags[1].Revision || !strings.Contains(next[1].Content, "First-person.") {
		t.Fatalf("live refresh failed: %#v", next)
	}
	// Identity uses ProjectID, not runtime root, and reflects hard limit changes.
	ws2 := t.TempDir()
	moved, _ := NewProjectInstructionsContextSource(&config.Config{ProjectID: "p1", Workspace: ws2}, config.AgentKindIDE, book.NewState(ws2))
	other, _ := NewProjectInstructionsContextSource(&config.Config{ProjectID: "p2", Workspace: ws2}, config.AgentKindIDE, book.NewState(ws2))
	limit := 16
	tight, _ := NewProjectInstructionsContextSource(&config.Config{ProjectID: "p1", Workspace: ws, AgentContexts: config.AgentContextSettings{IDE: config.AgentContextOverride{MaxFragmentBytes: &limit}}}, config.AgentKindIDE, state)
	if src.Identity() != moved.Identity() || src.Identity() == other.Identity() || src.Identity() == tight.Identity() {
		t.Fatal("project instruction identity contract broken")
	}
	if _, err := tight.Materialize(context.Background(), sdkcontext.ContextRequest{}); err == nil || !strings.Contains(err.Error(), "project instruction limit") {
		t.Fatalf("expected oversize error, got %v", err)
	}
	if StandingProjectInstructions(agentschema.ContextFragment{Resource: "setting/progress.md", Stability: agentschema.ContextStablePrefix, Placement: agentschema.ContextLeadingMessage}) {
		t.Fatal("non-root file marked standing")
	}
}
