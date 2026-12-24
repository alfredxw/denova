package googlegenerativeai

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/llmhttp"
	agentschema "github.com/alfredxw/denova/agent/schema"
	"google.golang.org/genai"
)

const (
	extraKeyRequestID  = "google-request-id"
	extraKeyResponseID = "response_id"
)

func responseMessage(resp *genai.GenerateContentResponse, config providers.ModelConfig) (*agentschema.Message, error) {
	if resp == nil {
		return nil, fmt.Errorf("google generative AI: empty response")
	}
	cand := firstCandidate(resp)
	if cand == nil || cand.Content == nil {
		if resp.PromptFeedback != nil && resp.PromptFeedback.BlockReasonMessage != "" {
			return nil, fmt.Errorf("google generative AI: %s", resp.PromptFeedback.BlockReasonMessage)
		}
		return nil, fmt.Errorf("google generative AI: response has no candidate")
	}
	msg := &agentschema.Message{
		Role:         agentschema.Assistant,
		ResponseMeta: &agentschema.ResponseMeta{FinishReason: string(cand.FinishReason), Usage: responseUsage(resp.UsageMetadata)},
		Extra:        responseExtra(resp, config),
	}
	var content, reasoning strings.Builder
	replayParts := make([]*genai.Part, 0, len(cand.Content.Parts))
	toolIdx := 0
	for _, orig := range cand.Content.Parts {
		if orig == nil {
			continue
		}
		part := responsePart(orig)
		if partReplayable(part) {
			replayParts = append(replayParts, part)
		}
		if part.Thought {
			reasoning.WriteString(part.Text)
		} else if part.Text != "" {
			content.WriteString(part.Text)
		}
		if part.FunctionCall != nil {
			tc, err := encodeFunctionCall(part.FunctionCall, &toolIdx, "google generative AI")
			if err != nil {
				return nil, err
			}
			msg.ToolCalls = append(msg.ToolCalls, tc)
		}
	}
	msg.Content, msg.ReasoningContent = content.String(), reasoning.String()
	if len(replayParts) > 0 {
		cont, err := providers.NewContinuation(config, replayParts)
		if err != nil {
			return nil, err
		}
		msg.Extra[providers.ExtraKeyContinuation] = cont
	}
	return msg, nil
}

func encodeFunctionCall(fc *genai.FunctionCall, nextIdx *int, scope string) (agentschema.ToolCall, error) {
	args, err := json.Marshal(fc.Args)
	if err != nil {
		return agentschema.ToolCall{}, fmt.Errorf("%s: encode tool call %q: %w", scope, fc.Name, err)
	}
	idx := *nextIdx
	*nextIdx++
	return agentschema.ToolCall{
		Index: &idx, ID: fc.ID, Type: "function",
		Function: agentschema.FunctionCall{Name: fc.Name, Arguments: string(args)},
	}, nil
}

func firstCandidate(resp *genai.GenerateContentResponse) *genai.Candidate {
	if resp == nil {
		return nil
	}
	for _, c := range resp.Candidates {
		if c != nil && c.Index == 0 {
			return c
		}
	}
	if len(resp.Candidates) != 0 {
		return resp.Candidates[0]
	}
	return nil
}

func responseUsage(usage *genai.GenerateContentResponseUsageMetadata) *agentschema.TokenUsage {
	if usage == nil {
		return nil
	}
	return &agentschema.TokenUsage{
		PromptTokens:            int(usage.PromptTokenCount),
		CompletionTokens:        int(usage.CandidatesTokenCount + usage.ThoughtsTokenCount),
		TotalTokens:             int(usage.TotalTokenCount),
		PromptTokenDetails:      agentschema.PromptTokenDetails{CachedTokens: int(usage.CachedContentTokenCount)},
		CompletionTokensDetails: agentschema.CompletionTokensDetails{ReasoningTokens: int(usage.ThoughtsTokenCount)},
	}
}

func responseExtra(resp *genai.GenerateContentResponse, config providers.ModelConfig) map[string]any {
	var id, model, reqID string
	if resp != nil {
		id, model = resp.ResponseID, resp.ModelVersion
		if resp.SDKHTTPResponse != nil {
			reqID = llmhttp.FirstHeader(resp.SDKHTTPResponse.Headers, "x-request-id", "request-id", "x-goog-request-id")
		}
	}
	return llmhttp.ResponseExtra(string(config.Provider), string(providers.ProtocolGoogleGenerativeAI), id, model, extraKeyRequestID, reqID)
}

type streamState struct {
	parts         []*genai.Part
	finishReason  genai.FinishReason
	nextToolIndex int
	sentMetadata  bool
}

func (s *streamState) convert(resp *genai.GenerateContentResponse, config providers.ModelConfig) ([]*agentschema.Message, error) {
	if resp == nil {
		return nil, nil
	}
	cand := firstCandidate(resp)
	var out []*agentschema.Message
	if !s.sentMetadata {
		out = append(out, &agentschema.Message{Role: agentschema.Assistant, Extra: responseExtra(resp, config)})
		s.sentMetadata = true
	}
	if cand != nil && cand.Content != nil {
		for _, part := range cand.Content.Parts {
			if part == nil {
				continue
			}
			part = responsePart(part)
			s.appendPart(part)
			msg := &agentschema.Message{Role: agentschema.Assistant}
			if part.Thought {
				msg.ReasoningContent = part.Text
			} else {
				msg.Content = part.Text
			}
			if part.FunctionCall != nil {
				tc, err := encodeFunctionCall(part.FunctionCall, &s.nextToolIndex, "google generative AI stream")
				if err != nil {
					return nil, err
				}
				msg.ToolCalls = []agentschema.ToolCall{tc}
			}
			if msg.Content != "" || msg.ReasoningContent != "" || len(msg.ToolCalls) != 0 {
				out = append(out, msg)
			}
		}
	}
	if cand != nil && cand.FinishReason != "" && cand.FinishReason != genai.FinishReasonUnspecified {
		s.finishReason = cand.FinishReason
	}
	if s.finishReason != "" || resp.UsageMetadata != nil {
		out = append(out, &agentschema.Message{
			Role:         agentschema.Assistant,
			ResponseMeta: &agentschema.ResponseMeta{FinishReason: string(s.finishReason), Usage: responseUsage(resp.UsageMetadata)},
		})
	}
	return out, nil
}

func (s *streamState) finish(config providers.ModelConfig) (*agentschema.Message, error) {
	if s.finishReason == "" {
		return nil, fmt.Errorf("google generative AI stream ended without a finish reason")
	}
	if len(s.parts) == 0 {
		return nil, nil
	}
	return llmhttp.ContinuationMessage(config, s.parts)
}

func responsePart(orig *genai.Part) *genai.Part {
	part := *orig
	if orig.FunctionCall != nil {
		call := *orig.FunctionCall
		if call.Args == nil {
			call.Args = map[string]any{}
		}
		if call.ID == "" {
			call.ID = "gemini_" + rand.Text()
		}
		part.FunctionCall = &call
	}
	return &part
}

// appendPart merges SSE text fragments and trailing signatures into replayable parts
// while dropping dataless unsigned chunks (e.g. trailing {"text":""}).
func (s *streamState) appendPart(part *genai.Part) {
	if !partReplayable(part) {
		return
	}
	if len(s.parts) > 0 {
		last := s.parts[len(s.parts)-1]
		if !partHasData(part) && len(last.ThoughtSignature) == 0 && isTextPart(last) && (!part.Thought || last.Thought) {
			last.ThoughtSignature = part.ThoughtSignature
			return
		}
		if isTextPart(part) && isTextPart(last) && last.Thought == part.Thought && len(last.ThoughtSignature) == 0 {
			last.Text += part.Text
			last.ThoughtSignature = part.ThoughtSignature
			return
		}
	}
	s.parts = append(s.parts, part)
}

func partHasNonTextData(p *genai.Part) bool {
	return p.InlineData != nil || p.FileData != nil || p.FunctionCall != nil || p.FunctionResponse != nil ||
		p.ExecutableCode != nil || p.CodeExecutionResult != nil || p.ToolCall != nil || p.ToolResponse != nil
}

func partHasData(p *genai.Part) bool    { return p != nil && (p.Text != "" || partHasNonTextData(p)) }
func partReplayable(p *genai.Part) bool { return partHasData(p) || (p != nil && len(p.ThoughtSignature) > 0) }
func isTextPart(p *genai.Part) bool     { return p != nil && p.Text != "" && !partHasNonTextData(p) }
