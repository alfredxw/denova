package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
)

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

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
func (*stubConversation) AppendAssistant(string) error                       { return nil }
func (*stubConversation) MarkInterrupted(string, string, string) error       { return nil }
func (*stubConversation) PendingInterruption() *session.Interruption         { return nil }
func (*stubConversation) ResolveInterruption(string) error                   { return nil }
func (c *stubConversation) BindAgentCycleIdentity(id agentrun.CycleIdentity) { c.cycle = id }
func (c *stubConversation) BindAgentKind(k string)                           { c.kind = k }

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

func TestConversationBoundaryAndProjectInstructions(t *testing.T) {
	ctx := context.Background()
	// 1. Cycle binding, inexact cycle rejection, OnPrepared, same-cycle compaction rematerialization, projected output.
	bConv, committer, preparedCalled := &stubConversation{}, &probeCommitter{}, false
	boundary := must(NewConversationBoundary(ConversationBoundaryConfig{
		Conversation: bConv, Request: agentchat.ChatRequest{Message: "raw"},
		Options:           agentrun.Options{AgentKind: agentrun.AgentKindIDE, Workspace: "/book"},
		ContextIdentity:   agentschema.CapabilityIdentity{Kind: "ctx.b", Version: 1},
		CanonicalIdentity: agentschema.CapabilityIdentity{Kind: "can.b", Version: 1},
		Committer:         committer,
		OnPrepared:        func(agentchat.AgentContextPreparation) { preparedCalled = true },
		ProjectOutput: func(out agentcanonical.OutputCommitRequest) (*agentschema.Message, *agentcanonical.OutputProjection) {
			p := out.Message.Clone()
			p.Content = "projected"
			return p, &agentcanonical.OutputProjection{Content: p.Content}
		},
	}))(t)
	if _, err := boundary.ContextSource().Materialize(ctx, sdkcontext.ContextRequest{Run: agentschema.RunView{ID: "run-1", Cycle: 1}}); err == nil || !strings.Contains(err.Error(), "exact Agent cycle identity") {
		t.Fatalf("expected inexact cycle error, got %v", err)
	}
	run := agentschema.RunView{ID: "run-1", CommandID: "cmd-1", Cycle: 2}
	inID := agentcanonical.CommitIdentity{CommandID: run.CommandID, RunID: run.ID, Cycle: run.Cycle, Stage: agentcanonical.CommitInput}
	must(boundary.CanonicalAdapter().MaterializeInput(ctx, agentcanonical.InputCommitRequest{Identity: inID, Hash: "h-in", Input: agent.Text("raw")}))(t)
	ctxReq := sdkcontext.ContextRequest{Run: run, Input: agent.Text("raw")}
	if frags := must(boundary.ContextSource().Materialize(ctx, ctxReq))(t); bConv.cycle.CommandID != "cmd-1" || bConv.kind != agentrun.AgentKindIDE || !preparedCalled || bConv.assemblies != 1 ||
		len(frags) != 3 || !strings.Contains(frags[0].Content, "stable body") || frags[1].Placement != agentschema.ContextAuditOnly || frags[2].Placement != agentschema.ContextFinalUserMessage {
		t.Fatalf("materialize failed: frags=%#v assemblies=%d", frags, bConv.assemblies)
	}
	ctxReq.Compaction = &agentcompaction.CompactionState{ID: "cp-1", Revision: 1, Summary: "s", SourceMessageCount: 1}
	if must(boundary.ContextSource().Materialize(ctx, ctxReq))(t); bConv.assemblies != 2 {
		t.Fatalf("same-cycle compaction assemblies=%d", bConv.assemblies)
	}
	outID := inID
	outID.Stage = agentcanonical.CommitOutput
	if receipt := must(boundary.CanonicalAdapter().CommitOutput(ctx, agentcanonical.OutputCommitRequest{Identity: outID, Hash: "h-out", Message: *agentschema.AssistantMessage("", nil)}))(t); bConv.assemblies != 2 || committer.outputReq.Message.Content != "projected" || committer.outputReq.Hash != "h-out" || receipt.Transcript == nil || receipt.Transcript.Content != "projected" {
		t.Fatalf("commit output failed: receipt=%#v req=%#v", receipt, committer.outputReq)
	}

	// 2. Selects user request before protocol tail.
	state, comp := agentschema.UserMessage("workspace state"), agentschema.UserMessage("done")
	state.Extra = map[string]any{"agent.context_state": "v1"}
	comp.TaskCompletion = &agentschema.TaskCompletionMessageMeta{CompletionID: "c1", Author: "a", Recipient: "b"}
	req := sdkcontext.ContextRequest{Run: agentschema.RunView{ID: "r1", CommandID: "c1", Cycle: 1}}
	if tail := must(projectConversationContext(agentchat.AgentContextPreparation{ModelContext: agentcontext.ModelContextResult{
		Messages: []*agentschema.Message{agentschema.UserMessage("rendered current request"), state, comp},
	}}, req, agentcontext.DefaultBudget()))(t); len(tail) != 1 || tail[0].Content != "rendered current request" {
		t.Fatalf("tail projection failed: %#v", tail)
	}
	if _, err := projectConversationContext(agentchat.AgentContextPreparation{ModelContext: agentcontext.ModelContextResult{Messages: []*agentschema.Message{state, comp}}}, req, agentcontext.DefaultBudget()); err == nil {
		t.Fatal("expected error without user message")
	}

	// 3. SessionConversationCommitter idempotency and canonical history persistence.
	store := must(session.NewStore(t.TempDir()))(t)
	defer store.Close()
	sess := must(store.GetOrCreate("public-boundary"))(t)
	opts := agentrun.Options{AgentKind: agentrun.AgentKindIDE, SessionID: sess.ID, Workspace: "/book", RootAgentName: "DenovaAgent"}
	conv := agentconversation.NewSessionConversationForAgent(sess, nil, opts.AgentKind)
	inputCallbacks, gotMsgID, gotRunID, gotCycle := 0, "", "", 0
	att := agentschema.Attachment{ID: "att_0123456789abcdef0123456789abcdef", Name: "ref.png", MediaType: "image/png", Size: 8, Path: "/state/ref.png", SHA256: "digest"}
	chatReq := agentchat.ChatRequest{CommandID: "cmd-1", Message: "first request", AttachedFiles: []agentschema.Attachment{att}}
	cm := must(NewSessionConversationCommitter(SessionCommitterConfig{
		Conversation: conv, Session: sess, Options: opts, Request: chatReq,
		InputEffect:       agentrun.InputCommitEffectFuncs{ApplyFunc: func(context.Context, agentrun.InputCommitEffectRequest) error { inputCallbacks++; return nil }},
		OnOutputCommitted: func(m, r string, c int) { gotMsgID, gotRunID, gotCycle = m, r, c },
	}))(t)
	sb := must(NewConversationBoundary(ConversationBoundaryConfig{
		Conversation: conv, Request: chatReq, Options: opts, Committer: cm,
		ContextIdentity:   agentschema.CapabilityIdentity{Kind: "ctx.s", Version: 1},
		CanonicalIdentity: agentschema.CapabilityIdentity{Kind: "can.s", Version: 1},
	}))(t)
	id := agentcanonical.CommitIdentity{CommandID: "cmd-1", RunID: "run-1", Cycle: 1, Stage: agentcanonical.CommitInput}
	in := agent.Input{Text: "first request", Attachments: []agentschema.Attachment{att}}
	r1 := must(sb.CanonicalAdapter().MaterializeInput(ctx, agentcanonical.InputCommitRequest{Identity: id, Hash: "h1", Input: in}))(t)
	r2 := must(sb.CanonicalAdapter().MaterializeInput(ctx, agentcanonical.InputCommitRequest{Identity: id, Hash: "h1", Input: in}))(t)
	if r1.Revision == "" || r1.Revision != r2.Revision || inputCallbacks != 1 {
		t.Fatalf("input idempotency failed: r1=%#v r2=%#v cb=%d", r1, r2, inputCallbacks)
	}
	id.Stage = agentcanonical.CommitOutput
	if outR := must(sb.CanonicalAdapter().CommitOutput(ctx, agentcanonical.OutputCommitRequest{Identity: id, Hash: "h2", Message: *agentschema.AssistantMessage("answer", nil)}))(t); outR.Revision == "" {
		t.Fatalf("output commit failed: %#v", outR)
	}
	if hist := sess.History(); len(hist) != 2 || hist[0].Content != "first request" || hist[1].Content != "answer" || !hist[1].Canonical || gotMsgID != hist[1].ID || gotRunID != "run-1" || gotCycle != 1 {
		t.Fatalf("history=%#v cb=(%s,%s,%d)", hist, gotMsgID, gotRunID, gotCycle)
	}

	// 4. Project instructions context source: empty, live refresh, portable identity, limit enforcement.
	ws, ws2, limit := t.TempDir(), t.TempDir(), 16
	bState := book.NewState(ws)
	src := must(NewProjectInstructionsContextSource(&config.Config{ProjectID: "p1", Workspace: ws}, config.AgentKindIDE, bState))(t)
	if fs := must(src.Materialize(ctx, sdkcontext.ContextRequest{}))(t); len(fs) != 0 {
		t.Fatalf("empty workspace frags=%#v", fs)
	}
	_ = os.WriteFile(filepath.Join(ws, book.AgentInstructionsFileName), []byte("Run tests."), 0o644)
	_ = os.WriteFile(filepath.Join(ws, book.CreatorFileName), []byte("Third-person."), 0o644)
	pFrags := must(src.Materialize(ctx, sdkcontext.ContextRequest{}))(t)
	if len(pFrags) != 2 || !StandingProjectInstructions(pFrags[0]) || !StandingProjectInstructions(pFrags[1]) {
		t.Fatalf("frags=%#v", pFrags)
	}
	_ = os.WriteFile(filepath.Join(ws, book.CreatorFileName), []byte("First-person."), 0o644)
	if next := must(src.Materialize(ctx, sdkcontext.ContextRequest{}))(t); next[0] != pFrags[0] || next[1].Revision == pFrags[1].Revision || !strings.Contains(next[1].Content, "First-person.") {
		t.Fatalf("live refresh failed: %#v", next)
	}
	moved, _ := NewProjectInstructionsContextSource(&config.Config{ProjectID: "p1", Workspace: ws2}, config.AgentKindIDE, book.NewState(ws2))
	other, _ := NewProjectInstructionsContextSource(&config.Config{ProjectID: "p2", Workspace: ws2}, config.AgentKindIDE, book.NewState(ws2))
	tight, _ := NewProjectInstructionsContextSource(&config.Config{ProjectID: "p1", Workspace: ws, AgentContexts: config.AgentContextSettings{IDE: config.AgentContextOverride{MaxFragmentBytes: &limit}}}, config.AgentKindIDE, bState)
	if src.Identity() != moved.Identity() || src.Identity() == other.Identity() || src.Identity() == tight.Identity() {
		t.Fatal("project instruction identity contract broken")
	}
	if _, err := tight.Materialize(ctx, sdkcontext.ContextRequest{}); err == nil || !strings.Contains(err.Error(), "project instruction limit") {
		t.Fatalf("expected oversize error, got %v", err)
	}
	if StandingProjectInstructions(agentschema.ContextFragment{Resource: "setting/progress.md", Stability: agentschema.ContextStablePrefix, Placement: agentschema.ContextLeadingMessage}) {
		t.Fatal("non-root file marked standing")
	}
}

func TestDenovaPermissionPolicyEvaluateAndRemember(t *testing.T) {
	ctx, ws := context.Background(), t.TempDir()
	bashReq := func(args string, scope agenttool.ToolMutationScope) agentpermission.PermissionRequest {
		return agentpermission.PermissionRequest{
			Tool: "bash", Arguments: json.RawMessage(args),
			Descriptor: agenttool.ToolDescriptor{Source: agenttool.ToolSourceShell, MutationScope: scope, Recovery: agenttool.ToolRecoveryNonIdempotent},
		}
	}
	// Critical shell blocked even in FullAccess; trajectory read allowed; non-interactive blocks prompts.
	fullPol := must(NewPermissionPolicy(PermissionConfig{Mode: config.AgentApprovalFullAccess, Workspace: t.TempDir(), GOOS: "linux"}))(t)
	if d := must(fullPol.Evaluate(ctx, bashReq(`{"command":"rm -rf /"}`, agenttool.ToolMutationExternal)))(t); d.Kind != agentpermission.PermissionBlock {
		t.Fatalf("critical=%#v", d)
	}
	if d := must(fullPol.Evaluate(ctx, agentpermission.PermissionRequest{Tool: "read", Arguments: json.RawMessage(`{"path":"trajectory://index"}`)}))(t); d.Kind != agentpermission.PermissionAllow {
		t.Fatalf("trajectory=%#v", d)
	}
	nonIntPol := must(NewPermissionPolicy(PermissionConfig{Mode: config.AgentApprovalAsk, Workspace: t.TempDir(), GOOS: "linux", NonInteractive: true}))(t)
	if d := must(nonIntPol.Evaluate(ctx, bashReq(`{"command":"go test ./..."}`, agenttool.ToolMutationWorkspace)))(t); d.Kind != agentpermission.PermissionBlock || d.Details.CanRemember || d.Reason.Chinese == "" || d.Reason.English == "" {
		t.Fatalf("non-interactive=%#v", d)
	}

	// Remember persists rule, applies immediately, keeps identity stable across reopen.
	var durable []config.AgentApprovalRule
	load := func(context.Context) ([]config.AgentApprovalRule, error) {
		return append([]config.AgentApprovalRule(nil), durable...), nil
	}
	persist := func(_ context.Context, rule config.AgentApprovalRule) error {
		durable = config.NormalizeAgentApprovalRules(append(durable, rule))
		return nil
	}
	pol := must(NewPermissionPolicy(PermissionConfig{
		Mode: config.AgentApprovalAsk, ProjectID: "p1", Workspace: ws, GOOS: "linux",
		LoadRules: load, PersistRule: persist, clock: func() time.Time { return time.Unix(100, 0).UTC() },
	}))(t)
	req := bashReq(`{"command":"go test ./..."}`, agenttool.ToolMutationWorkspace)
	rememberReq := agentpermission.PermissionResolveRequest{Request: req, Resolution: agentinteraction.InteractionResolution{Permission: agentinteraction.PermissionRemember}}
	before := pol.Identity()
	if d := must(pol.Evaluate(ctx, req))(t); d.Kind != agentpermission.PermissionAsk || d.Reason.Chinese == "" || d.Reason.English == "" {
		t.Fatalf("initial=%#v", d)
	}
	if res := must(pol.Resolve(ctx, rememberReq))(t); !res.Allowed || !res.Remembered || len(durable) != 1 || durable[0].ToolName != "bash" || durable[0].ApprovedArgsHash == "" {
		t.Fatalf("resolved=%#v durable=%#v", res, durable)
	}
	if d := must(pol.Evaluate(ctx, req))(t); d.Kind != agentpermission.PermissionAllow || pol.Identity() != before {
		t.Fatalf("same-run=%#v", d)
	}
	reopened := must(NewPermissionPolicy(PermissionConfig{Mode: config.AgentApprovalAsk, ProjectID: "p1", Workspace: ws, GOOS: "linux", Rules: durable, LoadRules: load, PersistRule: persist}))(t)
	if d := must(reopened.Evaluate(ctx, req))(t); d.Kind != agentpermission.PermissionAllow || reopened.Identity() != before {
		t.Fatalf("reopened=%#v", d)
	}

	// Failed persist must not authorize; conflicting deterministic rule id rejected before persist.
	failPol := must(NewPermissionPolicy(PermissionConfig{Mode: config.AgentApprovalAsk, ProjectID: "p1", Workspace: ws, GOOS: "linux", PersistRule: func(context.Context, config.AgentApprovalRule) error { return errors.New("disk full") }}))(t)
	if _, err := failPol.Resolve(ctx, rememberReq); err == nil {
		t.Fatal("expected persist failure")
	}
	if d := must(failPol.Evaluate(ctx, req))(t); d.Kind != agentpermission.PermissionAsk {
		t.Fatalf("post-failure=%#v", d)
	}
	conflictRule, persisted := durable[0], false
	conflictRule.ProjectID = "other-project"
	conflictPol := must(NewPermissionPolicy(PermissionConfig{
		Mode: config.AgentApprovalAsk, ProjectID: "p1", Workspace: ws, GOOS: "linux",
		Rules: []config.AgentApprovalRule{conflictRule}, PersistRule: func(context.Context, config.AgentApprovalRule) error { persisted = true; return nil },
	}))(t)
	if _, err := conflictPol.Resolve(ctx, rememberReq); err == nil || persisted {
		t.Fatalf("conflict should fail before persist: persisted=%t err=%v", persisted, err)
	}
}
