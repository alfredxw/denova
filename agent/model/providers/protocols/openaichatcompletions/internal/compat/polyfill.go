// Package compat contains compatibility repairs for non-standard providers
// that expose an OpenAI-compatible Chat Completions endpoint.
package compat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"

	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

// Config contains only the endpoint traits needed by compatibility repairs.
type Config struct {
	Model                 string
	RepairInlineThinking  bool
	RequestReasoningSplit bool
}

// Wrap returns a possibly-decorated chat model that hides provider-specific
// quirks. If the model needs no polyfill, the original is returned untouched.
func Wrap(cm agentmodel.ToolCallingChatModel, cfg Config) agentmodel.ToolCallingChatModel {
	if polyfills := detect(cfg); len(polyfills) > 0 {
		slog.InfoContext(context.Background(), fmt.Sprintf("[providercompat] Wrap called: applying %d polyfill(s) model=%q", len(polyfills), cfg.Model))
		cm = chain(cm, polyfills)
	}
	return cm
}

// ExtraRequestFields returns provider-specific fields that should be merged
// into the request body (e.g. reasoning_split to ask the API to return
// thinking via the standard reasoning_content field). Called once when
// building the chat model config, before any request is sent.
func ExtraRequestFields(cfg Config) map[string]any {
	out := map[string]any{}
	if cfg.RequestReasoningSplit {
		// Ask the provider to return thinking via the standard
		// reasoning_content field, instead of embedding it in content.
		out["reasoning_split"] = true
	}
	return out
}

type polyfill interface {
	apply(agentmodel.ToolCallingChatModel) agentmodel.ToolCallingChatModel
}

// detect inspects the config and returns the polyfill chain to apply.
// Order matters: later polyfills see output of earlier ones.
func detect(cfg Config) []polyfill {
	var out []polyfill
	if cfg.RepairInlineThinking {
		out = append(out, inlineThinkPolyfill{})
	}
	return out
}

func chain(cm agentmodel.ToolCallingChatModel, ps []polyfill) agentmodel.ToolCallingChatModel {
	for _, p := range ps {
		cm = p.apply(cm)
	}
	return cm
}

// -----------------------------------------------------------------------------
// Polyfill: some providers (or fallback paths) still emit <think>…</think>
// inline. Strip them from content and surface as ReasoningContent if missing.
// -----------------------------------------------------------------------------

type inlineThinkPolyfill struct{}

func (inlineThinkPolyfill) apply(inner agentmodel.ToolCallingChatModel) agentmodel.ToolCallingChatModel {
	return &inlineThinkModel{inner: inner}
}

type inlineThinkModel struct {
	inner agentmodel.ToolCallingChatModel
}

func (m *inlineThinkModel) InputEstimator() agentmodel.InputEstimator {
	if model, ok := m.inner.(agentmodel.ModelInputEstimator); ok {
		return model.InputEstimator()
	}
	return agentmodel.InputEstimator{}
}

func (m *inlineThinkModel) Generate(ctx context.Context, in []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentschema.Message, error) {
	msg, err := m.inner.Generate(ctx, in, opts...)
	if err != nil || msg == nil {
		return msg, err
	}
	stripInlineThink(msg)
	return msg, nil
}

func (m *inlineThinkModel) Stream(ctx context.Context, in []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	sr, err := m.inner.Stream(ctx, in, opts...)
	if err != nil {
		return nil, err
	}
	repair := &inlineThinkStreamRepair{}
	return transformMessageStream(sr, repair.push, repair.flush), nil
}

func (m *inlineThinkModel) WithTools(tools []*agentschema.ToolInfo) (agentmodel.ToolCallingChatModel, error) {
	inner, err := m.inner.WithTools(tools)
	if err != nil {
		return nil, err
	}
	return &inlineThinkModel{inner: inner}, nil
}

func stripInlineThink(msg *agentschema.Message) {
	if msg == nil || msg.Content == "" {
		return
	}
	clean, thinking := stripThinkTagsSimple(msg.Content)
	if thinking != "" && strings.TrimSpace(msg.ReasoningContent) == "" {
		msg.ReasoningContent = thinking
	}
	msg.Content = clean
}

// stripThinkTagsSimple removes paired/unclosed <think>…</think> and orphan </think>
// prelude in one shot. Used on whole-message content (post-stream concat), so
// regex is fine — no cross-chunk state to maintain. The agent package's
// thinkTagExtractor handles the streaming variant separately.
func stripThinkTagsSimple(s string) (content, thinking string) {
	// paired <think>…</think> (lazy, may not find anything if unclosed)
	paired := regexp.MustCompile(`(?is)<think>(.*?)(?:</think>|$)`)
	matches := paired.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		// no <think> opener: maybe an orphan </think> prelude
		if idx := strings.Index(strings.ToLower(s), "</think>"); idx >= 0 {
			prelude := strings.TrimSpace(s[:idx])
			if prelude != "" {
				thinking = prelude
			}
			content = strings.TrimLeft(s[idx+len("</think>"):], " \t\r\n")
		} else {
			content = s
		}
		return content, thinking
	}
	var contentBuilder, thinkBuilder strings.Builder
	last := 0
	for _, m := range matches {
		if m[0] > last {
			contentBuilder.WriteString(s[last:m[0]])
		}
		thinkBuilder.WriteString(s[m[2]:m[3]])
		last = m[1]
	}
	contentBuilder.WriteString(s[last:])
	// also strip any orphan </think> remaining in the content tail
	content = paired.ReplaceAllString(contentBuilder.String(), "")
	// and any orphan </think> fragments
	content = regexp.MustCompile(`(?i)\n?</think>\s*`).ReplaceAllString(content, "")
	content = strings.TrimLeft(content, " \t\r\n")
	return content, thinkBuilder.String()
}

type streamEmitFunc func(*agentschema.Message)

func transformMessageStream(
	input *agentstream.StreamReader[*agentschema.Message],
	push func(*agentschema.Message, streamEmitFunc),
	flush func(streamEmitFunc),
) *agentstream.StreamReader[*agentschema.Message] {
	output, writer := agentstream.Pipe[*agentschema.Message](1)
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				writer.Send(nil, fmt.Errorf("providercompat stream transform panic: %v", recovered))
			}
			writer.Close()
			input.Close()
		}()
		emit := func(message *agentschema.Message) {
			if message == nil || emptyMessage(message) {
				return
			}
			writer.Send(message, nil)
		}
		for {
			frame, err := input.Recv()
			if errors.Is(err, io.EOF) {
				if flush != nil {
					flush(emit)
				}
				return
			}
			if err != nil {
				writer.Send(nil, err)
				return
			}
			if push != nil {
				push(frame, emit)
			} else {
				emit(frame)
			}
		}
	}()
	return output
}

func emptyMessage(message *agentschema.Message) bool {
	return message.Content == "" &&
		message.ReasoningContent == "" &&
		len(message.ToolCalls) == 0 &&
		len(message.MultiContent) == 0 &&
		len(message.UserInputMultiContent) == 0 &&
		len(message.AssistantGenMultiContent) == 0 &&
		message.ResponseMeta == nil
}

type inlineThinkStreamRepair struct {
	buffer  string
	inThink bool
}

func (r *inlineThinkStreamRepair) push(frame *agentschema.Message, emit streamEmitFunc) {
	if frame == nil {
		return
	}
	if frame.Content == "" {
		emit(frame)
		return
	}
	if frame.ReasoningContent != "" {
		emit(messageWithThinking(frame, frame.ReasoningContent))
	}
	r.buffer += frame.Content
	r.drain(frame, emit)
}

func (r *inlineThinkStreamRepair) flush(emit streamEmitFunc) {
	if r.buffer == "" {
		return
	}
	base := &agentschema.Message{Role: agentschema.Assistant}
	if r.inThink {
		emit(messageWithThinking(base, r.buffer))
	} else {
		clean, thinking := stripThinkTagsSimple(r.buffer)
		if thinking != "" {
			emit(messageWithThinking(base, thinking))
		}
		if clean != "" {
			emit(messageWithContent(base, clean))
		}
	}
	r.buffer = ""
	r.inThink = false
}

func (r *inlineThinkStreamRepair) drain(base *agentschema.Message, emit streamEmitFunc) {
	const openTag = "<think>"
	const closeTag = "</think>"
	for r.buffer != "" {
		if r.inThink {
			closeIndex := indexFold(r.buffer, closeTag)
			if closeIndex >= 0 {
				if closeIndex > 0 {
					emit(messageWithThinking(base, r.buffer[:closeIndex]))
				}
				r.buffer = strings.TrimLeft(r.buffer[closeIndex+len(closeTag):], " \t\r\n")
				r.inThink = false
				continue
			}
			keep := partialTagSuffixLength(r.buffer, closeTag)
			if keep > 0 {
				if len(r.buffer) > keep {
					emit(messageWithThinking(base, r.buffer[:len(r.buffer)-keep]))
					r.buffer = r.buffer[len(r.buffer)-keep:]
				}
				return
			}
			emit(messageWithThinking(base, r.buffer))
			r.buffer = ""
			return
		}

		openIndex := indexFold(r.buffer, openTag)
		closeIndex := indexFold(r.buffer, closeTag)
		if closeIndex >= 0 && (openIndex < 0 || closeIndex < openIndex) {
			if closeIndex > 0 {
				emit(messageWithThinking(base, r.buffer[:closeIndex]))
			}
			r.buffer = strings.TrimLeft(r.buffer[closeIndex+len(closeTag):], " \t\r\n")
			continue
		}
		if openIndex >= 0 {
			if openIndex > 0 {
				emit(messageWithContent(base, r.buffer[:openIndex]))
			}
			r.buffer = r.buffer[openIndex+len(openTag):]
			r.inThink = true
			continue
		}
		keep := partialTagSuffixLength(r.buffer, openTag, closeTag)
		if keep > 0 {
			if len(r.buffer) > keep {
				emit(messageWithContent(base, r.buffer[:len(r.buffer)-keep]))
				r.buffer = r.buffer[len(r.buffer)-keep:]
			}
			return
		}
		emit(messageWithContent(base, r.buffer))
		r.buffer = ""
	}
}

func messageWithContent(base *agentschema.Message, content string) *agentschema.Message {
	if base == nil {
		return &agentschema.Message{Role: agentschema.Assistant, Content: content}
	}
	message := *base
	message.Content = content
	message.ToolCalls = nil
	message.ReasoningContent = ""
	return &message
}

func messageWithThinking(base *agentschema.Message, thinking string) *agentschema.Message {
	if base == nil {
		return &agentschema.Message{Role: agentschema.Assistant, ReasoningContent: thinking}
	}
	message := *base
	message.Content = ""
	message.ToolCalls = nil
	message.ReasoningContent = thinking
	return &message
}

func indexFold(value, needle string) int {
	return strings.Index(strings.ToLower(value), strings.ToLower(needle))
}

func partialTagSuffixLength(value string, tags ...string) int {
	maxLength := 0
	for _, tag := range tags {
		limit := len(tag) - 1
		if len(value) < limit {
			limit = len(value)
		}
		for length := limit; length > 0; length-- {
			if strings.EqualFold(value[len(value)-length:], tag[:length]) {
				if length > maxLength {
					maxLength = length
				}
				break
			}
		}
	}
	return maxLength
}
