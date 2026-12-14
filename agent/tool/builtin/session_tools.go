package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

// --- Ask tool ---

type askInput struct {
	Questions []askQuestionInput `json:"questions" jsonschema:"minItems=1,maxItems=3" jsonschema_description:"Questions shown together. Write visible text in the user's language."`
}

type askQuestionInput struct {
	ID       string                               `json:"id" jsonschema:"minLength=1,maxLength=256,pattern=^[A-Za-z0-9][A-Za-z0-9._:-]*$" jsonschema_description:"Stable question ID used to correlate the answer."`
	Prompt   string                               `json:"prompt" jsonschema:"minLength=1,maxLength=8192" jsonschema_description:"User-facing question in the user's language."`
	Options  []agentinteraction.InteractionOption `json:"options,omitempty" jsonschema:"maxItems=4" jsonschema_description:"Omit or use an empty array for free text. Otherwise provide two to four distinct choices, with exactly one recommended. The host adds Other automatically."`
	Multiple bool                                 `json:"multiple,omitempty" jsonschema_description:"Allow multiple listed choices. Must be false or omitted for a free-text question."`
}

func Ask() agenttool.Toolset {
	return defineToolset(func(context.Context) (agenttool.Toolset, error) {
		tool, err := agenttool.InferTool(
			"ask", "Ask one to three questions when required input cannot be inferred. For choice questions, prefer two or three concise options; use four only when every option is materially different. Set recommended=true on exactly one option per choice question. Write questions, options, and descriptions in the same language as the user's current input.",
			func(ctx context.Context, input askInput) (agentschema.ToolResult, error) {
				if !agentexecution.IsRootInvocation(ctx) {
					return agentschema.ToolResult{}, errors.New("ask is available only in a root Agent invocation")
				}
				execID := agentexecution.CurrentToolExecutionID(ctx)
				if execID == "" {
					return agentschema.ToolResult{}, errors.New("ask requires a durable tool execution ID")
				}
				questions := make([]agentinteraction.InteractionQuestion, len(input.Questions))
				for i, q := range input.Questions {
					questions[i] = agentinteraction.InteractionQuestion{
						ID: q.ID, Prompt: q.Prompt, Options: q.Options, Multiple: q.Multiple, AllowFreeText: len(q.Options) == 0,
					}
				}
				res, err := agentinteraction.RequestInteraction(ctx, agentinteraction.InteractionRequest{
					ID: "ask-" + execID, Kind: agentinteraction.InteractionAsk, Questions: questions, AllowOther: true,
				})
				if err != nil {
					return agentschema.ToolResult{}, err
				}
				return JSONResult(res)
			},
		)
		if err != nil {
			return nil, err
		}
		return agenttool.StaticToolsIdentified(agentschema.CapabilityIdentity{Kind: "tools.ask", Version: 4}, agenttool.ToolDefinition{
			Tool: tool,
			Descriptor: agenttool.ToolDescriptor{
				Source: agenttool.ToolSourceOther, Capability: "ask", Execution: agenttool.ToolExecutionInteractiveWait,
				MutationScope: agenttool.ToolMutationNone, PostCheck: agenttool.ToolPostCheckNone, Recovery: agenttool.ToolRecoveryReadOnly,
				ResultProjection: agentschema.ToolResultBoundedModelContext, ResultRetention: agentschema.ToolResultProtected,
				Steering: agenttool.SteeringInterruptibleWait, MaxResultBytes: 256 << 10,
				Presentation: agenttool.UniformToolPresentation(agenttool.ToolPresentationInteraction),
			},
		})
	})
}

// --- Todo tool ---

type (
	TodoStatus    = agentevent.TodoStatus
	TodoItem      = agentevent.TodoItem
	TodoApplyMode string
)

const (
	TodoSchema                   = "agent.todo.v1"
	TodoPending                  = agentevent.TodoPending
	TodoInProgress               = agentevent.TodoInProgress
	TodoCompleted                = agentevent.TodoCompleted
	TodoApplyUpdate  TodoApplyMode = "update"
	TodoApplyReplace TodoApplyMode = "replace"
	TodoApplyClear   TodoApplyMode = "clear"
)

type TodoMutation struct {
	ID     string      `json:"id" jsonschema:"minLength=1,maxLength=256" jsonschema_description:"Stable item ID; use an existing ID to update or delete it."`
	Text   *string     `json:"text,omitempty" jsonschema:"minLength=1,maxLength=65536" jsonschema_description:"Complete task text; required when creating a new ID."`
	Status *TodoStatus `json:"status,omitempty" jsonschema:"enum=pending,enum=in_progress,enum=completed" jsonschema_description:"New task status; at most one plan item may be in_progress."`
	Delete bool        `json:"delete,omitempty" jsonschema_description:"Delete the existing ID; omit text and status when true."`
}

type TodoApplyRequest struct {
	ExpectedRevision uint64         `json:"expected_revision"`
	Mode             TodoApplyMode  `json:"mode"`
	Mutations        []TodoMutation `json:"mutations,omitempty"`
	Items            []TodoItem     `json:"items,omitempty"`
}

type TodoStore interface {
	Identity() agentschema.CapabilityIdentity
	Load(context.Context) ([]TodoItem, uint64, error)
	Apply(context.Context, TodoApplyRequest) (TodoApplyResult, error)
}

type TodoMutationResult struct {
	Index int    `json:"index"`
	ID    string `json:"id,omitempty"`
	Error string `json:"error,omitempty"`
}

type TodoApplyResult struct {
	Schema   string               `json:"schema"`
	Items    []TodoItem           `json:"items"`
	Revision uint64               `json:"revision"`
	Results  []TodoMutationResult `json:"results"`
}

type todoToolInput struct {
	Action           string           `json:"action" jsonschema:"enum=read,enum=update,enum=replace,enum=clear" jsonschema_description:"Read the current plan, update selected items, replace the plan, or clear it."`
	ExpectedRevision *uint64          `json:"expected_revision,omitempty" jsonschema_description:"Required for update, replace, and clear. Copy the revision from the latest read or mutation; zero is a valid explicit revision."`
	Mutations        []TodoMutation   `json:"mutations,omitempty" jsonschema:"maxItems=256" jsonschema_description:"Required and non-empty for update only. Every item returns its own outcome."`
	Items            []todoItemSchema `json:"items,omitempty" jsonschema:"maxItems=256" jsonschema_description:"Required for replace only. An explicit empty array clears the plan; omission does not."`
}

type todoItemSchema struct {
	ID     string     `json:"id" jsonschema:"minLength=1,maxLength=256" jsonschema_description:"Stable task ID."`
	Text   string     `json:"text" jsonschema:"minLength=1,maxLength=65536" jsonschema_description:"Complete task text."`
	Status TodoStatus `json:"status" jsonschema:"enum=pending,enum=in_progress,enum=completed" jsonschema_description:"Task status; at most one item may be in_progress."`
}

func Todo(stores ...TodoStore) agenttool.Toolset {
	cloned := append([]TodoStore(nil), stores...)
	return defineToolset(func(context.Context) (agenttool.Toolset, error) {
		if len(cloned) > 1 {
			return nil, errors.New("todo Toolset accepts at most one TodoStore")
		}
		var store TodoStore
		identity := agentschema.CapabilityIdentity{Kind: "tools.todo.session", Version: 2}
		if len(cloned) == 1 {
			if store = cloned[0]; store == nil {
				return nil, errors.New("todo Toolset received a nil TodoStore")
			}
			if err := validateAdapterIdentity("todo Store", store.Identity()); err != nil {
				return nil, err
			}
			identity = toolsetIdentity("tools.todo.custom", store.Identity())
		}
		tool, err := agenttool.InferTool("todo", "Read or revise the durable task plan. Mutations use optimistic revisions; updates return one outcome per item, and at most one item may be in_progress.",
			func(ctx context.Context, input todoToolInput) (agentschema.ToolResult, error) {
				if err := input.validate(); err != nil {
					return agentschema.ToolResult{}, err
				}
				var res TodoApplyResult
				var err error
				if input.Action == "read" {
					if store == nil {
						res.Items, res.Revision, err = loadSessionTodo(ctx)
					} else {
						res.Items, res.Revision, err = store.Load(ctx)
					}
				} else {
					items := make([]TodoItem, len(input.Items))
					for i, it := range input.Items {
						items[i] = TodoItem{ID: it.ID, Text: it.Text, Status: it.Status}
					}
					req := TodoApplyRequest{ExpectedRevision: *input.ExpectedRevision, Mode: TodoApplyMode(input.Action), Mutations: input.Mutations, Items: items}
					if store == nil {
						res, err = applySessionTodo(ctx, req)
					} else {
						res, err = store.Apply(ctx, req)
					}
				}
				if err != nil {
					return agentschema.ToolResult{}, err
				}
				res.Schema = TodoSchema
				return JSONResult(res)
			})
		if err != nil {
			return nil, err
		}
		desc := writeDescriptor()
		desc.Capability, desc.MutationScope, desc.Execution = "todo", agenttool.ToolMutationSession, agenttool.ToolExecutionSessionExclusive
		desc.PostCheck, desc.Recovery = agenttool.ToolPostCheckSessionState, agenttool.ToolRecoveryIdempotent
		desc.Presentation = agenttool.UniformToolPresentation(agenttool.ToolPresentationTodo)
		return agenttool.StaticToolsIdentified(identity, agenttool.ToolDefinition{Tool: tool, Descriptor: desc, ImplementationIdentity: identity})
	})
}

func (input todoToolInput) validate() error {
	if input.Action != "read" && input.ExpectedRevision == nil {
		return errors.New("todo " + input.Action + " requires expected_revision from the latest read or mutation")
	}
	switch input.Action {
	case "read":
		if input.ExpectedRevision != nil || input.Mutations != nil || input.Items != nil {
			return errors.New("todo read accepts action only")
		}
	case "update":
		if len(input.Mutations) == 0 || input.Items != nil {
			return errors.New("todo update requires non-empty mutations and does not accept items")
		}
	case "replace":
		if input.Items == nil || input.Mutations != nil {
			return errors.New("todo replace requires items (use [] to clear) and does not accept mutations")
		}
	case "clear":
		if input.Items != nil || input.Mutations != nil {
			return errors.New("todo clear does not accept items or mutations")
		}
	default:
		return errors.New("todo action must be read, update, replace, or clear")
	}
	return nil
}

func loadSessionTodo(ctx context.Context) ([]TodoItem, uint64, error) {
	var st agentevent.TodoState
	present, err := agentexecution.LoadSessionState(ctx, agentexecution.TodoCapability, &st)
	if err != nil || !present {
		return nil, 0, err
	}
	return append([]TodoItem(nil), st.Items...), st.Revision, nil
}

func applySessionTodo(ctx context.Context, req TodoApplyRequest) (TodoApplyResult, error) {
	var res TodoApplyResult
	err := agentexecution.UpdateSessionState(ctx, agentexecution.TodoCapability, func(raw json.RawMessage, present bool) (json.RawMessage, bool, error) {
		var st agentevent.TodoState
		if present {
			if err := json.Unmarshal(raw, &st); err != nil {
				return nil, false, fmt.Errorf("decode Todo state: %w", err)
			}
		}
		if st.Revision != req.ExpectedRevision {
			return nil, false, fmt.Errorf("Todo revision conflict: have=%d want=%d", st.Revision, req.ExpectedRevision)
		}
		items, outcomes, err := applyTodoRequest(st.Items, req)
		if err != nil {
			return nil, false, err
		}
		anyOK := false
		for _, o := range outcomes {
			if o.Error == "" {
				anyOK = true
				break
			}
		}
		if !anyOK {
			res = TodoApplyResult{Schema: TodoSchema, Items: append([]TodoItem(nil), st.Items...), Revision: st.Revision, Results: outcomes}
			if !present {
				return nil, false, nil
			}
			return raw, false, nil
		}
		st.Revision++
		st.Items = items
		res = TodoApplyResult{Schema: TodoSchema, Items: append([]TodoItem(nil), items...), Revision: st.Revision, Results: outcomes}
		enc, err := json.Marshal(st)
		return enc, false, err
	})
	return res, err
}

func applyTodoRequest(current []TodoItem, req TodoApplyRequest) ([]TodoItem, []TodoMutationResult, error) {
	switch req.Mode {
	case TodoApplyUpdate:
		items, results := applyTodoMutations(current, req.Mutations)
		return items, results, nil
	case TodoApplyReplace:
		if len(req.Items) == 0 {
			return nil, []TodoMutationResult{{Index: 0}}, nil
		}
		muts := make([]TodoMutation, len(req.Items))
		for i, it := range req.Items {
			if it.Status == "" {
				it.Status = TodoPending
			}
			text, status := it.Text, it.Status
			muts[i] = TodoMutation{ID: it.ID, Text: &text, Status: &status}
		}
		items, results := applyTodoMutations(nil, muts)
		return items, results, nil
	case TodoApplyClear:
		if len(req.Items) != 0 || len(req.Mutations) != 0 {
			return nil, nil, errors.New("todo clear does not accept items or mutations")
		}
		return nil, []TodoMutationResult{{Index: 0}}, nil
	default:
		return nil, nil, fmt.Errorf("unsupported Todo apply mode %q", req.Mode)
	}
}

func applyTodoMutations(current []TodoItem, muts []TodoMutation) ([]TodoItem, []TodoMutationResult) {
	items := append([]TodoItem(nil), current...)
	seen := make(map[string]bool, len(muts))
	results := make([]TodoMutationResult, len(muts))
	valid := make([]bool, len(muts))
	find := func(id string) int {
		for i := range items {
			if items[i].ID == id {
				return i
			}
		}
		return -1
	}
	for i, m := range muts {
		id := strings.TrimSpace(m.ID)
		results[i] = TodoMutationResult{Index: i, ID: id}
		if id == "" || len(id) > 256 || seen[id] {
			results[i].Error = "Todo mutation requires a unique ID of at most 256 bytes"
			continue
		}
		seen[id] = true
		exists := find(id) >= 0
		if m.Delete {
			if !exists {
				results[i].Error = "Todo item does not exist"
			} else {
				valid[i] = true
			}
			continue
		}
		if m.Text == nil && m.Status == nil {
			results[i].Error = "Todo mutation requires text, status, or delete"
			continue
		}
		if !exists && m.Text == nil {
			results[i].Error = "New Todo item requires text"
			continue
		}
		if m.Text != nil {
			if t := strings.TrimSpace(*m.Text); t == "" || len(t) > 64<<10 {
				results[i].Error = "Todo text must contain 1..65536 bytes"
				continue
			}
		}
		if m.Status != nil && *m.Status != TodoPending && *m.Status != TodoInProgress && *m.Status != TodoCompleted {
			results[i].Error = "Todo status is invalid"
			continue
		}
		valid[i] = true
	}
	entersInProgress := func(m TodoMutation) bool {
		if m.Delete {
			return false
		}
		if m.Status != nil {
			return *m.Status == TodoInProgress
		}
		idx := find(strings.TrimSpace(m.ID))
		return idx >= 0 && items[idx].Status == TodoInProgress
	}
	apply := func(m TodoMutation) {
		id := strings.TrimSpace(m.ID)
		idx := find(id)
		if m.Delete {
			items = append(items[:idx], items[idx+1:]...)
			return
		}
		it := TodoItem{ID: id, Status: TodoPending}
		if idx >= 0 {
			it = items[idx]
		}
		if m.Text != nil {
			it.Text = strings.TrimSpace(*m.Text)
		}
		if m.Status != nil {
			it.Status = *m.Status
		}
		if idx >= 0 {
			items[idx] = it
		} else {
			items = append(items, it)
		}
	}
	// Apply non-in_progress mutations first so [next->in_progress, current->completed] succeeds.
	for i, m := range muts {
		if valid[i] && !entersInProgress(m) {
			apply(m)
		}
	}
	for i, m := range muts {
		if !valid[i] || !entersInProgress(m) {
			continue
		}
		id := strings.TrimSpace(m.ID)
		conflict := false
		for _, it := range items {
			if it.ID != id && it.Status == TodoInProgress {
				conflict = true
				break
			}
		}
		if conflict {
			results[i].Error = "Todo plan may contain at most one in_progress item"
			continue
		}
		apply(m)
	}
	return items, results
}
