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

func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func openTestSession(t *testing.T, dir, id string) (*session.Store, *session.Session) {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	store, err := session.NewStore(dir)
	check(t, err == nil, "new store: %v", err)
	t.Cleanup(func() { _ = store.Close() })
	sess, err := store.GetOrCreate(id)
	check(t, err == nil, "create session: %v", err)
	return store, sess
}

func assembleAndCommit(conv *SessionConversation, orig, userMsg string, refs ...agentcontext.UserReference) ([]*agentschema.Message, error) {
	_, _, idErr := conv.domainIdentity()
	if _, committed := conv.LastAgentCycleCommitReceipt(agentrun.DomainCommitInput); idErr != nil || committed {
		n := testCycleSeq.Add(1)
		conv.BindAgentCycleIdentity(agentrun.CycleIdentity{CommandID: agentrun.CommandID(fmt.Sprintf("cmd-%d", n)), OperationID: agentrun.OperationID(fmt.Sprintf("op-%d", n)), Cycle: 1})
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
	_, sess := openTestSession(t, "", "default")
	for i := 1; i <= 4; i++ {
		_ = sess.Append(agentschema.UserMessage(fmt.Sprintf("user %d", i)))
		_ = sess.Append(agentschema.AssistantMessage(fmt.Sprintf("assistant %d", i), nil))
	}
	hist, err := assembleAndCommit(NewSessionConversation(sess), "user 5", "agent user 5",
		agentcontext.UserReference{Kind: "file", Label: "chapters/ch01.md"},
		agentcontext.UserReference{Kind: "review_comment", ID: "c1", Label: "setting/progress.md", Detail: "需要增加爽点"},
	)
	vis := sess.History()
	check(t, err == nil && len(hist) == 9 && hist[0].Content == "user 1" && hist[8].Content == "agent user 5" &&
		len(vis[len(vis)-1].UserReferences) == 2 && vis[len(vis)-1].UserReferences[1].Detail == "需要增加爽点", "history/refs: len=%d err=%v refs=%#v", len(hist), err, vis[len(vis)-1].UserReferences)

	_, sess2 := openTestSession(t, "", "runtime-ctx")
	_ = sess2.Append(agentschema.UserMessage("旧用户请求"))
	_ = sess2.Append(agentschema.AssistantMessage("旧助手回复", nil))
	conv2 := NewSessionConversationForAgentWithRuntimeContexts(sess2, &config.Config{}, config.AgentKindIDE,
		"稳定作品上下文", "## 当前大纲\n\n主角进入废城。", "本轮动态作品状态", "## 当前进度\n\n刚抵达废城。")
	hist2, err := assembleAndCommit(conv2, "继续写", "继续写")
	sum := conv2.ContextSourceSummary()
	frags := (&SessionConversation{stableContextTitle: "Stable", stableContext: "snap"}).runtimeContextFragments()
	check(t, err == nil && len(hist2) == 4 && strings.Contains(hist2[0].Content, "# 稳定作品上下文") &&
		hist2[1].Content == "旧用户请求" && hist2[2].Content == "旧助手回复" &&
		strings.Contains(hist2[3].Content, "# 本轮动态作品状态") && strings.HasSuffix(strings.TrimSpace(hist2[3].Content), "继续写") &&
		strings.Contains(sum, `source="workspace.runtime.stable"`) && strings.Contains(sum, `placement="leading_message"`) && strings.Contains(sum, `source="workspace.runtime.dynamic"`) &&
		len(frags) == 1 && frags[0].Stability == agentschema.ContextStablePrefix && frags[0].Placement == agentcontext.PlacementLeadingMessage && frags[0].StateID == "",
		"runtime ctx: err=%v hist=%#v sum=%s frags=%#v", err, hist2, sum, frags)
	for id, want := range map[string]bool{"config-manager-agent": true, "config-manager-agent-automation-123": true, "configuration-planning": false} {
		check(t, IsReservedSessionID(id) == want, "reserved(%q)=%v", id, !want)
	}
}

func TestSessionConversationDomainCommitAndProviderContinuation(t *testing.T) {
	_, s1 := openTestSession(t, "", "missing-cycle")
	c1 := NewSessionConversation(s1)
	check(t, errors.Is(c1.AppendAssistant("nope"), ErrMissingAgentCycleIdentity) &&
		errors.Is(c1.AppendContextMessage(agentschema.ToolMessage(agentschema.TextToolResult("nope"), "call-1")), ErrMissingAgentCycleIdentity) &&
		s1.MessageCountTotal() == 0, "missing cycle guard: count=%d", s1.MessageCountTotal())

	_, s2 := openTestSession(t, "", "staged")
	c2, id := NewSessionConversation(s2), agentrun.CycleIdentity{CommandID: "cmd-1", OperationID: "op-1", Cycle: 1}
	c2.BindAgentCycleIdentity(id)
	_, err := assembleAndCommit(c2, "user input", "user input")
	check(t, err == nil && c2.AppendAssistant("staged answer") == nil && s2.MessageCountTotal() == 1, "stage err=%v count=%d", err, s2.MessageCountTotal())
	intent, ok, err := c2.PendingAgentCycleCommit(agentrun.DomainCommitOutput)
	check(t, err == nil && ok && intent.Identity == id && intent.Hash != "" &&
		c2.CommitAgentCycle(context.Background(), agentrun.Outcome{Status: agentrun.OutcomeCompleted}) == nil && s2.MessageCountTotal() == 2,
		"commit: pending=%+v ok=%t err=%v count=%d", intent, ok, err, s2.MessageCountTotal())
	r, ok := c2.LastAgentCycleCommitReceipt(agentrun.DomainCommitOutput)
	check(t, ok && r.Hash == intent.Hash && r.Revision != "", "receipt=%+v ok=%t", r, ok)

	for _, st := range []agentrun.OutcomeStatus{agentrun.OutcomeAborted, agentrun.OutcomeFailed} {
		_, sd := openTestSession(t, "", "discard-"+string(st))
		cd := NewSessionConversation(sd)
		cd.BindAgentCycleIdentity(id)
		_, _ = assembleAndCommit(cd, "u", "u")
		_ = cd.AppendAssistant("discard")
		_, gotR := cd.LastAgentCycleCommitReceipt(agentrun.DomainCommitOutput)
		check(t, cd.CommitAgentCycle(context.Background(), agentrun.Outcome{Status: st}) == nil && sd.MessageCountTotal() == 1 && !gotR, "discard %s count=%d", st, sd.MessageCountTotal())
		_, gotR = cd.LastAgentCycleCommitReceipt(agentrun.DomainCommitOutput)
		check(t, !gotR, "discard %s exposed receipt", st)
	}

	dir := t.TempDir()
	st3, s3 := openTestSession(t, dir, "cont")
	c3 := NewSessionConversation(s3)
	c3.BindAgentCycleIdentity(id)
	mcfg := providers.ModelConfig{Provider: providers.ProviderOpenAI, Protocol: providers.ProtocolOpenAIResponses, Model: "gpt-5", BaseURL: "https://api.openai.com/v1"}
	cont, err := providers.NewContinuation(mcfg, []any{map[string]any{"type": "reasoning", "encrypted_content": "enc"}})
	check(t, err == nil, "continuation: %v", err)
	_ = c3.AppendAssistantWithMetadata("final", "reasoning", session.MessageMetadata{ProviderContinuation: map[string]any{"request-id": "drop", providers.ExtraKeyContinuation: cont}})
	check(t, c3.CommitAgentCycle(context.Background(), agentrun.Outcome{Status: agentrun.OutcomeCompleted}) == nil, "commit cont")
	_ = st3.Close()
	_, rs := openTestSession(t, dir, "cont")
	msgs := rs.GetEffectiveMessages()
	var out []any
	matched, err := providers.DecodeContinuation(msgs[0].Extra, mcfg, &out)
	check(t, err == nil && matched && len(msgs[0].Extra) == 1 && len(out) == 1, "reopened cont: extra=%#v matched=%t err=%v", msgs[0].Extra, matched, err)
}

func TestSessionConversationAssemblesAcceptedInputAfterWindowTrimming(t *testing.T) {
	for _, toolResults := range []int{0, 1, 200} {
		t.Run(fmt.Sprintf("tools_%d", toolResults), func(t *testing.T) {
			dir := t.TempDir()
			store, sess := openTestSession(t, dir, "long-writing")
			var history []*agentschema.Message
			for i := range 100 {
				history = append(history, agentschema.UserMessage(fmt.Sprintf("old %d", i)), agentschema.AssistantMessage(fmt.Sprintf("ans %d", i), nil))
			}
			_ = sess.AppendContextMessages(history...)
			conv, id := NewSessionConversation(sess), agentrun.CycleIdentity{CommandID: "current-input", OperationID: "current-run", Cycle: 1}
			conv.BindAgentCycleIdentity(id)
			in := agentcontext.ModelContextInput{UserMessage: "continue the current chapter", Budget: conv.ModelContextBudget()}
			receipt, err := conv.MaterializeAgentCanonicalInput(t.Context(), in.UserMessage, in.Attachments, in.UserReferences, nil)
			check(t, err == nil, "materialize: %v", err)
			if toolResults > 0 {
				calls, msgs := make([]agentschema.ToolCall, toolResults), make([]agentschema.Message, toolResults+1)
				for i := range calls {
					cid := fmt.Sprintf("call-%d", i)
					calls[i] = agentschema.ToolCall{ID: cid, Type: "function", Function: agentschema.FunctionCall{Name: "inspect", Arguments: `{}`}}
					msgs[i+1] = *agentschema.ToolMessage(agentschema.TextToolResult("evidence"), cid, agentschema.WithToolName("inspect"))
				}
				msgs[0] = *agentschema.AssistantMessage("checking", calls)
				_, err = conv.CommitAgentCanonicalContext(t.Context(), agentcanonical.ContextCommitRequest{
					Identity: agentcanonical.CommitIdentity{CommandID: string(id.CommandID), RunID: string(id.OperationID), Cycle: id.Cycle, Stage: agentcanonical.CommitContext},
					Messages: msgs,
				})
				check(t, err == nil, "commit context: %v", err)
			}
			total := sess.MessageCountTotal()
			for _, phase := range []string{"hot", "reopened"} {
				if phase == "reopened" {
					_ = store.Close()
					store, sess = openTestSession(t, dir, "long-writing")
					conv = NewSessionConversation(sess)
					conv.BindAgentCycleIdentity(id)
				}
				assembled, err := conv.AssembleModelContext(t.Context(), in.UserMessage, in)
				check(t, err == nil, "%s assemble: %v", phase, err)
				found := 0
				for _, m := range assembled.Messages {
					if m.Role == agentschema.User && m.Content == in.UserMessage {
						found++
					}
				}
				retry, err := conv.MaterializeAgentCanonicalInput(t.Context(), in.UserMessage, in.Attachments, in.UserReferences, nil)
				check(t, found == 1 && err == nil && retry == receipt && sess.MessageCountTotal() == total, "%s: found=%d retry=%#v err=%v total=%d", phase, found, retry, err, sess.MessageCountTotal())
			}
		})
	}
}
