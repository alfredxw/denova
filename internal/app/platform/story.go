package platform

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"denova/internal/agents/conversationjournal"
	agentrun "denova/internal/agents/run"
	apptask "denova/internal/app/task"
	"denova/internal/interactive"
	"denova/internal/platform"
	"denova/internal/portablepath"
	"github.com/google/uuid"
)

const platformStoryBindingOwner = "denova.platform"

type platformStoryBinding struct {
	Instance platform.Instance `json:"instance"`
	Removed  bool              `json:"removed,omitempty"`
}

func platformStoryError(code, diagnostic string) error {
	return &platform.Error{Code: code, MessageKey: "platform.errors." + code, Diagnostic: diagnostic}
}

// --- Projections (direct struct conversions where layouts match) ---

func platformStoryStateSchema(schema *interactive.ActorStateSchemaSnapshot) *platform.StoryStateSchema {
	if schema == nil {
		return nil
	}
	result := &platform.StoryStateSchema{Version: schema.Version, Revision: schema.Revision, Templates: make([]platform.StoryStateTemplate, 0, len(schema.System.Templates))}
	for _, tpl := range schema.System.Templates {
		fields := make([]platform.StoryStateField, 0, len(tpl.Fields))
		for _, f := range tpl.Fields {
			fields = append(fields, platform.StoryStateField{
				Name: f.Name, Type: f.Type, Default: f.Default, Min: f.Min, Max: f.Max,
				Options: f.Options, Description: f.Description, Group: f.Group, Display: f.Display,
			})
		}
		result.Templates = append(result.Templates, platform.StoryStateTemplate{ID: tpl.ID, Name: tpl.Name, Description: tpl.Description, Fields: fields})
	}
	return result
}

func platformStoryStateChanges(delta *interactive.StateDelta) []platform.StoryStateChange {
	changes := []platform.StoryStateChange{}
	if delta == nil {
		return changes
	}
	for _, op := range delta.Ops {
		changes = append(changes, platform.StoryStateChange{
			Op: op.Op, Path: op.Path, Value: op.Value, Reason: op.Reason,
			SourceTurnID: op.SourceTurnID, SourceKind: op.SourceKind, SourceID: op.SourceID,
		})
	}
	for _, op := range delta.ActorOps {
		changes = append(changes, platform.StoryStateChange{
			Op: op.Op, ActorID: op.ActorID, FieldID: op.FieldID, Value: op.Value, Reason: op.Reason,
			SourceTurnID: op.SourceTurnID, SourceKind: op.SourceKind, SourceID: op.SourceID,
		})
	}
	return changes
}

func platformStoryTurn(turn interactive.TurnEvent) platform.StoryTurn {
	item := platform.StoryTurn{
		ID: turn.ID, Revision: interactive.TurnNarrativeRevision(turn),
		User: turn.User, Narrative: turn.Narrative, Choices: []string{}, Versions: []string{},
		StateChanges: platformStoryStateChanges(turn.StateDelta), StateStatus: turn.StateStatus,
	}
	if turn.UserContextOnly {
		item.User = ""
	}
	if turn.TurnResult != nil {
		item.Choices = append(item.Choices, turn.TurnResult.Choices...)
	} else if turn.HotState != nil {
		item.Choices = append(item.Choices, turn.HotState.Choices...)
	}
	for _, v := range turn.Versions {
		item.Versions = append(item.Versions, v.TurnID)
	}
	return item
}

func platformStoryTurns(turns []interactive.TurnEvent) []platform.StoryTurn {
	result := make([]platform.StoryTurn, len(turns))
	for i, t := range turns {
		result[i] = platformStoryTurn(t)
	}
	return result
}

// --- Story reads, commands, streaming & records ---

func (h Stories) Snapshot(ctx context.Context, scope platform.Scope) (platform.StorySnapshot, error) {
	store, err := h.host.OpenStoryStore(ctx, scope.ProjectID)
	if err != nil {
		return platform.StorySnapshot{}, err
	}
	defer store.Close()
	story, err := store.StoryContext(scope.StoryID, scope.BranchID)
	if err != nil {
		return platform.StorySnapshot{}, err
	}
	snap := story.Snapshot
	result := platform.StorySnapshot{
		StoryID: scope.StoryID, BranchID: snap.BranchID, Title: story.Meta.Title,
		Turns: platformStoryTurns(snap.Turns), Branches: make([]platform.StoryBranch, 0, len(snap.Graph.Branches)),
		BeforeCursor: snap.HistoryBeforeCursor, HasMore: snap.HasEarlierTurns, Status: "idle",
		State: snap.State, StateSchema: platformStoryStateSchema(snap.ActorStateSchema),
		Configuration: platformStoryConfiguration(story.Meta),
	}
	for _, b := range snap.Graph.Branches {
		result.Branches = append(result.Branches, platform.StoryBranch{
			ID: b.ID, Title: b.Title, Current: b.Current, ParentBranchID: b.From, ParentTurnID: b.FromEvent,
		})
	}
	if h.host.CurrentProjectID() == scope.ProjectID {
		view := h.host.StoryActivity(ctx, scope.StoryID, snap.BranchID)
		if view.RuntimeProjectionOK {
			result.Status = string(view.Runtime.Phase)
			result.OperationID = string(view.Runtime.ActiveOperation)
		}
		result.InterruptionID = view.PendingInterruptionID
	}
	return result, nil
}

func (h Stories) State(ctx context.Context, scope platform.Scope, turnID string) (platform.StoryState, error) {
	store, err := h.host.OpenStoryStore(ctx, scope.ProjectID)
	if err != nil {
		return platform.StoryState{}, err
	}
	defer store.Close()
	if turnID != "" {
		projection, err := store.ReadStateAtTurn(scope.StoryID, scope.BranchID, turnID)
		if err != nil {
			return platform.StoryState{}, platformStoryError("NOT_FOUND", err.Error())
		}
		return platform.StoryState{
			StoryID: scope.StoryID, BranchID: projection.BranchID, TurnID: turnID,
			SourceRevision: projection.SourceRevision, State: projection.State,
			StateSchema: platformStoryStateSchema(projection.Schema),
		}, nil
	}
	story, err := store.StoryContext(scope.StoryID, scope.BranchID)
	if err != nil {
		return platform.StoryState{}, err
	}
	result := platform.StoryState{
		StoryID: scope.StoryID, BranchID: story.Snapshot.BranchID,
		State: story.Snapshot.State, StateSchema: platformStoryStateSchema(story.Snapshot.ActorStateSchema),
	}
	if turn := story.Snapshot.CurrentTurn; turn != nil {
		result.TurnID = turn.ID
		result.SourceRevision = interactive.TurnNarrativeRevision(*turn)
	}
	return result, nil
}

func (h Stories) Scene(ctx context.Context, scope platform.Scope, turnID, sourceRevision string) (platform.StoryScene, error) {
	store, err := h.host.OpenStoryStore(ctx, scope.ProjectID)
	if err != nil {
		return platform.StoryScene{}, err
	}
	defer store.Close()
	scene, err := store.ReadSceneAtTurn(ctx, scope.StoryID, scope.BranchID, turnID, sourceRevision)
	if err != nil {
		switch {
		case errors.Is(err, interactive.ErrStorySceneNotFound):
			return platform.StoryScene{}, platformStoryError("NOT_FOUND", err.Error())
		case errors.Is(err, interactive.ErrStorySceneRevisionConflict):
			return platform.StoryScene{}, platformStoryError("DOCUMENT_CONFLICT", err.Error())
		default:
			return platform.StoryScene{}, err
		}
	}
	result := platform.StoryScene{
		Turn: platformStoryTurn(scene.Turn),
		State: platform.StoryState{
			StoryID: scope.StoryID, BranchID: scope.BranchID, TurnID: turnID,
			SourceRevision: scene.State.SourceRevision, State: scene.State.State,
			StateSchema: platformStoryStateSchema(scene.State.Schema),
		},
	}
	if scene.PreviousTurn != nil {
		prev := platformStoryTurn(*scene.PreviousTurn)
		result.PreviousTurn = &prev
	}
	return result, nil
}

func (h Stories) History(ctx context.Context, scope platform.Scope, before string, limit int) (platform.StoryHistory, error) {
	store, err := h.host.OpenStoryStore(ctx, scope.ProjectID)
	if err != nil {
		return platform.StoryHistory{}, err
	}
	defer store.Close()
	page, err := store.ReadHistoryPage(scope.StoryID, scope.BranchID, before, limit)
	return platform.StoryHistory{Turns: platformStoryTurns(page.Turns), BeforeCursor: page.BeforeCursor, HasMore: page.HasMore}, err
}

func (h Stories) Command(ctx context.Context, scope platform.Scope, command platform.StoryCommand) (platform.StorySnapshot, error) {
	operation, err := h.host.AcquireStory(ctx, scope.ProjectID)
	if err != nil {
		return platform.StorySnapshot{}, err
	}
	defer operation.Release()
	ctx = operation.Context()
	if strings.TrimSpace(command.CommandID) == "" || len(command.CommandID) > 256 {
		return platform.StorySnapshot{}, platformStoryError("INVALID_ARGUMENT", "commandId must contain 1..256 bytes")
	}
	snapshot, err := h.host.InteractiveSnapshot(scope.StoryID, command.BranchID)
	if err != nil {
		return platform.StorySnapshot{}, err
	}
	branch := snapshot.BranchID
	switch command.Kind {
	case platform.StoryAdvance, platform.StoryResume, platform.StoryRegenerate:
		if command.Kind == platform.StoryResume && command.InterruptionID == "" {
			return platform.StorySnapshot{}, platformStoryError("INVALID_ARGUMENT", "resume requires interruptionId")
		}
		if command.Kind == platform.StoryRegenerate && command.TurnID == "" {
			return platform.StorySnapshot{}, platformStoryError("INVALID_ARGUMENT", "regenerate requires turnId")
		}
		request := StartRequest{CommandID: "platform-" + scope.InstanceID + "-" + command.CommandID, StoryID: scope.StoryID, BranchID: branch, Message: command.Message, Locale: command.Locale}
		if command.Kind == platform.StoryResume {
			request.ResumeInterruptionID = command.InterruptionID
			if strings.TrimSpace(request.Message) == "" {
				request.Message = "Continue."
			}
		}
		if command.Kind == platform.StoryRegenerate {
			request.RegenerateFromTurnID = command.TurnID
			if snapshot.CurrentTurn == nil || snapshot.CurrentTurn.ID != command.TurnID {
				return platform.StorySnapshot{}, platformStoryError("DOCUMENT_CONFLICT", "Regenerate requires the latest turn; fork from history first")
			}
			if strings.TrimSpace(request.Message) == "" {
				request.Message = snapshot.CurrentTurn.User
				if strings.TrimSpace(request.Message) == "" {
					request.Message = snapshot.CurrentTurn.Narrative
				}
			}
			if snapshot.CurrentTurn.UserContextOnly {
				request.InputVisibility = agentrun.InputModelOnly
			}
		}
		err = h.host.StartStory(ctx, request)
	case platform.StoryStop:
		if command.OperationID == "" {
			return platform.StorySnapshot{}, platformStoryError("INVALID_ARGUMENT", "stop requires the observed operationId")
		}
		err = h.host.SuspendStory(ctx, SuspendRequest{CommandID: "platform-" + scope.InstanceID + "-" + command.CommandID, OperationID: agentrun.OperationID(command.OperationID), StoryID: scope.StoryID, BranchID: branch, Reason: "Stopped by the game extension"})
	case platform.StoryFork:
		_, err = h.host.CreateInteractiveBranch(scope.StoryID, interactive.CreateBranchRequest{ParentEventID: command.TurnID, Title: command.Title})
	case platform.StorySwitchBranch:
		if command.BranchID == "" {
			return platform.StorySnapshot{}, platformStoryError("INVALID_ARGUMENT", "switchBranch requires branchId")
		}
		err = h.host.SwitchInteractiveBranch(scope.StoryID, command.BranchID)
	case platform.StorySwitchVersion:
		if command.TurnID == "" || command.VersionTurnID == "" {
			return platform.StorySnapshot{}, platformStoryError("INVALID_ARGUMENT", "switchVersion requires turnId and versionTurnId")
		}
		err = h.host.SwitchInteractiveTurnVersion(scope.StoryID, interactive.SwitchTurnVersionRequest{BranchID: branch, TurnID: command.TurnID, VersionTurnID: command.VersionTurnID})
	default:
		err = platformStoryError("INVALID_ARGUMENT", fmt.Sprintf("Unsupported Story command %q", command.Kind))
	}
	if err != nil {
		return platform.StorySnapshot{}, err
	}
	scope.BranchID = ""
	return h.Snapshot(ctx, scope)
}

func (h Stories) StopRuntime(ctx context.Context, scope platform.Scope) error {
	operation, err := h.host.AcquireStory(ctx, scope.ProjectID)
	if err != nil {
		return nil
	}
	defer operation.Release()
	view := h.host.StoryActivity(ctx, scope.StoryID, "")
	if !view.RuntimeProjectionOK || view.Runtime.Phase == agentrun.RunPhaseIdle || view.Runtime.Phase == agentrun.RunPhaseSuspended || !strings.HasPrefix(string(view.Runtime.ActiveCommandID), "platform-"+scope.InstanceID+"-") {
		return nil
	}
	task := view.Task
	if err := h.host.SuspendStory(ctx, SuspendRequest{CommandID: "platform-stop-" + uuid.NewString(), OperationID: view.Runtime.ActiveOperation, StoryID: scope.StoryID, BranchID: view.Runtime.Binding.BranchID, Reason: "Game extension runtime stopped"}); err != nil {
		return err
	}
	if task != nil {
		select {
		case <-task.Done():
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	slog.InfoContext(ctx, "platform_story_runtime_stopped", "instance", scope.InstanceID, "story", scope.StoryID, "operation", view.Runtime.ActiveOperation)
	return nil
}

func (h Stories) Stream(ctx context.Context, scope platform.Scope, operationID string, emit func(platform.StoryStreamEvent) error) error {
	operation, err := h.host.AcquireStory(ctx, scope.ProjectID)
	if err != nil {
		return err
	}
	defer operation.Release()
	ctx = operation.Context()
	view := h.host.StoryActivity(ctx, scope.StoryID, "")
	if operationID == "" || string(view.Runtime.ActiveOperation) != operationID {
		return platformStoryError("STORY_CONFLICT", "The observed Story operation has changed; reload its snapshot")
	}
	if view.Task == nil {
		return platformStoryError("STORY_CONFLICT", "Story stream is no longer available; reload its snapshot")
	}
	return streamStoryTask(ctx, view.Task, emit)
}

func streamStoryTask(ctx context.Context, task *apptask.Task, emit func(platform.StoryStreamEvent) error) error {
	replay, sub, err := task.SubscribeDisplayAfter(0)
	if err != nil {
		return err
	}
	defer task.Unsubscribe(sub)
	if err := emit(platform.StoryStreamEvent{Kind: "reset"}); err != nil {
		return err
	}
	phase := ""
	activity := func(next string) error {
		if phase == next {
			return nil
		}
		phase = next
		return emit(platform.StoryStreamEvent{Kind: "activity", Phase: next})
	}
	forward := func(event agentrun.Event) error {
		if event.DataString("subagent") == "true" {
			return nil
		}
		switch event.Type {
		case "agent_cycle_started":
			return emit(platform.StoryStreamEvent{Kind: "reset"})
		case "interactive_content_reclassified":
			return emit(platform.StoryStreamEvent{Kind: "reset", Reason: "reclassified"})
		case "thinking":
			return activity("thinking")
		case "tool_call":
			switch event.DataString("name") {
			case "submit_interactive_turn":
				return activity("saving")
			case "prepare_interactive_turn":
				return activity("checking")
			default:
				return activity("reading")
			}
		case "chunk":
			if err := activity("writing"); err != nil {
				return err
			}
			return emit(platform.StoryStreamEvent{Kind: "delta", Text: event.DataString("content")})
		}
		return nil
	}
	if replay.Checkpoint != nil {
		if !replay.Checkpoint.Complete {
			return platformStoryError("STORY_CONFLICT", "Story display history expired; reload its canonical snapshot")
		}
		for _, event := range replay.Checkpoint.Events {
			if err := forward(event); err != nil {
				return err
			}
		}
	}
	for _, item := range replay.Events {
		if err := forward(item.Event); err != nil {
			return err
		}
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case item, ok := <-sub.Events():
			if !ok {
				if sub.EndReason() != apptask.SubscriptionTaskFinished {
					return fmt.Errorf("Story display subscription ended: %s", sub.EndReason())
				}
				return emit(platform.StoryStreamEvent{Kind: "settled"})
			}
			if err := forward(item.Event); err != nil {
				return err
			}
		}
	}
}

func (h Stories) ReadRecord(ctx context.Context, scope platform.Scope, owner string, request platform.StoryRecordRequest) (platform.StoryRecord, error) {
	store, err := h.host.OpenStoryStore(ctx, scope.ProjectID)
	if err != nil {
		return platform.StoryRecord{}, err
	}
	defer store.Close()
	record, revision, err := store.ExtensionRecord(ctx, scope.StoryID, request.BranchID, interactive.ExtensionRecord{Owner: owner, Key: request.Key, TurnID: request.TurnID, SourceRevision: request.SourceRevision})
	if record.Value == nil {
		record.Value = []byte("null")
	}
	return platform.StoryRecord{Revision: revision, SchemaVersion: record.SchemaVersion, Value: record.Value}, err
}

func (h Stories) WriteRecord(ctx context.Context, scope platform.Scope, owner string, request platform.StoryRecordRequest) (platform.StoryRecord, error) {
	store, err := h.host.OpenStoryStore(ctx, scope.ProjectID)
	if err != nil {
		return platform.StoryRecord{}, err
	}
	defer store.Close()
	record := interactive.ExtensionRecord{Owner: owner, Key: request.Key, TurnID: request.TurnID, SourceRevision: request.SourceRevision, SchemaVersion: request.SchemaVersion, Value: request.Value}
	revision, err := store.SetExtensionRecord(ctx, scope.StoryID, request.BranchID, request.ExpectedRevision, record)
	if errors.Is(err, conversationjournal.ErrConflict) {
		err = platformStoryError("DOCUMENT_CONFLICT", err.Error())
	}
	if err == nil {
		slog.InfoContext(ctx, "platform_story_record_committed", "story", scope.StoryID, "branch", request.BranchID, "owner", owner, "key", request.Key, "turn", request.TurnID, "revision", revision, "bytes", len(record.Value))
	}
	return platform.StoryRecord{Revision: revision, SchemaVersion: record.SchemaVersion, Value: record.Value}, err
}

// --- Managed Story instance bindings & export ---

func (h Stories) Instances(ctx context.Context) ([]platform.Instance, error) {
	projects, err := h.host.Projects()
	if err != nil {
		return nil, err
	}
	items := []platform.Instance{}
	for _, proj := range projects {
		store, err := h.host.OpenStoryStore(ctx, proj.ID)
		if err != nil {
			continue
		}
		values, err := platformStoryInstancesInStore(ctx, store)
		store.Close()
		if err != nil {
			return nil, err
		}
		items = append(items, values...)
	}
	return items, nil
}

func platformStoryInstancesInStore(ctx context.Context, store *StoryStore) ([]platform.Instance, error) {
	index, err := store.Index()
	if err != nil {
		return nil, err
	}
	items := []platform.Instance{}
	for _, story := range index.Stories {
		addresses, err := store.ExtensionRecordAddresses(story.ID, platformStoryBindingOwner)
		if err != nil {
			return nil, err
		}
		for _, address := range addresses {
			record, _, err := store.ExtensionRecord(ctx, story.ID, "", address)
			if err != nil {
				return nil, err
			}
			var binding platformStoryBinding
			if err := json.Unmarshal(record.Value, &binding); err != nil {
				return nil, err
			}
			if binding.Removed {
				continue
			}
			if binding.Instance.ProjectID != store.Operation.Layout().ProjectID || binding.Instance.StoryID != story.ID || binding.Instance.GameID != address.Key {
				return nil, fmt.Errorf("Story application binding identity is invalid")
			}
			items = append(items, binding.Instance)
		}
	}
	return items, nil
}

func (h Stories) Bind(ctx context.Context, instance platform.Instance, options platform.StoryBindingOptions) (platform.Instance, error) {
	operation, err := h.host.AcquireStory(ctx, instance.ProjectID)
	if err != nil {
		return platform.Instance{}, err
	}
	defer operation.Release()
	if instance.StoryID == "" {
		story, err := h.host.CreateInteractiveStoryContext(operation.Context(), interactive.CreateStoryRequest{Title: instance.Title, Origin: options.Origin, ProfileID: options.ModelProfile, Preview: instance.Preview})
		if err != nil {
			return platform.Instance{}, err
		}
		instance.StoryID = story.ID
	} else if instance.Preview {
		return platform.Instance{}, platformStoryError("INVALID_ARGUMENT", "Preview must create an isolated Story")
	}
	store, err := h.host.OpenStoryStore(ctx, instance.ProjectID)
	if err != nil {
		return platform.Instance{}, err
	}
	defer store.Close()
	if _, err := store.Snapshot(instance.StoryID, ""); err != nil {
		return platform.Instance{}, err
	}
	instance.ID = uuid.NewSHA1(uuid.NameSpaceURL, []byte(instance.ProjectID+"/"+instance.StoryID+"/"+instance.GameID)).String()
	address := interactive.ExtensionRecord{Owner: platformStoryBindingOwner, Key: instance.GameID}
	previous, revision, err := store.ExtensionRecord(ctx, instance.StoryID, "", address)
	if err != nil {
		return platform.Instance{}, err
	}
	if revision != 0 {
		var old platformStoryBinding
		if err := json.Unmarshal(previous.Value, &old); err != nil {
			return platform.Instance{}, err
		}
		if !old.Removed {
			return platform.Instance{}, platformStoryError("IDEMPOTENCY_CONFLICT", "This Story already has a binding for this game; open the existing journey")
		}
	}
	address.SchemaVersion = 1
	if address.Value, err = json.Marshal(platformStoryBinding{Instance: instance}); err != nil {
		return platform.Instance{}, err
	}
	_, err = store.SetExtensionRecord(ctx, instance.StoryID, "", revision, address)
	return instance, err
}

func (h Stories) SaveBinding(ctx context.Context, instance platform.Instance) error {
	return h.writeBinding(ctx, platformStoryBinding{Instance: instance})
}

func (h Stories) RemoveBinding(ctx context.Context, instance platform.Instance) error {
	return h.writeBinding(ctx, platformStoryBinding{Instance: instance, Removed: true})
}

func (h Stories) writeBinding(ctx context.Context, binding platformStoryBinding) error {
	inst := binding.Instance
	store, err := h.host.OpenStoryStore(ctx, inst.ProjectID)
	if err != nil {
		return err
	}
	defer store.Close()
	address := interactive.ExtensionRecord{Owner: platformStoryBindingOwner, Key: inst.GameID}
	_, revision, err := store.ExtensionRecord(ctx, inst.StoryID, "", address)
	if err != nil {
		return err
	}
	if revision == 0 {
		return platformStoryError("NOT_FOUND", "Story application binding is unavailable")
	}
	address.SchemaVersion = 1
	if address.Value, err = json.Marshal(binding); err != nil {
		return err
	}
	_, err = store.SetExtensionRecord(ctx, inst.StoryID, "", revision, address)
	return err
}

func (h Stories) Export(ctx context.Context, instance platform.Instance, writer io.Writer) error {
	store, err := h.host.OpenStoryStore(ctx, instance.ProjectID)
	if err != nil {
		return err
	}
	defer store.Close()
	archive := zip.NewWriter(writer)
	defer archive.Close()
	meta, err := archive.Create("export.json")
	if err != nil {
		return err
	}
	if err := json.NewEncoder(meta).Encode(struct {
		Version    int               `json:"version"`
		Instance   platform.Instance `json:"instance"`
		ExportedAt time.Time         `json:"exportedAt"`
	}{1, instance, time.Now().UTC()}); err != nil {
		return err
	}
	target, err := archive.Create("story.jsonl")
	if err != nil {
		return err
	}
	if err := store.ExportJournal(ctx, instance.StoryID, target); err != nil {
		return err
	}
	assets := filepath.Join(store.Operation.Layout().StoreRoot, "extensions", instance.GameID, instance.StoryID)
	if _, err := os.Stat(assets); os.IsNotExist(err) {
		return archive.Close()
	}
	if err := portablepath.PreflightTree(assets); err != nil {
		return err
	}
	if err := filepath.WalkDir(assets, func(p string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return walkErr
		}
		rel, err := filepath.Rel(assets, p)
		if err != nil {
			return err
		}
		w, err := archive.Create("assets/" + filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(w, f)
		return err
	}); err != nil {
		return err
	}
	return archive.Close()
}
