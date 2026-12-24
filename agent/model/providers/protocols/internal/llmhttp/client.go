// Package llmhttp owns shared transport policy and protocol adapter helpers.
package llmhttp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime/debug"
	"slices"
	"sort"
	"strings"

	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

// Client preserves caller transport settings without mutating its client,
// applies hardened transport liveness defaults when no custom Transport is
// configured, enforces per-attempt header/stream-idle deadlines, and checks
// serialized bodies against known official endpoint byte limits.
func Client(configured *http.Client) *http.Client {
	client := &http.Client{}
	if configured != nil {
		*client = *configured
	}
	transport := client.Transport
	if transport == nil {
		transport = sharedDefaultTransport()
	}
	client.Transport = requestLimitTransport{
		next: newLivenessTransport(transport, DefaultResponseHeaderTimeout, DefaultStreamIdleTimeout),
	}
	return client
}

type requestLimitTransport struct{ next http.RoundTripper }

func (t requestLimitTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var limit int64
	switch strings.ToLower(req.URL.Hostname()) {
	case "api.anthropic.com":
		limit = 32 << 20
	case "api.openai.com":
		limit = 512 << 20
	}
	if limit == 0 || req.Body == nil {
		return t.next.RoundTrip(req)
	}
	size := req.ContentLength
	if size <= 0 {
		data, err := io.ReadAll(io.LimitReader(req.Body, limit+1))
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		req = req.Clone(req.Context())
		req.Body = io.NopCloser(bytes.NewReader(data))
		size = int64(len(data))
	}
	if size > limit {
		_ = req.Body.Close()
		return nil, &providers.APIError{
			StatusCode: http.StatusRequestEntityTooLarge, Kind: "request_too_large",
			Message: fmt.Sprintf("serialized model request exceeds endpoint byte limit: bytes=%d limit=%d", size, limit),
		}
	}
	return t.next.RoundTrip(req)
}

func ValidateConfig(config providers.ModelConfig, protocol providers.ProtocolID, label string) (providers.ModelConfig, error) {
	if config.Protocol != protocol {
		return providers.ModelConfig{}, fmt.Errorf("%s: protocol must be %q", label, protocol)
	}
	if strings.TrimSpace(string(config.Provider)) == "" {
		return providers.ModelConfig{}, fmt.Errorf("%s: provider is required", label)
	}
	if strings.TrimSpace(config.Model) == "" {
		return providers.ModelConfig{}, fmt.Errorf("%s: model is required", label)
	}
	if strings.TrimSpace(config.BaseURL) == "" {
		return providers.ModelConfig{}, fmt.Errorf("%s: base URL is required", label)
	}
	cloned, err := config.Clone()
	if err != nil {
		return providers.ModelConfig{}, fmt.Errorf("%s config: %w", label, err)
	}
	return cloned, nil
}

func CallError(ctx context.Context, err error, adapt func(error) error) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return adapt(err)
}

// RunStream bridges a streaming producer into a capacity-one pipe with panic recovery.
func RunStream(run func(send func(*agentschema.Message, error) bool)) *agentstream.StreamReader[*agentschema.Message] {
	reader, writer := agentstream.Pipe[*agentschema.Message](1)
	go func() {
		defer writer.Close()
		defer func() {
			if value := recover(); value != nil {
				writer.Send(nil, &agentstream.PanicError{Value: value, Stack: append([]byte(nil), debug.Stack()...)})
			}
		}()
		run(writer.Send)
	}()
	return reader
}

func DefaultBool(p **bool, v bool) {
	if *p == nil {
		*p = &v
	}
}

func CheckEnum[T ~string](label, field string, val *T, def T, allowed ...T) error {
	if *val == "" {
		*val = def
	}
	if !slices.Contains(allowed, *val) {
		return fmt.Errorf("%s: unsupported %s %q", label, field, *val)
	}
	return nil
}

func ValidateToolChoice(label string, choice *agentmodel.ToolChoice, toolCount int, supported bool) (agentmodel.ToolChoice, bool, error) {
	if choice == nil {
		return "", false, nil
	}
	if !supported {
		return "", false, fmt.Errorf("%s: endpoint does not support tool_choice", label)
	}
	switch *choice {
	case agentmodel.ToolChoiceForbidden, agentmodel.ToolChoiceAllowed:
		return *choice, true, nil
	case agentmodel.ToolChoiceForced:
		if toolCount == 0 {
			return "", false, fmt.Errorf("%s: forced tool choice has no available tools", label)
		}
		return *choice, true, nil
	default:
		return "", false, fmt.Errorf("%s: unsupported tool choice %q", label, *choice)
	}
}

func ValidateEffortMap(label string, m map[string]string) error {
	for k, v := range m {
		if strings.TrimSpace(k) == "" {
			return fmt.Errorf("%s: effort map contains an empty source", label)
		}
		m[k] = strings.TrimSpace(v)
	}
	return nil
}

func MappedEffort(supported bool, effortMap map[string]string, level providers.ThinkingLevel, offValue string) (string, bool) {
	if level == "" || level == providers.ThinkingLevelDefault || !supported || (level == providers.ThinkingLevelOff && offValue == "") {
		return "", false
	}
	if mapped, ok := effortMap[string(level)]; ok {
		return mapped, mapped != ""
	}
	if level == providers.ThinkingLevelOff {
		return offValue, true
	}
	return string(level), true
}

func RetainedToolCalls(msg *agentschema.Message) map[string]agentschema.ToolCall {
	out := make(map[string]agentschema.ToolCall, len(msg.ToolCalls))
	for _, call := range msg.ToolCalls {
		if id := strings.TrimSpace(call.ID); id != "" {
			out[id] = call
		}
	}
	return out
}

func HasNativeImage(atts []agentschema.Attachment) bool {
	for _, att := range atts {
		if agentschema.IsNativeImageMediaType(att.MediaType) {
			return true
		}
	}
	return false
}

func DecodeJSONMap(schema any, sortReq bool) (map[string]any, error) {
	data, err := json.Marshal(schema)
	if err != nil {
		return nil, fmt.Errorf("marshal JSON Schema: %w", err)
	}
	result := map[string]any{}
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("decode JSON Schema: %w", err)
	}
	if sortReq {
		sortRequired(result)
	}
	return result, nil
}

func sortRequired(value any) {
	switch typed := value.(type) {
	case map[string]any:
		if req, ok := typed["required"].([]any); ok {
			vals := make([]string, 0, len(req))
			for _, item := range req {
				s, ok := item.(string)
				if !ok {
					vals = nil
					break
				}
				vals = append(vals, s)
			}
			if vals != nil {
				sort.Strings(vals)
				typed["required"] = vals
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

func FirstHeader(h http.Header, names ...string) string {
	if h == nil {
		return ""
	}
	for _, name := range names {
		if v := strings.TrimSpace(h.Get(name)); v != "" {
			return v
		}
	}
	return ""
}

func SortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func DedupeAndSortModels(in []providers.ModelInfo) []providers.ModelInfo {
	out := make([]providers.ModelInfo, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, m := range in {
		id := strings.TrimSpace(m.ID)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, providers.ModelInfo{ID: id, DisplayName: strings.TrimSpace(m.DisplayName), OwnedBy: strings.TrimSpace(m.OwnedBy)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func ContinuationMessage(config providers.ModelConfig, payload any) (*agentschema.Message, error) {
	cont, err := providers.NewContinuation(config, payload)
	if err != nil {
		return nil, err
	}
	return &agentschema.Message{Role: agentschema.Assistant, Extra: map[string]any{providers.ExtraKeyContinuation: cont}}, nil
}

func ResponseExtra(provider, protocol, responseID, model, reqKey, reqID string) map[string]any {
	out := map[string]any{"provider": provider, "protocol": protocol}
	if reqID != "" {
		out[reqKey] = reqID
	}
	if responseID != "" {
		out["response_id"] = responseID
	}
	if model != "" {
		out["model"] = model
	}
	return out
}
