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

func (m *forkCaptureModel) Generate(_ context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentschema.Message, error) {
	m.capture(input, opts)
	if m.response == nil {
		return nil, io.EOF
	}
	return m.response.Clone(), nil
}

func (m *forkCaptureModel) Stream(_ context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	m.capture(input, opts)
	if m.response == nil {
		return agentstream.StreamReaderFromArray([]*agentschema.Message{}), nil
	}
	return agentstream.StreamReaderFromArray([]*agentschema.Message{m.response.Clone()}), nil
}

func (m *forkCaptureModel) capture(input []*agentschema.Message, opts []agentmodel.ModelOption) {
	m.requests++
	cloned := make([]*agentschema.Message, len(input))
	for i, msg := range input {
		if msg != nil {
			cloned[i] = msg.Clone()
		}
	}
	m.inputs = append(m.inputs, cloned)
	m.options = append(m.options, agentmodel.GetCommonOptions(nil, opts...))
}

func TestAgentManagerBudgetIdentityAndElision(t *testing.T) {
	enabled, disabled := true, false
	fragBytes, totalBytes, providerBytes := 96<<10, 80<<10, 128<<10
	mgr, err := NewAgentManager(&config.Config{AgentContexts: config.AgentContextSettings{IDE: config.AgentContextOverride{
		CompactionEnabled: &enabled, MaxFragmentBytes: &fragBytes, MaxTotalInjectedBytes: &totalBytes, MaxProviderInputBytes: &providerBytes,
	}}}, config.AgentKindIDE)
	if err != nil || mgr.SummaryLimitBytes() != totalBytes {
		t.Fatalf("summary limit=%d want=%d err=%v", mgr.SummaryLimitBytes(), totalBytes, err)
	}

	// Concrete model window, checkpoint guidance, and tool visibility each affect identity.
	baseCfg := &config.Config{OpenAIContextWindowTokens: 100_000}
	small, err := NewAgentManagerForModel(baseCfg, config.AgentKindIDE, 12_000)
	large, err2 := NewAgentManagerForModel(baseCfg, config.AgentKindIDE, 24_000)
	if err != nil || err2 != nil || small.Identity() == large.Identity() {
		t.Fatalf("model window identity mismatch: err=%v/%v", err, err2)
	}
	msgs := []*agentschema.Message{agentschema.UserMessage(strings.Repeat("history ", 200)), agentschema.AssistantMessage("answer", nil), agentschema.UserMessage("continue")}
	plan, err := small.Plan(context.Background(), agentcompaction.CompactionPlanRequest{
		Groups: []agentcompaction.CompactionGroup{{Messages: msgs[:2]}}, ModelSnapshot: (&agentmodel.ModelCall{Messages: msgs}).Snapshot(), Force: true,
		EstimateAfter: func(int) (agentmodel.InputSize, error) { return (agentmodel.InputEstimator{}).Estimate(msgs[2:], nil) },
	})
	if err != nil || plan.Validation.ContextWindowTokens != 12_000 || plan.Metrics.ContextWindowTokens != 12_000 {
		t.Fatalf("plan=%#v err=%v", plan, err)
	}

	guidance := "Preserve verification evidence."
	withGuide, err := NewAgentManager(&config.Config{OpenAIContextWindowTokens: 100_000, AgentContexts: config.AgentContextSettings{IDE: config.AgentContextOverride{CheckpointGuidance: &guidance}}}, config.AgentKindIDE)
	baseMgr, err2 := NewAgentManager(baseCfg, config.AgentKindIDE)
	if err != nil || err2 != nil || withGuide.Identity() == baseMgr.Identity() {
		t.Fatalf("guidance identity mismatch: err=%v/%v", err, err2)
	}

	vis, err := NewAgentManager(&config.Config{OpenAIContextWindowTokens: 100_000, AgentContexts: config.AgentContextSettings{IDE: config.AgentContextOverride{ToolResultContextEnabled: &enabled}}}, config.AgentKindIDE)
	hid, err2 := NewAgentManager(&config.Config{OpenAIContextWindowTokens: 100_000, AgentContexts: config.AgentContextSettings{IDE: config.AgentContextOverride{ToolResultContextEnabled: &disabled}}}, config.AgentKindIDE)
	if err != nil || err2 != nil || vis.Identity() == hid.Identity() {
		t.Fatalf("tool visibility identity mismatch: err=%v/%v", err, err2)
	}

	threshold := 0.5
	elisionCfg := &config.Config{OpenAIContextWindowTokens: 100_000, AgentContexts: config.AgentContextSettings{
		IDE: config.AgentContextOverride{CompactionThreshold: &threshold}, InteractiveStory: config.AgentContextOverride{CompactionEnabled: &disabled},
	}}
	if p := NewElisionPolicyForModel(elisionCfg, config.AgentKindIDE, 12_000); p == nil || p.ContextWindowTokens != 12_000 || p.TriggerRatio >= threshold || p.ReservedTokens <= 0 {
		t.Fatalf("unexpected elision policy: %+v", p)
	}
	if p := NewElisionPolicyForModel(elisionCfg, config.AgentKindInteractiveStory, 12_000); p != nil {
		t.Fatalf("disabled compaction still enabled elision: %+v", p)
	}

	reserveCfg := &config.Config{OpenAIContextWindowTokens: 1_000_000, AgentToolResultLimitKB: 192}
	if _, tok := EstimateProjectionReserves(reserveCfg, config.AgentKindIDE, 0); tok != 192*1024/3 {
		t.Fatalf("tool reserve=%d want=%d", tok, 192*1024/3)
	}
	if _, tok := EstimateProjectionReserves(reserveCfg, config.AgentKindToolAgent, 0); tok != 0 {
		t.Fatalf("tool agent reserve=%d want=0", tok)
	}
}

func TestAgentManagerCompactionPreflightForkAndHiddenTools(t *testing.T) {
	mgr, err := NewAgentManager(&config.Config{OpenAIContextWindowTokens: 100_000}, config.AgentKindIDE)
	if err != nil {
		t.Fatal(err)
	}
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
	if err != nil || plan.Action != agentcompaction.CompactionCreate || plan.GroupCount != 1 {
		t.Fatalf("preflight plan=%#v err=%v", plan, err)
	}

	// Cache-safe fork preserves provider prefix and model options.
	resp := agentschema.AssistantMessage("## Goal\nPreserve the exact task.", nil)
	model := &forkCaptureModel{response: resp}
	forkSrc := []*agentschema.Message{agentschema.UserMessage("old request"), agentschema.AssistantMessage("old answer", nil)}
	forkPrimary := []*agentschema.Message{agentschema.SystemMessage("stable system"), forkSrc[0].Clone(), forkSrc[1].Clone(), agentschema.UserMessage("current request")}
	forkCall := &agentmodel.ModelCall{
		Model: model, Messages: forkPrimary,
		Options: []agentmodel.ModelOption{
			agentmodel.WithTools([]*agentschema.ToolInfo{{Name: "read", Desc: "read files"}}),
			agentmodel.WithMaxTokens(2048),
			agentmodel.WithToolChoice(agentmodel.ToolChoiceAllowed, "read"),
		},
	}
	cp, err := mgr.Compact(context.Background(), agentcompaction.CompactionCompactRequest{Messages: forkSrc, ModelSnapshot: forkCall.Snapshot()})
	if err != nil || cp.Summary != resp.Content || model.requests != 1 || len(model.inputs[0]) != len(forkPrimary)+1 || !reflect.DeepEqual(model.inputs[0][:len(forkPrimary)], forkPrimary) {
		t.Fatalf("fork mismatch: cp=%#v inputs=%#v err=%v", cp, model.inputs, err)
	}
	opts := model.options[0]
	if len(opts.Tools) != 1 || opts.Tools[0].Name != "read" || opts.MaxTokens == nil || *opts.MaxTokens != 4000 ||
		opts.ToolChoice == nil || *opts.ToolChoice != agentmodel.ToolChoiceAllowed || !reflect.DeepEqual(opts.AllowedToolNames, []string{"read"}) {
		t.Fatalf("fork changed options: %#v", opts)
	}

	// Model-hidden tool history must not be resurrected in compaction.
	disabled := false
	hiddenModel := &forkCaptureModel{response: agentschema.AssistantMessage("summary without hidden tool body", nil)}
	hiddenMgr, err := NewAgentManager(&config.Config{OpenAIContextWindowTokens: 100_000, AgentContexts: config.AgentContextSettings{IDE: config.AgentContextOverride{ToolResultContextEnabled: &disabled}}}, config.AgentKindIDE)
	if err != nil {
		t.Fatal(err)
	}
	tc := agentschema.ToolCall{ID: "read-secret", Type: "function", Function: agentschema.FunctionCall{Name: "read", Arguments: `{"path":"secret.md"}`}}
	raw := []*agentschema.Message{
		agentschema.UserMessage("old request"),
		agentschema.AssistantMessage("", []agentschema.ToolCall{tc}),
		{Role: agentschema.ToolRole, ToolCallID: "read-secret", ToolName: "read", Content: "MODEL_HIDDEN_SECRET_BODY"},
		agentschema.AssistantMessage("old answer", nil),
	}
	visible := []*agentschema.Message{raw[0].Clone(), raw[3].Clone(), agentschema.UserMessage("current request")}
	if cp, err := hiddenMgr.Compact(context.Background(), agentcompaction.CompactionCompactRequest{Messages: raw, ModelSnapshot: (&agentmodel.ModelCall{Model: hiddenModel, Messages: visible}).Snapshot()}); err != nil || cp.Summary != "summary without hidden tool body" {
		t.Fatalf("hidden tool compaction failed: %#v err=%v", cp, err)
	}
	for _, msg := range hiddenModel.inputs[0] {
		if msg != nil && strings.Contains(msg.Content, "MODEL_HIDDEN_SECRET_BODY") {
			t.Fatalf("hidden tool body leaked into compaction: %#v", hiddenModel.inputs[0])
		}
	}
}
