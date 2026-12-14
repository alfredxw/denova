package grok

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"denova/config"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/runtime/external"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

func (c *Client) Run(ctx context.Context, input external.Input, host external.Host) (result external.Result, runErr error) {
	if input.Selection.Kind != config.RuntimeGrok || input.Selection.Grok == nil || host == nil {
		return result, errors.New("Grok attempt requires its own settings and host")
	}
	if err := external.NormalizeTurnOrSummarize(&input, "Grok headless attempts"); err != nil {
		return result, err
	}
	settings := input.Selection.Grok
	if settings.Model == "" {
		return result, errors.New("Grok model was not selected")
	}
	if err := external.ValidateTools(input.Tools); err != nil {
		return result, err
	}
	prompt, historyImages, err := renderPrompt(input)
	if err != nil {
		return result, err
	}
	instructions := input.Instructions
	if input.Mode == external.OperationSummarize {
		instructions = ""
	}
	attempt, err := c.startHeadless(ctx, input, host, *settings, instructions, prompt, historyImages)
	if err != nil {
		return result, err
	}
	defer func() {
		if runErr != nil {
			slog.WarnContext(ctx, "[external-runtime] Grok attempt failed", "error", runErr)
		}
		runErr = errors.Join(runErr, attempt.close())
	}()
	state := &headlessTurn{host: host, session: input.SessionID}
	if err := external.ScanNDJSON(attempt.out, 4<<20, state.feed); err != nil {
		return result, err
	}
	waitErr := attempt.cmd.Wait()
	result.Text, result.Plan, result.SessionID = state.text.String(), state.plan, state.session
	if state.usage != nil {
		result.Usage = state.usage
		result.CumulativeUsage = external.AddUsage(external.AddUsage(nil, input.CumulativeUsage), state.usage)
	}
	if !state.ended {
		if waitErr != nil {
			return result, fmt.Errorf("Grok headless attempt exited: %w: %s", waitErr, attempt.diagnostic.String())
		}
		return result, errors.New("Grok headless attempt ended without a terminal event")
	}
	if state.stopReason != "end_turn" {
		return result, fmt.Errorf("Grok stopped with reason %q", state.stopReason)
	}
	result.Settled = true
	return result, nil
}

func renderPrompt(input external.Input) (string, []agentschema.Attachment, error) {
	var historyImages []agentschema.Attachment
	header := external.DefaultHistoryHeader + " Historical images are attached as media blocks in record order."
	prompt, err := external.EncodeHistoryPrompt(input, header, input.SessionID == "", func(_ int, m external.Message, _ *strings.Builder) error {
		historyImages = append(historyImages, external.NativeImages(m.Attachments, m.ToolImages)...)
		return nil
	})
	return prompt, historyImages, err
}

type headlessUsage struct {
	Input     int `json:"input_tokens"`
	Output    int `json:"output_tokens"`
	CacheRead int `json:"cache_read_input_tokens"`
	Reasoning int `json:"reasoning_tokens"`
	Total     int `json:"total_tokens"`
}

func (u headlessUsage) tokens() *agentschema.TokenUsage {
	total := u.Total
	if total == 0 {
		total = u.Input + u.Output
	}
	res := &agentschema.TokenUsage{PromptTokens: u.Input, CompletionTokens: u.Output, TotalTokens: total}
	res.PromptTokenDetails.CachedTokens, res.CompletionTokensDetails.ReasoningTokens = u.CacheRead, u.Reasoning
	return res
}

type headlessTurn struct {
	host                external.Host
	session, stopReason string
	text                strings.Builder
	plan                *agentevent.TodoState
	usage               *agentschema.TokenUsage
	ended, warnedTools  bool
}

func (t *headlessTurn) feed(line []byte) error {
	var event struct {
		Type       string                             `json:"type"`
		Data       string                             `json:"data"`
		StopReason string                             `json:"stopReason"`
		Message    string                             `json:"message"`
		SessionID  string                             `json:"sessionId"`
		Usage      *headlessUsage                     `json:"usage"`
		Entries    []struct{ Content, Status string } `json:"entries"`
		Tools      []string                           `json:"tools"`
	}
	if err := json.Unmarshal(line, &event); err != nil {
		return fmt.Errorf("decode Grok headless event: %w", err)
	}
	if event.Type == "" {
		return errors.New("Grok headless event without a type")
	}
	switch event.Type {
	case "text":
		if event.Data == "" {
			return nil
		}
		t.text.WriteString(event.Data)
		return t.host.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": event.Data, "display_segment_id": "grok-response"}})
	case "plan":
		items := make([]agentevent.TodoItem, 0, len(event.Entries))
		for i, e := range event.Entries {
			st := agentevent.TodoStatus(e.Status)
			if st != agentevent.TodoPending && st != agentevent.TodoInProgress && st != agentevent.TodoCompleted {
				return fmt.Errorf("unknown Grok plan status %q", e.Status)
			}
			items = append(items, agentevent.TodoItem{ID: fmt.Sprint(i + 1), Text: e.Content, Status: st})
		}
		t.plan = &agentevent.TodoState{Items: items}
		return t.host.Emit(external.PlanEvent(items))
	case "usage":
		if event.Usage != nil {
			t.usage = event.Usage.tokens()
		}
	case "available_commands":
		var extra []string
		for _, name := range event.Tools {
			if !slices.Contains(hostTools, name) && !strings.HasPrefix(name, "denova__") {
				extra = append(extra, name)
			}
		}
		if len(extra) > 0 && !t.warnedTools {
			t.warnedTools = true
			slog.Warn("Grok advertised tools outside the restricted toolset", "tools", extra)
		}
	case "thought", "tool_call", "tool_call_update":
	case "error":
		return fmt.Errorf("Grok reported: %s", event.Message)
	case "end":
		t.ended, t.stopReason = true, event.StopReason
		if event.SessionID != "" {
			t.session = event.SessionID
		}
		if event.Usage != nil {
			t.usage = event.Usage.tokens()
		}
	default:
		slog.Debug("Ignored unknown Grok headless event", "type", event.Type)
	}
	return nil
}
