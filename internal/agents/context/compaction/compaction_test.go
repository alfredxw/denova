package compaction

import (
	"context"
	"io"
	"reflect"
	"strings"
	"testing"

	"denova/config"

	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

type forkCaptureModel struct {
	response *agentschema.Message
	inputs   [][]*agentschema.Message
	options  []*agentmodel.Options
	requests int
}

func (m *forkCaptureModel) capture(in []*agentschema.Message, opts []agentmodel.ModelOption) {
	m.requests++
	m.inputs = append(m.inputs, agentschema.CloneMessages(in))
	m.options = append(m.options, agentmodel.GetCommonOptions(nil, opts...))
}

func (m *forkCaptureModel) Generate(_ context.Context, in []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentschema.Message, error) {
	m.capture(in, opts)
	if m.response == nil {
		return nil, io.EOF
	}
	return m.response.Clone(), nil
}

func (m *forkCaptureModel) Stream(ctx context.Context, in []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	if msg, err := m.Generate(ctx, in, opts...); err == nil {
		return agentstream.StreamReaderFromArray([]*agentschema.Message{msg}), nil
	}
	return agentstream.StreamReaderFromArray([]*agentschema.Message{}), nil
}

func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func ideMgr(t *testing.T, window int, ov config.AgentContextOverride) agentcompaction.CompactionManager {
	t.Helper()
	mgr, err := NewAgentManager(&config.Config{OpenAIContextWindowTokens: window, AgentContexts: config.AgentContextSettings{IDE: ov}}, config.AgentKindIDE)
	check(t, err == nil, "NewAgentManager: %v", err)
	return mgr
}

func TestAgentManagerBudgetIdentityAndElision(t *testing.T) {
	enabled, disabled := true, false
	fragBytes, totalBytes, providerBytes := 96<<10, 80<<10, 128<<10
	mgr := ideMgr(t, 0, config.AgentContextOverride{CompactionEnabled: &enabled, MaxFragmentBytes: &fragBytes, MaxTotalInjectedBytes: &totalBytes, MaxProviderInputBytes: &providerBytes})
	check(t, mgr.SummaryLimitBytes() == totalBytes, "summary limit=%d want=%d", mgr.SummaryLimitBytes(), totalBytes)

	baseCfg := &config.Config{OpenAIContextWindowTokens: 100_000}
	small, err := NewAgentManagerForModel(baseCfg, config.AgentKindIDE, 12_000, 0)
	large, err2 := NewAgentManagerForModel(baseCfg, config.AgentKindIDE, 24_000, 0)
	check(t, err == nil && err2 == nil && small.Identity() != large.Identity(), "model window identity mismatch: %v / %v", err, err2)

	limit := 3000
	profileCfg := &config.Config{OpenAIContextWindowTokens: 100_000, ModelProfiles: []config.ModelProfileSettings{{ID: "default", MaxTokens: &limit}}}
	fromProfile, errP := NewAgentManager(profileCfg, config.AgentKindIDE)
	explicitMax, errE := NewAgentManagerForModel(profileCfg, config.AgentKindIDE, 100_000, limit)
	unboundedMax, errU := NewAgentManagerForModel(profileCfg, config.AgentKindIDE, 100_000, 0)
	check(t, errP == nil && errE == nil && errU == nil && fromProfile.Identity() == explicitMax.Identity() && fromProfile.Identity() != unboundedMax.Identity(), "profile max output tokens identity mismatch: %v / %v / %v", errP, errE, errU)

	msgs := []*agentschema.Message{agentschema.UserMessage(strings.Repeat("history ", 200)), agentschema.AssistantMessage("answer", nil), agentschema.UserMessage("continue")}
	plan, err := small.Plan(context.Background(), agentcompaction.CompactionPlanRequest{
		Groups: []agentcompaction.CompactionGroup{{Messages: msgs[:2]}}, ModelSnapshot: (&agentmodel.ModelCall{Messages: msgs}).Snapshot(), Force: true,
		EstimateAfter: func(int) (agentmodel.InputSize, error) { return (agentmodel.InputEstimator{}).Estimate(msgs[2:], nil) },
	})
	check(t, err == nil && plan.Validation.ContextWindowTokens == 12_000 && plan.Metrics.ContextWindowTokens == 12_000, "plan=%#v err=%v", plan, err)

	guidance, threshold := "Preserve verification evidence.", 0.5
	check(t, ideMgr(t, 100_000, config.AgentContextOverride{CheckpointGuidance: &guidance}).Identity() != ideMgr(t, 100_000, config.AgentContextOverride{}).Identity(), "guidance identity mismatch")
	check(t, ideMgr(t, 100_000, config.AgentContextOverride{ToolResultContextEnabled: &enabled}).Identity() != ideMgr(t, 100_000, config.AgentContextOverride{ToolResultContextEnabled: &disabled}).Identity(), "tool visibility identity mismatch")

	elisionCfg := &config.Config{OpenAIContextWindowTokens: 100_000, AgentContexts: config.AgentContextSettings{
		IDE: config.AgentContextOverride{CompactionThreshold: &threshold}, InteractiveStory: config.AgentContextOverride{CompactionEnabled: &disabled},
	}}
	p := NewElisionPolicyForModel(elisionCfg, config.AgentKindIDE, 12_000)
	check(t, p != nil && p.ContextWindowTokens == 12_000 && p.TriggerRatio < threshold && p.ReservedTokens > 0 && NewElisionPolicyForModel(elisionCfg, config.AgentKindInteractiveStory, 12_000) == nil, "unexpected elision policy: %+v", p)

	reserveCfg := &config.Config{OpenAIContextWindowTokens: 1_000_000, AgentToolResultLimitKB: 192}
	_, ideTok := EstimateProjectionReserves(reserveCfg, config.AgentKindIDE, 0)
	_, toolTok := EstimateProjectionReserves(reserveCfg, config.AgentKindToolAgent, 0)
	check(t, ideTok == 192*1024/3 && toolTok == 0, "reserves ide=%d tool=%d", ideTok, toolTok)
}

func TestAgentManagerCompactionPreflightForkAndHiddenTools(t *testing.T) {
	mgr := ideMgr(t, 100_000, config.AgentContextOverride{})
	src := []*agentschema.Message{
		agentschema.UserMessage(strings.Repeat("old request ", 6_000)),
		agentschema.AssistantMessage(strings.Repeat("old answer ", 6_000), nil),
		agentschema.UserMessage("current request"),
		agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "latest-evidence", Type: "function", Function: agentschema.FunctionCall{Name: "read", Arguments: `{}`}}}),
		agentschema.ToolMessage(agentschema.TextToolResult("Latest original evidence"), "latest-evidence", agentschema.WithToolName("read")),
	}
	primary := append([]*agentschema.Message{agentschema.SystemMessage("stable system")}, src...)
	call := &agentmodel.ModelCall{Messages: primary, Options: []agentmodel.ModelOption{agentmodel.WithTools(nil), agentmodel.WithMaxTokens(70_000)}}
	plan, err := mgr.Plan(context.Background(), agentcompaction.CompactionPlanRequest{
		Groups: []agentcompaction.CompactionGroup{{Messages: src[:2]}}, ModelSnapshot: call.Snapshot(),
		EstimateAfter: func(int) (agentmodel.InputSize, error) {
			return call.Snapshot().WithMessages(append(primary[:1:1], src[2:]...)).EstimateInput()
		},
	})
	check(t, err == nil && plan.Action == agentcompaction.CompactionCreate && plan.GroupCount == 1, "preflight plan=%#v err=%v", plan, err)

	resp := agentschema.AssistantMessage("## Goal\nPreserve the exact task.", nil)
	model := &forkCaptureModel{response: resp}
	forkSrc := []*agentschema.Message{agentschema.UserMessage("old request"), agentschema.AssistantMessage("old answer", nil)}
	forkPrimary := []*agentschema.Message{agentschema.SystemMessage("stable system"), forkSrc[0].Clone(), forkSrc[1].Clone(), agentschema.UserMessage("current request")}
	forkCall := &agentmodel.ModelCall{
		Model: model, Messages: forkPrimary,
		Options: []agentmodel.ModelOption{agentmodel.WithTools([]*agentschema.ToolInfo{{Name: "read", Desc: "read files"}}), agentmodel.WithMaxTokens(2048), agentmodel.WithToolChoice(agentmodel.ToolChoiceAllowed, "read")},
	}
	cp, err := mgr.Compact(context.Background(), agentcompaction.CompactionCompactRequest{Messages: forkSrc, ModelSnapshot: forkCall.Snapshot()})
	check(t, err == nil && cp.Summary == resp.Content && model.requests == 1 && len(model.inputs[0]) == len(forkPrimary)+1 && reflect.DeepEqual(model.inputs[0][:len(forkPrimary)], forkPrimary), "fork mismatch: cp=%#v err=%v", cp, err)
	o := model.options[0]
	check(t, len(o.Tools) == 1 && o.Tools[0].Name == "read" && o.MaxTokens != nil && *o.MaxTokens == 4000 && o.ToolChoice != nil && *o.ToolChoice == agentmodel.ToolChoiceAllowed && reflect.DeepEqual(o.AllowedToolNames, []string{"read"}), "fork changed options: %#v", o)

	disabled := false
	hiddenModel := &forkCaptureModel{response: agentschema.AssistantMessage("summary without hidden tool body", nil)}
	hiddenMgr := ideMgr(t, 100_000, config.AgentContextOverride{ToolResultContextEnabled: &disabled})
	tc := agentschema.ToolCall{ID: "read-secret", Type: "function", Function: agentschema.FunctionCall{Name: "read", Arguments: `{"path":"secret.md"}`}}
	raw := []*agentschema.Message{
		agentschema.UserMessage("old request"), agentschema.AssistantMessage("", []agentschema.ToolCall{tc}),
		{Role: agentschema.ToolRole, ToolCallID: "read-secret", ToolName: "read", Content: "MODEL_HIDDEN_SECRET_BODY"},
		agentschema.AssistantMessage("old answer", nil),
	}
	visible := []*agentschema.Message{raw[0].Clone(), raw[3].Clone(), agentschema.UserMessage("current request")}
	cp, err = hiddenMgr.Compact(context.Background(), agentcompaction.CompactionCompactRequest{Messages: raw, ModelSnapshot: (&agentmodel.ModelCall{Model: hiddenModel, Messages: visible}).Snapshot()})
	check(t, err == nil && cp.Summary == "summary without hidden tool body", "hidden tool compaction failed: %#v err=%v", cp, err)
	for _, msg := range hiddenModel.inputs[0] {
		check(t, msg == nil || !strings.Contains(msg.Content, "MODEL_HIDDEN_SECRET_BODY"), "hidden tool body leaked: %#v", hiddenModel.inputs[0])
	}
}
