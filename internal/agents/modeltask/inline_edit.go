package modeltask

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"

	"denova/config"
	"denova/internal/agents/modelio"
	agentrun "denova/internal/agents/run"

	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

// InlineEditMode identifies the surface owning an inline prose edit request.
type InlineEditMode string

const (
	InlineEditModeWriting  InlineEditMode = "writing"
	InlineEditModeLore     InlineEditMode = "lore"
	InlineEditModeGameTurn InlineEditMode = "game_turn"
)

const (
	InlineEditMaxInstructionChars    = 2000
	InlineEditMaxSelectionChars      = 8000
	InlineEditMaxBeforeChars         = 2000
	InlineEditMaxAfterChars          = 1500
	InlineEditMaxPreviousResultChars = 12000
	InlineEditMaxStyleChars          = 4000
	InlineEditMaxLoreItems           = 6
	InlineEditMaxLoreChars           = 3000
)

var (
	ErrInlineEditModelNotConfigured  = errors.New("inline edit requires a configured direct language model")
	ErrInlineEditInvalidMode         = errors.New("unsupported inline edit mode")
	ErrInlineEditInstructionRequired = errors.New("inline edit instruction is required")
	ErrInlineEditSelectionTooLong    = errors.New("inline edit selection exceeds maximum length")
)

type InlineEditLoreContext struct {
	Name        string
	Type        string
	Description string
}

type InlineEditRequest struct {
	Mode           InlineEditMode
	Instruction    string
	Selection      string
	Before         string
	After          string
	PreviousResult string
	StyleGuidance  string
	LoreItems      []InlineEditLoreContext
}

func ValidateInlineEditMode(mode InlineEditMode) bool {
	return mode == InlineEditModeWriting || mode == InlineEditModeLore || mode == InlineEditModeGameTurn
}

func ResolveInlineEditModel(cfg *config.Config, agentKind string) (providers.ModelConfig, error) {
	if cfg == nil {
		return providers.ModelConfig{}, ErrInlineEditModelNotConfigured
	}
	modelCfg, err := modelio.ConfigForAgent(cfg, agentKind)
	if err != nil {
		return providers.ModelConfig{}, fmt.Errorf("resolve inline edit model configuration: %w", err)
	}
	if strings.TrimSpace(modelCfg.Model) == "" || (strings.TrimSpace(modelCfg.APIKey) == "" && !isLoopbackBaseURL(modelCfg.BaseURL)) {
		return providers.ModelConfig{}, ErrInlineEditModelNotConfigured
	}
	return modelCfg, nil
}

func ValidateInlineEditRequest(req InlineEditRequest) error {
	if !ValidateInlineEditMode(req.Mode) {
		return ErrInlineEditInvalidMode
	}
	if strings.TrimSpace(req.Instruction) == "" {
		return ErrInlineEditInstructionRequired
	}
	for _, check := range []struct {
		name, value string
		limit       int
	}{
		{"instruction", req.Instruction, InlineEditMaxInstructionChars},
		{"selection", req.Selection, InlineEditMaxSelectionChars},
		{"previous draft", req.PreviousResult, InlineEditMaxPreviousResultChars},
	} {
		if len([]rune(check.value)) > check.limit {
			return fmt.Errorf("%w: %s exceeds %d characters", ErrInlineEditSelectionTooLong, check.name, check.limit)
		}
	}
	return nil
}

// StreamInlineEdit streams one tool-free localized prose edit or insertion.
func StreamInlineEdit(ctx context.Context, cfg *config.Config, agentKind string, req InlineEditRequest, onDelta func(string) error) (string, error) {
	if err := ValidateInlineEditRequest(req); err != nil {
		return "", err
	}
	modelCfg, err := ResolveInlineEditModel(cfg, agentKind)
	if err != nil {
		return "", err
	}
	var runErr error
	traceCtx, finishTrace := agentrun.WithStandaloneTrace(ctx, cfg, agentKind, "inline_edit", "stream", map[string]any{
		"mode": string(req.Mode), "selection_chars": len([]rune(req.Selection)),
		"instruction_chars": len([]rune(req.Instruction)), "lore_count": len(req.LoreItems),
		"has_style": strings.TrimSpace(req.StyleGuidance) != "", "is_refinement": strings.TrimSpace(req.PreviousResult) != "",
	})
	defer func() { finishTrace(runErr) }()

	cm, err := modelio.NewChatModel(traceCtx, modelCfg)
	if err != nil {
		runErr = err
		return "", fmt.Errorf("create inline edit model: %w", err)
	}
	messages := []*agentschema.Message{
		agentschema.SystemMessage(buildInlineEditSystemPrompt(req)),
		agentschema.UserMessage(buildInlineEditUserPrompt(req)),
	}
	if err := modelio.ValidateConfiguredInput(cfg, agentKind, messages, nil); err != nil {
		runErr = err
		return "", err
	}
	slog.InfoContext(ctx, fmt.Sprintf("[inline-edit] stream begin agent=%s mode=%s model=%q selection_chars=%d lore_count=%d refinement=%t",
		agentKind, req.Mode, modelCfg.Model, len([]rune(req.Selection)), len(req.LoreItems), strings.TrimSpace(req.PreviousResult) != ""))

	span, callID, llmTraceCtx := agentrun.BeginLLMCallTrace(traceCtx, agentKind, "inline_edit", "stream", modelCfg, messages, nil, true)
	reader, err := cm.Stream(llmTraceCtx, messages, agentmodel.WithoutTools())
	if err != nil {
		agentrun.FinishLLMCallTrace(span, callID, agentKind, "inline_edit", "stream", modelCfg.Model, 0, nil, err, nil)
		runErr = err
		return "", fmt.Errorf("start inline edit stream: %w", err)
	}
	defer reader.Close()

	var raw strings.Builder
	var lastUsage *agentschema.TokenUsage
	for {
		chunk, recvErr := reader.Recv()
		if errors.Is(recvErr, io.EOF) {
			break
		}
		if recvErr != nil {
			agentrun.FinishLLMCallTrace(span, callID, agentKind, "inline_edit", "stream", modelCfg.Model, 0, nil, recvErr, nil)
			runErr = recvErr
			return "", fmt.Errorf("read inline edit stream: %w", recvErr)
		}
		if chunk == nil {
			continue
		}
		if chunk.ResponseMeta != nil && chunk.ResponseMeta.Usage != nil {
			lastUsage = chunk.ResponseMeta.Usage
		}
		if chunk.Content == "" {
			continue
		}
		raw.WriteString(chunk.Content)
		if onDelta != nil {
			if err := onDelta(chunk.Content); err != nil {
				agentrun.FinishLLMCallTrace(span, callID, agentKind, "inline_edit", "stream", modelCfg.Model, 0, nil, err, nil)
				runErr = err
				return "", err
			}
		}
	}
	result := normalizeInlineEditOutput(req.Selection, raw.String())
	finalMsg := agentschema.AssistantMessage(result, nil)
	if lastUsage != nil {
		finalMsg.ResponseMeta = &agentschema.ResponseMeta{Usage: lastUsage}
	}
	agentrun.FinishLLMCallTrace(span, callID, agentKind, "inline_edit", "stream", modelCfg.Model, 0, finalMsg, nil, nil)
	slog.InfoContext(ctx, fmt.Sprintf("[inline-edit] stream done agent=%s mode=%s output_chars=%d", agentKind, req.Mode, len([]rune(result))))
	return result, nil
}

func buildInlineEditSystemPrompt(req InlineEditRequest) string {
	var b strings.Builder
	b.WriteString("You are Denova's inline prose editor. Perform one surgical localized text edit without calling tools.\nCore rules:\n" +
		"- Output ONLY the replacement or inserted prose. Never add explanations, greetings, labels, XML tags, or commentary.\n" +
		"- Do not wrap your output in Markdown code fences unless the target selection itself uses code fences.\n" +
		"- Match the language, point of view, tense, punctuation habits, and Markdown formatting of the surrounding text.\n" +
		"- Keep names, facts, and relationships faithful to any provided lore references and surrounding context.\n" +
		"- Do not repeat text that already appears immediately before or after the edit range.\n")
	switch req.Mode {
	case InlineEditModeWriting:
		b.WriteString("- Surface: novel manuscript editor. Preserve literary flow and paragraph rhythm.\n")
	case InlineEditModeLore:
		b.WriteString("- Surface: structured lore and worldbuilding entry. Keep setting details clear, concrete, and concise, preserving any [[reference]] links when relevant.\n")
	case InlineEditModeGameTurn:
		b.WriteString("- Surface: interactive story turn prose revision. Preserve immersive narrative voice and continuity; do not emit state-ledger markers, metadata blocks, or numbered choice lists unless already part of the target selection.\n")
	}
	if req.Selection == "" {
		b.WriteString("- Operation: insert new prose directly at the cursor position between <before_context> and <after_context>.\n")
	} else {
		b.WriteString("- Operation: rewrite <target_selection> so it fits seamlessly between <before_context> and <after_context>.\n")
	}
	if strings.TrimSpace(req.PreviousResult) != "" {
		b.WriteString("- Refinement: revise <previous_draft> according to the new <instruction> while keeping it aligned with the surrounding context.\n")
	}
	if style := clipRunes(strings.TrimSpace(req.StyleGuidance), InlineEditMaxStyleChars, false); style != "" {
		b.WriteString("\n<narrative_style>\n" + style + "\n</narrative_style>\n")
	}
	return strings.TrimSpace(b.String())
}

func buildInlineEditUserPrompt(req InlineEditRequest) string {
	var b strings.Builder
	writeTag := func(tag, body string) {
		if body != "" {
			b.WriteString("<" + tag + ">\n" + body + "\n</" + tag + ">\n\n")
		}
	}
	writeTag("lore_context", formatInlineEditLore(req.LoreItems))
	if before := clipRunes(req.Before, InlineEditMaxBeforeChars, true); strings.TrimSpace(before) != "" {
		writeTag("before_context", before)
	}
	writeTag("target_selection", req.Selection)
	if after := clipRunes(req.After, InlineEditMaxAfterChars, false); strings.TrimSpace(after) != "" {
		writeTag("after_context", after)
	}
	writeTag("previous_draft", strings.TrimSpace(req.PreviousResult))
	b.WriteString("<instruction>\n" + strings.TrimSpace(req.Instruction) + "\n</instruction>")
	return b.String()
}

func formatInlineEditLore(items []InlineEditLoreContext) string {
	var b strings.Builder
	remaining, count := InlineEditMaxLoreChars, 0
	for _, item := range items {
		if count >= InlineEditMaxLoreItems || remaining <= 0 {
			break
		}
		name := strings.TrimSpace(item.Name)
		if name == "" {
			continue
		}
		entry := "- " + name
		if t := strings.TrimSpace(item.Type); t != "" {
			entry += " (" + t + ")"
		}
		if d := strings.TrimSpace(item.Description); d != "" {
			entry += ": " + clipRunes(d, 360, false)
		}
		if len([]rune(entry)) > remaining {
			if count > 0 {
				break
			}
			entry = clipRunes(entry, remaining, false)
		}
		if count > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(entry)
		remaining -= len([]rune(entry)) + 1
		count++
	}
	return b.String()
}

func normalizeInlineEditOutput(selection, output string) string {
	trimmed := strings.TrimSpace(strings.ReplaceAll(output, "\r\n", "\n"))
	if trimmed == "" {
		return ""
	}
	if !strings.Contains(selection, "```") && strings.HasPrefix(trimmed, "```") && strings.HasSuffix(trimmed, "```") {
		if nl := strings.IndexByte(trimmed, '\n'); nl >= 0 {
			if candidate, ok := strings.CutSuffix(trimmed[nl+1:], "```"); ok && !strings.Contains(candidate, "```") {
				trimmed = strings.Trim(candidate, "\n")
			}
		}
	}
	for _, tag := range []string{"target_selection", "previous_draft", "replacement", "output"} {
		openTag, closeTag := "<"+tag+">", "</"+tag+">"
		if strings.HasPrefix(trimmed, openTag) && strings.HasSuffix(trimmed, closeTag) {
			trimmed = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(trimmed, openTag), closeTag))
		}
	}
	return trimmed
}

func clipRunes(value string, maxRunes int, tail bool) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= maxRunes {
		return value
	}
	if tail {
		return string(runes[len(runes)-maxRunes:])
	}
	return string(runes[:maxRunes])
}

func isLoopbackBaseURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == "localhost" || host == "127.0.0.1" || host == "::1" || host == "0.0.0.0"
}
