package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"sync"

	"denova/config"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/runtime/external"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	interaction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

type turnState struct {
	ID, Status string
	Error      *struct{ Message string } `json:"error"`
}

type turnEvent struct {
	RequestID                json.RawMessage `json:"requestId"`
	ThreadID, TurnID, ItemID string
	Delta, CallID, Tool      string
	SummaryIndex             int                             `json:"summaryIndex"`
	Turn                     turnState                       `json:"turn"`
	Item                     struct{ ID, Type, Text string } `json:"item"`
	Arguments                json.RawMessage                 `json:"arguments"`
	Plan                     []struct{ Step, Status string } `json:"plan"`
	TokenUsage               *struct {
		Total struct {
			Input     int `json:"inputTokens"`
			Cached    int `json:"cachedInputTokens"`
			Output    int `json:"outputTokens"`
			Reasoning int `json:"reasoningOutputTokens"`
			Total     int `json:"totalTokens"`
		} `json:"total"`
	} `json:"tokenUsage"`
}

func appendImageItems(items []map[string]any, atts []agentschema.Attachment, imgType, urlKey string) ([]map[string]any, error) {
	for _, att := range atts {
		url, err := agentschema.AttachmentDataURL(att)
		if err != nil {
			return nil, err
		}
		items = append(items, map[string]any{"type": imgType, urlKey: url})
	}
	return items, nil
}

func (c *Client) Run(ctx context.Context, input external.Input, host external.Host) (res external.Result, err error) {
	if input.Mode != external.OperationTurn {
		ctx = external.WithSteering(ctx, nil)
	}
	if input.Selection.Kind != config.RuntimeCodex || input.Selection.Codex == nil || host == nil {
		return res, errors.New("Codex attempt requires its own model settings and host")
	}
	if err = external.ValidateTools(input.Tools); err != nil {
		return res, err
	}
	toolSet, specs := make(map[string]bool, len(input.Tools)), make([]map[string]any, 0, len(input.Tools))
	for _, tool := range input.Tools {
		toolSet[tool.Name] = true
		if tool.Name != "ask" {
			specs = append(specs, map[string]any{"name": tool.Name, "description": tool.Description, "inputSchema": tool.Schema})
		}
	}
	if err = ctx.Err(); err != nil {
		return res, err
	}
	setup, cancelSetup := context.WithTimeout(context.WithoutCancel(ctx), external.InfrastructureTimeout)
	defer cancelSetup()
	model := external.ResolveRuntimeModelName(input.Selection.Codex.Model, input.Selection.ModelProfileID(), c.apiModel)
	if model == "" {
		return res, errors.New("runtime API model was not resolved")
	}
	cwd := cmp.Or(input.Directory, c.cwd)
	nativeSettings, err := c.nativeConfig(setup, input)
	if err != nil {
		return res, err
	}
	method, params := "thread/start", map[string]any{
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
			method, params["ephemeral"], params["excludeTurns"] = "thread/fork", true, true
			delete(params, "dynamicTools")
		}
	}
	var thread struct {
		Thread          struct{ ID string } `json:"thread"`
		ReasoningEffort string              `json:"reasoningEffort"`
	}
	if err = c.call(setup, method, params, &thread); err != nil {
		var rpc *rpcError
		if input.SessionID != "" && errors.As(err, &rpc) && external.ContainsAnyFold(rpc.Message, "not found", "no rollout") {
			return res, fmt.Errorf("%w: %v", external.ErrSessionUnavailable, err)
		}
		return res, err
	}
	threadID := thread.Thread.ID
	if threadID == "" {
		return res, errors.New("App Server returned an empty thread ID")
	}
	var turnID string
	completed := false
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), external.InfrastructureTimeout)
		defer cancel()
		if !completed && turnID == "" {
			var state struct {
				Thread struct{ Turns []turnState } `json:"thread"`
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
	if err = ctx.Err(); err != nil {
		return res, err
	}
	if len(input.History) != 0 {
		items := make([]map[string]any, 0, len(input.History))
		for _, m := range input.History {
			if external.ValidateHistoryRole(m.Role) != nil {
				return res, errors.New("external history must contain public user or assistant content")
			}
			kind := "input_text"
			if m.Role == "assistant" {
				kind = "output_text"
			}
			content, err := appendImageItems([]map[string]any{{"type": kind, "text": m.Text}}, external.NativeImages(m.Attachments, m.ToolImages), "input_image", "image_url")
			if err != nil {
				return res, err
			}
			items = append(items, map[string]any{"type": "message", "role": m.Role, "content": content})
		}
		if err = c.call(setup, "thread/inject_items", map[string]any{"threadId": threadID, "items": items}, nil); err != nil {
			return res, err
		}
	}
	sub, release, err := c.subscribe(threadID)
	if err != nil {
		return res, err
	}
	defer release()
	if err = ctx.Err(); err != nil {
		return res, err
	}
	if input.Mode == external.OperationCompact {
		if err = c.call(setup, "thread/compact/start", map[string]string{"threadId": threadID}, nil); err != nil {
			return res, err
		}
		toolSet = map[string]bool{}
	} else {
		content, err := userInput(input)
		if err != nil {
			return res, err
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
		if err = c.call(setup, "turn/start", params, &started); err != nil {
			return res, err
		}
		if turnID = started.Turn.ID; turnID == "" {
			return res, errors.New("App Server returned an empty turn ID")
		}
	}
	cancelSetup()
	if err = ctx.Err(); err != nil {
		return res, err
	}
	res, err = c.runTurn(ctx, sub, threadID, turnID, toolSet, host, input)
	completed = res.Settled || (input.Mode == external.OperationCompact && err == nil)
	res.SessionID = threadID
	res.CumulativeUsage, res.Usage = res.Usage, external.DeltaUsage(res.Usage, input.CumulativeUsage, false)
	return res, err
}

func userInput(input external.Input) ([]map[string]any, error) {
	return appendImageItems([]map[string]any{{"type": "text", "text": input.Text, "text_elements": []any{}}}, external.NativeImages(input.Attachments), "image", "url")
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
	if errors.As(err, &rpc) && external.ContainsAnyFold(rpc.Message, "no active turn", "no active task") {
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

type toolComp struct {
	id     string
	result external.ToolResult
	err    error
}

type codexTurn struct {
	c                *Client
	threadID, turnID string
	tools            map[string]bool
	host             external.Host
	input            external.Input
	observer         external.NativeObserver
	toolCtx          context.Context
	transport        context.Context
	workers          sync.WaitGroup
	finishedTools    chan toolComp
	ctrlGroup        *external.ControlGroup[json.RawMessage]
	executions       map[string]*toolExecution
	output           external.SegmentStream
	usage            *agentschema.TokenUsage
	inFlight         int
	terminal         bool
	manualCompaction bool
	runErr           error
}

func (c *Client) runTurn(ctx context.Context, sub *subscription, threadID, turnID string, tools map[string]bool, host external.Host, input external.Input) (result external.Result, runErr error) {
	toolCtx, cancelTools := context.WithCancel(ctx)
	t := &codexTurn{
		c: c, threadID: threadID, turnID: turnID, tools: tools, host: host, input: input,
		observer: external.NativeObserver{Input: input, Host: host}, toolCtx: toolCtx, transport: ctx,
		finishedTools: make(chan toolComp, 64), ctrlGroup: external.NewControlGroup[json.RawMessage](toolCtx, 64),
		executions: map[string]*toolExecution{}, output: external.SegmentStream{Sep: "\n\n"}, manualCompaction: turnID == "",
	}
	defer func() {
		t.ctrlGroup.Close()
		cancelTools()
		t.workers.Wait()
		runErr = errors.Join(runErr, t.observer.Close())
		result.Usage = t.usage
	}()
	cancelled := ctx.Done()
	var drainDeadline <-chan struct{}
	controls := external.SteeringFromContext(ctx)
	var steering <-chan struct{}
	if controls != nil {
		steering = controls.Changed
	}
	for {
		if t.terminal && t.inFlight == 0 && t.ctrlGroup.Pending() == 0 {
			return external.Result{Text: t.output.Text(), Settled: true}, t.runErr
		}
		if t.terminal {
			steering = nil
		}
		select {
		case <-steering:
			if err := controls.Deliver(ctx, host, func(ctx context.Context, in external.Input) error { return c.steer(ctx, threadID, t.turnID, in) }); err != nil {
				return external.Result{}, fmt.Errorf("steer native turn: %w", err)
			}
		case <-cancelled:
			cancelled, steering, t.runErr = nil, nil, ctx.Err()
			drainCtx, releaseDrain := context.WithTimeout(context.WithoutCancel(ctx), external.InfrastructureTimeout)
			defer releaseDrain()
			t.transport, drainDeadline = drainCtx, drainCtx.Done()
			if err := c.call(t.transport, "turn/interrupt", map[string]string{"threadId": threadID, "turnId": t.turnID}, nil); err != nil {
				return external.Result{}, errors.Join(t.runErr, err)
			}
		case <-drainDeadline:
			return external.Result{}, errors.Join(t.runErr, errors.New("App Server interrupt did not settle"))
		case <-c.done:
			return external.Result{}, c.err
		case <-sub.done:
			return external.Result{}, sub.err
		case comp := <-t.finishedTools:
			if err := t.finishTool(ctx, comp); err != nil {
				return external.Result{}, err
			}
		case comp := <-t.ctrlGroup.Done:
			if t.ctrlGroup.Finish(comp.ID) {
				resp := packet{ID: comp.RawID, Result: comp.Value}
				if comp.Err != nil {
					resp.Result, resp.Error = nil, &rpcError{Code: -32000, Message: comp.Err.Error()}
				}
				if err := c.send(t.transport, resp); err != nil {
					return external.Result{}, err
				}
			}
		case msg := <-sub.events:
			if err := t.handleEvent(ctx, msg); err != nil {
				return external.Result{}, err
			}
		}
	}
}

func (t *codexTurn) finishTool(ctx context.Context, comp toolComp) error {
	t.inFlight--
	if comp.err != nil {
		if ctx.Err() == nil {
			return comp.err
		}
		comp.result = external.ToolResult{Text: "Execution interrupted; consult confirmed product tool outcomes before continuing."}
	}
	content, err := appendImageItems([]map[string]any{{"type": "inputText", "text": comp.result.Text}}, comp.result.Images, "inputImage", "imageUrl")
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{"success": comp.result.Success, "contentItems": content})
	if err != nil {
		return err
	}
	exec := t.executions[comp.id]
	exec.result = body
	for _, id := range exec.requests {
		if err := t.c.send(t.transport, packet{ID: id, Result: body}); err != nil {
			return err
		}
	}
	exec.requests = nil
	return nil
}

func (t *codexTurn) handleEvent(ctx context.Context, msg packet) error {
	event, err := external.DecodeJSON[turnEvent](msg.Params)
	if err != nil {
		return fmt.Errorf("decode App Server %s event: %w", msg.Method, err)
	}
	if t.turnID == "" && msg.Method == "turn/started" {
		t.turnID = event.Turn.ID
	}
	if event.ThreadID != t.threadID {
		return fmt.Errorf("App Server %s callback belongs to another thread", msg.Method)
	}
	if callbackTurn := cmp.Or(event.TurnID, event.Turn.ID); callbackTurn != "" && callbackTurn != t.turnID {
		if len(msg.ID) != 0 {
			return fmt.Errorf("App Server %s request belongs to another turn", msg.Method)
		}
		return nil
	}
	emitErr := func(err error) error {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	switch msg.Method {
	case "item/tool/call":
		if t.terminal || len(msg.ID) == 0 || event.CallID == "" || !t.tools[event.Tool] || !json.Valid(event.Arguments) {
			return errors.New("App Server requested an invalid or unregistered host tool")
		}
		call := external.ToolCall{ID: event.CallID, Name: event.Tool, Arguments: event.Arguments}
		if prev := t.executions[call.ID]; prev != nil {
			if prev.call.Name != call.Name || !equalArguments(prev.call.Arguments, call.Arguments) {
				return errors.New("App Server reused a call ID with different arguments")
			}
			if prev.result != nil {
				return t.c.send(t.transport, packet{ID: msg.ID, Result: prev.result})
			}
			prev.requests = append(prev.requests, msg.ID)
			return nil
		}
		if t.inFlight >= cap(t.finishedTools) {
			return errors.New("App Server concurrent tool capacity exceeded")
		}
		t.executions[call.ID] = &toolExecution{call: call, requests: []json.RawMessage{msg.ID}}
		t.inFlight++
		t.workers.Add(1)
		go func() {
			defer t.workers.Done()
			comp := toolComp{id: call.ID}
			defer func() {
				if r := recover(); r != nil {
					slog.Error("[external-runtime] host tool panicked", "tool", call.Name, "panic", r)
					comp.err = errors.New("external host tool panicked")
				}
				t.finishedTools <- comp
			}()
			comp.result, comp.err = t.host.CallTool(t.toolCtx, call)
		}()
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval", "item/permissions/requestApproval", "item/tool/requestUserInput", "mcpServer/elicitation/request":
		if t.terminal || len(msg.ID) == 0 || !t.ctrlGroup.Start(string(msg.ID), msg.ID, func(reqCtx context.Context) (json.RawMessage, error) {
			switch msg.Method {
			case "item/tool/requestUserInput":
				return nativeQuestion(reqCtx, t.host, t.input, string(msg.ID), msg.Params)
			case "mcpServer/elicitation/request":
				req, err := external.DecodeJSON[external.NativeElicitation](msg.Params)
				if err != nil {
					return nil, err
				}
				return external.ElicitNative(reqCtx, t.host, t.input, string(msg.ID), req)
			default:
				return nativeApproval(reqCtx, t.host, t.input, string(msg.ID), msg.Method, msg.Params)
			}
		}) {
			return errors.New("invalid native interaction request")
		}
	case "serverRequest/resolved":
		t.ctrlGroup.Withdraw(string(event.RequestID))
	case "item/agentMessage/delta":
		if event.ItemID == "" {
			return errors.New("App Server message has no item ID")
		}
		return emitErr(t.output.Append(t.host, event.ItemID, event.Delta, false))
	case "item/reasoning/summaryTextDelta":
		if event.Delta != "" {
			return emitErr(t.host.Emit(agentrun.Event{Type: "thinking", Data: map[string]any{
				"content": event.Delta, "display_segment_id": fmt.Sprintf("%s-summary-%s-%d", t.turnID, event.ItemID, event.SummaryIndex),
			}}))
		}
	case "item/started", "item/completed":
		completed := msg.Method == "item/completed"
		if err := nativeItem(&t.observer, msg.Params, completed); err != nil {
			return err
		}
		if event.Item.Type == "contextCompaction" {
			status, phase := "started", "model_step"
			if t.manualCompaction {
				phase = "agent"
			}
			if completed {
				status = "completed"
			}
			if err := emitErr(t.host.Emit(agentrun.Event{Type: "context_compaction", Data: map[string]any{"id": event.Item.ID, "status": status, "automatic": !t.manualCompaction, "runtime_managed": true, "phase": phase}})); err != nil {
				return err
			}
		}
		if event.Item.Type == "agentMessage" && completed {
			if event.Item.ID == "" {
				return errors.New("App Server message has no item ID")
			}
			return emitErr(t.output.Append(t.host, event.Item.ID, event.Item.Text, true))
		}
	case "turn/completed":
		if event.Turn.ID != t.turnID {
			return errors.New("App Server completed a different turn")
		}
		switch event.Turn.Status {
		case "completed":
			t.terminal = true
		case "interrupted":
			t.terminal, t.runErr = true, context.Canceled
		case "failed":
			if event.Turn.Error != nil {
				return fmt.Errorf("App Server turn failed: %s", event.Turn.Error.Message)
			}
			return errors.New("App Server turn failed")
		default:
			return fmt.Errorf("unknown App Server terminal status %q", event.Turn.Status)
		}
	case "error":
		n, err := external.DecodeJSON[struct {
			Error     struct{ Message string } `json:"error"`
			WillRetry bool                     `json:"willRetry"`
		}](msg.Params)
		if err != nil {
			return fmt.Errorf("decode App Server turn error: %w", err)
		}
		if !n.WillRetry {
			return fmt.Errorf("App Server turn error: %s", n.Error.Message)
		}
	case "thread/tokenUsage/updated":
		if event.TokenUsage != nil {
			u := event.TokenUsage.Total
			t.usage = external.NewTokenUsage(u.Input, u.Output, u.Total, u.Cached, 0, u.Reasoning)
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
		return t.host.Emit(external.PlanEvent(items))
	case "turn/started", "thread/status/changed", "turn/diff/updated", "item/reasoning/summaryPartAdded", "item/reasoning/textDelta":
	default:
		if len(msg.ID) != 0 {
			return fmt.Errorf("unsupported App Server request %q", msg.Method)
		}
		slog.Debug("[external-runtime] ignored extension notification", "method", msg.Method)
	}
	return nil
}

func (c *Client) nativeConfig(ctx context.Context, input external.Input) (map[string]any, error) {
	settings := map[string]any{"features.default_mode_request_user_input": input.Interactive()}
	if input.Mode == external.OperationTurn && input.AgentKind != config.AgentKindInteractiveStory {
		return settings, nil
	}
	// Noninteractive product turns cannot approve ambient integrations. Disable
	// each configured server explicitly: an empty TOML table merges, not replaces.
	if c.cwd != "" {
		var response struct {
			Config struct {
				Servers map[string]json.RawMessage `json:"mcp_servers"`
			} `json:"config"`
		}
		if err := c.call(ctx, "config/read", map[string]any{"includeLayers": false}, &response); err != nil {
			return nil, err
		}
		servers := map[string]any{}
		for name := range response.Config.Servers {
			servers[name] = map[string]bool{"enabled": false}
		}
		settings["mcp_servers"] = servers
	}
	for _, feature := range []string{"apps", "plugins", "browser_use", "browser_use_external", "computer_use", "in_app_browser", "image_generation", "shell_tool", "unified_exec"} {
		settings["features."+feature] = false
	}
	if input.Mode != external.OperationTurn {
		settings["web_search"] = "disabled"
	}
	return settings, nil
}

func nativeItem(observer *external.NativeObserver, params json.RawMessage, completed bool) error {
	event, err := external.DecodeJSON[struct {
		Item struct {
			ID, Type, Status, Tool, Server, Command, Cwd, Query, Path string
			Arguments, Result, Error, Action                          json.RawMessage
			Output                                                    string `json:"aggregatedOutput"`
			ExitCode                                                  *int   `json:"exitCode"`
		} `json:"item"`
	}](params)
	if err != nil {
		return err
	}
	item := event.Item
	name, args, result, success := item.Type, json.RawMessage(`{}`), "", item.Status != "failed" && item.Status != "declined"
	switch item.Type {
	case "commandExecution":
		args, _ = json.Marshal(map[string]string{"command": item.Command, "cwd": item.Cwd})
		result = item.Output
		if item.ExitCode != nil {
			success = *item.ExitCode == 0
			result += fmt.Sprintf("\nExit code: %d", *item.ExitCode)
		}
	case "mcpToolCall":
		name, args, result = item.Server+"/"+item.Tool, item.Arguments, external.NativeResultText(item.Result)
		if len(item.Error) > 0 && string(item.Error) != "null" {
			result, success = result+"\n"+string(item.Error), false
		}
	case "webSearch":
		args, _ = json.Marshal(map[string]any{"query": item.Query, "action": item.Action})
		result = "Search completed. Search again after recovery if the cited sources are absent from the assistant response."
	case "imageView":
		args, _ = json.Marshal(map[string]string{"path": item.Path})
		result = "Image viewed by the runtime. Read the source again if visual context is needed after recovery."
	default:
		return nil
	}
	if err := observer.Start(item.ID, name, args); err != nil {
		return err
	}
	if completed {
		return observer.Finish(item.ID, result, success)
	}
	return nil
}

func nativeQuestion(ctx context.Context, host external.Host, input external.Input, id string, params json.RawMessage) (json.RawMessage, error) {
	request, err := external.DecodeJSON[struct {
		Questions []struct {
			ID, Question string
			Secret       bool                            `json:"isSecret"`
			Options      []interaction.InteractionOption `json:"options"`
		} `json:"questions"`
	}](params)
	if err != nil {
		return nil, err
	}
	questions := make([]external.NativeQuestion, 0, len(request.Questions))
	for _, q := range request.Questions {
		if q.Secret {
			return nil, errors.New("secret input must use the runtime's account interface")
		}
		questions = append(questions, external.NativeQuestion{ID: q.ID, Prompt: q.Question, Options: q.Options})
	}
	answers, err := external.AskNative(ctx, host, input, id, questions)
	if err != nil {
		return nil, err
	}
	values := map[string]any{}
	for key, answer := range answers {
		values[key] = map[string]any{"answers": answer}
	}
	return json.Marshal(map[string]any{"answers": values})
}

func nativeApproval(ctx context.Context, host external.Host, input external.Input, id, method string, params json.RawMessage) (json.RawMessage, error) {
	// Shell/file escalation would bypass product review. Only a network-only
	// request can be approved while retaining the read-only filesystem sandbox.
	request, err := external.DecodeJSON[struct {
		Network json.RawMessage `json:"networkApprovalContext"`
	}](params)
	if err != nil {
		return nil, err
	}
	if method == "item/permissions/requestApproval" {
		return json.RawMessage(`{"permissions":{},"scope":"turn"}`), nil
	}
	decision := "decline"
	if method == "item/commandExecution/requestApproval" && len(request.Network) > 0 && string(request.Network) != "null" {
		if allowed, err := external.ApproveNative(ctx, host, input, id, string(params)); err != nil {
			return nil, err
		} else if allowed {
			decision = "accept"
		}
	}
	return json.Marshal(map[string]string{"decision": decision})
}

func equalArguments(left, right json.RawMessage) bool {
	a, errA := external.DecodeJSON[any](left)
	b, errB := external.DecodeJSON[any](right)
	return errA == nil && errB == nil && reflect.DeepEqual(a, b)
}
