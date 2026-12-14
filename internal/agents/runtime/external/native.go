package external

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	conversation "denova/internal/agents/conversation"
	agentrun "denova/internal/agents/run"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/i18n"

	interaction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

var ErrInteractionWithdrawn = errors.New("native interaction withdrawn")

const (
	nativeResultUnknown    = "Native execution ended without a confirmed result. Its external effects are unknown; inspect the current state before retrying."
	nativeObservationLimit = 64 << 10
)

type NativeTool struct {
	ID, Name, Result, Status string
	Arguments                json.RawMessage
}

type NativeQuestion struct {
	ID, Prompt string
	Options    []interaction.InteractionOption
	Multiple   bool
}

type NativeElicitation struct {
	Mode    string          `json:"mode"`
	Message string          `json:"message"`
	URL     string          `json:"url"`
	Schema  json.RawMessage `json:"requestedSchema"`
}

func (input Input) Interactive() bool {
	return input.Mode == OperationTurn && slices.ContainsFunc(input.Tools, func(t Tool) bool { return t.Name == "ask" })
}

func (input Input) NativeInstructions() string {
	return input.Instructions + "\n\nUse native tools for general research, file inspection and computation. The working directory is disposable scratch space. Product workspace: " + input.Workspace + ". Use the supplied product tools for managed content edits, configuration changes and story-state submissions; these tools preserve review and transaction semantics. The native filesystem sandbox does not restrict authorized product tool callbacks. Do not bypass product mutations through shell commands, integrations or UI automation. Use the product read tool for virtual resource URIs and portable tool artifacts."
}

func (input Input) PortableText(value string) string {
	for _, r := range []struct{ path, label string }{
		{input.Workspace, "<workspace>"}, {input.StoreRoot, "<project-store>"},
		{input.DataRoot, "<managed-data>"}, {input.Directory, "<runtime-scratch>"},
	} {
		if r.path == "" {
			continue
		}
		for _, p := range []string{r.path, filepath.ToSlash(r.path)} {
			enc, _ := json.Marshal(p)
			value = strings.ReplaceAll(strings.ReplaceAll(value, string(enc[1:len(enc)-1]), r.label), p, r.label)
		}
	}
	return value
}

func NativeResultText(raw json.RawMessage) string {
	var value any
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return string(raw)
	}
	var clean func(any) any
	clean = func(v any) any {
		switch typed := v.(type) {
		case map[string]any:
			if typed["type"] == "image" || typed["type"] == "input_image" || typed["type"] == "image_url" {
				return map[string]string{"type": "text", "text": "[Image observed by the runtime. Capture again if visual context is needed after recovery.]"}
			}
			for k, item := range typed {
				typed[k] = clean(item)
			}
		case []any:
			for i, item := range typed {
				typed[i] = clean(item)
			}
		}
		return v
	}
	if text, ok := value.(string); ok {
		return text
	}
	body, _ := json.Marshal(clean(value))
	return string(body)
}

type NativeObserver struct {
	Input    Input
	Host     Host
	calls    map[string]NativeTool
	finished map[string]bool
}

func (o *NativeObserver) Start(id, name string, arguments json.RawMessage) error {
	if id == "" || name == "" || !json.Valid(arguments) {
		return errors.New("native tool observation lacks identity or arguments")
	}
	if o.calls == nil {
		o.calls, o.finished = map[string]NativeTool{}, map[string]bool{}
	}
	if _, exists := o.calls[id]; exists {
		return nil
	}
	args := o.Input.PortableText(string(arguments))
	if len(args) > nativeObservationLimit {
		body, _ := json.Marshal(map[string]string{"preview": boundedNativeText(args)})
		args = string(body)
	}
	call := NativeTool{ID: id, Name: "native/" + name, Arguments: json.RawMessage(args), Status: "running"}
	if err := o.Host.Emit(agentrun.Event{Type: "native_tool", Data: call}); err != nil {
		return err
	}
	o.calls[id] = call
	return nil
}

func (o *NativeObserver) Finish(id, result string, success bool) error {
	call, exists := o.calls[id]
	if !exists || o.finished[id] {
		return nil
	}
	call.Result, call.Status = boundedNativeText(o.Input.PortableText(result)), "success"
	if !success {
		call.Status = "error"
	}
	if err := o.Host.Emit(agentrun.Event{Type: "native_tool", Data: call}); err != nil {
		return err
	}
	o.finished[id] = true
	return nil
}

func (o *NativeObserver) Close() error {
	var err error
	for id := range o.calls {
		if !o.finished[id] {
			err = errors.Join(err, o.Finish(id, nativeResultUnknown, false))
		}
	}
	return err
}

func boundedNativeText(value string) string {
	if len(value) <= nativeObservationLimit {
		return value
	}
	end := nativeObservationLimit
	for !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end] + "\n[Observation truncated. Read the source again if more detail is needed.]"
}

func (tool NativeTool) ExecutionID(operationID string) string {
	d := sha256.Sum256([]byte(tool.ID))
	return operationID + "-native-" + hex.EncodeToString(d[:])
}

func (tool NativeTool) DisplayEvent(operationID string) agentrun.Event {
	data := map[string]any{"id": tool.ExecutionID(operationID), "name": tool.Name}
	if tool.Status == "running" {
		data["args"] = string(tool.Arguments)
		return agentrun.Event{Type: "tool_call", Data: data}
	}
	data["content"], data["status"] = tool.Result, tool.Status
	return agentrun.Event{Type: "tool_result", Data: data}
}

func (op *Operation) observeNative(event agentrun.Event) error {
	tool, ok := event.Data.(NativeTool)
	if !ok {
		return errors.New("invalid native tool observation")
	}
	id := tool.ExecutionID(op.id)
	var err error
	if tool.Status == "running" {
		err = op.transition(context.WithoutCancel(op.runContext), externaljournal.ToolStarted,
			externaljournal.StartedTool{ExecutionID: id, AgentKind: op.request.ToolPolicy.AgentKind, Tool: tool.Name, Arguments: tool.Arguments, Recovery: externaljournal.NonReplayable})
	} else {
		err = op.transition(context.WithoutCancel(op.runContext), externaljournal.ToolFinished,
			externaljournal.FinishedTool{ExecutionID: id, Success: tool.Status == "success", Result: tool.Result})
	}
	if err == nil {
		op.send(tool.DisplayEvent(op.id))
	}
	return err
}

func callAsk(ctx context.Context, host Host, callID string, items []interaction.InteractionQuestion) (conversation.HostAskResolution, bool, error) {
	body, err := json.Marshal(map[string]any{"questions": items})
	if err != nil {
		return conversation.HostAskResolution{}, false, err
	}
	res, err := host.CallTool(ctx, ToolCall{ID: callID, Name: "ask", Arguments: body})
	if err != nil {
		return conversation.HostAskResolution{}, false, err
	}
	var resolved conversation.HostAskResolution
	if !res.Success || json.Unmarshal([]byte(res.Text), &resolved) != nil || resolved.Status != "answered" {
		return conversation.HostAskResolution{}, false, nil
	}
	return resolved, true, nil
}

func AskNative(ctx context.Context, host Host, input Input, id string, questions []NativeQuestion) (map[string][]string, error) {
	if !input.Interactive() {
		return nil, nil
	}
	if len(questions) > 3 {
		answers := map[string][]string{}
		for off := 0; off < len(questions); off += 3 {
			batch, err := AskNative(ctx, host, input, fmt.Sprintf("%s-%d", id, off), questions[off:min(off+3, len(questions))])
			if err != nil || batch == nil {
				return nil, err
			}
			for k, v := range batch {
				answers[k] = v
			}
		}
		return answers, nil
	}
	items := make([]interaction.InteractionQuestion, len(questions))
	for i, q := range questions {
		opts := append([]interaction.InteractionOption(nil), q.Options...)
		for j := range opts {
			opts[j].Value = fmt.Sprintf("option_%d", j)
		}
		items[i] = interaction.InteractionQuestion{ID: fmt.Sprintf("question_%d", i), Prompt: input.PortableText(q.Prompt), Options: opts, Multiple: q.Multiple, AllowFreeText: true}
	}
	resolved, ok, err := callAsk(ctx, host, "native-question-"+id, items)
	if err != nil || !ok {
		return nil, err
	}
	answers := map[string][]string{}
	for i, q := range questions {
		for _, a := range resolved.Answers {
			if a.QuestionID != items[i].ID {
				continue
			}
			for _, sel := range a.SelectedOptions {
				answers[q.ID] = append(answers[q.ID], sel.Label)
			}
			if a.CustomInput != "" {
				answers[q.ID] = append(answers[q.ID], a.CustomInput)
			}
		}
	}
	return answers, nil
}

func ApproveNative(ctx context.Context, host Host, input Input, id, description string) (bool, error) {
	if !input.Interactive() {
		return false, nil
	}
	locale := i18n.New(input.Locale)
	resolved, ok, err := callAsk(ctx, host, "native-approval-"+id, []interaction.InteractionQuestion{{
		ID: "approval", Prompt: locale.T("agentRuntime.nativeApproval") + "\n\n" + input.PortableText(description),
		Options: []interaction.InteractionOption{{Value: "allow", Label: locale.T("agentRuntime.allowOnce")}, {Value: "deny", Label: locale.T("agentRuntime.deny")}},
	}})
	if err != nil || !ok {
		return false, err
	}
	for _, a := range resolved.Answers {
		if a.QuestionID == "approval" && strings.TrimSpace(a.CustomInput) == "" && len(a.SelectedOptions) == 1 && a.SelectedOptions[0].ID == "allow" {
			return true, nil
		}
	}
	return false, nil
}

func ElicitNative(ctx context.Context, host Host, input Input, id string, req NativeElicitation) (json.RawMessage, error) {
	decline := json.RawMessage(`{"action":"decline"}`)
	if !input.Interactive() {
		return decline, nil
	}
	if req.Mode == "url" {
		if ok, err := ApproveNative(ctx, host, input, id, req.Message+"\n"+req.URL); err != nil || !ok {
			return decline, err
		}
		return json.RawMessage(`{"action":"accept"}`), nil
	}
	var schema struct {
		Properties map[string]struct {
			Type, Title, Description, Format string
			Enum                             []string `json:"enum"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if json.Unmarshal(req.Schema, &schema) != nil {
		return decline, nil
	}
	keys := slices.Sorted(maps.Keys(schema.Properties))
	values := map[string]any{}
	for _, k := range keys {
		f := schema.Properties[k]
		if f.Format == "password" || f.Format == "secret" || !slices.Contains([]string{"string", "boolean", "number", "integer"}, f.Type) {
			return decline, nil
		}
		prompt := f.Title
		if prompt == "" {
			prompt = k
		}
		q := NativeQuestion{ID: k, Prompt: req.Message + "\n\n" + prompt + "\n" + f.Description}
		opts := f.Enum
		if f.Type == "boolean" {
			opts = []string{"true", "false"}
		}
		if len(opts) >= 2 && len(opts) <= 8 {
			for _, label := range opts {
				q.Options = append(q.Options, interaction.InteractionOption{Label: label})
			}
		}
		answers, err := AskNative(ctx, host, input, id+"-"+k, []NativeQuestion{q})
		if err != nil || answers == nil {
			return decline, err
		}
		text := strings.Join(answers[k], ", ")
		if text == "" && !slices.Contains(schema.Required, k) {
			continue
		}
		switch f.Type {
		case "string":
			values[k] = text
		case "boolean":
			if v, err := strconv.ParseBool(text); err != nil {
				return decline, nil
			} else {
				values[k] = v
			}
		case "number", "integer":
			if v, err := strconv.ParseFloat(text, 64); err != nil {
				return decline, nil
			} else {
				values[k] = v
			}
		}
	}
	var doc any
	if json.Unmarshal(req.Schema, &doc) != nil {
		return decline, nil
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource("urn:runtime:elicitation", doc); err != nil {
		return nil, err
	}
	if compiled, err := compiler.Compile("urn:runtime:elicitation"); err != nil {
		return decline, fmt.Errorf("compile native elicitation: %w", err)
	} else if compiled.Validate(values) != nil {
		return decline, nil
	}
	if len(keys) == 0 {
		if ok, err := ApproveNative(ctx, host, input, id, req.Message); err != nil || !ok {
			return decline, err
		}
	}
	return json.Marshal(map[string]any{"action": "accept", "content": values})
}
