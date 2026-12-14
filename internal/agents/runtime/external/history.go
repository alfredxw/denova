package external

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"denova/config"
	"denova/internal/agents/attachment"
	"denova/internal/agents/conversationjournal"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"
	agenttool "denova/internal/agents/tool"
	"denova/internal/agents/toolruntime"

	agentschema "github.com/alfredxw/denova/agent/schema"
	sdktool "github.com/alfredxw/denova/agent/tool"
)

// History captures admission facts and a canonical source interval without
// eagerly loading its messages.
type History struct {
	Cursor               conversationjournal.Cursor
	ContextCursor        conversationjournal.Cursor
	Revision             uint64
	Selection            config.RuntimeSelection
	ContinuesOperationID string
	Checkpoint           *externaljournal.Checkpoint
	PriorMutations       []agenttool.Mutation
	session              *session.Session
	source               session.ExternalContextSource
}

// PrepareHistory requires an idle runtime and captures the pre-admission boundary.
func PrepareHistory(ctx context.Context, sess *session.Session, continuesOperationID string) (History, error) {
	history := History{session: sess, ContinuesOperationID: continuesOperationID}
	err := sess.ReadExternal(ctx, func(state session.ExternalState) error {
		history.Cursor, history.Revision, history.Selection = state.Cursor, state.Config.Revision, state.Config.Engine()
		history.ContextCursor, history.source = state.ContextCursor, state.ContextSource
		if state.Projection.Checkpoint != nil {
			var cp externaljournal.Checkpoint
			if err := readRecordData(state, *state.Projection.Checkpoint, &cp); err != nil {
				return err
			}
			history.Checkpoint = &cp
		}
		if err := state.Projection.RequireIdle(); err != nil {
			return err
		}
		ancestors := map[string]bool{}
		var receipts []externaljournal.Locator
		for id := history.ContinuesOperationID; id != ""; {
			if ancestors[id] {
				return fmt.Errorf("cyclic external continuation")
			}
			op := state.Projection.Operations[id]
			if op == nil {
				return fmt.Errorf("external continuation source is missing")
			}
			if op.Status != externaljournal.Interrupted {
				return fmt.Errorf("external continuation requires an interrupted operation")
			}
			ancestors[id] = true
			for _, tool := range op.Tools {
				receipts = append(receipts, *tool.Finished)
			}
			var accepted externaljournal.Accepted
			if err := readRecordData(state, op.Accepted, &accepted); err != nil {
				return err
			}
			id = accepted.ContinuesOperationID
		}
		sort.Slice(receipts, func(i, j int) bool {
			if receipts[i].Cursor == receipts[j].Cursor {
				return receipts[i].Index < receipts[j].Index
			}
			return receipts[i].Cursor < receipts[j].Cursor
		})
		for _, loc := range receipts {
			var finished externaljournal.FinishedTool
			if err := readRecordData(state, loc, &finished); err != nil {
				return err
			}
			if finished.Receipt == nil {
				continue
			}
			for _, effect := range finished.Receipt.Effects {
				if effect.Kind != toolruntime.AgentToolMutationEffectKind {
					continue
				}
				mutation, err := toolruntime.DecodeAgentToolMutationEffect(effect)
				if err != nil {
					return err
				}
				history.PriorMutations = append(history.PriorMutations, mutation)
			}
		}
		return nil
	})
	return history, err
}

// Messages loads the captured pre-admission interval.
func (history History) Messages(ctx context.Context) ([]Message, error) {
	var messages []Message
	err := history.session.ReadExternal(ctx, func(state session.ExternalState) error {
		return state.ScanContext(history.source, func(source session.ExternalContextRecord) error {
			if m := source.Message; m != nil {
				role, content := string(m.Role), m.Content
				projected := Message{Role: role, Text: content, Cursor: uint64(source.Cursor), Attachments: m.Attachments}
				if m.Role == agentschema.ToolRole {
					projected = Message{Role: "user", Text: "Confirmed tool observation (" + m.ToolName + "):\n" + content, Cursor: uint64(source.Cursor), ToolImages: m.Attachments}
				}
				messages = append(messages, projected)
			}
			if source.Runtime == nil || source.Runtime.Kind != externaljournal.ToolFinished {
				return nil
			}
			var finished externaljournal.FinishedTool
			if err := json.Unmarshal(source.Runtime.Data, &finished); err != nil {
				return err
			}
			op := state.Projection.Operations[source.Runtime.OperationID]
			if op == nil {
				return nil
			}
			tool := op.Tools[finished.ExecutionID]
			var started externaljournal.StartedTool
			if err := readRecordData(state, tool.Started, &started); err != nil {
				return err
			}
			projected := Message{
				Role: "user", Cursor: uint64(source.Cursor),
				Text: fmt.Sprintf("Confirmed tool observation: %s\nArguments: %s\nSuccess: %t\nResult: %s", tool.Name, started.Arguments, finished.Success, finished.Result),
			}
			if finished.Receipt != nil {
				projected.ToolImages = finished.Receipt.Attachments
			}
			messages = append(messages, projected)
			return nil
		})
	})
	return messages, err
}

func readRecordData(state session.ExternalState, loc externaljournal.Locator, dst any) error {
	rec, err := state.Read(loc)
	if err != nil {
		return err
	}
	return json.Unmarshal(rec.Data, dst)
}

// MediaProjection resolves product-scoped attachment and tool-artifact paths on a copy.
type MediaProjection struct {
	Root      string
	Scope     attachment.Scope
	Artifacts sdktool.ToolArtifactPathResolver
}

func (m MediaProjection) Resolve(ctx context.Context, input Input) (Input, error) {
	project := func(files []agentschema.Attachment) ([]agentschema.Attachment, error) {
		if len(files) == 0 {
			return nil, nil
		}
		return attachment.ProjectFiles(m.Root, m.Scope, files)
	}
	var err error
	if input.Attachments, err = project(input.Attachments); err != nil {
		return Input{}, err
	}
	input.History = append([]Message(nil), input.History...)
	for i := range input.History {
		if input.History[i].Attachments, err = project(input.History[i].Attachments); err != nil {
			return Input{}, err
		}
		if input.History[i].ToolImages, err = m.ResolveToolImages(ctx, input.History[i].ToolImages); err != nil {
			return Input{}, err
		}
	}
	return input, nil
}

func (m MediaProjection) ResolveToolImages(ctx context.Context, images []agentschema.Attachment) ([]agentschema.Attachment, error) {
	res := append([]agentschema.Attachment(nil), images...)
	if len(res) == 0 {
		return res, nil
	}
	if m.Artifacts == nil {
		return nil, fmt.Errorf("external tool images require the product artifact resolver")
	}
	for i := range res {
		path, err := m.Artifacts.ResolveToolArtifactPath(ctx, res[i].Path)
		if err != nil {
			return nil, err
		}
		res[i].RuntimePath = path
	}
	return res, nil
}

func (m MediaProjection) Prepare(ctx context.Context, input Input, limit int) (Input, error) {
	resolved, err := m.Resolve(ctx, input)
	if err != nil {
		return Input{}, err
	}
	return prepareInput(resolved, limit)
}

func (op *Operation) media() MediaProjection {
	resolver, _ := op.request.Session.ToolArtifactStore().(sdktool.ToolArtifactPathResolver)
	return MediaProjection{Root: op.request.AttachmentRoot, Scope: attachment.SessionScope(op.request.Session.ID), Artifacts: resolver}
}

func (op *Operation) projectMedia(ctx context.Context, input Input) (Input, error) {
	return op.media().Prepare(ctx, input, op.request.ProviderInputMaxBytes)
}

func projectToolImages(ctx context.Context, sess *session.Session, images []agentschema.Attachment) ([]agentschema.Attachment, error) {
	resolver, _ := sess.ToolArtifactStore().(sdktool.ToolArtifactPathResolver)
	return (MediaProjection{Artifacts: resolver}).ResolveToolImages(ctx, images)
}
