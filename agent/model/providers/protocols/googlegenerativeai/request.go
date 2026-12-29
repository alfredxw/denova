package googlegenerativeai

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"

	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/llmhttp"
	agentschema "github.com/alfredxw/denova/agent/schema"
	"google.golang.org/genai"
)

func (m *ChatModel) request(input []*agentschema.Message, opts ...agentmodel.ModelOption) ([]*genai.Content, *genai.GenerateContentConfig, error) {
	system, contents, err := requestContents(input, m.config)
	if err != nil {
		return nil, nil, err
	}
	common := agentmodel.GetCommonOptions(m.options, opts...)
	tools, err := requestTools(providers.SelectTools(common))
	if err != nil {
		return nil, nil, err
	}
	toolConfig, err := requestToolConfig(common.ToolChoice, common.AllowedToolNames, len(tools))
	if err != nil {
		return nil, nil, err
	}
	cfg := &genai.GenerateContentConfig{SystemInstruction: system, Tools: tools, ToolConfig: toolConfig}
	if m.config.Temperature != nil {
		v := *m.config.Temperature
		cfg.Temperature = &v
	}
	if maxTokens := providers.EffectiveMaxOutputTokens(m.config.MaxOutputTokens, common.MaxTokens); maxTokens != nil {
		cfg.MaxOutputTokens = int32(*maxTokens)
	}
	applyThinking(cfg, m.compatibility, m.config.ThinkingLevel)
	if err := applyOutputFormat(cfg, m.config.OutputFormat); err != nil {
		return nil, nil, err
	}
	cfg.HTTPOptions = &genai.HTTPOptions{ExtraBody: maps.Clone(m.compatibility.ExtraBody)}
	if mapping := m.config.SessionKeyMapping; mapping != nil && common.SessionKey != "" {
		switch mapping.Location {
		case providers.SessionKeyLocationHeader:
			cfg.HTTPOptions.Headers = http.Header{mapping.Name: []string{common.SessionKey}}
		case providers.SessionKeyLocationBody:
			if cfg.HTTPOptions.ExtraBody == nil {
				cfg.HTTPOptions.ExtraBody = map[string]any{}
			}
			cfg.HTTPOptions.ExtraBody[mapping.Name] = common.SessionKey
		}
	}
	return contents, cfg, nil
}

func appendUserParts(contents []*genai.Content, parts []*genai.Part) []*genai.Content {
	if len(contents) > 0 {
		last := contents[len(contents)-1]
		if last.Role == genai.RoleUser && len(last.Parts) > 0 && last.Parts[0].FunctionResponse != nil {
			last.Parts = append(last.Parts, parts...)
			return contents
		}
	}
	return append(contents, genai.NewContentFromParts(parts, genai.RoleUser))
}

func requestContents(input []*agentschema.Message, config providers.ModelConfig) (*genai.Content, []*genai.Content, error) {
	var systemParts []*genai.Part
	contents := make([]*genai.Content, 0, len(input))
	toolNames := make(map[string]string)
	imageCount := providers.NativeImageCount(input)
	for i, message := range input {
		if message == nil {
			return nil, nil, fmt.Errorf("google generative AI input %d: nil message", i)
		}
		switch message.Role {
		case agentschema.System:
			if message.Content != "" {
				systemParts = append(systemParts, genai.NewPartFromText(message.Content))
			}
		case agentschema.User:
			parts := make([]*genai.Part, 0, 1+len(message.Attachments))
			if text := agentschema.ModelUserContent(message); text != "" {
				parts = append(parts, genai.NewPartFromText(text))
			}
			for _, att := range message.Attachments {
				if !agentschema.IsNativeImageMediaType(att.MediaType) {
					continue
				}
				img, err := requestImage(att, config, imageCount)
				if err != nil {
					return nil, nil, fmt.Errorf("google generative AI input %d: %w", i, err)
				}
				parts = append(parts, &genai.Part{InlineData: img})
			}
			if len(parts) > 0 {
				contents = appendUserParts(contents, parts)
			}
		case agentschema.Assistant:
			parts, err := assistantParts(message, config)
			if err != nil {
				return nil, nil, fmt.Errorf("google generative AI input %d: %w", i, err)
			}
			for _, call := range message.ToolCalls {
				toolNames[call.ID] = call.Function.Name
			}
			if len(parts) > 0 {
				contents = append(contents, genai.NewContentFromParts(parts, genai.RoleModel))
			}
		case agentschema.ToolRole:
			name := strings.TrimSpace(message.ToolName)
			if name == "" {
				name = toolNames[message.ToolCallID]
			}
			if name == "" {
				return nil, nil, fmt.Errorf("google generative AI input %d: tool result requires tool name", i)
			}
			response := map[string]any{"output": message.Content}
			if message.ToolResult != nil && message.ToolResult.Status == agentschema.ToolResultError {
				response = map[string]any{"error": message.Content}
			}
			result := &genai.FunctionResponse{ID: message.ToolCallID, Name: name, Response: response}
			for _, att := range message.Attachments {
				img, err := requestImage(att, config, imageCount)
				if err != nil {
					return nil, nil, fmt.Errorf("google generative AI tool result %d: %w", i, err)
				}
				result.Parts = append(result.Parts, &genai.FunctionResponsePart{InlineData: &genai.FunctionResponseBlob{MIMEType: img.MIMEType, Data: img.Data}})
			}
			contents = appendUserParts(contents, []*genai.Part{{FunctionResponse: result}})
		default:
			return nil, nil, fmt.Errorf("google generative AI input %d: unsupported role %q", i, message.Role)
		}
	}
	var system *genai.Content
	if len(systemParts) != 0 {
		system = genai.NewContentFromParts(systemParts, genai.RoleUser)
	}
	return system, contents, nil
}

func requestImage(att agentschema.Attachment, config providers.ModelConfig, imageCount int) (*genai.Blob, error) {
	prepared, err := config.PrepareImage(att, imageCount)
	if err != nil {
		return nil, err
	}
	data, err := base64.StdEncoding.DecodeString(prepared.Base64)
	if err != nil {
		return nil, err
	}
	return &genai.Blob{MIMEType: prepared.MediaType, Data: data}, nil
}

func parseArgsMap(raw string) (map[string]any, error) {
	args := map[string]any{}
	if strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &args); err != nil {
			return nil, err
		}
		if args == nil {
			args = map[string]any{}
		}
	}
	return args, nil
}

func assistantParts(message *agentschema.Message, config providers.ModelConfig) ([]*genai.Part, error) {
	if message.Extra != nil {
		var parts []*genai.Part
		matched, err := providers.DecodeContinuation(message.Extra, config, &parts)
		if err != nil {
			return nil, err
		}
		if matched {
			retained := llmhttp.RetainedToolCalls(message)
			replay := make([]*genai.Part, 0, len(parts))
			for _, part := range parts {
				if !partReplayable(part) {
					continue
				}
				if part.FunctionCall != nil {
					call, keep := retained[strings.TrimSpace(part.FunctionCall.ID)]
					if !keep {
						continue
					}
					args, err := parseArgsMap(call.Function.Arguments)
					if err != nil {
						return nil, fmt.Errorf("google generative AI retained tool arguments: %w", err)
					}
					part.FunctionCall.Args, part.FunctionCall.Name = args, call.Function.Name
				}
				replay = append(replay, part)
			}
			if len(replay) > 0 || message.Content == "" {
				return replay, nil
			}
		}
	}
	parts := make([]*genai.Part, 0, 1+len(message.ToolCalls))
	if message.Content != "" {
		parts = append(parts, genai.NewPartFromText(message.Content))
	}
	for i, call := range message.ToolCalls {
		if call.Type != "" && call.Type != "function" {
			return nil, fmt.Errorf("tool call %d has unsupported type %q", i, call.Type)
		}
		args, err := parseArgsMap(call.Function.Arguments)
		if err != nil {
			return nil, fmt.Errorf("tool call %d arguments: %w", i, err)
		}
		part := &genai.Part{FunctionCall: &genai.FunctionCall{ID: call.ID, Name: call.Function.Name, Args: args}}
		if i == 0 {
			// Gemini documents this marker for portable tool history without a
			// compatible signature. Only the first call in a parallel batch needs it.
			part.ThoughtSignature = []byte("skip_thought_signature_validator")
		}
		parts = append(parts, part)
	}
	return parts, nil
}

func requestTools(tools []*agentschema.ToolInfo) ([]*genai.Tool, error) {
	if len(tools) == 0 {
		return nil, nil
	}
	decls := make([]*genai.FunctionDeclaration, 0, len(tools))
	for i, tool := range tools {
		if tool == nil || strings.TrimSpace(tool.Name) == "" {
			return nil, fmt.Errorf("google generative AI tool %d: name is required", i)
		}
		var schema any = map[string]any{"type": "object", "properties": map[string]any{}}
		if tool.ParamsOneOf != nil {
			val, err := tool.ParamsOneOf.ToJSONSchema()
			if err != nil {
				return nil, fmt.Errorf("google generative AI tool %q schema: %w", tool.Name, err)
			}
			if val != nil {
				if schema, err = llmhttp.DecodeJSONMap(val, false); err != nil {
					return nil, fmt.Errorf("google generative AI tool %q schema: %w", tool.Name, err)
				}
			}
		}
		decls = append(decls, &genai.FunctionDeclaration{Name: tool.Name, Description: tool.Desc, ParametersJsonSchema: schema})
	}
	return []*genai.Tool{{FunctionDeclarations: decls}}, nil
}

func requestToolConfig(choice *agentmodel.ToolChoice, allowedNames []string, toolCount int) (*genai.ToolConfig, error) {
	resolved, ok, err := llmhttp.ValidateToolChoice("google generative AI", choice, toolCount, true)
	if !ok || err != nil {
		return nil, err
	}
	modes := map[agentmodel.ToolChoice]genai.FunctionCallingConfigMode{
		agentmodel.ToolChoiceForbidden: genai.FunctionCallingConfigModeNone,
		agentmodel.ToolChoiceAllowed:   genai.FunctionCallingConfigModeAuto,
		agentmodel.ToolChoiceForced:    genai.FunctionCallingConfigModeAny,
	}
	return &genai.ToolConfig{FunctionCallingConfig: &genai.FunctionCallingConfig{
		Mode: modes[resolved], AllowedFunctionNames: append([]string(nil), allowedNames...),
	}}, nil
}

func applyThinking(cfg *genai.GenerateContentConfig, compat Compatibility, level providers.ThinkingLevel) {
	if level == "" || level == providers.ThinkingLevelDefault || compat.ThinkingMode == ThinkingModeNone {
		return
	}
	thinking := &genai.ThinkingConfig{IncludeThoughts: level != providers.ThinkingLevelOff}
	switch compat.ThinkingMode {
	case ThinkingModeLevel:
		if level == providers.ThinkingLevelOff {
			zero := int32(0)
			thinking.ThinkingBudget = &zero
		} else {
			mapped := compat.ThinkingLevels[string(level)]
			if mapped == "" {
				mapped = strings.ToUpper(string(level))
				if level == providers.ThinkingLevelXHigh || level == providers.ThinkingLevelMax {
					mapped = "HIGH"
				}
			}
			thinking.ThinkingLevel = genai.ThinkingLevel(mapped)
		}
	case ThinkingModeBudget:
		budget, ok := compat.ThinkingBudgets[string(level)]
		if !ok {
			switch level {
			case providers.ThinkingLevelLow:
				budget = 1024
			case providers.ThinkingLevelMedium:
				budget = 8192
			case providers.ThinkingLevelHigh, providers.ThinkingLevelXHigh, providers.ThinkingLevelMax:
				budget = 24576
			}
		}
		thinking.ThinkingBudget = &budget
	}
	cfg.ThinkingConfig = thinking
}

func applyOutputFormat(cfg *genai.GenerateContentConfig, format *providers.OutputFormat) error {
	if format == nil || format.Type == "" || format.Type == providers.OutputFormatText {
		return nil
	}
	if format.Type != providers.OutputFormatJSONObject && format.Type != providers.OutputFormatJSONSchema {
		return fmt.Errorf("google generative AI: unsupported output format %q", format.Type)
	}
	cfg.ResponseMIMEType = "application/json"
	if format.Type == providers.OutputFormatJSONSchema {
		schema, err := llmhttp.DecodeJSONMap(format.Schema, false)
		if err != nil {
			return fmt.Errorf("google generative AI output format: %w", err)
		}
		cfg.ResponseJsonSchema = schema
	}
	return nil
}
