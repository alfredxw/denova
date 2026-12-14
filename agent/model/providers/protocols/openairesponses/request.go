package openairesponses

import (
	"encoding/json"
	"fmt"
	"strings"

	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/llmhttp"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/openaiclient"
	agentschema "github.com/alfredxw/denova/agent/schema"
	sdk "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/responses"
	"github.com/openai/openai-go/v3/shared"
)

func (m *ChatModel) request(input []*agentschema.Message, opts ...agentmodel.ModelOption) (responses.ResponseNewParams, []option.RequestOption, error) {
	items, err := requestInput(input, m.config)
	if err != nil {
		return responses.ResponseNewParams{}, nil, err
	}
	common := agentmodel.GetCommonOptions(m.options, opts...)
	tools, err := requestTools(providers.SelectTools(common))
	if err != nil {
		return responses.ResponseNewParams{}, nil, err
	}
	toolChoice, err := requestToolChoice(common.ToolChoice, len(tools), *m.compatibility.SupportsToolChoice)
	if err != nil {
		return responses.ResponseNewParams{}, nil, err
	}
	params := responses.ResponseNewParams{
		Input: responses.ResponseNewParamsInputUnion{OfInputItemList: items},
		Model: shared.ResponsesModel(m.config.Model), Tools: tools, ToolChoice: toolChoice,
	}
	if m.compatibility.Store == StoreModeFalse {
		params.Store = sdk.Bool(false)
	} else if m.compatibility.Store == StoreModeTrue {
		params.Store = sdk.Bool(true)
	}
	if m.compatibility.IncludeEncryptedReasoning {
		params.Include = []responses.ResponseIncludable{responses.ResponseIncludableReasoningEncryptedContent}
	}
	if m.config.Temperature != nil {
		params.Temperature = sdk.Float(float64(*m.config.Temperature))
	}
	if maxTokens := providers.EffectiveMaxOutputTokens(m.config.MaxOutputTokens, common.MaxTokens); maxTokens != nil {
		params.MaxOutputTokens = sdk.Int(int64(*maxTokens))
	}
	applyThinkingLevel(&params, m.compatibility, m.config.ThinkingLevel)
	if err := applyOutputFormat(&params, m.config.OutputFormat); err != nil {
		return responses.ResponseNewParams{}, nil, err
	}
	return params, openaiclient.AppendExtraBodyOptions(nil, m.compatibility.ExtraBody, m.config.SessionKeyMapping, common.SessionKey), nil
}

func requestInput(messages []*agentschema.Message, config providers.ModelConfig) (responses.ResponseInputParam, error) {
	result := make(responses.ResponseInputParam, 0, len(messages))
	imageCount := providers.NativeImageCount(messages)
	for i, message := range messages {
		if message == nil {
			return nil, fmt.Errorf("openai responses input message %d: nil message", i)
		}
		items, err := requestMessage(message, config, imageCount)
		if err != nil {
			return nil, fmt.Errorf("openai responses input message %d: %w", i, err)
		}
		result = append(result, items...)
	}
	return result, nil
}

func requestMessage(message *agentschema.Message, config providers.ModelConfig, imageCount int) ([]responses.ResponseInputItemUnionParam, error) {
	switch message.Role {
	case agentschema.System:
		return []responses.ResponseInputItemUnionParam{responses.ResponseInputItemParamOfMessage(message.Content, responses.EasyInputMessageRole(message.Role))}, nil
	case agentschema.User:
		if !llmhttp.HasNativeImage(message.Attachments) {
			return []responses.ResponseInputItemUnionParam{responses.ResponseInputItemParamOfMessage(agentschema.ModelUserContent(message), responses.EasyInputMessageRoleUser)}, nil
		}
		content := responses.ResponseInputMessageContentListParam{responses.ResponseInputContentParamOfInputText(agentschema.ModelUserContent(message))}
		for _, att := range message.Attachments {
			if !agentschema.IsNativeImageMediaType(att.MediaType) {
				continue
			}
			prepared, err := config.PrepareImage(att, imageCount)
			if err != nil {
				return nil, err
			}
			img := responses.ResponseInputContentParamOfInputImage(responses.ResponseInputImageDetailAuto)
			img.OfInputImage.ImageURL = sdk.String(prepared.DataURL())
			content = append(content, img)
		}
		return []responses.ResponseInputItemUnionParam{responses.ResponseInputItemParamOfMessage(content, responses.EasyInputMessageRoleUser)}, nil
	case agentschema.Assistant:
		if replay, found, err := replayResponseOutput(message, config); found || err != nil {
			return replay, err
		}
		result := make([]responses.ResponseInputItemUnionParam, 0, 1+len(message.ToolCalls))
		if message.Content != "" || len(message.ToolCalls) == 0 {
			result = append(result, responses.ResponseInputItemParamOfMessage(message.Content, responses.EasyInputMessageRoleAssistant))
		}
		for i, call := range message.ToolCalls {
			if call.Type != "" && call.Type != "function" {
				return nil, fmt.Errorf("tool call %d has unsupported type %q", i, call.Type)
			}
			if strings.TrimSpace(call.ID) == "" || strings.TrimSpace(call.Function.Name) == "" {
				return nil, fmt.Errorf("tool call %d requires id and function name", i)
			}
			result = append(result, responses.ResponseInputItemParamOfFunctionCall(call.Function.Arguments, call.ID, call.Function.Name))
		}
		return result, nil
	case agentschema.ToolRole:
		if strings.TrimSpace(message.ToolCallID) == "" {
			return nil, fmt.Errorf("tool result requires tool call id")
		}
		if len(message.Attachments) > 0 {
			content := responses.ResponseFunctionCallOutputItemListParam{responses.ResponseFunctionCallOutputItemParamOfInputText(message.Content)}
			for _, att := range message.Attachments {
				prepared, err := config.PrepareImage(att, imageCount)
				if err != nil {
					return nil, err
				}
				content = append(content, responses.ResponseFunctionCallOutputItemUnionParam{
					OfInputImage: &responses.ResponseInputImageContentParam{ImageURL: sdk.String(prepared.DataURL()), Detail: "auto"},
				})
			}
			return []responses.ResponseInputItemUnionParam{responses.ResponseInputItemParamOfFunctionCallOutput(message.ToolCallID, content)}, nil
		}
		return []responses.ResponseInputItemUnionParam{responses.ResponseInputItemParamOfFunctionCallOutput(message.ToolCallID, message.Content)}, nil
	default:
		return nil, fmt.Errorf("unsupported role %q", message.Role)
	}
}

func replayResponseOutput(message *agentschema.Message, config providers.ModelConfig) ([]responses.ResponseInputItemUnionParam, bool, error) {
	if message == nil || message.Extra == nil {
		return nil, false, nil
	}
	var rawItems []json.RawMessage
	matched, err := providers.DecodeContinuation(message.Extra, config, &rawItems)
	if err != nil || !matched {
		return nil, matched, err
	}
	retained := llmhttp.RetainedToolCalls(message)
	items := make([]responses.ResponseInputItemUnionParam, 0, len(rawItems))
	for i, raw := range rawItems {
		var id struct {
			Type   string `json:"type"`
			CallID string `json:"call_id"`
		}
		if err := json.Unmarshal(raw, &id); err != nil {
			return nil, true, fmt.Errorf("decode stored Responses output item %d identity: %w", i, err)
		}
		projected := append(json.RawMessage(nil), raw...)
		if id.Type == "function_call" {
			call, ok := retained[strings.TrimSpace(id.CallID)]
			if !ok {
				continue
			}
			var item map[string]any
			if err := json.Unmarshal(raw, &item); err != nil {
				return nil, true, fmt.Errorf("decode stored Responses function call %d: %w", i, err)
			}
			item["call_id"], item["name"], item["arguments"] = call.ID, call.Function.Name, call.Function.Arguments
			if projected, err = json.Marshal(item); err != nil {
				return nil, true, fmt.Errorf("project stored Responses function call %d: %w", i, err)
			}
		}
		var validated responses.ResponseInputItemUnionParam
		if err := json.Unmarshal(projected, &validated); err != nil {
			return nil, true, fmt.Errorf("decode stored Responses output item %d: %w", i, err)
		}
		// Raw override preserves output-only fields (id, status, phase) lost by union decoding.
		items = append(items, param.Override[responses.ResponseInputItemUnionParam](projected))
	}
	if len(items) == 0 && message.Content != "" {
		return nil, false, nil
	}
	return items, true, nil
}

func requestTools(tools []*agentschema.ToolInfo) ([]responses.ToolUnionParam, error) {
	if tools == nil {
		return nil, nil
	}
	result := make([]responses.ToolUnionParam, 0, len(tools))
	for i, tool := range tools {
		if tool == nil || strings.TrimSpace(tool.Name) == "" {
			return nil, fmt.Errorf("openai responses tool %d: name is required", i)
		}
		params := map[string]any{"type": "object", "properties": map[string]any{}}
		if tool.ParamsOneOf != nil {
			var err error
			if params, err = tool.ParamsOneOf.ToJSONSchemaMap(); err != nil {
				return nil, fmt.Errorf("openai responses tool %q schema: %w", tool.Name, err)
			}
		}
		def := responses.ToolParamOfFunction(tool.Name, params, false)
		if tool.Desc != "" {
			def.OfFunction.Description = sdk.String(tool.Desc)
		}
		result = append(result, def)
	}
	return result, nil
}

func requestToolChoice(choice *agentmodel.ToolChoice, toolCount int, supported bool) (responses.ResponseNewParamsToolChoiceUnion, error) {
	resolved, ok, err := llmhttp.ValidateToolChoice("openai responses", choice, toolCount, supported)
	if !ok || err != nil {
		return responses.ResponseNewParamsToolChoiceUnion{}, err
	}
	modes := map[agentmodel.ToolChoice]responses.ToolChoiceOptions{
		agentmodel.ToolChoiceForbidden: responses.ToolChoiceOptionsNone,
		agentmodel.ToolChoiceAllowed:   responses.ToolChoiceOptionsAuto,
		agentmodel.ToolChoiceForced:    responses.ToolChoiceOptionsRequired,
	}
	return responses.ResponseNewParamsToolChoiceUnion{OfToolChoiceMode: sdk.Opt(modes[resolved])}, nil
}

func applyThinkingLevel(params *responses.ResponseNewParams, compat Compatibility, level providers.ThinkingLevel) {
	if compat.ReasoningContext != ReasoningContextOmit {
		params.Reasoning.Context = shared.ReasoningContext(compat.ReasoningContext)
	}
	if effort, ok := compat.mappedEffort(level); ok {
		params.Reasoning.Effort = shared.ReasoningEffort(effort)
		if level != providers.ThinkingLevelOff && compat.ReasoningSummary == ReasoningSummaryAuto {
			params.Reasoning.Summary = shared.ReasoningSummaryAuto
		}
	}
}

func applyOutputFormat(params *responses.ResponseNewParams, format *providers.OutputFormat) error {
	if format == nil || format.Type == "" {
		return nil
	}
	switch format.Type {
	case providers.OutputFormatText:
		v := shared.NewResponseFormatTextParam()
		params.Text.Format.OfText = &v
	case providers.OutputFormatJSONObject:
		v := shared.NewResponseFormatJSONObjectParam()
		params.Text.Format.OfJSONObject = &v
	case providers.OutputFormatJSONSchema:
		schema, err := llmhttp.DecodeJSONMap(format.Schema, true)
		if err != nil {
			return fmt.Errorf("openai responses output format: %w", err)
		}
		v := responses.ResponseFormatTextJSONSchemaConfigParam{Name: format.Name, Schema: schema, Strict: sdk.Bool(format.Strict)}
		if format.Description != "" {
			v.Description = sdk.String(format.Description)
		}
		params.Text.Format.OfJSONSchema = &v
	default:
		return fmt.Errorf("openai responses: unsupported output format %q", format.Type)
	}
	return nil
}
