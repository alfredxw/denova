package openairesponses

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
	sdk "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/param"
	"github.com/openai/openai-go/v3/responses"
	"github.com/openai/openai-go/v3/shared"
)

func (model *ChatModel) request(input []*agentschema.Message, opts ...agentmodel.ModelOption) (responses.ResponseNewParams, []option.RequestOption, error) {
	items, err := requestInput(input, model.config)
	if err != nil {
		return responses.ResponseNewParams{}, nil, err
	}
	common := agentmodel.GetCommonOptions(model.options, opts...)
	tools := common.Tools
	if common.ToolChoice != nil && len(common.AllowedToolNames) != 0 {
		tools = filterTools(tools, common.AllowedToolNames)
	}
	requestTools, err := requestTools(tools)
	if err != nil {
		return responses.ResponseNewParams{}, nil, err
	}
	toolChoice, err := requestToolChoice(common.ToolChoice, len(requestTools), *model.compatibility.SupportsToolChoice)
	if err != nil {
		return responses.ResponseNewParams{}, nil, err
	}

	params := responses.ResponseNewParams{
		Input:      responses.ResponseNewParamsInputUnion{OfInputItemList: items},
		Model:      shared.ResponsesModel(model.config.Model),
		Tools:      requestTools,
		ToolChoice: toolChoice,
	}
	switch model.compatibility.Store {
	case StoreModeFalse:
		params.Store = sdk.Bool(false)
	case StoreModeTrue:
		params.Store = sdk.Bool(true)
	}
	if model.compatibility.IncludeEncryptedReasoning {
		params.Include = []responses.ResponseIncludable{responses.ResponseIncludableReasoningEncryptedContent}
	}
	if model.config.Temperature != nil {
		params.Temperature = sdk.Float(float64(*model.config.Temperature))
	}
	maxTokens := model.config.MaxOutputTokens
	if common.MaxTokens != nil {
		maxTokens = common.MaxTokens
	}
	if maxTokens != nil {
		params.MaxOutputTokens = sdk.Int(int64(*maxTokens))
	}
	applyThinkingLevel(&params, model.compatibility, model.config.ThinkingLevel)
	if err := applyOutputFormat(&params, model.config.OutputFormat); err != nil {
		return responses.ResponseNewParams{}, nil, err
	}
	return params, model.requestOptions(common.SessionKey), nil
}

func requestInput(messages []*agentschema.Message, config providers.ModelConfig) (responses.ResponseInputParam, error) {
	result := make(responses.ResponseInputParam, 0, len(messages))
	imageCount := providers.NativeImageCount(messages)
	for index, message := range messages {
		if message == nil {
			return nil, fmt.Errorf("openai responses input message %d: nil message", index)
		}
		items, err := requestMessage(message, config, imageCount)
		if err != nil {
			return nil, fmt.Errorf("openai responses input message %d: %w", index, err)
		}
		result = append(result, items...)
	}
	return result, nil
}

func requestMessage(message *agentschema.Message, config providers.ModelConfig, imageCount int) ([]responses.ResponseInputItemUnionParam, error) {
	switch message.Role {
	case agentschema.System:
		role := responses.EasyInputMessageRole(message.Role)
		return []responses.ResponseInputItemUnionParam{
			responses.ResponseInputItemParamOfMessage(message.Content, role),
		}, nil
	case agentschema.User:
		hasNativeImage := false
		for _, attachment := range message.Attachments {
			if agentschema.IsNativeImageMediaType(attachment.MediaType) {
				hasNativeImage = true
				break
			}
		}
		if !hasNativeImage {
			return []responses.ResponseInputItemUnionParam{
				responses.ResponseInputItemParamOfMessage(agentschema.ModelUserContent(message), responses.EasyInputMessageRoleUser),
			}, nil
		}
		content := responses.ResponseInputMessageContentListParam{
			responses.ResponseInputContentParamOfInputText(agentschema.ModelUserContent(message)),
		}
		for _, attachment := range message.Attachments {
			if !agentschema.IsNativeImageMediaType(attachment.MediaType) {
				continue
			}
			prepared, err := config.PrepareImage(attachment, imageCount)
			if err != nil {
				return nil, err
			}
			image := responses.ResponseInputContentParamOfInputImage(responses.ResponseInputImageDetailAuto)
			image.OfInputImage.ImageURL = sdk.String(prepared.DataURL())
			content = append(content, image)
		}
		return []responses.ResponseInputItemUnionParam{
			responses.ResponseInputItemParamOfMessage(content, responses.EasyInputMessageRoleUser),
		}, nil
	case agentschema.Assistant:
		if replay, found, err := replayResponseOutput(message, config); found || err != nil {
			return replay, err
		}
		result := make([]responses.ResponseInputItemUnionParam, 0, 1+len(message.ToolCalls))
		if message.Content != "" || len(message.ToolCalls) == 0 {
			result = append(result, responses.ResponseInputItemParamOfMessage(message.Content, responses.EasyInputMessageRoleAssistant))
		}
		for callIndex, call := range message.ToolCalls {
			if call.Type != "" && call.Type != "function" {
				return nil, fmt.Errorf("tool call %d has unsupported type %q", callIndex, call.Type)
			}
			if strings.TrimSpace(call.ID) == "" || strings.TrimSpace(call.Function.Name) == "" {
				return nil, fmt.Errorf("tool call %d requires id and function name", callIndex)
			}
			result = append(result, responses.ResponseInputItemParamOfFunctionCall(
				call.Function.Arguments,
				call.ID,
				call.Function.Name,
			))
		}
		return result, nil
	case agentschema.ToolRole:
		if strings.TrimSpace(message.ToolCallID) == "" {
			return nil, fmt.Errorf("tool result requires tool call id")
		}
		if len(message.Attachments) > 0 {
			content := responses.ResponseFunctionCallOutputItemListParam{
				responses.ResponseFunctionCallOutputItemParamOfInputText(message.Content),
			}
			for _, attachment := range message.Attachments {
				prepared, err := config.PrepareImage(attachment, imageCount)
				if err != nil {
					return nil, err
				}
				content = append(content, responses.ResponseFunctionCallOutputItemUnionParam{
					OfInputImage: &responses.ResponseInputImageContentParam{ImageURL: sdk.String(prepared.DataURL()), Detail: "auto"},
				})
			}
			return []responses.ResponseInputItemUnionParam{
				responses.ResponseInputItemParamOfFunctionCallOutput(message.ToolCallID, content),
			}, nil
		}
		// A JSON-looking tool result deliberately remains a string. Changing it
		// to an object would alter the durable transcript's model projection.
		return []responses.ResponseInputItemUnionParam{
			responses.ResponseInputItemParamOfFunctionCallOutput(message.ToolCallID, message.Content),
		}, nil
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
	// The provider-neutral context normalizer may atomically remove malformed or
	// ambiguous tool call/result pairs. Continuation output is the provider's raw
	// response, so replaying it without consulting the normalized ToolCalls would
	// resurrect a removed function_call without its function_call_output. Strict
	// Responses endpoints reject that transcript and would turn a recoverable
	// tool error into a terminal model error.
	retainedToolCalls := make(map[string]agentschema.ToolCall, len(message.ToolCalls))
	for _, call := range message.ToolCalls {
		if callID := strings.TrimSpace(call.ID); callID != "" {
			retainedToolCalls[callID] = call
		}
	}
	items := make([]responses.ResponseInputItemUnionParam, 0, len(rawItems))
	for index, raw := range rawItems {
		var identity struct {
			Type   string `json:"type"`
			CallID string `json:"call_id"`
		}
		if err := json.Unmarshal(raw, &identity); err != nil {
			return nil, true, fmt.Errorf("decode stored Responses output item %d identity: %w", index, err)
		}
		projected := append(json.RawMessage(nil), raw...)
		if identity.Type == "function_call" {
			call, retained := retainedToolCalls[strings.TrimSpace(identity.CallID)]
			if !retained {
				continue
			}
			var item map[string]any
			if err := json.Unmarshal(raw, &item); err != nil {
				return nil, true, fmt.Errorf("decode stored Responses function call %d: %w", index, err)
			}
			item["call_id"] = call.ID
			item["name"] = call.Function.Name
			item["arguments"] = call.Function.Arguments
			projected, err = json.Marshal(item)
			if err != nil {
				return nil, true, fmt.Errorf("project stored Responses function call %d: %w", index, err)
			}
		}
		var validated responses.ResponseInputItemUnionParam
		if err := json.Unmarshal(projected, &validated); err != nil {
			return nil, true, fmt.Errorf("decode stored Responses output item %d: %w", index, err)
		}
		// Output and input message variants share the same `type: message`
		// discriminator. The SDK union decoder therefore selects its first message
		// variant and can silently discard output-only content parts, IDs, status,
		// and phase. Validate the durable JSON above, then use the SDK's supported
		// raw override so stateless continuation replay remains byte-for-byte exact.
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
	for index, tool := range tools {
		if tool == nil {
			return nil, fmt.Errorf("openai responses tool %d: nil tool", index)
		}
		if strings.TrimSpace(tool.Name) == "" {
			return nil, fmt.Errorf("openai responses tool %d: name is required", index)
		}
		parameters := map[string]any{"type": "object", "properties": map[string]any{}}
		if tool.ParamsOneOf != nil {
			var err error
			parameters, err = tool.ParamsOneOf.ToJSONSchemaMap()
			if err != nil {
				return nil, fmt.Errorf("openai responses tool %q schema: %w", tool.Name, err)
			}
		}
		definition := responses.ToolParamOfFunction(tool.Name, parameters, false)
		if tool.Desc != "" {
			definition.OfFunction.Description = sdk.String(tool.Desc)
		}
		result = append(result, definition)
	}
	return result, nil
}

func schemaMap(schema any) (map[string]any, error) {
	data, err := json.Marshal(schema)
	if err != nil {
		return nil, fmt.Errorf("marshal JSON Schema: %w", err)
	}
	result := map[string]any{}
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("decode JSON Schema: %w", err)
	}
	sortRequired(result)
	return result, nil
}

func sortRequired(value any) {
	switch typed := value.(type) {
	case map[string]any:
		if required, ok := typed["required"].([]any); ok {
			values := make([]string, 0, len(required))
			for _, item := range required {
				text, ok := item.(string)
				if !ok {
					values = nil
					break
				}
				values = append(values, text)
			}
			if values != nil {
				sort.Strings(values)
				typed["required"] = values
			}
		}
		for _, child := range typed {
			sortRequired(child)
		}
	case []any:
		for _, child := range typed {
			sortRequired(child)
		}
	}
}

func filterTools(tools []*agentschema.ToolInfo, names []string) []*agentschema.ToolInfo {
	allowed := make(map[string]struct{}, len(names))
	for _, name := range names {
		allowed[name] = struct{}{}
	}
	result := make([]*agentschema.ToolInfo, 0, len(tools))
	for _, tool := range tools {
		if tool == nil {
			continue
		}
		if _, ok := allowed[tool.Name]; ok {
			result = append(result, tool)
		}
	}
	return result
}

func requestToolChoice(choice *agentmodel.ToolChoice, toolCount int, supported bool) (responses.ResponseNewParamsToolChoiceUnion, error) {
	result := responses.ResponseNewParamsToolChoiceUnion{}
	if choice == nil {
		return result, nil
	}
	if !supported {
		return result, fmt.Errorf("openai responses: endpoint does not support tool_choice")
	}
	switch *choice {
	case agentmodel.ToolChoiceForbidden:
		result.OfToolChoiceMode = sdk.Opt(responses.ToolChoiceOptionsNone)
	case agentmodel.ToolChoiceAllowed:
		result.OfToolChoiceMode = sdk.Opt(responses.ToolChoiceOptionsAuto)
	case agentmodel.ToolChoiceForced:
		if toolCount == 0 {
			return result, fmt.Errorf("openai responses: forced tool choice has no available tools")
		}
		result.OfToolChoiceMode = sdk.Opt(responses.ToolChoiceOptionsRequired)
	default:
		return result, fmt.Errorf("openai responses: unsupported tool choice %q", *choice)
	}
	return result, nil
}

func applyThinkingLevel(params *responses.ResponseNewParams, compatibility Compatibility, level providers.ThinkingLevel) {
	if compatibility.ReasoningContext != ReasoningContextOmit {
		params.Reasoning.Context = shared.ReasoningContext(compatibility.ReasoningContext)
	}
	effort, ok := compatibility.mappedEffort(level)
	if !ok {
		return
	}
	params.Reasoning.Effort = shared.ReasoningEffort(effort)
	if level != providers.ThinkingLevelOff && compatibility.ReasoningSummary == ReasoningSummaryAuto {
		params.Reasoning.Summary = shared.ReasoningSummaryAuto
	}
}

func (model *ChatModel) requestOptions(sessionKey string) []option.RequestOption {
	keys := make([]string, 0, len(model.compatibility.ExtraBody))
	for key := range model.compatibility.ExtraBody {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]option.RequestOption, 0, len(keys))
	for _, key := range keys {
		result = append(result, option.WithJSONSet(escapeJSONPathKey(key), model.compatibility.ExtraBody[key]))
	}
	if mapping := model.config.SessionKeyMapping; mapping != nil && sessionKey != "" {
		switch mapping.Location {
		case providers.SessionKeyLocationHeader:
			result = append(result, option.WithHeader(mapping.Name, sessionKey))
		case providers.SessionKeyLocationBody:
			result = append(result, option.WithJSONSet(escapeJSONPathKey(mapping.Name), sessionKey))
		}
	}
	return result
}

func escapeJSONPathKey(key string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `.`, `\.`, `:`, `\:`, `#`, `\#`, `@`, `\@`)
	return replacer.Replace(key)
}

func applyOutputFormat(params *responses.ResponseNewParams, format *providers.OutputFormat) error {
	if format == nil || format.Type == "" {
		return nil
	}
	switch format.Type {
	case providers.OutputFormatText:
		value := shared.NewResponseFormatTextParam()
		params.Text.Format.OfText = &value
	case providers.OutputFormatJSONObject:
		value := shared.NewResponseFormatJSONObjectParam()
		params.Text.Format.OfJSONObject = &value
	case providers.OutputFormatJSONSchema:
		schema, err := schemaMap(format.Schema)
		if err != nil {
			return fmt.Errorf("openai responses output format: %w", err)
		}
		value := responses.ResponseFormatTextJSONSchemaConfigParam{
			Name:   format.Name,
			Schema: schema,
			Strict: sdk.Bool(format.Strict),
		}
		if format.Description != "" {
			value.Description = sdk.String(format.Description)
		}
		params.Text.Format.OfJSONSchema = &value
	default:
		return fmt.Errorf("openai responses: unsupported output format %q", format.Type)
	}
	return nil
}
