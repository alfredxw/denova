package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"

	"denova/config"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/runtime/external"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

type threadReply struct {
	Thread struct {
		ID string `json:"id"`
	} `json:"thread"`
	ReasoningEffort string `json:"reasoningEffort"`
}

type turnState struct {
	ID, Status string
	Error      *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type turnEvent struct {
	RequestID    json.RawMessage                 `json:"requestId"`
	ThreadID     string                          `json:"threadId"`
	TurnID       string                          `json:"turnId"`
	ItemID       string                          `json:"itemId"`
	Delta        string                          `json:"delta"`
	SummaryIndex int                             `json:"summaryIndex"`
	Turn         turnState                       `json:"turn"`
	Item         struct{ ID, Type, Text string } `json:"item"`
	CallID       string                          `json:"callId"`
	Tool         string                          `json:"tool"`
	Arguments    json.RawMessage                 `json:"arguments"`
	Plan         []struct{ Step, Status string } `json:"plan"`
	TokenUsage   *struct {
		Total struct {
			Input     int `json:"inputTokens"`
			Cached    int `json:"cachedInputTokens"`
			Output    int `json:"outputTokens"`
			Reasoning int `json:"reasoningOutputTokens"`
			Total     int `json:"totalTokens"`
		} `json:"total"`
	} `json:"tokenUsage"`
}

func (c *Client) Version() string { return c.version }

func (c *Client) Run(ctx context.Context, input external.Input, host external.Host) (external.Result, error) {
	if input.Mode != external.OperationTurn {
		ctx = external.WithSteering(ctx, nil)
	}
	if input.Selection.Kind != config.RuntimeCodex || input.Selection.Codex == nil || host == nil {
		return external.Result{}, errors.New("Codex attempt requires its own model settings and host")
	}
	if err := external.ValidateTools(input.Tools); err != nil {
		return external.Result{}, err
	}
	toolSet := make(map[string]bool, len(input.Tools))
	specs := make([]map[string]any, 0, len(input.Tools))
	for _, tool := range input.Tools {
		toolSet[tool.Name] = true
		if tool.Name != "ask" {
			specs = append(specs, map[string]any{"name": tool.Name, "description": tool.Description, "inputSchema": tool.Schema})
		}
	}
	if err := ctx.Err(); err != nil {
		return external.Result{}, err
	}
	setup, cancelSetup := context.WithTimeout(context.WithoutCancel(ctx), external.InfrastructureTimeout)
	defer cancelSetup()
	model := input.Selection.Codex.Model
	if input.Selection.ModelProfileID() != "" {
		model = c.apiModel
	}
	if model == "" {
		return external.Result{}, errors.New("runtime API model was not resolved")
	}
	cwd := input.Directory
	if cwd == "" {
		cwd = c.cwd
	}
	nativeSettings, err := c.nativeConfig(setup, input)
	if err != nil {
		return external.Result{}, err
	}
	method := "thread/start"
	params := map[string]any{
		"model": model, "cwd": cwd, "ephemeral": input.Directory == "",
		"sandbox": config.CodexReadOnly, "approvalPolicy": "on-request", "config": nativeSettings,
		"developerInstructions": input.NativeInstructions(), "dynamicTools": specs,
	}
	if input.Mode != external.OperationTurn {
		params["developerInstructions"] = "This is read-only context maintenance. Use only the supplied conversation and instructions. Do not call tools or ask questions."
	}
	if input.SessionID != "" {
		method, params["threadId"] = "thread/resume", input.SessionID
		delete(params, "ephemeral")
		if input.Mode == external.OperationEvaluate {
			method = "thread/fork"
			delete(params, "dynamicTools")
			params["ephemeral"], params["excludeTurns"] = true, true
		}
	}
	var thread threadReply
	if err := c.call(setup, method, params, &thread); err != nil {
		var rpc *rpcError
		if input.SessionID != "" && errors.As(err, &rpc) && (strings.Contains(strings.ToLower(rpc.Message), "not found") || strings.Contains(strings.ToLower(rpc.Message), "no rollout")) {
			return external.Result{}, fmt.Errorf("%w: %v", external.ErrSessionUnavailable, err)
		}
		return external.Result{}, err
	}
	threadID := thread.Thread.ID
	if threadID == "" {
		return external.Result{}, errors.New("App Server returned an empty thread ID")
	}
	var turnID string
	completed := false
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), external.InfrastructureTimeout)
		defer cancel()
		if !completed && turnID == "" {
			var state struct {
				Thread struct {
					Turns []turnState `json:"turns"`
				} `json:"thread"`
			}
			if c.call(cleanup, "thread/read", map[string]any{"threadId": threadID, "includeTurns": true}, &state) == nil {
				for _, turn := range state.Thread.Turns {
					if turn.Status == "inProgress" {
						turnID = turn.ID
					}
				}
			}
		}
		if !completed && turnID != "" {
			if err := c.call(cleanup, "turn/interrupt", map[string]string{"threadId": threadID, "turnId": turnID}, nil); err != nil {
				slog.Warn("[external-runtime] interrupt engine turn failed", "error", err)
			}
		}
		if err := c.call(cleanup, "thread/unsubscribe", map[string]string{"threadId": threadID}, nil); err != nil {
			slog.Warn("[external-runtime] release engine thread failed", "error", err)
		}
	}()
	if err := ctx.Err(); err != nil {
		return external.Result{}, err
	}
	if len(input.History) != 0 {
		items := make([]map[string]any, 0, len(input.History))
		for _, m := range input.History {
			if external.ValidateHistoryRole(m.Role) != nil {
				return external.Result{}, errors.New("external history must contain public user or assistant content")
			}
			kind := "input_text"
			if m.Role == "assistant" {
				kind = "output_text"
			}
			content := []map[string]string{{"type": kind, "text": m.Text}}
			for _, att := range external.NativeImages(m.Attachments, m.ToolImages) {
				url, err := agentschema.AttachmentDataURL(att)
				if err != nil {
					return external.Result{}, err
				}
				content = append(content, map[string]string{"type": "input_image", "image_url": url})
			}
			items = append(items, map[string]any{"type": "message", "role": m.Role, "content": content})
		}
		if err := c.call(setup, "thread/inject_items", map[string]any{"threadId": threadID, "items": items}, nil); err != nil {
			return external.Result{}, err
		}
	}
	sub, release, err := c.subscribe(threadID)
	if err != nil {
		return external.Result{}, err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return external.Result{}, err
	}
	if input.Mode == external.OperationCompact {
		if err := c.call(setup, "thread/compact/start", map[string]string{"threadId": threadID}, nil); err != nil {
			return external.Result{}, err
		}
		cancelSetup()
		res, err := c.runTurn(ctx, sub, threadID, "", map[string]bool{}, host, input)
		completed, res.SessionID = err == nil, threadID
		res.CumulativeUsage, res.Usage = res.Usage, external.DeltaUsage(res.Usage, input.CumulativeUsage, false)
		return res, err
	}
	content, err := userInput(input)
	if err != nil {
		return external.Result{}, err
	}
	params = map[string]any{"threadId": threadID, "input": content}
	effort := input.Selection.Codex.Effort
	if effort != "" {
		params["effort"] = effort
	} else {
		effort = thread.ReasoningEffort
	}
	slog.InfoContext(ctx, "[external-runtime] starting Codex model turn", "model", model, "effort", effort, "resumed", input.SessionID != "")
	var started struct {
		Turn turnState `json:"turn"`
	}
	if err := c.call(setup, "turn/start", params, &started); err != nil {
		return external.Result{}, err
	}
	if turnID = started.Turn.ID; turnID == "" {
		return external.Result{}, errors.New("App Server returned an empty turn ID")
	}
	cancelSetup()
	if err := ctx.Err(); err != nil {
		return external.Result{}, err
	}
	res, err := c.runTurn(ctx, sub, threadID, turnID, toolSet, host, input)
	completed, res.SessionID = res.Settled, threadID
	res.CumulativeUsage, res.Usage = res.Usage, external.DeltaUsage(res.Usage, input.CumulativeUsage, false)
	return res, err
}

func userInput(input external.Input) ([]map[string]any, error) {
	content := []map[string]any{{"type": "text", "text": input.Text, "text_elements": []any{}}}
	for _, att := range external.NativeImages(input.Attachments) {
		url, err := agentschema.AttachmentDataURL(att)
		if err != nil {
			return nil, err
		}
		content = append(content, map[string]any{"type": "image", "url": url})
	}
	return content, nil
}

func (c *Client) steer(ctx context.Context, threadID, turnID string, input external.Input) error {
	content, err := userInput(input)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, external.InfrastructureTimeout)
	defer cancel()
	var accepted struct {
		TurnID string `json:"turnId"`
	}
	err = c.call(ctx, "turn/steer", map[string]any{"threadId": threadID, "expectedTurnId": turnID, "input": content}, &accepted)
	var rpc *rpcError
	if errors.As(err, &rpc) && (strings.Contains(strings.ToLower(rpc.Message), "no active turn") || strings.Contains(strings.ToLower(rpc.Message), "no active task")) {
		return external.ErrSteerUnavailable
	}
	if err == nil && accepted.TurnID != turnID {
		return errors.New("App Server accepted guidance for a different turn")
	}
	return err
}

type toolExecution struct {
	call     external.ToolCall
	requests []json.RawMessage
	result   json.RawMessage
}

func (c *Client) runTurn(ctx context.Context, sub *subscription, threadID, turnID string, tools map[string]bool, host external.Host, input external.Input) (result external.Result, runErr error) {
	observer := external.NativeObserver{Input: input, Host: host}
	defer func() { runErr = errors.Join(runErr, observer.Close()) }()
	var usage *agentschema.TokenUsage
	defer func() { result.Usage = usage }()
	toolCtx, cancelTools := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() { cancelTools(); workers.Wait() }()
	type toolComp struct {
		id     string
		result external.ToolResult
		err    error
	}
	type ctrlComp struct {
		id, result json.RawMessage
		err        error
	}
	finishedTools, finishedControls := make(chan toolComp, 64), make(chan ctrlComp, 64)
	pendingControls, executions := map[string]context.CancelCauseFunc{}, map[string]*toolExecution{}
	output := messageOutput{items: map[string]string{}}
	inFlight, terminal, manualCompaction := 0, false, turnID == ""
	cancelled, transport := ctx.Done(), ctx
	var drainDeadline <-chan struct{}
	controls := external.SteeringFromContext(ctx)
	var steering <-chan struct{}
	if controls != nil {
		steering = controls.Changed
	}
	for {
		if terminal && inFlight == 0 {
			return external.Result{Text: output.text(), Settled: true}, runErr
		}
		if terminal {
			steering = nil
		}
		select {
		case <-steering:
			if err := controls.Deliver(ctx, host, func(ctx context.Context, in external.Input) error { return c.steer(ctx, threadID, turnID, in) }); err != nil {
				return external.Result{}, fmt.Errorf("steer native turn: %w", err)
			}
		case <-cancelled:
			cancelled, steering, runErr = nil, nil, ctx.Err()
			drainCtx, releaseDrain := context.WithTimeout(context.WithoutCancel(ctx), external.InfrastructureTimeout)
			defer releaseDrain()
			transport, drainDeadline = drainCtx, drainCtx.Done()
			if err := c.call(transport, "turn/interrupt", map[string]string{"threadId": threadID, "turnId": turnID}, nil); err != nil {
				return external.Result{}, errors.Join(runErr, err)
			}
		case <-drainDeadline:
			return external.Result{}, errors.Join(runErr, errors.New("App Server interrupt did not settle"))
		case <-c.done:
			return external.Result{}, c.err
		case <-sub.done:
			return external.Result{}, sub.err
		case comp := <-finishedTools:
			inFlight--
			if comp.err != nil {
				if ctx.Err() == nil {
					return external.Result{}, comp.err
				}
				comp.result = external.ToolResult{Text: "Execution interrupted; consult confirmed product tool outcomes before continuing."}
			}
			exec := executions[comp.id]
			content := []map[string]string{{"type": "inputText", "text": comp.result.Text}}
			for _, att := range comp.result.Images {
				url, err := agentschema.AttachmentDataURL(att)
				if err != nil {
					return external.Result{}, err
				}
				content = append(content, map[string]string{"type": "inputImage", "imageUrl": url})
			}
			body, err := json.Marshal(map[string]any{"success": comp.result.Success, "contentItems": content})
			if err != nil {
				return external.Result{}, err
			}
			exec.result = body
			for _, id := range exec.requests {
				if err := c.send(transport, packet{ID: id, Result: body}); err != nil {
					return external.Result{}, err
				}
			}
			exec.requests = nil
		case comp := <-finishedControls:
			inFlight--
			finish, pending := pendingControls[string(comp.id)]
			if !pending {
				continue
			}
			finish(nil)
			delete(pendingControls, string(comp.id))
			resp := packet{ID: comp.id, Result: comp.result}
			if comp.err != nil {
				resp.Result, resp.Error = nil, &rpcError{Code: -32000, Message: comp.err.Error()}
			}
			if err := c.send(transport, resp); err != nil {
				return external.Result{}, err
			}
		case msg := <-sub.events:
			var event turnEvent
			if err := json.Unmarshal(msg.Params, &event); err != nil {
				return external.Result{}, fmt.Errorf("decode App Server %s event: %w", msg.Method, err)
			}
			if turnID == "" && msg.Method == "turn/started" {
				turnID = event.Turn.ID
			}
			if event.ThreadID != threadID {
				return external.Result{}, fmt.Errorf("App Server %s callback belongs to another thread", msg.Method)
			}
			callbackTurn := event.TurnID
			if callbackTurn == "" {
				callbackTurn = event.Turn.ID
			}
			if callbackTurn != "" && callbackTurn != turnID {
				if len(msg.ID) != 0 {
					return external.Result{}, fmt.Errorf("App Server %s request belongs to another turn", msg.Method)
				}
				continue
			}
			switch msg.Method {
			case "item/tool/call":
				if terminal || len(msg.ID) == 0 || event.CallID == "" || !tools[event.Tool] || !json.Valid(event.Arguments) {
					return external.Result{}, errors.New("App Server requested an invalid or unregistered host tool")
				}
				call := external.ToolCall{ID: event.CallID, Name: event.Tool, Arguments: event.Arguments}
				if prev := executions[call.ID]; prev != nil {
					if prev.call.Name != call.Name || !equalArguments(prev.call.Arguments, call.Arguments) {
						return external.Result{}, errors.New("App Server reused a call ID with different arguments")
					}
					if prev.result != nil {
						if err := c.send(transport, packet{ID: msg.ID, Result: prev.result}); err != nil {
							return external.Result{}, err
						}
					} else {
						prev.requests = append(prev.requests, msg.ID)
					}
					continue
				}
				if inFlight >= cap(finishedTools) {
					return external.Result{}, errors.New("App Server concurrent tool capacity exceeded")
				}
				executions[call.ID] = &toolExecution{call: call, requests: []json.RawMessage{msg.ID}}
				inFlight++
				workers.Add(1)
				go func() {
					defer workers.Done()
					comp := toolComp{id: call.ID}
					defer func() {
						if r := recover(); r != nil {
							slog.Error("[external-runtime] host tool panicked", "tool", call.Name, "panic", r)
							comp.err = errors.New("external host tool panicked")
						}
						finishedTools <- comp
					}()
					comp.result, comp.err = host.CallTool(toolCtx, call)
				}()
			case "item/commandExecution/requestApproval", "item/fileChange/requestApproval", "item/permissions/requestApproval", "item/tool/requestUserInput", "mcpServer/elicitation/request":
				if terminal || len(msg.ID) == 0 || inFlight >= cap(finishedControls) || pendingControls[string(msg.ID)] != nil {
					return external.Result{}, errors.New("invalid native interaction request")
				}
				reqCtx, finish := context.WithCancelCause(toolCtx)
				pendingControls[string(msg.ID)] = finish
				inFlight++
				workers.Add(1)
				go func() {
					defer workers.Done()
					comp := ctrlComp{id: msg.ID}
					defer func() {
						if v := recover(); v != nil {
							comp.err = fmt.Errorf("native interaction panic: %v", v)
							slog.Error("Native interaction panicked", "error", comp.err)
						}
						finishedControls <- comp
					}()
					switch msg.Method {
					case "item/tool/requestUserInput":
						comp.result, comp.err = nativeQuestion(reqCtx, host, input, string(msg.ID), msg.Params)
					case "mcpServer/elicitation/request":
						var req external.NativeElicitation
						if comp.err = json.Unmarshal(msg.Params, &req); comp.err == nil {
							comp.result, comp.err = external.ElicitNative(reqCtx, host, input, string(msg.ID), req)
						}
					default:
						comp.result, comp.err = nativeApproval(reqCtx, host, input, string(msg.ID), msg.Method, msg.Params)
					}
				}()
			case "serverRequest/resolved":
				if finish := pendingControls[string(event.RequestID)]; finish != nil {
					finish(external.ErrInteractionWithdrawn)
					delete(pendingControls, string(event.RequestID))
				}
			case "item/agentMessage/delta":
				if err := output.append(host, event.ItemID, event.Delta); err != nil && ctx.Err() == nil {
					return external.Result{}, err
				}
			case "item/reasoning/summaryTextDelta":
				if event.Delta != "" {
					if err := host.Emit(agentrun.Event{Type: "thinking", Data: map[string]any{
						"content": event.Delta, "display_segment_id": fmt.Sprintf("%s-summary-%s-%d", turnID, event.ItemID, event.SummaryIndex),
					}}); err != nil && ctx.Err() == nil {
						return external.Result{}, err
					}
				}
			case "item/started", "item/completed":
				if err := nativeItem(&observer, msg.Params, msg.Method == "item/completed"); err != nil {
					return external.Result{}, err
				}
				if event.Item.Type == "contextCompaction" {
					status, phase := "started", "model_step"
					if manualCompaction {
						phase = "agent"
					}
					if msg.Method == "item/completed" {
						status = "completed"
					}
					if err := host.Emit(agentrun.Event{Type: "context_compaction", Data: map[string]any{"id": event.Item.ID, "status": status, "automatic": !manualCompaction, "runtime_managed": true, "phase": phase}}); err != nil && ctx.Err() == nil {
						return external.Result{}, err
					}
				}
				if event.Item.Type == "agentMessage" && msg.Method == "item/completed" {
					if err := output.complete(host, event.Item.ID, event.Item.Text); err != nil && ctx.Err() == nil {
						return external.Result{}, err
					}
				}
			case "turn/completed":
				if event.Turn.ID != turnID {
					return external.Result{}, errors.New("App Server completed a different turn")
				}
				switch event.Turn.Status {
				case "completed":
					terminal = true
				case "interrupted":
					terminal, runErr = true, context.Canceled
				case "failed":
					if event.Turn.Error != nil {
						return external.Result{}, fmt.Errorf("App Server turn failed: %s", event.Turn.Error.Message)
					}
					return external.Result{}, errors.New("App Server turn failed")
				default:
					return external.Result{}, fmt.Errorf("unknown App Server terminal status %q", event.Turn.Status)
				}
			case "error":
				var n struct {
					Error struct {
						Message string `json:"message"`
					} `json:"error"`
					WillRetry bool `json:"willRetry"`
				}
				if err := json.Unmarshal(msg.Params, &n); err != nil {
					return external.Result{}, fmt.Errorf("decode App Server turn error: %w", err)
				}
				if !n.WillRetry {
					return external.Result{}, fmt.Errorf("App Server turn error: %s", n.Error.Message)
				}
			case "thread/tokenUsage/updated":
				if event.TokenUsage != nil {
					t := event.TokenUsage.Total
					usage = &agentschema.TokenUsage{PromptTokens: t.Input, CompletionTokens: t.Output, TotalTokens: t.Total}
					usage.PromptTokenDetails.CachedTokens, usage.CompletionTokensDetails.ReasoningTokens = t.Cached, t.Reasoning
				}
			case "turn/plan/updated":
				items := make([]agentevent.TodoItem, 0, len(event.Plan))
				for i, step := range event.Plan {
					st := agentevent.TodoStatus(step.Status)
					if step.Status == "inProgress" {
						st = agentevent.TodoInProgress
					}
					items = append(items, agentevent.TodoItem{ID: fmt.Sprint(i + 1), Text: step.Step, Status: st})
				}
				if err := host.Emit(external.PlanEvent(items)); err != nil {
					return external.Result{}, err
				}
			case "turn/started", "thread/status/changed", "turn/diff/updated", "item/reasoning/summaryPartAdded", "item/reasoning/textDelta":
			default:
				if len(msg.ID) != 0 {
					return external.Result{}, fmt.Errorf("unsupported App Server request %q", msg.Method)
				}
				slog.Debug("[external-runtime] ignored extension notification", "method", msg.Method)
			}
		}
	}
}

func equalArguments(left, right json.RawMessage) bool {
	var a, b any
	return json.Unmarshal(left, &a) == nil && json.Unmarshal(right, &b) == nil && reflect.DeepEqual(a, b)
}

type messageOutput struct {
	items map[string]string
	order []string
}

func (o *messageOutput) append(host external.Host, id, text string) error {
	if id == "" {
		return errors.New("App Server message has no item ID")
	}
	if _, exists := o.items[id]; !exists {
		if len(o.order) > 0 {
			text = "\n\n" + text
		}
		o.order, o.items[id] = append(o.order, id), ""
	}
	o.items[id] += text
	if text == "" {
		return nil
	}
	return host.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": text}})
}

func (o *messageOutput) complete(host external.Host, id, full string) error {
	prev := o.items[id]
	if len(o.order) > 0 && o.order[0] != id {
		prev = strings.TrimPrefix(prev, "\n\n")
	}
	if !strings.HasPrefix(full, prev) {
		return errors.New("App Server final message differs from streamed content")
	}
	return o.append(host, id, strings.TrimPrefix(full, prev))
}

func (o *messageOutput) text() string {
	var sb strings.Builder
	for _, id := range o.order {
		sb.WriteString(o.items[id])
	}
	return sb.String()
}
