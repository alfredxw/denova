package conversation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"denova/config"
	agentcontext "denova/internal/agents/context"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"

	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

var testCycleSeq atomic.Uint64

func newTestSession(t *testing.T, id string) (*session.Store, *session.Session) {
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
	return store, sess
}

func assembleAndCommit(conv *SessionConversation, orig, userMsg string, refs ...agentcontext.UserReference) ([]*agentschema.Message, error) {
	id := conv.agentCycleIdentitySnapshot()
	_, committed := conv.LastAgentCycleCommitReceipt(agentrun.DomainCommitInput)
	if !agentrun.ValidCycleIdentity(id) || committed {
		n := testCycleSeq.Add(1)
		conv.BindAgentCycleIdentity(agentrun.CycleIdentity{
			CommandID: agentrun.CommandID(fmt.Sprintf("cmd-%d", n)), OperationID: agentrun.OperationID(fmt.Sprintf("op-%d", n)), Cycle: 1,
		})
	}
	res, err := agentcontext.AssembleModelContext(context.Background(), conv, orig, agentcontext.ModelContextInput{
		UserMessage: userMsg, UserReferences: refs, Budget: agentcontext.ModelContextBudgetFor(conv),
	})
	if err == nil {
		err = agentcontext.CommitModelInput(context.Background(), conv, orig, res)
	}
	return res.Messages, err
}

func TestSessionConversationHistoryReferencesAndRuntimeContext(t *testing.T) {
	// 1. Raw history preserved + user references kept out of model content.
	_, sess := newTestSession(t, "default")
	for i := 1; i <= 4; i++ {
		_ = sess.Append(agentschema.UserMessage(fmt.Sprintf("user %d", i)))
		_ = sess.Append(agentschema.AssistantMessage(fmt.Sprintf("assistant %d", i), nil))
	}
	conv := NewSessionConversation(sess)
	hist, err := assembleAndCommit(conv, "user 5", "agent user 5",
		agentcontext.UserReference{Kind: "file", Label: "chapters/ch01.md"},
		agentcontext.UserReference{Kind: "review_comment", ID: "c1", Label: "setting/progress.md", Detail: "需要增加爽点"},
	)
	if err != nil || len(hist) != 9 || hist[0].Content != "user 1" || hist[8].Content != "agent user 5" {
		t.Fatalf("history mismatch: len=%d err=%v", len(hist), err)
	}
	vis := sess.History()
	if len(vis[len(vis)-1].UserReferences) != 2 || vis[len(vis)-1].UserReferences[1].Detail != "需要增加爽点" {
		t.Fatalf("user references lost: %#v", vis[len(vis)-1].UserReferences)
	}

	// 2. Stable + dynamic runtime contexts placed at leading message and final user prefix respectively.
	_, sess2 := newTestSession(t, "runtime-ctx")
	_ = sess2.Append(agentschema.UserMessage("旧用户请求"))
	_ = sess2.Append(agentschema.AssistantMessage("旧助手回复", nil))
	conv2 := NewSessionConversationForAgentWithRuntimeContexts(sess2, &config.Config{}, config.AgentKindIDE,
		"稳定作品上下文", "## 当前大纲\n\n主角进入废城。", "本轮动态作品状态", "## 当前进度\n\n刚抵达废城。")
	hist2, err := assembleAndCommit(conv2, "继续写", "继续写")
	if err != nil || len(hist2) != 4 || !strings.Contains(hist2[0].Content, "# 稳定作品上下文") ||
		hist2[1].Content != "旧用户请求" || hist2[2].Content != "旧助手回复" ||
		!strings.Contains(hist2[3].Content, "# 本轮动态作品状态") || !strings.HasSuffix(strings.TrimSpace(hist2[3].Content), "继续写") {
		t.Fatalf("stable/dynamic context mismatch: %#v err=%v", hist2, err)
	}
	if sum := conv2.ContextSourceSummary(); !strings.Contains(sum, `source="workspace.runtime.stable"`) || !strings.Contains(sum, `placement="leading_message"`) || !strings.Contains(sum, `source="workspace.runtime.dynamic"`) {
		t.Fatalf("context source summary=%s", sum)
	}
	frags := (&SessionConversation{stableContextTitle: "Stable", stableContext: "snap"}).runtimeContextFragments()
	if len(frags) != 1 || frags[0].Stability != agentschema.ContextStablePrefix || frags[0].Placement != agentcontext.PlacementLeadingMessage || frags[0].StateID != "" {
		t.Fatalf("unexpected stable fragment: %#v", frags)
	}

	// 3. Reserved session IDs.
	for _, id := range []string{"config-manager-agent", "config-manager-agent-automation-123"} {
		if !IsReservedSessionID(id) {
			t.Fatalf("expected reserved id: %s", id)
		}
	}
	if IsReservedSessionID("configuration-planning") {
		t.Fatal("ordinary session treated as reserved")
	}
}

func TestSessionConversationDomainCommitAndProviderContinuation(t *testing.T) {
	// 1. Rejects canonical writes without durable cycle identity.
	_, s1 := newTestSession(t, "missing-cycle")
	c1 := NewSessionConversation(s1)
	if err := c1.AppendAssistant("nope"); !errors.Is(err, ErrMissingAgentCycleIdentity) {
		t.Fatalf("got %v want ErrMissingAgentCycleIdentity", err)
	}
	if err := c1.AppendContextMessage(agentschema.ToolMessage(agentschema.TextToolResult("nope"), "call-1")); !errors.Is(err, ErrMissingAgentCycleIdentity) {
		t.Fatalf("got %v want ErrMissingAgentCycleIdentity", err)
	}
	if s1.MessageCountTotal() != 0 {
		t.Fatalf("unexpected writes: %d", s1.MessageCountTotal())
	}

	// 2. Stages assistant until authorized commit; discards on abort/failure.
	_, s2 := newTestSession(t, "staged")
	c2 := NewSessionConversation(s2)
	id := agentrun.CycleIdentity{CommandID: "cmd-1", OperationID: "op-1", Cycle: 1}
	c2.BindAgentCycleIdentity(id)
	if _, err := assembleAndCommit(c2, "user input", "user input"); err != nil {
		t.Fatal(err)
	}
	if err := c2.AppendAssistant("staged answer"); err != nil || s2.MessageCountTotal() != 1 {
		t.Fatalf("staging failed: count=%d err=%v", s2.MessageCountTotal(), err)
	}
	intent, ok, err := c2.PendingAgentCycleCommit(agentrun.DomainCommitOutput)
	if err != nil || !ok || intent.Identity != id || intent.Hash == "" {
		t.Fatalf("pending=%+v ok=%t err=%v", intent, ok, err)
	}
	if err := c2.CommitAgentCycle(context.Background(), agentrun.Outcome{Status: agentrun.OutcomeCompleted}); err != nil || s2.MessageCountTotal() != 2 {
		t.Fatalf("commit failed: count=%d err=%v", s2.MessageCountTotal(), err)
	}
	if r, ok := c2.LastAgentCycleCommitReceipt(agentrun.DomainCommitOutput); !ok || r.Hash != intent.Hash || r.Revision == "" {
		t.Fatalf("receipt=%+v ok=%t", r, ok)
	}

	for _, st := range []agentrun.OutcomeStatus{agentrun.OutcomeAborted, agentrun.OutcomeFailed} {
		_, sd := newTestSession(t, "discard-"+string(st))
		cd := NewSessionConversation(sd)
		cd.BindAgentCycleIdentity(id)
		_, _ = assembleAndCommit(cd, "u", "u")
		_ = cd.AppendAssistant("discard")
		if err := cd.CommitAgentCycle(context.Background(), agentrun.Outcome{Status: st}); err != nil || sd.MessageCountTotal() != 1 {
			t.Fatalf("discard %s failed: count=%d err=%v", st, sd.MessageCountTotal(), err)
		}
		if _, ok := cd.LastAgentCycleCommitReceipt(agentrun.DomainCommitOutput); ok {
			t.Fatalf("discard %s exposed receipt", st)
		}
	}

	// 3. Commits only provider continuation extra and survives store reopen.
	dir := t.TempDir()
	st3, _ := session.NewStore(dir)
	s3, _ := st3.GetOrCreate("cont")
	c3 := NewSessionConversation(s3)
	c3.BindAgentCycleIdentity(id)
	mcfg := providers.ModelConfig{Provider: providers.ProviderOpenAI, Protocol: providers.ProtocolOpenAIResponses, Model: "gpt-5", BaseURL: "https://api.openai.com/v1"}
	cont, err := providers.NewContinuation(mcfg, []any{map[string]any{"type": "reasoning", "encrypted_content": "enc"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = c3.AppendAssistantWithMetadata("final", "reasoning", session.MessageMetadata{ProviderContinuation: map[string]any{
		"request-id": "drop", providers.ExtraKeyContinuation: cont,
	}})
	if err := c3.CommitAgentCycle(context.Background(), agentrun.Outcome{Status: agentrun.OutcomeCompleted}); err != nil {
		t.Fatal(err)
	}
	_ = st3.Close()
	reopen, _ := session.NewStore(dir)
	defer reopen.Close()
	rs, _ := reopen.Get("cont")
	msgs := rs.GetEffectiveMessages()
	var out []any
	if matched, err := providers.DecodeContinuation(msgs[0].Extra, mcfg, &out); err != nil || !matched || len(msgs[0].Extra) != 1 || len(out) != 1 {
		t.Fatalf("reopened continuation failed: extra=%#v matched=%t err=%v", msgs[0].Extra, matched, err)
	}
}

func TestSessionConversationAssemblesAcceptedInputAfterWindowTrimming(t *testing.T) {
	for _, toolResults := range []int{0, 1, 200} {
		t.Run(fmt.Sprintf("tools_%d", toolResults), func(t *testing.T) {
			dir := t.TempDir()
			store, err := session.NewStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			sess, _ := store.GetOrCreate("long-writing")
			var history []*agentschema.Message
			for i := 0; i < 100; i++ {
				history = append(history, agentschema.UserMessage(fmt.Sprintf("old %d", i)), agentschema.AssistantMessage(fmt.Sprintf("ans %d", i), nil))
			}
			_ = sess.AppendContextMessages(history...)
			conv := NewSessionConversation(sess)
			id := agentrun.CycleIdentity{CommandID: "current-input", OperationID: "current-run", Cycle: 1}
			conv.BindAgentCycleIdentity(id)
			in := agentcontext.ModelContextInput{UserMessage: "continue the current chapter", Budget: conv.ModelContextBudget()}
			receipt, err := conv.MaterializeAgentCanonicalInput(t.Context(), in.UserMessage, in.Attachments, in.UserReferences, nil)
			if err != nil {
				t.Fatal(err)
			}
			if toolResults > 0 {
				calls := make([]agentschema.ToolCall, toolResults)
				msgs := make([]agentschema.Message, toolResults+1)
				for i := range calls {
					cid := fmt.Sprintf("call-%d", i)
					calls[i] = agentschema.ToolCall{ID: cid, Type: "function", Function: agentschema.FunctionCall{Name: "inspect", Arguments: `{}`}}
					msgs[i+1] = *agentschema.ToolMessage(agentschema.TextToolResult("evidence"), cid, agentschema.WithToolName("inspect"))
				}
				msgs[0] = *agentschema.AssistantMessage("checking", calls)
				if _, err := conv.CommitAgentCanonicalContext(t.Context(), agentcanonical.ContextCommitRequest{
					Identity: agentcanonical.CommitIdentity{CommandID: string(id.CommandID), RunID: string(id.OperationID), Cycle: id.Cycle, Stage: agentcanonical.CommitContext},
					Sequence: 0, Messages: msgs,
				}); err != nil {
					t.Fatal(err)
				}
			}
			total := sess.MessageCountTotal()
			for _, phase := range []string{"hot", "reopened"} {
				if phase == "reopened" {
					_ = store.Close()
					store, _ = session.NewStore(dir)
					sess, _ = store.Get("long-writing")
					conv = NewSessionConversation(sess)
					conv.BindAgentCycleIdentity(id)
				}
				assembled, err := conv.AssembleModelContext(t.Context(), in.UserMessage, in)
				if err != nil {
					t.Fatal(err)
				}
				found := 0
				for _, m := range assembled.Messages {
					if m.Role == agentschema.User && m.Content == in.UserMessage {
						found++
					}
				}
				if found != 1 {
					t.Fatalf("%s: accepted inputs=%d want 1", phase, found)
				}
				if retry, err := conv.MaterializeAgentCanonicalInput(t.Context(), in.UserMessage, in.Attachments, in.UserReferences, nil); err != nil || retry != receipt || sess.MessageCountTotal() != total {
					t.Fatalf("%s: retry=%#v err=%v total=%d", phase, retry, err, sess.MessageCountTotal())
				}
			}
		})
	}
}
