package anthropicmessages

import (
	"encoding/json"
	"fmt"
	"strings"

	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/llmhttp"
	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

func (m *ChatModel) request(input []*agentschema.Message, opts ...agentmodel.ModelOption) (anthropic.MessageNewParams, []option.RequestOption, error) {
	common := agentmodel.GetCommonOptions(m.options, opts...)
	system, messages, prefixPos, err := requestMessages(input, m.config, common.CachePrefixMessages)
	if err != nil {
		return anthropic.MessageNewParams{}, nil, err
	}
	tools, err := requestTools(providers.SelectTools(common))
	if err != nil {
		return anthropic.MessageNewParams{}, nil, err
	}
	toolChoice, err := requestToolChoice(common.ToolChoice, len(tools), *m.compatibility.SupportsToolChoice)
	if err != nil {
		return anthropic.MessageNewParams{}, nil, err
	}
	maxTokens := int(m.compatibility.DefaultMaxOutputTokens)
	if resolved := providers.EffectiveMaxOutputTokens(m.config.MaxOutputTokens, common.MaxTokens); resolved != nil {
		maxTokens = *resolved
	}
	params := anthropic.MessageNewParams{
		MaxTokens: int64(maxTokens), Messages: messages, Model: anthropic.Model(m.config.Model),
		System: system, Tools: tools, ToolChoice: toolChoice,
	}
	if m.config.Temperature != nil {
		params.Temperature = anthropic.Float(float64(*m.config.Temperature))
	}
	if err := applyThinking(&params, m.compatibility, m.config.ThinkingLevel); err != nil {
		return anthropic.MessageNewParams{}, nil, err
	}
	if err := applyOutputFormat(&params, m.config.OutputFormat); err != nil {
		return anthropic.MessageNewParams{}, nil, err
	}
	applyPromptCacheControl(&params, m.compatibility, prefixPos)
	return params, requestOptions(m.compatibility.ExtraBody, m.config.SessionKeyMapping, common.SessionKey), nil
}

type messageBlockPos struct{ msg, block int }

func (p messageBlockPos) valid() bool { return p.msg >= 0 && p.block >= 0 }
func (p messageBlockPos) before(o messageBlockPos) bool {
	return p.msg < o.msg || (p.msg == o.msg && p.block < o.block)
}

func requestMessages(input []*agentschema.Message, config providers.ModelConfig, cachePrefix int) ([]anthropic.TextBlockParam, []anthropic.MessageParam, messageBlockPos, error) {
	var system []anthropic.TextBlockParam
	messages := make([]anthropic.MessageParam, 0, len(input))
	imageCount := providers.NativeImageCount(input)
	prefixPos := messageBlockPos{-1, -1}
	previousWasTool := false
	markPrefix := func(index int) {
		if index < cachePrefix && len(messages) > 0 {
			last := len(messages) - 1
			prefixPos = messageBlockPos{last, len(messages[last].Content) - 1}
		}
	}
	for index, message := range input {
		if message == nil {
			return nil, nil, messageBlockPos{-1, -1}, fmt.Errorf("anthropic messages input %d: nil message", index)
		}
		switch message.Role {
		case agentschema.System:
			previousWasTool = false
			system = append(system, anthropic.TextBlockParam{Text: message.Content})
		case agentschema.User:
			blocks := []anthropic.ContentBlockParamUnion{anthropic.NewTextBlock(agentschema.ModelUserContent(message))}
			for _, att := range message.Attachments {
				if !agentschema.IsNativeImageMediaType(att.MediaType) {
					continue
				}
				prepared, err := config.PrepareImage(att, imageCount)
				if err != nil {
					return nil, nil, messageBlockPos{-1, -1}, fmt.Errorf("anthropic messages input %d: %w", index, err)
				}
				blocks = append(blocks, anthropic.NewImageBlockBase64(prepared.MediaType, prepared.Base64))
			}
			if previousWasTool && len(messages) > 0 {
				messages[len(messages)-1].Content = append(messages[len(messages)-1].Content, blocks...)
			} else {
				messages = append(messages, anthropic.NewUserMessage(blocks...))
			}
			previousWasTool = false
			markPrefix(index)
		case agentschema.Assistant:
			previousWasTool = false
			blocks, err := assistantBlocks(message, config)
			if err != nil {
				return nil, nil, messageBlockPos{-1, -1}, fmt.Errorf("anthropic messages input %d: %w", index, err)
			}
			if len(blocks) == 0 {
				continue
			}
			messages = append(messages, anthropic.NewAssistantMessage(blocks...))
			markPrefix(index)
		case agentschema.ToolRole:
			if strings.TrimSpace(message.ToolCallID) == "" {
				return nil, nil, messageBlockPos{-1, -1}, fmt.Errorf("anthropic messages input %d: tool result requires tool call id", index)
			}
			isError := message.ToolResult != nil && message.ToolResult.Status == agentschema.ToolResultError
			result := anthropic.NewToolResultBlock(message.ToolCallID, message.Content, isError)
			for _, att := range message.Attachments {
				prepared, err := config.PrepareImage(att, imageCount)
				if err != nil {
					return nil, nil, messageBlockPos{-1, -1}, fmt.Errorf("anthropic messages input %d: %w", index, err)
				}
				img := anthropic.NewImageBlockBase64(prepared.MediaType, prepared.Base64)
				result.OfToolResult.Content = append(result.OfToolResult.Content, anthropic.ToolResultBlockParamContentUnion{OfImage: img.OfImage})
			}
			if previousWasTool && len(messages) > 0 {
				messages[len(messages)-1].Content = append(messages[len(messages)-1].Content, result)
			} else {
				messages = append(messages, anthropic.NewUserMessage(result))
			}
			previousWasTool = true
			markPrefix(index)
		default:
			return nil, nil, messageBlockPos{-1, -1}, fmt.Errorf("anthropic messages input %d: unsupported role %q", index, message.Role)
		}
	}
	return system, messages, prefixPos, nil
}

// applyPromptCacheControl places at most four ephemeral cache breakpoints
// (tools, system, committed prefix tail, and final cacheable message block).
func applyPromptCacheControl(params *anthropic.MessageNewParams, compat Compatibility, prefixPos messageBlockPos) {
	if params == nil || compat.PromptCacheMode == PromptCacheModeDisabled {
		return
	}
	ephemeral := anthropic.NewCacheControlEphemeralParam()
	if len(params.Tools) > 0 && compat.SupportsCacheControlOnTools != nil && *compat.SupportsCacheControlOnTools {
		if last := params.Tools[len(params.Tools)-1].OfTool; last != nil {
			last.CacheControl = ephemeral
		}
	}
	for i := len(params.System) - 1; i >= 0; i-- {
		if params.System[i].Text != "" {
			params.System[i].CacheControl = ephemeral
			break
		}
	}
	if len(params.Messages) == 0 {
		return
	}
	tail := messageBlockPos{len(params.Messages) - 1, len(params.Messages[len(params.Messages)-1].Content) - 1}
	lastMarked := applyMessageCacheControl(params.Messages, tail, ephemeral)
	if prefixPos.valid() && lastMarked.valid() && prefixPos.before(lastMarked) {
		applyMessageCacheControl(params.Messages, prefixPos, ephemeral)
	}
}

func applyMessageCacheControl(messages []anthropic.MessageParam, limit messageBlockPos, cc anthropic.CacheControlEphemeralParam) messageBlockPos {
	for m := min(limit.msg, len(messages)-1); m >= 0; m-- {
		content := messages[m].Content
		maxB := len(content) - 1
		if m == limit.msg {
			maxB = min(limit.block, maxB)
		}
		for b := maxB; b >= 0; b-- {
			if setBlockCacheControl(&content[b], cc) {
				return messageBlockPos{m, b}
			}
		}
	}
	return messageBlockPos{-1, -1}
}

func setBlockCacheControl(block *anthropic.ContentBlockParamUnion, cc anthropic.CacheControlEphemeralParam) bool {
	switch {
	case block.OfText != nil:
		if block.OfText.Text == "" {
			return false
		}
		block.OfText.CacheControl = cc
	case block.OfImage != nil:
		block.OfImage.CacheControl = cc
	case block.OfDocument != nil:
		block.OfDocument.CacheControl = cc
	case block.OfSearchResult != nil:
		block.OfSearchResult.CacheControl = cc
	case block.OfToolUse != nil:
		block.OfToolUse.CacheControl = cc
	case block.OfToolResult != nil:
		block.OfToolResult.CacheControl = cc
	default:
		return false
	}
	return true
}

func parseToolArguments(raw string, index int) (any, error) {
	var args any = map[string]any{}
	if strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &args); err != nil {
			return nil, fmt.Errorf("tool call %d arguments: %w", index, err)
		}
	}
	return args, nil
}

func assistantBlocks(message *agentschema.Message, config providers.ModelConfig) ([]anthropic.ContentBlockParamUnion, error) {
	if message.Extra != nil {
		var rawBlocks []json.RawMessage
		matched, err := providers.DecodeContinuation(message.Extra, config, &rawBlocks)
		if err != nil {
			return nil, err
		}
		if matched {
			retained := llmhttp.RetainedToolCalls(message)
			blocks := make([]anthropic.ContentBlockParamUnion, 0, len(rawBlocks))
			for index, raw := range rawBlocks {
				var id struct {
					Type string `json:"type"`
					ID   string `json:"id"`
				}
				if err := json.Unmarshal(raw, &id); err != nil {
					return nil, fmt.Errorf("decode stored Anthropic content block %d identity: %w", index, err)
				}
				projected := append(json.RawMessage(nil), raw...)
				if id.Type == "tool_use" {
					call, ok := retained[strings.TrimSpace(id.ID)]
					if !ok {
						continue
					}
					input, err := parseToolArguments(call.Function.Arguments, index)
					if err != nil {
						return nil, err
					}
					var item map[string]any
					if err := json.Unmarshal(raw, &item); err != nil {
						return nil, fmt.Errorf("decode stored Anthropic tool block %d: %w", index, err)
					}
					item["id"], item["name"], item["input"] = call.ID, call.Function.Name, input
					if projected, err = json.Marshal(item); err != nil {
						return nil, fmt.Errorf("project stored Anthropic tool block %d: %w", index, err)
					}
				}
				var block anthropic.ContentBlockParamUnion
				if err := json.Unmarshal(projected, &block); err != nil {
					return nil, fmt.Errorf("decode stored Anthropic content block %d: %w", index, err)
				}
				blocks = append(blocks, block)
			}
			if len(blocks) > 0 || message.Content == "" {
				return blocks, nil
			}
		}
	}
	blocks := make([]anthropic.ContentBlockParamUnion, 0, 1+len(message.ToolCalls))
	if message.Content != "" || len(message.ToolCalls) == 0 {
		blocks = append(blocks, anthropic.NewTextBlock(message.Content))
	}
	for index, call := range message.ToolCalls {
		if call.Type != "" && call.Type != "function" {
			return nil, fmt.Errorf("tool call %d has unsupported type %q", index, call.Type)
		}
		args, err := parseToolArguments(call.Function.Arguments, index)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, anthropic.NewToolUseBlock(call.ID, args, call.Function.Name))
	}
	return blocks, nil
}

func requestTools(tools []*agentschema.ToolInfo) ([]anthropic.ToolUnionParam, error) {
	result := make([]anthropic.ToolUnionParam, 0, len(tools))
	for index, tool := range tools {
		if tool == nil || strings.TrimSpace(tool.Name) == "" {
			return nil, fmt.Errorf("anthropic messages tool %d: name is required", index)
		}
		schema := map[string]any{"properties": json.RawMessage(`{}`)}
		if tool.ParamsOneOf != nil {
			var err error
			if schema, err = tool.ParamsOneOf.ToJSONSchemaMap(); err != nil {
				return nil, fmt.Errorf("anthropic messages tool %q schema: %w", tool.Name, err)
			}
		}
		inputSchema := anthropic.ToolInputSchemaParam{Properties: schema["properties"], ExtraFields: map[string]any{}}
		if req, ok := schema["required"].(json.RawMessage); ok {
			if err := json.Unmarshal(req, &inputSchema.Required); err != nil {
				return nil, fmt.Errorf("anthropic messages tool %q required fields: %w", tool.Name, err)
			}
		}
		for k, v := range schema {
			if k != "type" && k != "properties" && k != "required" {
				inputSchema.ExtraFields[k] = v
			}
		}
		def := anthropic.ToolParam{Name: tool.Name, InputSchema: inputSchema}
		if tool.Desc != "" {
			def.Description = anthropic.String(tool.Desc)
		}
		result = append(result, anthropic.ToolUnionParam{OfTool: &def})
	}
	return result, nil
}

func requestToolChoice(choice *agentmodel.ToolChoice, toolCount int, supported bool) (anthropic.ToolChoiceUnionParam, error) {
	resolved, ok, err := llmhttp.ValidateToolChoice("anthropic messages", choice, toolCount, supported)
	if !ok || err != nil {
		return anthropic.ToolChoiceUnionParam{}, err
	}
	switch resolved {
	case agentmodel.ToolChoiceForbidden:
		v := anthropic.NewToolChoiceNoneParam()
		return anthropic.ToolChoiceUnionParam{OfNone: &v}, nil
	case agentmodel.ToolChoiceAllowed:
		return anthropic.ToolChoiceUnionParam{OfAuto: &anthropic.ToolChoiceAutoParam{}}, nil
	default:
		return anthropic.ToolChoiceUnionParam{OfAny: &anthropic.ToolChoiceAnyParam{}}, nil
	}
}

func applyThinking(params *anthropic.MessageNewParams, compat Compatibility, level providers.ThinkingLevel) error {
	if level == "" || level == providers.ThinkingLevelDefault {
		return nil
	}
	if level == providers.ThinkingLevelOff {
		disabled := anthropic.NewThinkingConfigDisabledParam()
		params.Thinking.OfDisabled = &disabled
		return nil
	}
	switch compat.ThinkingMode {
	case ThinkingModeAdaptive:
		params.Thinking.OfAdaptive = &anthropic.ThinkingConfigAdaptiveParam{}
	case ThinkingModeBudget:
		budget := compat.thinkingBudget(level)
		if budget >= params.MaxTokens {
			return fmt.Errorf("anthropic messages: thinking budget %d must be lower than max output tokens %d", budget, params.MaxTokens)
		}
		params.Thinking = anthropic.ThinkingConfigParamOfEnabled(budget)
	}
	if effort, ok := compat.mappedEffort(level); ok {
		params.OutputConfig.Effort = anthropic.OutputConfigEffort(effort)
	}
	return nil
}

func applyOutputFormat(params *anthropic.MessageNewParams, format *providers.OutputFormat) error {
	if format == nil || format.Type == "" || format.Type == providers.OutputFormatText {
		return nil
	}
	if format.Type != providers.OutputFormatJSONSchema && format.Type != providers.OutputFormatJSONObject {
		return fmt.Errorf("anthropic messages: unsupported output format %q", format.Type)
	}
	schema := map[string]any{"type": "object"}
	if format.Type == providers.OutputFormatJSONSchema {
		var err error
		if schema, err = llmhttp.DecodeJSONMap(format.Schema, false); err != nil {
			return fmt.Errorf("anthropic messages output format: %w", err)
		}
	}
	params.OutputConfig.Format = anthropic.JSONOutputFormatParam{Schema: schema}
	return nil
}

func requestOptions(extraBody map[string]any, mapping *providers.SessionKeyMapping, sessionKey string) []option.RequestOption {
	result := make([]option.RequestOption, 0, len(extraBody)+1)
	for _, key := range llmhttp.SortedKeys(extraBody) {
		result = append(result, option.WithJSONSet(providers.EscapeJSONPathKey(key), extraBody[key]))
	}
	if mapping != nil && sessionKey != "" {
		switch mapping.Location {
		case providers.SessionKeyLocationHeader:
			result = append(result, option.WithHeader(mapping.Name, sessionKey))
		case providers.SessionKeyLocationBody:
			result = append(result, option.WithJSONSet(providers.EscapeJSONPathKey(mapping.Name), sessionKey))
		}
	}
	return result
}
