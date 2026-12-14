package agentrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"denova/internal/agents/modelio"
	"denova/internal/agents/prompts"

	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

var (
	modelInputLogEnabled atomic.Bool
	modelInputLogSeq     atomic.Uint64
	modelInputLogMu      sync.Mutex
	modelInputLogPath    = filepath.Join("log", "llm-inputs.jsonl")
)

const modelInputLogMaxLines = 10

type modelInputLogOptions struct {
	CallID    string
	RunID     string
	SpanID    string
	AgentKind string
	Source    string
	Mode      string
	Config    providers.ModelConfig
	Messages  []*agentschema.Message
	Tools     []*agentschema.ToolInfo
}

type modelInputLogCache struct {
	MessageFingerprint      string `json:"message_fingerprint,omitempty"`
	SystemPromptFingerprint string `json:"system_prompt_fingerprint,omitempty"`
	ToolSchemaFingerprint   string `json:"tool_schema_fingerprint,omitempty"`
}

type modelInputLogRecord struct {
	Type         string                   `json:"type"`
	Timestamp    string                   `json:"timestamp"`
	CallID       string                   `json:"call_id"`
	RunID        string                   `json:"run_id,omitempty"`
	SpanID       string                   `json:"span_id,omitempty"`
	AgentKind    string                   `json:"agent_kind,omitempty"`
	Source       string                   `json:"source,omitempty"`
	Mode         string                   `json:"mode,omitempty"`
	ModelConfig  modelInputLogModelConfig `json:"model_config"`
	MessageCount int                      `json:"message_count"`
	ToolCount    int                      `json:"tool_count"`
	Cache        modelInputLogCache       `json:"cache_attribution"`
	Messages     []*agentschema.Message   `json:"messages"`
	Tools        []modelInputLogTool      `json:"tools,omitempty"`
}

type modelInputLogModelConfig struct {
	Provider        providers.ProviderID    `json:"provider,omitempty"`
	Protocol        providers.ProtocolID    `json:"protocol,omitempty"`
	Model           string                  `json:"model,omitempty"`
	BaseURL         string                  `json:"base_url,omitempty"`
	MaxOutputTokens *int                    `json:"max_output_tokens,omitempty"`
	Temperature     *float32                `json:"temperature,omitempty"`
	OutputFormat    *providers.OutputFormat `json:"output_format,omitempty"`
	ThinkingLevel   providers.ThinkingLevel `json:"thinking_level"`
}

type modelInputLogTool struct {
	Name            string         `json:"name"`
	Description     string         `json:"description,omitempty"`
	Extra           map[string]any `json:"extra,omitempty"`
	Parameters      any            `json:"parameters,omitempty"`
	ParametersError string         `json:"parameters_error,omitempty"`
}

// SetModelInputLoggingEnabled controls full dev-mode model input logging.
func SetModelInputLoggingEnabled(enabled bool) {
	modelInputLogEnabled.Store(enabled)
}

func newModelInputCallID() string {
	return fmt.Sprintf("llm-%d", modelInputLogSeq.Add(1))
}

func modelInputLogFingerprint(value any) string {
	data, err := json.Marshal(value)
	if err != nil || len(data) == 0 {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

func modelInputLogCacheAttribution(messages []*agentschema.Message, tools []modelInputLogTool) modelInputLogCache {
	var system []*agentschema.Message
	for _, msg := range messages {
		if msg != nil && msg.Role == agentschema.System {
			system = append(system, msg)
		}
	}
	return modelInputLogCache{
		MessageFingerprint:      modelInputLogFingerprint(messages),
		SystemPromptFingerprint: modelInputLogFingerprint(system),
		ToolSchemaFingerprint:   modelInputLogFingerprint(tools),
	}
}

func logFullModelInput(opts modelInputLogOptions) string {
	if !modelInputLogEnabled.Load() {
		return ""
	}
	callID := strings.TrimSpace(opts.CallID)
	if callID == "" {
		callID = newModelInputCallID()
	}
	tools := modelInputLogTools(opts.Tools)
	record := modelInputLogRecord{
		Type:         "model_input",
		Timestamp:    time.Now().UTC().Format(time.RFC3339Nano),
		CallID:       callID,
		RunID:        strings.TrimSpace(opts.RunID),
		SpanID:       strings.TrimSpace(opts.SpanID),
		AgentKind:    strings.TrimSpace(opts.AgentKind),
		Source:       strings.TrimSpace(opts.Source),
		Mode:         strings.TrimSpace(opts.Mode),
		ModelConfig:  modelInputLogConfig(opts.Config),
		MessageCount: len(opts.Messages),
		ToolCount:    len(opts.Tools),
		Cache:        modelInputLogCacheAttribution(opts.Messages, tools),
		Messages:     opts.Messages,
		Tools:        tools,
	}
	payload, err := json.Marshal(record)
	if err != nil {
		slog.Warn("[llm-input-log] marshal failed", "call_id", callID, "error", err)
		return ""
	}
	if err := appendModelInputLog(append(payload, '\n')); err != nil {
		slog.Warn("[llm-input-log] write failed", "call_id", callID, "error", err)
		return ""
	}
	return callID
}

func logModelProviderRequestIDForCall(callID, agentKind, source, mode, modelName, runID string, callIndex int, msg *agentschema.Message) string {
	requestID := providerRequestIDFromMessage(msg)
	if requestID == "" {
		return ""
	}
	slog.InfoContext(context.Background(), fmt.Sprintf(
		"[model-response] provider_request_id=%s agent=%s source=%s mode=%s model=%q run_id=%s call_index=%d",
		requestID, strings.TrimSpace(agentKind), strings.TrimSpace(source), strings.TrimSpace(mode),
		strings.TrimSpace(modelName), strings.TrimSpace(runID), callIndex,
	))
	return requestID
}

func providerRequestIDFromMessage(msg *agentschema.Message) string {
	if msg == nil || msg.Extra == nil {
		return ""
	}
	if requestID, ok := msg.Extra["openai-request-id"].(string); ok {
		return strings.TrimSpace(requestID)
	}
	return ""
}

func appendModelInputLog(payload []byte) error {
	modelInputLogMu.Lock()
	defer modelInputLogMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(modelInputLogPath), 0o755); err != nil {
		return err
	}
	var lines [][]byte
	if existing, err := os.ReadFile(modelInputLogPath); err == nil {
		for _, line := range strings.Split(strings.TrimRight(string(existing), "\n"), "\n") {
			if line != "" {
				lines = append(lines, []byte(line+"\n"))
			}
		}
	}
	lines = append(lines, payload)
	if len(lines) > modelInputLogMaxLines {
		lines = lines[len(lines)-modelInputLogMaxLines:]
	}
	var out strings.Builder
	for _, line := range lines {
		out.Write(line)
	}
	return os.WriteFile(modelInputLogPath, []byte(out.String()), 0o600)
}

func modelInputLogConfig(cfg providers.ModelConfig) modelInputLogModelConfig {
	return modelInputLogModelConfig{
		Provider:        cfg.Provider,
		Protocol:        cfg.Protocol,
		Model:           cfg.Model,
		BaseURL:         cfg.BaseURL,
		MaxOutputTokens: cfg.MaxOutputTokens,
		Temperature:     cfg.Temperature,
		OutputFormat:    cfg.OutputFormat,
		ThinkingLevel:   cfg.ThinkingLevel,
	}
}

func modelInputLogTools(tools []*agentschema.ToolInfo) []modelInputLogTool {
	if len(tools) == 0 {
		return nil
	}
	result := make([]modelInputLogTool, 0, len(tools))
	for _, tool := range tools {
		if tool == nil {
			continue
		}
		item := modelInputLogTool{Name: tool.Name, Description: tool.Desc, Extra: tool.Extra}
		if tool.ParamsOneOf != nil {
			if parameters, err := tool.ParamsOneOf.ToJSONSchema(); err != nil {
				item.ParametersError = err.Error()
			} else {
				item.Parameters = parameters
			}
		}
		result = append(result, item)
	}
	return result
}

type modelInputLoggingMiddleware struct {
	*agentmiddleware.BaseMiddleware
	agentKind             string
	config                providers.ModelConfig
	contextWindowTokens   int
	providerInputMaxBytes int
}

// NewModelInputLoggingMiddleware creates the provider boundary that validates,
// traces, and optionally logs the model request.
func NewModelInputLoggingMiddleware(agentKind string, cfg providers.ModelConfig, contextWindowTokens, providerInputMaxBytes int, _ prompts.SystemPromptComposition) agentmiddleware.Middleware {
	return &modelInputLoggingMiddleware{
		BaseMiddleware: &agentmiddleware.BaseMiddleware{}, agentKind: agentKind, config: cfg,
		contextWindowTokens: contextWindowTokens, providerInputMaxBytes: providerInputMaxBytes,
	}
}

func (m *modelInputLoggingMiddleware) WrapModel(_ context.Context, wrapped agentmodel.BaseChatModel, mc *agentmiddleware.ModelContext) (agentmodel.BaseChatModel, error) {
	var tools []*agentschema.ToolInfo
	if mc != nil && len(mc.Tools) > 0 {
		tools = cloneToolInfos(mc.Tools)
	}
	return &modelInputLoggingChatModel{
		inner:                 wrapped,
		agentKind:             m.agentKind,
		config:                m.config,
		tools:                 tools,
		contextWindowTokens:   m.contextWindowTokens,
		providerInputMaxBytes: m.providerInputMaxBytes,
	}, nil
}

type modelInputLoggingChatModel struct {
	inner                 agentmodel.BaseChatModel
	agentKind             string
	config                providers.ModelConfig
	tools                 []*agentschema.ToolInfo
	contextWindowTokens   int
	providerInputMaxBytes int
}

func (m *modelInputLoggingChatModel) InputEstimator() agentmodel.InputEstimator {
	return m.config.InputEstimator()
}

func (m *modelInputLoggingChatModel) Generate(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentschema.Message, error) {
	if err := modelio.ValidateInput(m.agentKind, m.config, input, m.tools, m.providerInputMaxBytes, m.contextWindowTokens); err != nil {
		return nil, err
	}
	source := modelio.TraceSource(ctx)
	span, callID, spanCtx := BeginLLMCallTrace(ctx, m.agentKind, source, "generate", m.config, input, m.tools, false)
	msg, err := m.inner.Generate(spanCtx, input, stableToolModelOptions(opts, m.tools)...)
	FinishLLMCallTrace(span, callID, m.agentKind, source, "generate", m.config.Model, 0, msg, err, nil)
	return msg, err
}

func (m *modelInputLoggingChatModel) Stream(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	if err := modelio.ValidateInput(m.agentKind, m.config, input, m.tools, m.providerInputMaxBytes, m.contextWindowTokens); err != nil {
		return nil, err
	}
	source := modelio.TraceSource(ctx)
	span, callID, spanCtx := BeginLLMCallTrace(ctx, m.agentKind, source, "stream", m.config, input, m.tools, true)
	started := time.Now()
	var firstChunk time.Time
	var chunks []*agentschema.Message
	stream, err := m.inner.Stream(spanCtx, input, stableToolModelOptions(opts, m.tools)...)
	if err != nil {
		FinishLLMCallTrace(span, callID, m.agentKind, source, "stream", m.config.Model, 0, nil, err, nil)
		return nil, err
	}
	return agentstream.StreamReaderWithConvert(stream, func(msg *agentschema.Message) (*agentschema.Message, error) {
		if msg != nil {
			if firstChunk.IsZero() {
				firstChunk = time.Now()
			}
			chunks = append(chunks, msg)
		}
		return msg, nil
	}, agentstream.WithErrWrapper(func(err error) error {
		FinishLLMCallTrace(span, callID, m.agentKind, source, "stream", m.config.Model, 0, nil, err, map[string]any{
			"ttft_ms": durationMilliseconds(started, firstChunk),
		})
		return err
	}), agentstream.WithOnEOF(func() (any, error) {
		msg, concatErr := agentschema.ConcatMessages(chunks)
		FinishLLMCallTrace(span, callID, m.agentKind, source, "stream", m.config.Model, 0, msg, concatErr, map[string]any{
			"ttft_ms": durationMilliseconds(started, firstChunk),
		})
		return nil, io.EOF
	})), nil
}

func stableToolModelOptions(opts []agentmodel.ModelOption, tools []*agentschema.ToolInfo) []agentmodel.ModelOption {
	if len(tools) == 0 {
		return opts
	}
	next := make([]agentmodel.ModelOption, 0, len(opts)+1)
	next = append(next, opts...)
	next = append(next, agentmodel.WithTools(cloneToolInfos(tools)))
	return next
}

func cloneToolInfos(tools []*agentschema.ToolInfo) []*agentschema.ToolInfo {
	if len(tools) == 0 {
		return nil
	}
	result := make([]*agentschema.ToolInfo, 0, len(tools))
	for _, item := range tools {
		if item == nil {
			continue
		}
		if data, err := json.Marshal(item); err == nil {
			var cloned agentschema.ToolInfo
			if json.Unmarshal(data, &cloned) == nil {
				result = append(result, &cloned)
				continue
			}
		}
		result = append(result, &agentschema.ToolInfo{Name: item.Name, Desc: item.Desc, ParamsOneOf: item.ParamsOneOf})
	}
	return result
}
