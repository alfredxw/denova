package chat

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"denova/config"
	agentcontext "denova/internal/agents/context"
	agentconversation "denova/internal/agents/conversation"
	"denova/internal/agents/prompts"
	agentreview "denova/internal/agents/review"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	novaskills "denova/internal/agents/skills"
	"denova/internal/book"
	"denova/internal/book/lore"

	"github.com/alfredxw/denova/agent"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

type stubTurnConv struct {
	budget      agentcontext.Budget
	invocations []novaskills.Invocation
}

func (c stubTurnConv) ResolveExplicitSkills(context.Context, string) ([]novaskills.Invocation, error) {
	return append([]novaskills.Invocation(nil), c.invocations...), nil
}
func (stubTurnConv) AssembleModelContext(ctx context.Context, _ string, in agentcontext.ModelContextInput) (agentcontext.ModelContextResult, error) {
	assembled, err := agentcontext.NewAssembler(in.Budget).Assemble(ctx, agentcontext.AssembleRequest{
		Messages: []*agentschema.Message{agentschema.UserMessage(in.UserMessage)}, Fragments: in.Fragments,
	})
	return agentcontext.ModelContextResult{Messages: assembled.Messages, Context: assembled}, err
}
func (stubTurnConv) AppendAssistant(string) error                 { return nil }
func (stubTurnConv) MarkInterrupted(string, string, string) error { return nil }
func (stubTurnConv) PendingInterruption() *session.Interruption   { return nil }
func (stubTurnConv) ResolveInterruption(string) error             { return nil }
func (c stubTurnConv) ModelContextBudget() agentcontext.Budget    { return c.budget }

func fixedTurnEnv(ws string) turnRuntimeEnvironment {
	return turnRuntimeEnvironment{CapturedAt: time.Date(2026, 7, 24, 7, 30, 20, 0, time.UTC), Workspace: ws}
}

func lastUserText(t *testing.T, msgs []*agentschema.Message) string {
	t.Helper()
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i] != nil && msgs[i].Role == agentschema.User {
			return msgs[i].Content
		}
	}
	t.Fatal("no user message in assembled context")
	return ""
}

func TestTurnContextProjectionFragmentsReferencesAndLimits(t *testing.T) {
	ws := t.TempDir()
	_ = os.MkdirAll(filepath.Join(ws, "references"), 0o755)
	_ = os.MkdirAll(filepath.Join(ws, "chapters"), 0o755)
	_ = os.WriteFile(filepath.Join(ws, "references", "voice.md"), []byte("reference body"), 0o644)
	_ = os.WriteFile(filepath.Join(ws, "chapters", "ch01.md"), []byte("第一章正文"), 0o644)
	_, _ = lore.NewStore(ws).Create(lore.ItemInput{ID: "hero", Type: "character", Name: "Hero", Content: "lore body"})
	svc := book.NewService(ws)

	// 1. All explicit turn sources become auditable fragments and keep user request last.
	turn, err := prepareTurnContext(context.Background(), turnContextPreparationInput{
		Conversation: stubTurnConv{budget: agentcontext.DefaultBudget()},
		BookService:  svc,
		Environment:  fixedTurnEnv(ws),
		Request: ChatRequest{
			Message: "Revise the scene", PlanMode: true, WritingSkill: "novel-standard",
			References:     []string{"references/voice.md", "chapters/ch01.md", "chapters/ch01.md", "chapters/missing.md"},
			LoreReferences: []string{"hero"},
			Selections:     []TextSelectionRef{{FileName: "chapter.md", StartLine: 2, EndLine: 4, Content: "selected body"}},
			StyleScenes:    []string{" 激烈打斗 ", "悬疑推理", "激烈打斗", ""},
			ImagePresetID:  "realistic",
			ImagePreset:    ImagePresetContext{ID: "realistic", Name: "写实", ToolRequestPrompt: "真实光影"},
			ResolvedReviewFeedback: agentreview.Context{{ID: "c1", Body: "review body"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := lastUserText(t, turn.ModelContext.Messages)
	for _, want := range []string{
		"[Plan Mode]", "<proposed_plan>", "[Context Boundary]", "reference body", "第一章正文",
		"Read failed:", "lore body", "selected body", "review body", "novel-standard",
		"激烈打斗, 悬疑推理", "# Current User Request (Highest Priority)",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("assembled input missing %q", want)
		}
	}
	if !strings.HasSuffix(strings.TrimSpace(got), "Revise the scene") || strings.Count(got, "# @chapters/ch01.md") != 1 ||
		strings.Contains(got, "真实光影") || strings.Contains(got, "<plan_questions>...") {
		t.Fatalf("unexpected assembled output:\n%s", got)
	}

	// 2. Lore item tool result parser & explicit resume detection.
	itemIDs, deletedIDs := parseWriteLoreItemsToolResult("write_lore_items", "item_ids: [\"a\",\"b\"]\ndeleted_ids: [\"c\"]")
	if strings.Join(itemIDs, ",") != "a,b" || strings.Join(deletedIDs, ",") != "c" {
		t.Fatalf("lore parse failed: %v / %v", itemIDs, deletedIDs)
	}
	if !shouldResumeInterruptedRequest("继续") || !shouldResumeInterruptedRequest("继续刚才的任务") || shouldResumeInterruptedRequest("写下一章") {
		t.Fatal("resume detection mismatch")
	}

	// 3. Interruption resume & stale rejection + durable cycle clock vs structural preparation.
	pend := &session.Interruption{ID: "int-7", Status: session.InterruptionPending, UserMessage: "Draft ending", AssistantContent: "Door opened", Reason: agentrun.AbortReasonUserRequested}
	resumed, err := prepareTurnContext(context.Background(), turnContextPreparationInput{
		Conversation: stubTurnConv{budget: agentcontext.DefaultBudget()}, Request: ChatRequest{Message: "Continue.", ResumeInterruptionID: "int-7"},
		PendingInterruption: pend, Environment: fixedTurnEnv(""),
	})
	if err != nil || resumed.ResumeInterruption == nil || !strings.Contains(lastUserText(t, resumed.ModelContext.Messages), "[Interrupted Run Recovery]") {
		t.Fatalf("interruption resume failed: err=%v", err)
	}
	if _, err := prepareTurnContext(context.Background(), turnContextPreparationInput{
		Conversation: stubTurnConv{budget: agentcontext.DefaultBudget()}, Request: ChatRequest{Message: "Continue.", ResumeInterruptionID: "stale"},
		PendingInterruption: pend, Environment: fixedTurnEnv(""),
	}); !errors.Is(err, ErrInterruptionNotPending) {
		t.Fatalf("expected ErrInterruptionNotPending, got %v", err)
	}
	startedAt := time.Date(2026, 8, 13, 9, 45, 30, 0, time.FixedZone("UTC+08:00", 8*3600))
	pReal, _ := PrepareAgentContext(context.Background(), stubTurnConv{budget: agentcontext.DefaultBudget()}, ChatRequest{Message: "继续"}, nil, "/ws", startedAt)
	pStruct, _ := PrepareAgentContext(context.Background(), stubTurnConv{budget: agentcontext.DefaultBudget()}, ChatRequest{Message: "compact"}, nil, "/ws", time.Time{})
	if !strings.Contains(lastUserText(t, pReal.ModelContext.Messages), "Captured at: 2026-08-13T09:45:30+08:00") ||
		strings.Contains(lastUserText(t, pStruct.ModelContext.Messages), "Captured at:") {
		t.Fatal("durable cycle clock vs structural preparation mismatch")
	}

	// 4. Reference file byte limits (>128KB intact; UTF-8 safe fenced truncation when over budget).
	if ReferenceFileByteLimit <= 128<<10 {
		t.Fatalf("ReferenceFileByteLimit=%d <= 128KiB", ReferenceFileByteLimit)
	}
	largeBody := strings.Repeat("x", 96<<10)
	_ = os.WriteFile(filepath.Join(ws, "references", "large.md"), []byte(largeBody), 0o644)
	tLarge, _ := prepareTurnContext(context.Background(), turnContextPreparationInput{
		Conversation: stubTurnConv{budget: agentcontext.DefaultBudget()}, BookService: svc, Environment: fixedTurnEnv(ws),
		Request: ChatRequest{Message: "参考", References: []string{"references/large.md"}},
	})
	if m := lastUserText(t, tLarge.ModelContext.Messages); !strings.Contains(m, largeBody) || strings.Contains(m, "Content truncated") {
		t.Fatal("96KB reference should remain intact")
	}
	_ = os.WriteFile(filepath.Join(ws, "references", "over.md"), []byte(strings.Repeat("边界内容", 256)), 0o644)
	tight := agentcontext.DefaultBudget()
	tight.MaxFragmentBytes, tight.MaxTotalBytes = 257, 8<<10
	tOver, _ := prepareTurnContext(context.Background(), turnContextPreparationInput{
		Conversation: stubTurnConv{budget: tight}, BookService: svc, Environment: fixedTurnEnv(ws),
		Request: ChatRequest{Message: "参考", References: []string{"references/over.md"}},
	})
	if m := lastUserText(t, tOver.ModelContext.Messages); !strings.Contains(m, "Content truncated;") || strings.Count(m, "```") != 2 || strings.ContainsRune(m, '\uFFFD') {
		t.Fatalf("truncated reference invalid:\n%s", m)
	}

	// 5. Explicit skills fail closed on tight budget and match between runtime & context analysis.
	smallBudget := agentcontext.DefaultBudget()
	smallBudget.MaxTotalBytes = 1024
	if _, err := prepareTurnContext(context.Background(), turnContextPreparationInput{
		Conversation: stubTurnConv{budget: smallBudget, invocations: []novaskills.Invocation{{Name: "alpha", Instructions: strings.Repeat("A ", 200)}}},
		Request:      ChatRequest{Message: "/alpha"},
	}); err == nil || !strings.Contains(err.Error(), "source=turn.skill.explicit") {
		t.Fatalf("expected explicit skill budget error, got %v", err)
	}
	skConv := stubTurnConv{budget: agentcontext.DefaultBudget(), invocations: []novaskills.Invocation{{Name: "alpha", Instructions: "# Skill: alpha\nALPHA_BODY"}}}
	skPrep, err := prepareTurnContext(context.Background(), turnContextPreparationInput{Conversation: skConv, Request: ChatRequest{Message: "/alpha"}})
	if err != nil {
		t.Fatal(err)
	}
	comp, _ := prompts.ComposeInstruction(&config.Config{}, nil, prompts.IDEStoryTeller{})
	analysis, err := BuildInspectedContextAnalysis(&config.Config{}, config.AgentKindIDE, "ide", comp, agent.Inspection{
		ModelRequest: agentmodel.ModelRequestInspection{Messages: append([]*agentschema.Message{agentschema.SystemMessage(comp.Instruction())}, skPrep.ModelContext.Messages...)},
	})
	if err != nil || !strings.Contains(analysis.ContextMessages[len(analysis.ContextMessages)-1].Content, "ALPHA_BODY") {
		t.Fatalf("explicit skill missing from analysis: err=%v", err)
	}
}

func TestSessionConversationTurnAssemblyAndCommitInvariants(t *testing.T) {
	// 1. Pure preparation + user references + budget enforcement + commit only persists raw message.
	_, sess := newChatTestSession(t, "turn-budget")
	maxFrag, maxTotal := 256, 4096
	cfg := &config.Config{AgentContexts: config.AgentContextSettings{IDE: config.AgentContextOverride{MaxFragmentBytes: &maxFrag, MaxTotalInjectedBytes: &maxTotal}}}
	conv := agentconversation.NewSessionConversationForAgentWithRuntimeContexts(sess, cfg, config.AgentKindIDE, "Stable", strings.Repeat("s-", 20), "Dynamic", strings.Repeat("d-", 80))
	conv.BindAgentCycleIdentity(agentrun.CycleIdentity{CommandID: "c1", OperationID: "o1", Cycle: 1})
	prep, err := prepareTurnContext(context.Background(), turnContextPreparationInput{
		Conversation: conv, Environment: fixedTurnEnv(""), Request: ChatRequest{Message: "修改这一章", References: []string{"chapters/ch01.md"}},
	})
	if err != nil || sess.MessageCountTotal() != 0 || prep.ModelContext.Context.InjectedBytes > maxTotal {
		t.Fatalf("pure prep failed: count=%d err=%v", sess.MessageCountTotal(), err)
	}
	if err := agentcontext.CommitModelInput(context.Background(), conv, prep.OriginalMessage, prep.ModelContext); err != nil {
		t.Fatal(err)
	}
	vis := sess.History()
	if len(vis) != 1 || vis[0].Content != "修改这一章" || len(vis[0].UserReferences) != 1 || vis[0].UserReferences[0].Label != "chapters/ch01.md" {
		t.Fatalf("committed history mismatch: %#v", vis)
	}

	// 2. Rejects truncated stable Lore; reuses materialized input once; CAS rejects stale snapshot; fails closed without identity.
	_, sLore := newChatTestSession(t, "lore-trunc")
	cLore := agentconversation.NewSessionConversationForAgentWithRuntimeContexts(sLore, &config.Config{Language: "en-US"}, config.AgentKindIDE, "Lore", strings.Repeat("canon ", 100), "", "")
	if _, err := cLore.AssembleModelContext(context.Background(), "go", agentcontext.ModelContextInput{UserMessage: "go", Budget: agentcontext.Budget{MaxFragmentBytes: 128}}); err == nil || !strings.Contains(err.Error(), "will not be truncated") {
		t.Fatalf("expected complete-Lore budget error, got %v", err)
	}

	_, sMat := newChatTestSession(t, "materialized")
	id := agentrun.CycleIdentity{CommandID: "mc", OperationID: "mo", Cycle: 1}
	att := agentschema.Attachment{ID: "att_0123456789abcdef0123456789abcdef", Name: "ref.png", MediaType: "image/png", Size: 8, Path: "/s/ref.png", SHA256: "d"}
	intent, _ := session.NewDomainCommitIntent(session.DomainCommitIdentity{CommandID: "mc", OperationID: "mo", Cycle: 1}, agentschema.UserMessageWithAttachments("继续写", []agentschema.Attachment{att}), session.MessageMetadata{AgentKind: config.AgentKindIDE})
	_, _ = sMat.CommitDomainMessage(intent)
	cMat := agentconversation.NewSessionConversationForAgent(sMat, &config.Config{}, config.AgentKindIDE)
	cMat.BindAgentCycleIdentity(id)
	assembled, err := cMat.AssembleModelContext(context.Background(), "继续写", agentcontext.ModelContextInput{
		UserMessage: "继续写", Attachments: []agentschema.Attachment{att}, Budget: cMat.ModelContextBudget(),
		Fragments: []agentcontext.Fragment{{ID: "sel", Source: "editor.selection", Title: "选区", Purpose: "edit", Content: "第一段", Placement: agentcontext.PlacementFinalUserPrefix, Included: true}},
	})
	if err != nil || len(assembled.Messages) != 1 || len(assembled.Messages[0].Attachments) != 1 || assembled.Messages[0].Content == "继续写" {
		t.Fatalf("materialized reuse failed: %#v err=%v", assembled.Messages, err)
	}
	if err := agentcontext.CommitModelInput(context.Background(), cMat, "other", assembled); err != nil || len(sMat.History()) != 1 {
		t.Fatalf("materialized commit duplicated input: err=%v hist=%#v", err, sMat.History())
	}

	_, sCAS := newChatTestSession(t, "cas")
	cCAS := agentconversation.NewSessionConversationForAgent(sCAS, &config.Config{}, config.AgentKindIDE)
	cCAS.BindAgentCycleIdentity(id)
	stale, _ := cCAS.AssembleModelContext(context.Background(), "stale", agentcontext.ModelContextInput{UserMessage: "stale", Budget: cCAS.ModelContextBudget()})
	_ = sCAS.AppendContextMessage(agentschema.UserMessage("concurrent"))
	if err := agentcontext.CommitModelInput(context.Background(), cCAS, "stale", stale); !errors.Is(err, session.ErrContextRevisionConflict) {
		t.Fatalf("expected ErrContextRevisionConflict, got %v", err)
	}

	_, sNoID := newChatTestSession(t, "no-id")
	cNoID := agentconversation.NewSessionConversationForAgent(sNoID, &config.Config{}, config.AgentKindIDE)
	noIDRes, _ := cNoID.AssembleModelContext(context.Background(), "analysis", agentcontext.ModelContextInput{UserMessage: "analysis", Budget: cNoID.ModelContextBudget()})
	if err := agentcontext.CommitModelInput(context.Background(), cNoID, "analysis", noIDRes); !errors.Is(err, agentconversation.ErrMissingAgentCycleIdentity) {
		t.Fatalf("expected ErrMissingAgentCycleIdentity, got %v", err)
	}
}
