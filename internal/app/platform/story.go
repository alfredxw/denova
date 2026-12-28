package platform

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"denova/internal/agents/conversationjournal"
	agentrun "denova/internal/agents/run"
	apptask "denova/internal/app/task"
	imagepreset "denova/internal/image/preset"
	"denova/internal/interactive"
	"denova/internal/interactive/teller"
	"denova/internal/platform"
	"denova/internal/portablepath"
	"denova/internal/style"
	"github.com/google/uuid"
)

const platformStoryBindingOwner = "denova.platform"

type (
	platformStoryBinding struct {
		Instance platform.Instance `json:"instance"`
		Removed  bool              `json:"removed,omitempty"`
	}
	portableNarrativeContent struct {
		StyleRefs     []string             `json:"styleRefs"`
		StyleRules    []teller.StyleRule   `json:"styleRules"`
		ContextPolicy teller.ContextPolicy `json:"contextPolicy"`
		Slots         []teller.PromptSlot  `json:"slots"`
	}
	portableImageContent struct {
		Prompt string             `json:"prompt"`
		Slots  []imagepreset.Slot `json:"slots"`
	}
)

func storyErr(code, diagnostic string) error {
	return &platform.Error{Code: code, MessageKey: "platform.errors." + code, Diagnostic: diagnostic}
}

func badArg(msg string) error { return storyErr("INVALID_ARGUMENT", msg) }

func withStoryStore[T any](ctx context.Context, h Stories, projectID string, fn func(*StoryStore) (T, error)) (T, error) {
	var zero T
	store, err := h.host.OpenStoryStore(ctx, projectID)
	if err != nil {
		return zero, err
	}
	defer store.Close()
	return fn(store)
}

func withStoryLease[T any](ctx context.Context, h Stories, projectID string, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	op, err := h.host.AcquireStory(ctx, projectID)
	if err != nil {
		return zero, err
	}
	defer op.Release()
	return fn(op.Context())
}

// --- Projections ---

func storyStateSchema(schema *interactive.ActorStateSchemaSnapshot) *platform.StoryStateSchema {
	if schema == nil {
		return nil
	}
	res := &platform.StoryStateSchema{Version: schema.Version, Revision: schema.Revision, Templates: make([]platform.StoryStateTemplate, len(schema.System.Templates))}
	for i, tpl := range schema.System.Templates {
		fields := make([]platform.StoryStateField, len(tpl.Fields))
		for j, f := range tpl.Fields {
			fields[j] = platform.StoryStateField{
				Name: f.Name, Type: f.Type, Default: f.Default, Min: f.Min, Max: f.Max,
				Options: f.Options, Description: f.Description, Group: f.Group, Display: f.Display,
			}
		}
		res.Templates[i] = platform.StoryStateTemplate{ID: tpl.ID, Name: tpl.Name, Description: tpl.Description, Fields: fields}
	}
	return res
}

func storyState(storyID, branchID, turnID, rev string, state map[string]any, schema *interactive.ActorStateSchemaSnapshot) platform.StoryState {
	return platform.StoryState{StoryID: storyID, BranchID: branchID, TurnID: turnID, SourceRevision: rev, State: state, StateSchema: storyStateSchema(schema)}
}

func storyTurn(turn interactive.TurnEvent) platform.StoryTurn {
	changes := []platform.StoryStateChange{}
	if d := turn.StateDelta; d != nil {
		for _, op := range d.Ops {
			changes = append(changes, platform.StoryStateChange{Op: op.Op, Path: op.Path, Value: op.Value, Reason: op.Reason, SourceTurnID: op.SourceTurnID, SourceKind: op.SourceKind, SourceID: op.SourceID})
		}
		for _, op := range d.ActorOps {
			changes = append(changes, platform.StoryStateChange{Op: op.Op, ActorID: op.ActorID, FieldID: op.FieldID, Value: op.Value, Reason: op.Reason, SourceTurnID: op.SourceTurnID, SourceKind: op.SourceKind, SourceID: op.SourceID})
		}
	}
	item := platform.StoryTurn{
		ID: turn.ID, Revision: interactive.TurnNarrativeRevision(turn), User: turn.User, Narrative: turn.Narrative,
		Choices: []string{}, Versions: make([]string, 0, len(turn.Versions)), StateChanges: changes, StateStatus: turn.StateStatus,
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

func storyTurns(turns []interactive.TurnEvent) []platform.StoryTurn {
	out := make([]platform.StoryTurn, len(turns))
	for i, t := range turns {
		out[i] = storyTurn(t)
	}
	return out
}

func storyConfiguration(meta interactive.StoryMeta) platform.StoryConfiguration {
	p := platform.StoryProtagonist(meta.Protagonist)
	cfg := platform.StoryConfiguration{
		Origin: meta.Origin, Protagonist: &p, PlanningTemplateID: meta.PlanningTemplateID,
		PlanningMode: meta.PlanningMode, ReplyTargetChars: meta.ReplyTargetChars, ChoiceCount: meta.ChoiceCount,
	}
	if meta.ModuleRefs != nil {
		v := platform.StoryModuleRefs(*meta.ModuleRefs)
		cfg.ModuleRefs = &v
	}
	if meta.StateSchemaPolicy != nil {
		cfg.StateSchemaMode = meta.StateSchemaPolicy.Mode
	}
	if meta.ActorStateSchema != nil {
		cfg.StatePreset, _ = json.Marshal(meta.ActorStateSchema.System)
		cfg.RulePreset, _ = json.Marshal(meta.ActorStateSchema.TRPGSystem)
		for _, a := range meta.ActorStateSchema.System.InitialActors {
			cfg.InitialActors = append(cfg.InitialActors, platform.StoryInitialActor(a))
		}
	}
	return cfg
}

// --- Story reads, commands, streaming & records ---

func (h Stories) Snapshot(ctx context.Context, scope platform.Scope) (platform.StorySnapshot, error) {
	return withStoryStore(ctx, h, scope.ProjectID, func(store *StoryStore) (platform.StorySnapshot, error) {
		story, err := store.StoryContext(scope.StoryID, scope.BranchID)
		if err != nil {
			return platform.StorySnapshot{}, err
		}
		snap := story.Snapshot
		res := platform.StorySnapshot{
			StoryID: scope.StoryID, BranchID: snap.BranchID, Title: story.Meta.Title,
			Turns: storyTurns(snap.Turns), Branches: make([]platform.StoryBranch, len(snap.Graph.Branches)),
			BeforeCursor: snap.HistoryBeforeCursor, HasMore: snap.HasEarlierTurns, Status: "idle",
			State: snap.State, StateSchema: storyStateSchema(snap.ActorStateSchema), Configuration: storyConfiguration(story.Meta),
		}
		for i, b := range snap.Graph.Branches {
			res.Branches[i] = platform.StoryBranch{ID: b.ID, Title: b.Title, Current: b.Current, ParentBranchID: b.From, ParentTurnID: b.FromEvent}
		}
		if h.host.CurrentProjectID() == scope.ProjectID {
			view := h.host.StoryActivity(ctx, scope.StoryID, snap.BranchID)
			if view.RuntimeProjectionOK {
				res.Status, res.OperationID = string(view.Runtime.Phase), string(view.Runtime.ActiveOperation)
			}
			res.InterruptionID = view.PendingInterruptionID
		}
		return res, nil
	})
}

func (h Stories) State(ctx context.Context, scope platform.Scope, turnID string) (platform.StoryState, error) {
	return withStoryStore(ctx, h, scope.ProjectID, func(store *StoryStore) (platform.StoryState, error) {
		if turnID != "" {
			proj, err := store.ReadStateAtTurn(scope.StoryID, scope.BranchID, turnID)
			if err != nil {
				return platform.StoryState{}, storyErr("NOT_FOUND", err.Error())
			}
			return storyState(scope.StoryID, proj.BranchID, turnID, proj.SourceRevision, proj.State, proj.Schema), nil
		}
		story, err := store.StoryContext(scope.StoryID, scope.BranchID)
		if err != nil {
			return platform.StoryState{}, err
		}
		tid, rev := "", ""
		if t := story.Snapshot.CurrentTurn; t != nil {
			tid, rev = t.ID, interactive.TurnNarrativeRevision(*t)
		}
		return storyState(scope.StoryID, story.Snapshot.BranchID, tid, rev, story.Snapshot.State, story.Snapshot.ActorStateSchema), nil
	})
}

func (h Stories) Scene(ctx context.Context, scope platform.Scope, turnID, sourceRevision string) (platform.StoryScene, error) {
	return withStoryStore(ctx, h, scope.ProjectID, func(store *StoryStore) (platform.StoryScene, error) {
		scene, err := store.ReadSceneAtTurn(ctx, scope.StoryID, scope.BranchID, turnID, sourceRevision)
		if err != nil {
			if errors.Is(err, interactive.ErrStorySceneNotFound) {
				return platform.StoryScene{}, storyErr("NOT_FOUND", err.Error())
			}
			if errors.Is(err, interactive.ErrStorySceneRevisionConflict) {
				return platform.StoryScene{}, storyErr("DOCUMENT_CONFLICT", err.Error())
			}
			return platform.StoryScene{}, err
		}
		res := platform.StoryScene{
			Turn:  storyTurn(scene.Turn),
			State: storyState(scope.StoryID, scope.BranchID, turnID, scene.State.SourceRevision, scene.State.State, scene.State.Schema),
		}
		if scene.PreviousTurn != nil {
			prev := storyTurn(*scene.PreviousTurn)
			res.PreviousTurn = &prev
		}
		return res, nil
	})
}

func (h Stories) History(ctx context.Context, scope platform.Scope, before string, limit int) (platform.StoryHistory, error) {
	return withStoryStore(ctx, h, scope.ProjectID, func(store *StoryStore) (platform.StoryHistory, error) {
		page, err := store.ReadHistoryPage(scope.StoryID, scope.BranchID, before, limit)
		return platform.StoryHistory{Turns: storyTurns(page.Turns), BeforeCursor: page.BeforeCursor, HasMore: page.HasMore}, err
	})
}

func (h Stories) Command(ctx context.Context, scope platform.Scope, cmd platform.StoryCommand) (platform.StorySnapshot, error) {
	return withStoryLease(ctx, h, scope.ProjectID, func(opCtx context.Context) (platform.StorySnapshot, error) {
		if strings.TrimSpace(cmd.CommandID) == "" || len(cmd.CommandID) > 256 {
			return platform.StorySnapshot{}, badArg("commandId must contain 1..256 bytes")
		}
		snap, err := h.host.InteractiveSnapshot(scope.StoryID, cmd.BranchID)
		if err != nil {
			return platform.StorySnapshot{}, err
		}
		branch, cmdID := snap.BranchID, "platform-"+scope.InstanceID+"-"+cmd.CommandID
		switch cmd.Kind {
		case platform.StoryAdvance, platform.StoryResume, platform.StoryRegenerate:
			req := StartRequest{CommandID: cmdID, StoryID: scope.StoryID, BranchID: branch, Message: cmd.Message, Locale: cmd.Locale}
			if cmd.Kind == platform.StoryResume {
				if cmd.InterruptionID == "" {
					return platform.StorySnapshot{}, badArg("resume requires interruptionId")
				}
				req.ResumeInterruptionID = cmd.InterruptionID
				if strings.TrimSpace(req.Message) == "" {
					req.Message = "Continue."
				}
			} else if cmd.Kind == platform.StoryRegenerate {
				if cmd.TurnID == "" {
					return platform.StorySnapshot{}, badArg("regenerate requires turnId")
				}
				if snap.CurrentTurn == nil || snap.CurrentTurn.ID != cmd.TurnID {
					return platform.StorySnapshot{}, storyErr("DOCUMENT_CONFLICT", "Regenerate requires the latest turn; fork from history first")
				}
				req.RegenerateFromTurnID = cmd.TurnID
				if strings.TrimSpace(req.Message) == "" {
					if req.Message = snap.CurrentTurn.User; strings.TrimSpace(req.Message) == "" {
						req.Message = snap.CurrentTurn.Narrative
					}
				}
				if snap.CurrentTurn.UserContextOnly {
					req.InputVisibility = agentrun.InputModelOnly
				}
			}
			err = h.host.StartStory(opCtx, req)
		case platform.StoryStop:
			if cmd.OperationID == "" {
				return platform.StorySnapshot{}, badArg("stop requires the observed operationId")
			}
			err = h.host.SuspendStory(opCtx, SuspendRequest{CommandID: cmdID, OperationID: agentrun.OperationID(cmd.OperationID), StoryID: scope.StoryID, BranchID: branch, Reason: "Stopped by the game extension"})
		case platform.StoryFork:
			_, err = h.host.CreateInteractiveBranch(scope.StoryID, interactive.CreateBranchRequest{ParentEventID: cmd.TurnID, Title: cmd.Title})
		case platform.StorySwitchBranch:
			if cmd.BranchID == "" {
				return platform.StorySnapshot{}, badArg("switchBranch requires branchId")
			}
			err = h.host.SwitchInteractiveBranch(scope.StoryID, cmd.BranchID)
		case platform.StorySwitchVersion:
			if cmd.TurnID == "" || cmd.VersionTurnID == "" {
				return platform.StorySnapshot{}, badArg("switchVersion requires turnId and versionTurnId")
			}
			err = h.host.SwitchInteractiveTurnVersion(scope.StoryID, interactive.SwitchTurnVersionRequest{BranchID: branch, TurnID: cmd.TurnID, VersionTurnID: cmd.VersionTurnID})
		default:
			err = badArg(fmt.Sprintf("Unsupported Story command %q", cmd.Kind))
		}
		if err != nil {
			return platform.StorySnapshot{}, err
		}
		scope.BranchID = ""
		return h.Snapshot(opCtx, scope)
	})
}

func (h Stories) StopRuntime(ctx context.Context, scope platform.Scope) error {
	op, err := h.host.AcquireStory(ctx, scope.ProjectID)
	if err != nil {
		return nil
	}
	defer op.Release()
	view := h.host.StoryActivity(ctx, scope.StoryID, "")
	if !view.RuntimeProjectionOK || view.Runtime.Phase == agentrun.RunPhaseIdle || view.Runtime.Phase == agentrun.RunPhaseSuspended || !strings.HasPrefix(string(view.Runtime.ActiveCommandID), "platform-"+scope.InstanceID+"-") {
		return nil
	}
	if err := h.host.SuspendStory(ctx, SuspendRequest{CommandID: "platform-stop-" + uuid.NewString(), OperationID: view.Runtime.ActiveOperation, StoryID: scope.StoryID, BranchID: view.Runtime.Binding.BranchID, Reason: "Game extension runtime stopped"}); err != nil {
		return err
	}
	if view.Task != nil {
		select {
		case <-view.Task.Done():
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	slog.InfoContext(ctx, "platform_story_runtime_stopped", "instance", scope.InstanceID, "story", scope.StoryID, "operation", view.Runtime.ActiveOperation)
	return nil
}

func (h Stories) Stream(ctx context.Context, scope platform.Scope, operationID string, emit func(platform.StoryStreamEvent) error) error {
	_, err := withStoryLease(ctx, h, scope.ProjectID, func(opCtx context.Context) (struct{}, error) {
		view := h.host.StoryActivity(opCtx, scope.StoryID, "")
		if operationID == "" || string(view.Runtime.ActiveOperation) != operationID {
			return struct{}{}, storyErr("STORY_CONFLICT", "The observed Story operation has changed; reload its snapshot")
		}
		if view.Task == nil {
			return struct{}{}, storyErr("STORY_CONFLICT", "Story stream is no longer available; reload its snapshot")
		}
		return struct{}{}, streamStoryTask(opCtx, view.Task, emit)
	})
	return err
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
	phase, toolPhases := "", map[string]string{"submit_interactive_turn": "saving", "prepare_interactive_turn": "checking"}
	activity := func(next string) error {
		if phase == next {
			return nil
		}
		phase = next
		return emit(platform.StoryStreamEvent{Kind: "activity", Phase: next})
	}
	forward := func(ev agentrun.Event) error {
		if ev.DataString("subagent") == "true" {
			return nil
		}
		switch ev.Type {
		case "agent_cycle_started":
			return emit(platform.StoryStreamEvent{Kind: "reset"})
		case "interactive_content_reclassified":
			return emit(platform.StoryStreamEvent{Kind: "reset", Reason: "reclassified"})
		case "thinking":
			return activity("thinking")
		case "tool_call":
			if next, ok := toolPhases[ev.DataString("name")]; ok {
				return activity(next)
			}
			return activity("reading")
		case "chunk":
			if err := activity("writing"); err != nil {
				return err
			}
			return emit(platform.StoryStreamEvent{Kind: "delta", Text: ev.DataString("content")})
		}
		return nil
	}
	if replay.Checkpoint != nil {
		if !replay.Checkpoint.Complete {
			return storyErr("STORY_CONFLICT", "Story display history expired; reload its canonical snapshot")
		}
		for _, ev := range replay.Checkpoint.Events {
			if err := forward(ev); err != nil {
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

func (h Stories) ReadRecord(ctx context.Context, scope platform.Scope, owner string, req platform.StoryRecordRequest) (platform.StoryRecord, error) {
	return withStoryStore(ctx, h, scope.ProjectID, func(store *StoryStore) (platform.StoryRecord, error) {
		rec, rev, err := store.ExtensionRecord(ctx, scope.StoryID, req.BranchID, interactive.ExtensionRecord{Owner: owner, Key: req.Key, TurnID: req.TurnID, SourceRevision: req.SourceRevision})
		if rec.Value == nil {
			rec.Value = []byte("null")
		}
		return platform.StoryRecord{Revision: rev, SchemaVersion: rec.SchemaVersion, Value: rec.Value}, err
	})
}

func (h Stories) WriteRecord(ctx context.Context, scope platform.Scope, owner string, req platform.StoryRecordRequest) (platform.StoryRecord, error) {
	return withStoryStore(ctx, h, scope.ProjectID, func(store *StoryStore) (platform.StoryRecord, error) {
		rec := interactive.ExtensionRecord{Owner: owner, Key: req.Key, TurnID: req.TurnID, SourceRevision: req.SourceRevision, SchemaVersion: req.SchemaVersion, Value: req.Value}
		rev, err := store.SetExtensionRecord(ctx, scope.StoryID, req.BranchID, req.ExpectedRevision, rec)
		if errors.Is(err, conversationjournal.ErrConflict) {
			err = storyErr("DOCUMENT_CONFLICT", err.Error())
		} else if err == nil {
			slog.InfoContext(ctx, "platform_story_record_committed", "story", scope.StoryID, "branch", req.BranchID, "owner", owner, "key", req.Key, "turn", req.TurnID, "revision", rev, "bytes", len(rec.Value))
		}
		return platform.StoryRecord{Revision: rev, SchemaVersion: rec.SchemaVersion, Value: rec.Value}, err
	})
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
		vals, err := func() ([]platform.Instance, error) {
			defer store.Close()
			index, err := store.Index()
			if err != nil {
				return nil, err
			}
			out := []platform.Instance{}
			for _, story := range index.Stories {
				if story.ExtensionOwners != nil && !slices.Contains(*story.ExtensionOwners, platformStoryBindingOwner) {
					continue
				}
				addrs, err := store.ExtensionRecordAddresses(story.ID, platformStoryBindingOwner)
				if err != nil {
					return nil, err
				}
				for _, addr := range addrs {
					rec, _, err := store.ExtensionRecord(ctx, story.ID, "", addr)
					if err != nil {
						return nil, err
					}
					var b platformStoryBinding
					if err := json.Unmarshal(rec.Value, &b); err != nil {
						return nil, err
					}
					if b.Removed {
						continue
					}
					if b.Instance.ProjectID != store.Operation.Layout().ProjectID || b.Instance.StoryID != story.ID || b.Instance.GameID != addr.Key {
						return nil, fmt.Errorf("Story application binding identity is invalid")
					}
					out = append(out, b.Instance)
				}
			}
			return out, nil
		}()
		if err != nil {
			return nil, err
		}
		items = append(items, vals...)
	}
	return items, nil
}

func (h Stories) saveBinding(ctx context.Context, binding platformStoryBinding, create bool) (platform.Instance, error) {
	inst := binding.Instance
	return withStoryStore(ctx, h, inst.ProjectID, func(store *StoryStore) (platform.Instance, error) {
		if create {
			if _, err := store.Snapshot(inst.StoryID, ""); err != nil {
				return platform.Instance{}, err
			}
			inst.ID = uuid.NewSHA1(uuid.NameSpaceURL, []byte(inst.ProjectID+"/"+inst.StoryID+"/"+inst.GameID)).String()
			binding.Instance = inst
		}
		addr := interactive.ExtensionRecord{Owner: platformStoryBindingOwner, Key: inst.GameID, SchemaVersion: 1}
		prev, rev, err := store.ExtensionRecord(ctx, inst.StoryID, "", addr)
		if err != nil {
			return platform.Instance{}, err
		}
		if create && rev != 0 {
			var old platformStoryBinding
			if err := json.Unmarshal(prev.Value, &old); err != nil {
				return platform.Instance{}, err
			}
			if !old.Removed {
				return platform.Instance{}, storyErr("IDEMPOTENCY_CONFLICT", "This Story already has a binding for this game; open the existing journey")
			}
		} else if !create && rev == 0 {
			return platform.Instance{}, storyErr("NOT_FOUND", "Story application binding is unavailable")
		}
		if addr.Value, err = json.Marshal(binding); err != nil {
			return platform.Instance{}, err
		}
		_, err = store.SetExtensionRecord(ctx, inst.StoryID, "", rev, addr)
		return inst, err
	})
}

func (h Stories) Bind(ctx context.Context, inst platform.Instance, options platform.StoryBindingOptions) (platform.Instance, error) {
	return withStoryLease(ctx, h, inst.ProjectID, func(opCtx context.Context) (platform.Instance, error) {
		if inst.StoryID == "" {
			story, err := h.host.CreateInteractiveStoryContext(opCtx, interactive.CreateStoryRequest{Title: inst.Title, Origin: options.Origin, ProfileID: options.ModelProfile, Preview: inst.Preview})
			if err != nil {
				return platform.Instance{}, err
			}
			inst.StoryID = story.ID
		} else if inst.Preview {
			return platform.Instance{}, badArg("Preview must create an isolated Story")
		}
		return h.saveBinding(ctx, platformStoryBinding{Instance: inst}, true)
	})
}

func (h Stories) SaveBinding(ctx context.Context, inst platform.Instance) error {
	_, err := h.saveBinding(ctx, platformStoryBinding{Instance: inst}, false)
	return err
}

func (h Stories) RemoveBinding(ctx context.Context, inst platform.Instance) error {
	_, err := h.saveBinding(ctx, platformStoryBinding{Instance: inst, Removed: true}, false)
	return err
}

func (h Stories) Export(ctx context.Context, inst platform.Instance, writer io.Writer) error {
	_, err := withStoryStore(ctx, h, inst.ProjectID, func(store *StoryStore) (struct{}, error) {
		archive := zip.NewWriter(writer)
		defer archive.Close()
		add := func(name string, fn func(io.Writer) error) error {
			w, err := archive.Create(name)
			if err != nil {
				return err
			}
			return fn(w)
		}
		if err := add("export.json", func(w io.Writer) error {
			return json.NewEncoder(w).Encode(struct {
				Version    int               `json:"version"`
				Instance   platform.Instance `json:"instance"`
				ExportedAt time.Time         `json:"exportedAt"`
			}{1, inst, time.Now().UTC()})
		}); err != nil {
			return struct{}{}, err
		}
		if err := add("story.jsonl", func(w io.Writer) error { return store.ExportJournal(ctx, inst.StoryID, w) }); err != nil {
			return struct{}{}, err
		}
		assets := filepath.Join(store.Operation.Layout().StoreRoot, "extensions", inst.GameID, inst.StoryID)
		if _, err := os.Stat(assets); !os.IsNotExist(err) {
			if err := portablepath.PreflightTree(assets); err != nil {
				return struct{}{}, err
			}
			if err := filepath.WalkDir(assets, func(p string, entry fs.DirEntry, walkErr error) error {
				if walkErr != nil || entry.IsDir() {
					return walkErr
				}
				rel, err := filepath.Rel(assets, p)
				if err != nil {
					return err
				}
				return add("assets/"+filepath.ToSlash(rel), func(w io.Writer) error {
					f, err := os.Open(p)
					if err != nil {
						return err
					}
					defer f.Close()
					_, err = io.Copy(w, f)
					return err
				})
			}); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, archive.Close()
	})
	return err
}

// --- Opening configuration, pacing & portable presets ---

func (h Stories) Tune(ctx context.Context, scope platform.Scope, input platform.StoryPacing) (platform.StorySnapshot, error) {
	return withStoryLease(ctx, h, scope.ProjectID, func(opCtx context.Context) (platform.StorySnapshot, error) {
		if input.ReplyTargetChars <= 0 {
			return platform.StorySnapshot{}, badArg("Reply target must be positive")
		}
		if _, err := h.host.UpdateInteractiveStory(scope.StoryID, interactive.UpdateStoryRequest{ReplyTargetChars: &input.ReplyTargetChars}); err != nil {
			slog.WarnContext(opCtx, "platform_story_pacing_failed", "story", scope.StoryID, "error", err)
			return platform.StorySnapshot{}, err
		}
		slog.InfoContext(opCtx, "platform_story_pacing_updated", "story", scope.StoryID, "reply_target_chars", input.ReplyTargetChars)
		return h.Snapshot(opCtx, scope)
	})
}

func (h Stories) Configure(ctx context.Context, scope platform.Scope, input platform.StoryConfiguration) (platform.StorySnapshot, error) {
	return withStoryLease(ctx, h, scope.ProjectID, func(opCtx context.Context) (platform.StorySnapshot, error) {
		if len(input.Origin) > 256*1024 {
			return platform.StorySnapshot{}, badArg("Story origin exceeds 256 KiB")
		}
		if err := validatePlatformStoryPresetSelection(h.host.DataDir(), input); err != nil {
			slog.WarnContext(opCtx, "platform_story_preset_unavailable", "story", scope.StoryID, "error", err)
			return platform.StorySnapshot{}, badArg("Selected Story preset is unavailable")
		}
		if err := h.host.WithStoryOpening(opCtx, scope.StoryID, func(opening Opening) error {
			return configureStoryOpening(opCtx, scope, opening, input)
		}); err != nil {
			slog.WarnContext(opCtx, "platform_story_configuration_rejected", "story", scope.StoryID, "error", err)
			return platform.StorySnapshot{}, err
		}
		slog.InfoContext(opCtx, "platform_story_configured", "story", scope.StoryID, "instance", scope.InstanceID, "actors", len(input.InitialActors))
		return h.Snapshot(opCtx, scope)
	})
}

func configureStoryOpening(ctx context.Context, scope platform.Scope, opening Opening, input platform.StoryConfiguration) error {
	snap, err := opening.Store().Snapshot(scope.StoryID, "")
	if err != nil {
		return err
	}
	if snap.TurnCount != 0 || len(snap.Graph.Branches) != 1 {
		return storyErr("DOCUMENT_CONFLICT", "Opening configuration requires a Story without turns or additional branches")
	}
	mode := input.StateSchemaMode
	if mode == "" {
		mode = interactive.StoryStateSchemaModeFixedTemplate
	}
	switch mode {
	case interactive.StoryStateSchemaModeFixedTemplate, interactive.StoryStateSchemaModeAdaptTemplate, interactive.StoryStateSchemaModeGenerate:
	default:
		return badArg("Unknown stateSchemaMode")
	}
	req := interactive.UpdateStoryRequest{Origin: &input.Origin, PlanningTemplateID: input.PlanningTemplateID, StateSchemaPolicy: &interactive.StoryStateSchemaPolicy{Mode: mode}}
	if input.ModuleRefs != nil {
		v := interactive.StoryDirectorModuleRefs(*input.ModuleRefs)
		req.ModuleRefs = &v
	}
	hasPresets := len(input.StatePreset) > 0 || len(input.RulePreset) > 0
	if hasPresets {
		if mode != interactive.StoryStateSchemaModeFixedTemplate {
			return badArg("Portable state and rule snapshots require fixed_template mode")
		}
		if req.ModuleRefs == nil {
			d := interactive.DefaultStoryDirectorModuleRefs()
			req.ModuleRefs = &d
		}
		if len(input.StatePreset) > 0 {
			if req.ModuleRefs.ActorStateDisabled {
				return badArg("A state snapshot cannot enable an explicitly disabled state system")
			}
			req.ModuleRefs.ActorStateID, req.ModuleRefs.ActorStateDisabled = "", false
		}
		if len(input.RulePreset) > 0 {
			req.ModuleRefs.RuleSystemID, req.ModuleRefs.RuleSystemDisabled = "", false
		}
	}
	if input.PlanningMode != "" {
		req.PlanningMode = &input.PlanningMode
	}
	if input.ReplyTargetChars != 0 {
		req.ReplyTargetChars = &input.ReplyTargetChars
	}
	if input.ChoiceCount != 0 {
		req.ChoiceCount = &input.ChoiceCount
	}
	if input.Protagonist != nil {
		p, err := opening.ResolveProtagonist(ctx, interactive.StoryProtagonist(*input.Protagonist))
		if err != nil {
			return badArg(err.Error())
		}
		req.Protagonist = &p
	}
	if req, err = opening.PrepareUpdate(req); err != nil {
		return badArg(err.Error())
	}
	if hasPresets {
		var state interactive.StoryDirectorActorStateSystem
		var rules interactive.StoryDirectorTRPGSystem
		if len(input.StatePreset) > 0 {
			if err := decodePortableStoryContent(input.StatePreset, &state); err != nil {
				return err
			}
		} else if req.ActorState != nil {
			state = *req.ActorState
		}
		if len(input.RulePreset) > 0 {
			if err := decodePortableStoryContent(input.RulePreset, &rules); err != nil {
				return err
			}
			if input.ModuleRefs != nil && input.ModuleRefs.RuleSystemDisabled && len(rules.RuleTemplates) > 0 {
				return badArg("A nonempty rule snapshot cannot enable an explicitly disabled rule system")
			}
		} else if req.TRPGSystem != nil {
			rules = *req.TRPGSystem
		}
		if len(state.Templates) == 0 {
			return badArg("Portable state requires Actor templates")
		}
		frozen, err := interactive.PreparePortableStoryState(state, rules)
		if err != nil {
			return badArg(err.Error())
		}
		req.ActorState, req.TRPGSystem = &frozen.System, &frozen.TRPGSystem
		if len(input.RulePreset) > 0 && len(frozen.TRPGSystem.RuleTemplates) == 0 {
			req.ModuleRefs.RuleSystemDisabled = true
		}
	}
	if len(input.InitialActors) > 0 {
		if req.ActorState == nil {
			return badArg("Initial Actors require an enabled state template")
		}
		if mode != interactive.StoryStateSchemaModeFixedTemplate {
			return badArg("Explicit initial Actors require fixed_template mode")
		}
		actors, byID, seen := req.ActorState.InitialActors, map[string]int{}, map[string]bool{}
		for i, a := range actors {
			byID[a.ID] = i
		}
		for _, a := range input.InitialActors {
			if a.ID == "" || strings.TrimSpace(a.ID) != a.ID || seen[a.ID] {
				return badArg("Initial Actor IDs must be nonempty and unique")
			}
			seen[a.ID] = true
			if strings.TrimSpace(a.Name) == "" || len(a.Name) > 128 || len(a.Role) > 128 || len(a.Description) > 4000 {
				return badArg("Initial Actor name requires 1..128 UTF-8 bytes; role allows 128 and description 4000 bytes. Put full profiles in origin")
			}
			patch := interactive.ActorStatePatch{ActorID: a.ID, ActorName: a.Name, TemplateID: a.TemplateID, Role: a.Role, Description: a.Description, State: a.State}
			validated, err := interactive.ValidateActorStatePatches(*req.ActorState, []interactive.ActorStatePatch{patch}, "")
			if err != nil {
				return badArg(fmt.Sprintf("Invalid initial Actor %q: %v", a.ID, err))
			}
			if len(validated.AppliedActors) != 1 || validated.AppliedActors[0] != a.ID {
				return badArg("Initial Actor IDs must already use their exact native identity without dots, controls or normalization changes")
			}
			val := interactive.ActorStateInitialActor(a)
			if i, exists := byID[a.ID]; exists {
				actors[i] = val
			} else {
				byID[a.ID], actors = len(actors), append(actors, val)
			}
		}
		req.ActorState.InitialActors = actors
	}
	return opening.Commit(ctx, scope.StoryID, req)
}

func validatePlatformStoryPresetSelection(dataDir string, input platform.StoryConfiguration) error {
	check := func(skip bool, get func(string) error, ids ...string) error {
		if skip {
			return nil
		}
		for _, id := range ids {
			if id == "" {
				return fmt.Errorf("Preset ID is empty")
			}
			if err := get(id); err != nil {
				return err
			}
		}
		return nil
	}
	if err := check(input.PlanningTemplateID == "", func(id string) error {
		_, err := interactive.NewGamePlanningTemplateLibrary(dataDir).Get(id)
		return err
	}, input.PlanningTemplateID); err != nil || input.ModuleRefs == nil {
		return err
	}
	r := input.ModuleRefs
	for _, err := range []error{
		check(r.ActorStateID == "" || r.ActorStateDisabled || len(input.StatePreset) > 0, func(id string) error { _, err := interactive.NewActorStateLibrary(dataDir).Get(id); return err }, r.ActorStateID),
		check(r.RuleSystemID == "" || r.RuleSystemDisabled || len(input.RulePreset) > 0, func(id string) error { _, err := interactive.NewRuleSystemLibrary(dataDir).Get(id); return err }, r.RuleSystemID),
		check(r.EventPackagesDisabled, func(id string) error { _, err := interactive.NewEventPackageLibrary(dataDir).Get(id); return err }, r.EventPackageIDs...),
		check(r.NarrativeStyleID == "" || r.NarrativeStyleDisabled, func(id string) error { _, err := teller.NewLibrary(dataDir).Get(id); return err }, r.NarrativeStyleID),
		check(r.ImagePresetID == "" || r.ImagePresetDisabled, func(id string) error { _, err := imagepreset.NewLibrary(dataDir).Get(id); return err }, r.ImagePresetID),
	} {
		if err != nil {
			return err
		}
	}
	return nil
}

func mkPreset(kind, id, name, desc, rev string, content any) platform.StoryPreset {
	return platform.StoryPreset{Kind: kind, ID: id, Name: name, Description: desc, Revision: rev, Content: content}
}

func collectPresets[T any](out *[]platform.StoryPreset, prev error, list func() ([]T, error), project func(T) (platform.StoryPreset, bool)) error {
	if prev != nil {
		return prev
	}
	items, err := list()
	if err != nil {
		return err
	}
	for _, it := range items {
		if p, ok := project(it); ok {
			*out = append(*out, p)
		}
	}
	return nil
}

func (h Stories) Presets(ctx context.Context, scope platform.Scope) ([]platform.StoryPreset, error) {
	return withStoryLease(ctx, h, scope.ProjectID, func(opCtx context.Context) ([]platform.StoryPreset, error) {
		dir, items := h.host.DataDir(), []platform.StoryPreset{}
		err := collectPresets(&items, nil, interactive.NewActorStateLibrary(dir).List, func(it interactive.ActorStateModule) (platform.StoryPreset, bool) {
			return mkPreset("state", it.ID, it.Name, it.Description, it.Revision, it.ActorState), !it.Invalid
		})
		err = collectPresets(&items, err, interactive.NewRuleSystemLibrary(dir).List, func(it interactive.RuleSystemModule) (platform.StoryPreset, bool) {
			return mkPreset("rules", it.ID, it.Name, it.Description, it.Revision, it.TRPGSystem), !it.Invalid
		})
		err = collectPresets(&items, err, interactive.NewEventPackageLibrary(dir).List, func(it interactive.EventPackageModule) (platform.StoryPreset, bool) {
			return mkPreset("events", it.ID, it.Name, it.Description, it.Revision, it.Events), !it.Invalid
		})
		err = collectPresets(&items, err, interactive.NewGamePlanningTemplateLibrary(dir).List, func(it interactive.GamePlanningTemplate) (platform.StoryPreset, bool) {
			return mkPreset("planning", it.ID, it.Name, it.Description, it.Revision, it.Sections), !it.Invalid
		})
		err = collectPresets(&items, err, teller.NewLibrary(dir).List, func(it teller.Definition) (platform.StoryPreset, bool) {
			if it.Invalid {
				return platform.StoryPreset{}, false
			}
			content, cerr := portableStoryNarrative(dir, it)
			if cerr != nil {
				slog.WarnContext(opCtx, "platform_story_preset_unavailable", "kind", "narrative", "preset", it.ID, "error", cerr)
				return platform.StoryPreset{}, false
			}
			return mkPreset("narrative", it.ID, it.Name, it.Description, it.Revision, content), true
		})
		err = collectPresets(&items, err, imagepreset.NewLibrary(dir).List, func(it imagepreset.Preset) (platform.StoryPreset, bool) {
			return mkPreset("image", it.ID, it.Name, it.Description, it.Revision, portableImageContent{Prompt: it.Prompt, Slots: it.Slots}), !it.Invalid
		})
		return items, err
	})
}

func portableStoryNarrative(dataDir string, item teller.Definition) (portableNarrativeContent, error) {
	rules := make([]teller.StyleRule, 0, len(item.StyleRules)+1)
	if len(item.StyleRefs) > 0 {
		rules = append(rules, teller.StyleRule{Scene: "global", StyleRefs: item.StyleRefs})
	}
	rules, styles := append(rules, item.StyleRules...), style.NewLibrary(dataDir)
	for i := range rules {
		rules[i].StyleContents = append([]string(nil), rules[i].StyleContents...)
		for _, ref := range rules[i].StyleRefs {
			file, err := styles.Read(ref)
			if err != nil {
				return portableNarrativeContent{}, badArg("A narrative style reference is unavailable")
			}
			rules[i].StyleContents = append(rules[i].StyleContents, file.Content)
		}
		rules[i].StyleRefs = nil
	}
	return portableNarrativeContent{StyleRules: teller.NormalizeStyleRules(rules), ContextPolicy: item.ContextPolicy, Slots: item.Slots}, nil
}

func decodePortableStoryContent(raw json.RawMessage, target any) error {
	if len(raw) == 0 || len(raw) > platform.MaxDefinitionBytes || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return badArg("Portable preset content requires non-null JSON; the complete request must fit within 1 MiB")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return badArg("Invalid portable preset content: " + err.Error())
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return badArg("Portable preset content must contain one JSON value")
	}
	return nil
}

func portableStoryPresetDigest(value platform.StoryPreset) (string, error) {
	data, err := json.Marshal(struct {
		Kind, Name, Description string
		Content                 any
	}{value.Kind, value.Name, value.Description, value.Content})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return "imported-" + hex.EncodeToString(digest[:]), nil
}

func runPresetImport[C, T any](ctx context.Context, storyID string, raw json.RawMessage, prepare func(C) (T, error), get func(string) (T, error), create func(string, T) (T, error), project func(T) platform.StoryPreset) (platform.StoryPreset, error) {
	var content C
	if err := decodePortableStoryContent(raw, &content); err != nil {
		return platform.StoryPreset{}, err
	}
	item, err := prepare(content)
	if err != nil {
		var pe *platform.Error
		if errors.As(err, &pe) {
			return platform.StoryPreset{}, err
		}
		return platform.StoryPreset{}, badArg(err.Error())
	}
	value := project(item)
	id, err := portableStoryPresetDigest(value)
	if err != nil {
		return value, err
	}
	verify := func(existing T) (platform.StoryPreset, error) {
		projected := project(existing)
		digest, err := portableStoryPresetDigest(projected)
		if err == nil && digest != id {
			return projected, storyErr("DOCUMENT_CONFLICT", "Content-addressed preset was changed locally; restore or remove the conflicting custom copy")
		}
		return projected, err
	}
	if existing, err := get(id); err == nil {
		return verify(existing)
	}
	created, err := create(id, item)
	if err != nil {
		if existing, getErr := get(id); getErr == nil {
			return verify(existing)
		}
		slog.WarnContext(ctx, "platform_story_preset_import_failed", "kind", value.Kind, "preset", id, "error", err)
		return value, fmt.Errorf("Create portable Story preset: %w", err)
	}
	slog.InfoContext(ctx, "platform_story_preset_imported", "kind", value.Kind, "preset", id, "story", storyID)
	return verify(created)
}

func (h Stories) ImportPreset(ctx context.Context, scope platform.Scope, input platform.StoryPresetImport) (platform.StoryPreset, error) {
	return withStoryLease(ctx, h, scope.ProjectID, func(opCtx context.Context) (platform.StoryPreset, error) {
		if _, err := h.host.InteractiveSnapshot(scope.StoryID, ""); err != nil {
			return platform.StoryPreset{}, err
		}
		if strings.TrimSpace(input.Name) == "" || len(input.Name) > 256 || len(input.Description) > 1024 {
			return platform.StoryPreset{}, badArg("Preset name requires 1..256 bytes and description allows 1024 bytes")
		}
		dir, name, desc := h.host.DataDir(), strings.TrimSpace(input.Name), strings.TrimSpace(input.Description)
		switch input.Kind {
		case "events":
			lib := interactive.NewEventPackageLibrary(dir)
			return runPresetImport(opCtx, scope.StoryID, input.Content,
				func(c []interactive.EventCard) (interactive.EventPackageModule, error) {
					return interactive.PreparePortableEventPackage(interactive.EventPackageModule{ID: "portable-import", Name: name, Description: desc, Events: c})
				}, lib.Get, func(id string, v interactive.EventPackageModule) (interactive.EventPackageModule, error) {
					v.ID = id
					return lib.Create(v)
				},
				func(v interactive.EventPackageModule) platform.StoryPreset {
					return mkPreset(input.Kind, v.ID, v.Name, v.Description, v.Revision, v.Events)
				})
		case "planning":
			lib := interactive.NewGamePlanningTemplateLibrary(dir)
			return runPresetImport(opCtx, scope.StoryID, input.Content,
				func(c []interactive.GamePlanningSection) (interactive.GamePlanningTemplate, error) {
					return interactive.PreparePortablePlanningTemplate(interactive.GamePlanningTemplate{ID: "portable-import", Name: name, Description: desc, Sections: c})
				}, lib.Get, func(id string, v interactive.GamePlanningTemplate) (interactive.GamePlanningTemplate, error) {
					v.ID = id
					return lib.Create(v)
				},
				func(v interactive.GamePlanningTemplate) platform.StoryPreset {
					return mkPreset(input.Kind, v.ID, v.Name, v.Description, v.Revision, v.Sections)
				})
		case "narrative":
			lib := teller.NewLibrary(dir)
			return runPresetImport(opCtx, scope.StoryID, input.Content,
				func(c portableNarrativeContent) (teller.Definition, error) {
					if len(c.StyleRefs) > 0 {
						return teller.Definition{}, badArg("Portable narrative styles must embed references as style_contents")
					}
					for _, rule := range c.StyleRules {
						if len(rule.StyleRefs) > 0 {
							return teller.Definition{}, badArg("Portable narrative styles must embed references as style_contents")
						}
					}
					return teller.PreparePortable(teller.Definition{ID: "portable-import", Name: name, Description: desc, StyleRules: c.StyleRules, ContextPolicy: c.ContextPolicy, Slots: c.Slots})
				}, lib.Get, func(id string, v teller.Definition) (teller.Definition, error) { v.ID = id; return lib.Create(v) },
				func(v teller.Definition) platform.StoryPreset {
					return mkPreset(input.Kind, v.ID, v.Name, v.Description, v.Revision, portableNarrativeContent{StyleRefs: v.StyleRefs, StyleRules: v.StyleRules, ContextPolicy: v.ContextPolicy, Slots: v.Slots})
				})
		case "image":
			lib := imagepreset.NewLibrary(dir)
			return runPresetImport(opCtx, scope.StoryID, input.Content,
				func(c portableImageContent) (imagepreset.Preset, error) {
					return imagepreset.PreparePortable(imagepreset.Preset{ID: "portable-import", Name: name, Description: desc, Prompt: c.Prompt, Slots: c.Slots})
				}, lib.Get, func(id string, v imagepreset.Preset) (imagepreset.Preset, error) { v.ID = id; return lib.Create(v) },
				func(v imagepreset.Preset) platform.StoryPreset {
					return mkPreset(input.Kind, v.ID, v.Name, v.Description, v.Revision, portableImageContent{Prompt: v.Prompt, Slots: v.Slots})
				})
		default:
			return platform.StoryPreset{}, badArg("Import supports events, planning, narrative and image; freeze state and rules through Story configuration")
		}
	})
}
