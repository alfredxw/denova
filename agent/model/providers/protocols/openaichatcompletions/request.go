package openaichatcompletions

import (
	"fmt"
	"maps"
	"strings"

	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/llmhttp"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/openaiclient"
	agentschema "github.com/alfredxw/denova/agent/schema"
	sdk "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/shared"
)

func (m *ChatModel) request(input []*agentschema.Message, stream bool, opts ...agentmodel.ModelOption) (sdk.ChatCompletionNewParams, []option.RequestOption, error) {
	messages, err := requestMessages(input, m.compatibility, m.config)
	if err != nil {
		return sdk.ChatCompletionNewParams{}, nil, err
	}
	common := agentmodel.GetCommonOptions(m.options, opts...)
	tools, err := requestTools(providers.SelectTools(common))
	if err != nil {
		return sdk.ChatCompletionNewParams{}, nil, err
	}
	toolChoice, err := requestToolChoice(common.ToolChoice, len(tools), *m.compatibility.SupportsToolChoice)
	if err != nil {
		return sdk.ChatCompletionNewParams{}, nil, err
	}
	params := sdk.ChatCompletionNewParams{
		Messages: messages, Model: shared.ChatModel(m.config.Model), Tools: tools, ToolChoice: toolChoice,
	}
	if m.config.Temperature != nil {
		params.Temperature = sdk.Float(float64(*m.config.Temperature))
	}
	if maxTokens := providers.EffectiveMaxOutputTokens(m.config.MaxOutputTokens, common.MaxTokens); maxTokens != nil {
		if m.compatibility.MaxTokensField == MaxTokensFieldMaxCompletionTokens {
			params.MaxCompletionTokens = sdk.Int(int64(*maxTokens))
		} else {
			params.MaxTokens = sdk.Int(int64(*maxTokens))
		}
	}
	if stream && *m.compatibility.SupportsStreamUsage {
		params.StreamOptions.IncludeUsage = sdk.Bool(true)
	}
	return params, m.requestOptions(common.SessionKey), nil
}

func requestMessages(messages []*agentschema.Message, compat Compatibility, config providers.ModelConfig) ([]sdk.ChatCompletionMessageParamUnion, error) {
	result := make([]sdk.ChatCompletionMessageParamUnion, 0, len(messages))
	imageCount := providers.NativeImageCount(messages)
	var toolImages []sdk.ChatCompletionContentPartUnionParam
	for i, message := range messages {
		if message == nil {
			return nil, fmt.Errorf("openai request message %d: nil message", i)
		}
		if message.Role == agentschema.System && len(result) == 1 && result[0].OfSystem != nil {
			result[0].OfSystem.Content.OfString = sdk.String(result[0].OfSystem.Content.OfString.Value + "\n\n" + message.Content)
			continue
		}
		mapped, err := requestMessage(message, compat, config, imageCount)
		if err != nil {
			return nil, fmt.Errorf("openai request message %d: %w", i, err)
		}
		result = append(result, mapped)
		if message.Role == agentschema.ToolRole {
			for _, att := range message.Attachments {
				prepared, err := config.PrepareImage(att, imageCount)
				if err != nil {
					return nil, fmt.Errorf("openai request tool image %d: %w", i, err)
				}
				toolImages = append(toolImages,
					sdk.TextContentPart(fmt.Sprintf("Image from tool call %q (%s).", message.ToolCallID, att.Name)),
					sdk.ImageContentPart(sdk.ChatCompletionContentPartImageImageURLParam{URL: prepared.DataURL(), Detail: "auto"}),
				)
			}
		}
		if len(toolImages) > 0 && (i+1 == len(messages) || messages[i+1] == nil || messages[i+1].Role != agentschema.ToolRole) {
			result = append(result, sdk.UserMessage(toolImages))
			toolImages = nil
		}
	}
	return result, nil
}

func requestMessage(message *agentschema.Message, compat Compatibility, config providers.ModelConfig, imageCount int) (sdk.ChatCompletionMessageParamUnion, error) {
	switch message.Role {
	case agentschema.System:
		res := sdk.SystemMessage(message.Content)
		if message.Name != "" {
			res.OfSystem.Name = sdk.String(message.Name)
		}
		return res, nil
	case agentschema.User:
		content := agentschema.ModelUserContent(message)
		var res sdk.ChatCompletionMessageParamUnion
		if !llmhttp.HasNativeImage(message.Attachments) {
			res = sdk.UserMessage(content)
		} else {
			parts := []sdk.ChatCompletionContentPartUnionParam{sdk.TextContentPart(content)}
			for _, att := range message.Attachments {
				if !agentschema.IsNativeImageMediaType(att.MediaType) {
					continue
				}
				img, err := config.PrepareImage(att, imageCount)
				if err != nil {
					return sdk.ChatCompletionMessageParamUnion{}, err
				}
				parts = append(parts, sdk.ImageContentPart(sdk.ChatCompletionContentPartImageImageURLParam{URL: img.DataURL(), Detail: "auto"}))
			}
			res = sdk.UserMessage(parts)
		}
		if message.Name != "" {
			res.OfUser.Name = sdk.String(message.Name)
		}
		return res, nil
	case agentschema.Assistant:
		var cont chatContinuation
		if _, err := providers.DecodeContinuation(message.Extra, config, &cont); err != nil {
			return sdk.ChatCompletionMessageParamUnion{}, err
		}
		assistant := sdk.ChatCompletionAssistantMessageParam{}
		if message.Content != "" || len(message.ToolCalls) == 0 || compat.RequiresAssistantToolContent {
			assistant.Content.OfString = sdk.String(message.Content)
		}
		if message.Name != "" {
			assistant.Name = sdk.String(message.Name)
		}
		extra := map[string]any{}
		if compat.shouldReplayReasoning(message, config.ThinkingLevel) && message.ReasoningContent != "" {
			extra[compat.ReasoningContentField] = message.ReasoningContent
		}
		if len(cont.ExtraContent) != 0 {
			extra["extra_content"] = cont.ExtraContent
		}
		assistant.SetExtraFields(extra)
		for i, call := range message.ToolCalls {
			if call.Type != "" && call.Type != "function" {
				return sdk.ChatCompletionMessageParamUnion{}, fmt.Errorf("tool call %d has unsupported type %q", i, call.Type)
			}
			fn := sdk.ChatCompletionMessageFunctionToolCallParam{
				ID:       call.ID,
				Function: sdk.ChatCompletionMessageFunctionToolCallFunctionParam{Name: call.Function.Name, Arguments: call.Function.Arguments},
			}
			if extraContent := cont.ToolCalls[call.ID]; len(extraContent) != 0 {
				fn.SetExtraFields(map[string]any{"extra_content": extraContent})
			}
			assistant.ToolCalls = append(assistant.ToolCalls, sdk.ChatCompletionMessageToolCallUnionParam{OfFunction: &fn})
		}
		return sdk.ChatCompletionMessageParamUnion{OfAssistant: &assistant}, nil
	case agentschema.ToolRole:
		return sdk.ToolMessage(message.Content, message.ToolCallID), nil
	default:
		return sdk.ChatCompletionMessageParamUnion{}, fmt.Errorf("unsupported role %q", message.Role)
	}
}

func requestTools(tools []*agentschema.ToolInfo) ([]sdk.ChatCompletionToolUnionParam, error) {
	if tools == nil {
		return nil, nil
	}
	result := make([]sdk.ChatCompletionToolUnionParam, 0, len(tools))
	for i, tool := range tools {
		if tool == nil || strings.TrimSpace(tool.Name) == "" {
			return nil, fmt.Errorf("openai request tool %d: name is required", i)
		}
		def := shared.FunctionDefinitionParam{Name: tool.Name}
		if tool.Desc != "" {
			def.Description = sdk.String(tool.Desc)
		}
		if tool.ParamsOneOf != nil {
			params, err := tool.ParamsOneOf.ToJSONSchemaMap()
			if err != nil {
				return nil, fmt.Errorf("openai request tool %q schema: %w", tool.Name, err)
			}
			if params != nil {
				def.Parameters = shared.FunctionParameters(params)
			}
		}
		result = append(result, sdk.ChatCompletionFunctionTool(def))
	}
	return result, nil
}

func requestToolChoice(choice *agentmodel.ToolChoice, toolCount int, supported bool) (sdk.ChatCompletionToolChoiceOptionUnionParam, error) {
	resolved, ok, err := llmhttp.ValidateToolChoice("openai request", choice, toolCount, supported)
	if !ok || err != nil {
		return sdk.ChatCompletionToolChoiceOptionUnionParam{}, err
	}
	modes := map[agentmodel.ToolChoice]string{
		agentmodel.ToolChoiceForbidden: "none",
		agentmodel.ToolChoiceAllowed:   "auto",
		agentmodel.ToolChoiceForced:    "required",
	}
	return sdk.ChatCompletionToolChoiceOptionUnionParam{OfAuto: sdk.String(modes[resolved])}, nil
}

func (m *ChatModel) requestOptions(sessionKey string) []option.RequestOption {
	extra := maps.Clone(m.extraFields)
	if extra == nil {
		extra = map[string]any{}
	}
	maps.Copy(extra, m.compatibility.thinkingFields(m.config.ThinkingLevel))
	var res []option.RequestOption
	if effort, ok := m.compatibility.mappedEffort(m.config.ThinkingLevel); ok {
		res = append(res, option.WithJSONSet("reasoning_effort", effort))
	}
	if format := chatResponseFormat(m.config.OutputFormat); format != nil {
		res = append(res, option.WithJSONSet("response_format", format))
	}
	return openaiclient.AppendExtraBodyOptions(res, extra, m.config.SessionKeyMapping, sessionKey)
}

func chatResponseFormat(format *providers.OutputFormat) any {
	if format == nil || format.Type == "" {
		return nil
	}
	res := map[string]any{"type": string(format.Type)}
	if format.Type != providers.OutputFormatJSONSchema {
		return res
	}
	js := map[string]any{"name": format.Name, "schema": format.Schema, "strict": format.Strict}
	if format.Description != "" {
		js["description"] = format.Description
	}
	res["json_schema"] = js
	return res
}
