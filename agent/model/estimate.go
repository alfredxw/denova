package model

import (
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"sync"
	"time"
	"unicode"

	agentschema "github.com/alfredxw/denova/agent/schema"
	_ "golang.org/x/image/webp"
)

// InputEstimateVersion changes when local token-counting units change.
const InputEstimateVersion uint16 = 3

// InputSize measures context capacity (text + native vision tokens, and JSON envelope bytes).
type InputSize struct {
	Tokens int
	Bytes  int
}

// InputEstimator supplies a model's visual token policy to shared request accounting.
type InputEstimator struct {
	ImageTokens func(width, height int) int
}

// ModelInputEstimator is an optional model capability exposing a custom visual token policy.
type ModelInputEstimator interface {
	InputEstimator() InputEstimator
}

func InputEstimatorForModel(model BaseChatModel) InputEstimator {
	if capability, ok := model.(ModelInputEstimator); ok {
		return capability.InputEstimator()
	}
	return InputEstimator{}
}

func (estimator InputEstimator) Estimate(messages []*agentschema.Message, tools []*agentschema.ToolInfo) (InputSize, error) {
	encoded, err := json.Marshal(struct {
		Messages []*agentschema.Message  `json:"messages"`
		Tools    []*agentschema.ToolInfo `json:"tools,omitempty"`
	}{messages, tools})
	if err != nil {
		return InputSize{}, fmt.Errorf("serialize model input for estimation: %w", err)
	}
	size := InputSize{Tokens: EstimateRequestTextTokens(messages, tools), Bytes: len(encoded)}
	for _, message := range messages {
		if message == nil || (message.Role != agentschema.User && message.Role != agentschema.ToolRole) {
			continue
		}
		for _, attachment := range message.Attachments {
			if !agentschema.IsNativeImageMediaType(attachment.MediaType) {
				continue
			}
			config, err := attachmentImageSize(attachment)
			if err != nil {
				return InputSize{}, err
			}
			tokens := 1844
			if estimator.ImageTokens != nil {
				tokens = estimator.ImageTokens(config.Width, config.Height)
			}
			if tokens <= 0 {
				return InputSize{}, fmt.Errorf("image token estimator returned %d for %q", tokens, attachment.Name)
			}
			size.Tokens += tokens
		}
	}
	return size, nil
}

type cachedImageDimensions struct {
	size    int64
	modTime time.Time
	config  image.Config
}

var (
	imageDimensionsMu    sync.RWMutex
	imageDimensionsCache = map[string]cachedImageDimensions{}
)

const maxCachedImageDimensions = 256

func attachmentImageSize(attachment agentschema.Attachment) (image.Config, error) {
	path := agentschema.AttachmentFilePath(attachment)
	info, err := os.Stat(path)
	if err != nil {
		return image.Config{}, fmt.Errorf("inspect attached image %q: %w", attachment.Name, err)
	}
	if !info.Mode().IsRegular() {
		return image.Config{}, fmt.Errorf("attached image %q is not a regular file", attachment.Name)
	}
	imageDimensionsMu.RLock()
	if cached, ok := imageDimensionsCache[path]; ok && cached.size == info.Size() && cached.modTime.Equal(info.ModTime()) {
		imageDimensionsMu.RUnlock()
		return cached.config, nil
	}
	imageDimensionsMu.RUnlock()

	file, err := os.Open(path)
	if err != nil {
		return image.Config{}, fmt.Errorf("inspect attached image %q: %w", attachment.Name, err)
	}
	defer file.Close()
	config, _, err := image.DecodeConfig(file)
	if err != nil {
		return image.Config{}, fmt.Errorf("decode attached image %q dimensions: %w", attachment.Name, err)
	}
	if config.Width <= 0 || config.Height <= 0 {
		return image.Config{}, fmt.Errorf("attached image %q has invalid dimensions", attachment.Name)
	}
	imageDimensionsMu.Lock()
	if len(imageDimensionsCache) >= maxCachedImageDimensions {
		clear(imageDimensionsCache)
	}
	imageDimensionsCache[path] = cachedImageDimensions{size: info.Size(), modTime: info.ModTime(), config: config}
	imageDimensionsMu.Unlock()
	return config, nil
}

// CapacityAwareTokenReserve returns the smallest planning reserve that keeps a
// configured response cap feasible by the maintenance trigger.
func CapacityAwareTokenReserve(baseReserve, maxOutputTokens, contextWindowTokens int, triggerRatio float64) int {
	baseReserve = max(0, baseReserve)
	if maxOutputTokens <= 0 || contextWindowTokens <= 0 || triggerRatio <= 0 || triggerRatio >= 1 {
		return baseReserve
	}
	triggerHeadroom := max(0, contextWindowTokens-int(float64(contextWindowTokens)*triggerRatio))
	return max(baseReserve, max(0, maxOutputTokens-triggerHeadroom))
}

func EstimateMessagesTextTokens(messages []*agentschema.Message) int {
	tokens := 0
	for _, message := range messages {
		tokens += EstimateMessageTextTokens(message)
	}
	return tokens
}

func EstimateMessageTextTokens(message *agentschema.Message) int {
	if message == nil {
		return 0
	}
	content := message.Content
	if message.Role == agentschema.User {
		content = agentschema.ModelUserContent(message)
	}
	tokens := 4 + EstimateTextTokens(string(message.Role))
	bodyTokens := EstimateTextTokens(content) + EstimateTextTokens(message.ReasoningContent)
	if len(message.ToolCalls) > 0 {
		if encoded, err := json.Marshal(message.ToolCalls); err == nil {
			bodyTokens += EstimateTextTokens(string(encoded))
		}
	}
	if len(message.MultiContent) > 0 {
		if encoded, err := json.Marshal(message.MultiContent); err == nil {
			bodyTokens += EstimateTextTokens(string(encoded))
		}
	}
	if len(message.UserInputMultiContent) > 0 {
		if encoded, err := json.Marshal(message.UserInputMultiContent); err == nil {
			bodyTokens += EstimateTextTokens(string(encoded))
		}
	}
	if len(message.AssistantGenMultiContent) > 0 {
		if encoded, err := json.Marshal(message.AssistantGenMultiContent); err == nil {
			bodyTokens += EstimateTextTokens(string(encoded))
		}
	}
	if continuation, ok := message.Extra[agentschema.ExtraKeyProviderContinuation]; ok && continuation != nil {
		bodyTokens = max(bodyTokens, estimateContinuationTokens(continuation))
	}
	return tokens + bodyTokens + EstimateTextTokens(message.ToolName) + EstimateTextTokens(message.ToolCallID)
}

func estimateContinuationTokens(raw any) int {
	encoded, err := json.Marshal(raw)
	if err != nil || len(encoded) == 0 {
		return 0
	}
	var envelope struct {
		Payload json.RawMessage `json:"payload"`
	}
	target := encoded
	if json.Unmarshal(encoded, &envelope) == nil && len(envelope.Payload) > 0 {
		target = envelope.Payload
	}
	var decoded any
	if json.Unmarshal(target, &decoded) != nil {
		return 0
	}
	return estimateContinuationValueTokens(decoded)
}

func estimateContinuationValueTokens(value any) int {
	switch typed := value.(type) {
	case string:
		return EstimateTextTokens(typed)
	case []any:
		total := 0
		for _, item := range typed {
			total += estimateContinuationValueTokens(item)
		}
		return total
	case map[string]any:
		total := 0
		for key, item := range typed {
			switch key {
			case "type", "id", "call_id", "role", "status", "phase":
				continue
			}
			total += estimateContinuationValueTokens(item)
		}
		return total
	default:
		return 0
	}
}

// EstimateTextTokens keeps the established mixed ASCII/CJK estimate stable.
func EstimateTextTokens(content string) int {
	if content == "" {
		return 0
	}
	tokens, asciiRunes := 0, 0
	flushASCII := func() {
		if asciiRunes > 0 {
			tokens += (asciiRunes + 3) / 4
			asciiRunes = 0
		}
	}
	for _, value := range content {
		if value <= unicode.MaxASCII {
			asciiRunes++
		} else {
			flushASCII()
			tokens++
		}
	}
	flushASCII()
	return max(1, tokens)
}

func EstimateRequestTextTokens(messages []*agentschema.Message, tools []*agentschema.ToolInfo) int {
	tokens := EstimateMessagesTextTokens(messages)
	if len(tools) > 0 {
		if encoded, err := json.Marshal(tools); err == nil {
			tokens += EstimateTextTokens(string(encoded))
		}
	}
	return max(1, tokens)
}
