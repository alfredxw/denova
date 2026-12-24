// Package schema contains provider-neutral message, input, attachment, and tool
// result values shared by the Native Agent domains. It does not execute work.
package schema

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

type RoleType string

const (
	System    RoleType = "system"
	User      RoleType = "user"
	Assistant RoleType = "assistant"
	ToolRole  RoleType = "tool"
)

type FunctionCall struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

type ToolCall struct {
	Index    *int           `json:"index,omitempty"`
	ID       string         `json:"id"`
	Type     string         `json:"type"`
	Function FunctionCall   `json:"function"`
	Extra    map[string]any `json:"extra,omitempty"`
}

type TopLogProb struct {
	Token   string  `json:"token"`
	LogProb float64 `json:"logprob"`
	Bytes   []int64 `json:"bytes,omitempty"`
}

type LogProb struct {
	Token       string       `json:"token"`
	LogProb     float64      `json:"logprob"`
	Bytes       []int64      `json:"bytes,omitempty"`
	TopLogProbs []TopLogProb `json:"top_logprobs"`
}

type LogProbs struct {
	Content []LogProb `json:"content"`
}

type PromptTokenDetails struct {
	CachedTokens     int `json:"cached_tokens"`
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
}

type CompletionTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens,omitempty"`
}

type TokenUsage struct {
	PromptTokens            int                     `json:"prompt_tokens"`
	PromptTokenDetails      PromptTokenDetails      `json:"prompt_token_details"`
	CompletionTokens        int                     `json:"completion_tokens"`
	TotalTokens             int                     `json:"total_tokens"`
	CompletionTokensDetails CompletionTokensDetails `json:"completion_token_details"`
}

type ResponseMeta struct {
	FinishReason  string              `json:"finish_reason,omitempty"`
	Usage         *TokenUsage         `json:"usage,omitempty"`
	LogProbs      *LogProbs           `json:"logprobs,omitempty"`
	InputEstimate *ModelInputEstimate `json:"input_estimate,omitempty"`
}

type ModelInputEstimate struct {
	Version uint16             `json:"version,omitempty"`
	Tokens  int                `json:"tokens"`
	Model   CapabilityIdentity `json:"model"`
}

type AgentMessageMeta struct {
	ModelResponseOrdinal int `json:"model_response_ordinal,omitempty"`
}

type TaskCompletionMessageMeta struct {
	CompletionID string `json:"completion_id"`
	Author       string `json:"author"`
	Recipient    string `json:"recipient"`
}

const (
	ExtraKeyAgentContinuation    = "agent_continuation"
	ExtraKeyProviderContinuation = "provider-continuation"
)

func IsAgentContinuationMessage(m *Message) bool {
	return m != nil && m.Role == User && m.Extra[ExtraKeyAgentContinuation] == true
}

func ClearProviderContinuation(extra map[string]any) map[string]any {
	if len(extra) == 0 {
		return nil
	}
	delete(extra, ExtraKeyProviderContinuation)
	if len(extra) == 0 {
		return nil
	}
	return extra
}

var providerTelemetryExtraKeys = map[string]struct{}{
	"provider": {}, "protocol": {}, "response_id": {}, "model": {}, "created": {},
	"response_status": {}, "anthropic-request-id": {}, "openai-request-id": {},
	"google-request-id": {}, "service_tier": {}, "system_fingerprint": {},
}

func CanonicalMessage(m *Message) *Message {
	if m == nil {
		return nil
	}
	cp := m.Clone()
	if len(cp.Extra) == 0 {
		return cp
	}
	stripped := make(map[string]any, len(cp.Extra))
	for k, v := range cp.Extra {
		if _, telemetry := providerTelemetryExtraKeys[k]; !telemetry {
			stripped[k] = v
		}
	}
	cp.Extra = stripped
	return cp
}

func HashCanonicalMessages(messages []*Message) (string, error) {
	norm := make([]*Message, len(messages))
	for i, m := range messages {
		norm[i] = CanonicalMessage(m)
	}
	return HashCanonical(norm)
}

type ToolResultSummary struct {
	Status              ToolResultStatus            `json:"status"`
	SyntheticReason     ToolSyntheticReason         `json:"synthetic_reason,omitempty"`
	ModelTruncated      bool                        `json:"model_truncated,omitempty"`
	DisplayTruncated    bool                        `json:"display_truncated,omitempty"`
	ResultRetention     ToolResultRetentionMode     `json:"result_retention"`
	ContextHints        *ToolResultContextHints     `json:"context_hints,omitempty"`
	ArtifactPersistence *ToolArtifactPersistence    `json:"artifact_persistence,omitempty"`
	ProtectedReceipt    *ToolResultProtectedReceipt `json:"protected_receipt,omitempty"`
	Artifacts           []ToolArtifactRef           `json:"artifacts,omitempty"`
}

type Message struct {
	Role                     RoleType                   `json:"role"`
	Content                  string                     `json:"content"`
	Attachments              []Attachment               `json:"attachments,omitempty"`
	MultiContent             []json.RawMessage          `json:"multi_content,omitempty"`
	UserInputMultiContent    []json.RawMessage          `json:"user_input_multi_content,omitempty"`
	AssistantGenMultiContent []json.RawMessage          `json:"assistant_output_multi_content,omitempty"`
	Name                     string                     `json:"name,omitempty"`
	ToolCalls                []ToolCall                 `json:"tool_calls,omitempty"`
	ToolCallID               string                     `json:"tool_call_id,omitempty"`
	ToolName                 string                     `json:"tool_name,omitempty"`
	ToolResult               *ToolResultSummary         `json:"tool_result,omitempty"`
	ResponseMeta             *ResponseMeta              `json:"response_meta,omitempty"`
	AgentMeta                *AgentMessageMeta          `json:"agent_meta,omitempty"`
	TaskCompletion           *TaskCompletionMessageMeta `json:"task_completion,omitempty"`
	ReasoningContent         string                     `json:"reasoning_content,omitempty"`
	Extra                    map[string]any             `json:"extra,omitempty"`
}

func SystemMessage(content string) *Message { return &Message{Role: System, Content: content} }
func UserMessage(content string) *Message   { return &Message{Role: User, Content: content} }
func AssistantMessage(content string, toolCalls []ToolCall) *Message {
	return &Message{Role: Assistant, Content: content, ToolCalls: toolCalls}
}

type toolMessageOptions struct{ toolName string }
type ToolMessageOption func(*toolMessageOptions)

func WithToolName(name string) ToolMessageOption {
	return func(o *toolMessageOptions) { o.toolName = name }
}

func ToolMessage(result ToolResult, toolCallID string, opts ...ToolMessageOption) *Message {
	o := &toolMessageOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(o)
		}
	}
	return &Message{
		Role: ToolRole, Content: result.ModelContent, Attachments: CloneAttachments(result.Attachments),
		ToolCallID: toolCallID, ToolName: o.toolName,
		ToolResult: &ToolResultSummary{
			Status: result.Status, SyntheticReason: result.SyntheticReason,
			ModelTruncated: result.Metadata.ModelTruncated, DisplayTruncated: result.Metadata.DisplayTruncated,
			ResultRetention:     result.ResultRetention,
			ContextHints:        cloneToolResultContextHints(result.ContextHints),
			ArtifactPersistence: clonePtr(result.Metadata.ArtifactPersistence),
			ProtectedReceipt:    clonePtr(result.ProtectedReceipt),
			Artifacts:           append([]ToolArtifactRef(nil), result.Artifacts...),
		},
	}
}

func (m *Message) EffectiveToolResult() ToolResult {
	if m == nil || m.Role != ToolRole {
		return ToolResult{}
	}
	r := TextToolResult(m.Content)
	r.Attachments = CloneAttachments(m.Attachments)
	if tr := m.ToolResult; tr != nil {
		if tr.Status != "" {
			r.Status = tr.Status
		}
		r.SyntheticReason = tr.SyntheticReason
		r.Metadata.ModelTruncated, r.Metadata.DisplayTruncated = tr.ModelTruncated, tr.DisplayTruncated
		r.ResultRetention = tr.ResultRetention
		r.ContextHints = cloneToolResultContextHints(tr.ContextHints)
		r.Metadata.ArtifactPersistence = clonePtr(tr.ArtifactPersistence)
		r.ProtectedReceipt = clonePtr(tr.ProtectedReceipt)
		r.Artifacts = append([]ToolArtifactRef(nil), tr.Artifacts...)
	}
	return r
}

func clonePtr[T any](v *T) *T {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func (tr *ToolResultSummary) clone() *ToolResultSummary {
	if tr == nil {
		return nil
	}
	cp := *tr
	cp.Artifacts = append([]ToolArtifactRef(nil), tr.Artifacts...)
	cp.ContextHints = cloneToolResultContextHints(tr.ContextHints)
	cp.ArtifactPersistence = clonePtr(tr.ArtifactPersistence)
	cp.ProtectedReceipt = clonePtr(tr.ProtectedReceipt)
	return &cp
}

func (m *Message) Clone() *Message {
	if m == nil {
		return nil
	}
	cp := *m
	cp.Attachments = CloneAttachments(m.Attachments)
	cp.MultiContent = cloneRawMessages(m.MultiContent)
	cp.UserInputMultiContent = cloneRawMessages(m.UserInputMultiContent)
	cp.AssistantGenMultiContent = cloneRawMessages(m.AssistantGenMultiContent)
	cp.ToolCalls = CloneToolCalls(m.ToolCalls)
	cp.ToolResult = m.ToolResult.clone()
	cp.Extra = CloneStringAnyMap(m.Extra)
	cp.ResponseMeta = cloneResponseMeta(m.ResponseMeta)
	cp.AgentMeta = clonePtr(m.AgentMeta)
	cp.TaskCompletion = clonePtr(m.TaskCompletion)
	return &cp
}

func CloneMessage(m *Message) *Message { return m.Clone() }

func CloneMessages(messages []*Message) []*Message {
	if messages == nil {
		return nil
	}
	out := make([]*Message, len(messages))
	for i, m := range messages {
		out[i] = m.Clone()
	}
	return out
}

func cloneToolResultContextHints(h *ToolResultContextHints) *ToolResultContextHints {
	if h == nil {
		return nil
	}
	cp := *h
	cp.Recovery.Reference = CloneStringAnyMap(h.Recovery.Reference)
	return &cp
}

func cloneRawMessages(values []json.RawMessage) []json.RawMessage {
	if values == nil {
		return nil
	}
	out := make([]json.RawMessage, len(values))
	for i, v := range values {
		out[i] = append(json.RawMessage(nil), v...)
	}
	return out
}

func CloneToolCalls(values []ToolCall) []ToolCall {
	if values == nil {
		return nil
	}
	out := make([]ToolCall, len(values))
	for i, v := range values {
		out[i] = v
		out[i].Index = clonePtr(v.Index)
		out[i].Extra = CloneStringAnyMap(v.Extra)
	}
	return out
}

func cloneResponseMeta(meta *ResponseMeta) *ResponseMeta {
	if meta == nil {
		return nil
	}
	cp := *meta
	cp.Usage = clonePtr(meta.Usage)
	cp.InputEstimate = clonePtr(meta.InputEstimate)
	if meta.LogProbs != nil {
		lp := &LogProbs{Content: append([]LogProb(nil), meta.LogProbs.Content...)}
		for i := range lp.Content {
			lp.Content[i].Bytes = append([]int64(nil), meta.LogProbs.Content[i].Bytes...)
			lp.Content[i].TopLogProbs = append([]TopLogProb(nil), meta.LogProbs.Content[i].TopLogProbs...)
			for j := range lp.Content[i].TopLogProbs {
				lp.Content[i].TopLogProbs[j].Bytes = append([]int64(nil), meta.LogProbs.Content[i].TopLogProbs[j].Bytes...)
			}
		}
		cp.LogProbs = lp
	}
	return &cp
}

func CloneStringAnyMap(source map[string]any) map[string]any {
	if source == nil {
		return nil
	}
	out := make(map[string]any, len(source))
	for k, v := range source {
		out[k] = CloneAny(v)
	}
	return out
}

func CloneAny(value any) any {
	if value == nil {
		return nil
	}
	return cloneReflectValue(reflect.ValueOf(value)).Interface()
}

func cloneReflectValue(v reflect.Value) reflect.Value {
	if !v.IsValid() {
		return v
	}
	switch v.Kind() {
	case reflect.Interface:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		out := reflect.New(v.Type()).Elem()
		out.Set(cloneReflectValue(v.Elem()))
		return out
	case reflect.Pointer:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(cloneReflectValue(v.Elem()))
		return out
	case reflect.Map:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		out := reflect.MakeMapWithSize(v.Type(), v.Len())
		for it := v.MapRange(); it.Next(); {
			out.SetMapIndex(it.Key(), cloneReflectValue(it.Value()))
		}
		return out
	case reflect.Slice:
		if v.IsNil() {
			return reflect.Zero(v.Type())
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := range v.Len() {
			out.Index(i).Set(cloneReflectValue(v.Index(i)))
		}
		return out
	case reflect.Array:
		out := reflect.New(v.Type()).Elem()
		for i := range v.Len() {
			out.Index(i).Set(cloneReflectValue(v.Index(i)))
		}
		return out
	default:
		return v
	}
}

type MessageAssembler struct{ chunks []*Message }

func NewMessageAssembler() *MessageAssembler { return &MessageAssembler{} }

func (a *MessageAssembler) Append(chunk *Message) error {
	if chunk == nil {
		return fmt.Errorf("append message chunk: nil chunk")
	}
	cand := append(append([]*Message(nil), a.chunks...), chunk)
	if _, err := ConcatMessages(cand); err != nil {
		return err
	}
	a.chunks = cand
	return nil
}

func (a *MessageAssembler) Message() (*Message, error) { return ConcatMessages(a.chunks) }
func (a *MessageAssembler) Reset()                     { a.chunks = nil }

func ConcatMessages(messages []*Message) (*Message, error) {
	result := &Message{}
	var content, reasoning strings.Builder
	var calls []ToolCall
	for i, m := range messages {
		if m == nil {
			return nil, fmt.Errorf("concat messages: nil chunk at index %d", i)
		}
		if err := mergeStringField("role", string(m.Role), (*string)(&result.Role)); err != nil {
			return nil, err
		}
		if err := mergeStringField("name", m.Name, &result.Name); err != nil {
			return nil, err
		}
		if err := mergeStringField("tool call ID", m.ToolCallID, &result.ToolCallID); err != nil {
			return nil, err
		}
		if err := mergeStringField("tool name", m.ToolName, &result.ToolName); err != nil {
			return nil, err
		}
		content.WriteString(m.Content)
		reasoning.WriteString(m.ReasoningContent)
		calls = append(calls, m.ToolCalls...)
		result.MultiContent = append(result.MultiContent, cloneRawMessages(m.MultiContent)...)
		result.UserInputMultiContent = append(result.UserInputMultiContent, cloneRawMessages(m.UserInputMultiContent)...)
		result.AssistantGenMultiContent = append(result.AssistantGenMultiContent, cloneRawMessages(m.AssistantGenMultiContent)...)
		var err error
		if result.Extra, err = mergeExtraMaps(result.Extra, m.Extra); err != nil {
			return nil, fmt.Errorf("concat message extra: %w", err)
		}
		mergeResponseMeta(&result.ResponseMeta, m.ResponseMeta)
	}
	result.Content, result.ReasoningContent = content.String(), reasoning.String()
	if len(calls) > 0 {
		merged, err := concatToolCalls(calls)
		if err != nil {
			return nil, err
		}
		result.ToolCalls = merged
	}
	return result, nil
}

func mergeStringField(label, incoming string, target *string) error {
	if incoming == "" {
		return nil
	}
	if *target != "" && *target != incoming {
		return fmt.Errorf("concat messages: conflicting %s %q and %q", label, *target, incoming)
	}
	*target = incoming
	return nil
}

func concatToolCalls(chunks []ToolCall) ([]ToolCall, error) {
	var unindexed []ToolCall
	byIndex := make(map[int][]ToolCall)
	var indices []int
	for _, c := range chunks {
		if c.Index == nil {
			unindexed = append(unindexed, CloneToolCalls([]ToolCall{c})[0])
			continue
		}
		idx := *c.Index
		if _, ok := byIndex[idx]; !ok {
			indices = append(indices, idx)
		}
		byIndex[idx] = append(byIndex[idx], c)
	}
	sort.Ints(indices)
	out := unindexed
	for _, idx := range indices {
		merged := ToolCall{Index: &idx}
		var args strings.Builder
		for _, c := range byIndex[idx] {
			if err := mergeStringField(fmt.Sprintf("tool call[%d] ID", idx), c.ID, &merged.ID); err != nil {
				return nil, err
			}
			if err := mergeStringField(fmt.Sprintf("tool call[%d] type", idx), c.Type, &merged.Type); err != nil {
				return nil, err
			}
			if err := mergeStringField(fmt.Sprintf("tool call[%d] name", idx), c.Function.Name, &merged.Function.Name); err != nil {
				return nil, err
			}
			args.WriteString(c.Function.Arguments)
			var err error
			if merged.Extra, err = mergeExtraMaps(merged.Extra, c.Extra); err != nil {
				return nil, fmt.Errorf("concat tool call[%d] extra: %w", idx, err)
			}
		}
		merged.Function.Arguments = args.String()
		out = append(out, merged)
	}
	return out, nil
}

func mergeResponseMeta(target **ResponseMeta, incoming *ResponseMeta) {
	if incoming == nil {
		return
	}
	if *target == nil {
		*target = &ResponseMeta{}
	}
	if incoming.FinishReason != "" {
		(*target).FinishReason = incoming.FinishReason
	}
	if incoming.Usage != nil {
		if (*target).Usage == nil {
			(*target).Usage = &TokenUsage{}
		}
		u, in := (*target).Usage, incoming.Usage
		u.PromptTokens = max(u.PromptTokens, in.PromptTokens)
		u.CompletionTokens = max(u.CompletionTokens, in.CompletionTokens)
		u.TotalTokens = max(u.TotalTokens, in.TotalTokens)
		u.PromptTokenDetails.CachedTokens = max(u.PromptTokenDetails.CachedTokens, in.PromptTokenDetails.CachedTokens)
		u.PromptTokenDetails.CacheWriteTokens = max(u.PromptTokenDetails.CacheWriteTokens, in.PromptTokenDetails.CacheWriteTokens)
		u.CompletionTokensDetails.ReasoningTokens = max(u.CompletionTokensDetails.ReasoningTokens, in.CompletionTokensDetails.ReasoningTokens)
	}
	if incoming.InputEstimate != nil {
		(*target).InputEstimate = clonePtr(incoming.InputEstimate)
	}
	if incoming.LogProbs != nil {
		if (*target).LogProbs == nil {
			(*target).LogProbs = &LogProbs{}
		}
		cp := cloneResponseMeta(&ResponseMeta{LogProbs: incoming.LogProbs}).LogProbs
		(*target).LogProbs.Content = append((*target).LogProbs.Content, cp.Content...)
	}
}

func mergeExtraMaps(current, incoming map[string]any) (map[string]any, error) {
	if incoming == nil {
		return current, nil
	}
	if current == nil {
		return CloneStringAnyMap(incoming), nil
	}
	out := CloneStringAnyMap(current)
	for k, v := range incoming {
		cur, ok := out[k]
		if !ok {
			out[k] = CloneAny(v)
			continue
		}
		merged, err := mergeExtraValue(cur, v)
		if err != nil {
			return nil, fmt.Errorf("key %q: %w", k, err)
		}
		out[k] = merged
	}
	return out, nil
}

func mergeExtraValue(current, incoming any) (any, error) {
	if cm, ok := current.(map[string]any); ok {
		im, ok := incoming.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("conflicting extra types %T and %T", current, incoming)
		}
		return mergeExtraMaps(cm, im)
	}
	if cs, ok := current.(string); ok {
		is, ok := incoming.(string)
		if !ok {
			return nil, fmt.Errorf("conflicting extra types %T and %T", current, incoming)
		}
		return cs + is, nil
	}
	if reflect.TypeOf(current) != reflect.TypeOf(incoming) {
		return nil, fmt.Errorf("conflicting extra types %T and %T", current, incoming)
	}
	if reflect.DeepEqual(current, incoming) {
		return CloneAny(incoming), nil
	}
	if v := reflect.ValueOf(incoming); v.IsValid() {
		switch v.Kind() {
		case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
			return CloneAny(incoming), nil
		}
	}
	return nil, fmt.Errorf("cannot merge multiple non-zero values of type %T", incoming)
}
