package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strconv"
	"strings"
)

type (
	// StoryHost adapts the native interactive Story service for extension runtimes.
	StoryHost interface {
		Instances(context.Context) ([]Instance, error)
		Bind(context.Context, Instance, StoryBindingOptions) (Instance, error)
		SaveBinding(context.Context, Instance) error
		RemoveBinding(context.Context, Instance) error
		Export(context.Context, Instance, io.Writer) error
		StopRuntime(context.Context, Scope) error
		Snapshot(context.Context, Scope) (StorySnapshot, error)
		State(context.Context, Scope, string) (StoryState, error)
		Scene(context.Context, Scope, string, string) (StoryScene, error)
		Presets(context.Context, Scope) ([]StoryPreset, error)
		ImportPreset(context.Context, Scope, StoryPresetImport) (StoryPreset, error)
		Configure(context.Context, Scope, StoryConfiguration) (StorySnapshot, error)
		Tune(context.Context, Scope, StoryPacing) (StorySnapshot, error)
		Stream(context.Context, Scope, string, func(StoryStreamEvent) error) error
		History(context.Context, Scope, string, int) (StoryHistory, error)
		Command(context.Context, Scope, StoryCommand) (StorySnapshot, error)
		ReadRecord(context.Context, Scope, string, StoryRecordRequest) (StoryRecord, error)
		WriteRecord(context.Context, Scope, string, StoryRecordRequest) (StoryRecord, error)
	}
	StoryBindingOptions struct {
		Origin       string
		ModelProfile string
	}
	StoryStreamEvent struct {
		Kind   string `json:"kind"`
		Text   string `json:"text,omitempty"`
		Phase  string `json:"phase,omitempty"`
		Reason string `json:"reason,omitempty"`
	}
	StoryPacing struct {
		ReplyTargetChars int `json:"replyTargetChars"`
	}
	StoryTurn struct {
		ID           string             `json:"id"`
		Revision     string             `json:"revision"`
		User         string             `json:"user"`
		Narrative    string             `json:"narrative"`
		Choices      []string           `json:"choices"`
		Versions     []string           `json:"versions"`
		StateChanges []StoryStateChange `json:"stateChanges"`
		StateStatus  string             `json:"stateStatus,omitempty"`
	}
	StoryBranch struct {
		ID             string `json:"id"`
		Title          string `json:"title"`
		Current        bool   `json:"current"`
		ParentBranchID string `json:"parentBranchId,omitempty"`
		ParentTurnID   string `json:"parentTurnId,omitempty"`
	}
	StorySnapshot struct {
		StoryID        string             `json:"storyId"`
		BranchID       string             `json:"branchId"`
		Title          string             `json:"title"`
		Turns          []StoryTurn        `json:"turns"`
		Branches       []StoryBranch      `json:"branches"`
		BeforeCursor   string             `json:"beforeCursor,omitempty"`
		HasMore        bool               `json:"hasMore"`
		Status         string             `json:"status"`
		OperationID    string             `json:"operationId,omitempty"`
		InterruptionID string             `json:"interruptionId,omitempty"`
		State          map[string]any     `json:"state"`
		StateSchema    *StoryStateSchema  `json:"stateSchema,omitempty"`
		Configuration  StoryConfiguration `json:"configuration"`
	}
	StoryHistory struct {
		Turns        []StoryTurn `json:"turns"`
		BeforeCursor string      `json:"beforeCursor,omitempty"`
		HasMore      bool        `json:"hasMore"`
	}
	StoryState struct {
		StoryID        string            `json:"storyId"`
		BranchID       string            `json:"branchId"`
		TurnID         string            `json:"turnId,omitempty"`
		SourceRevision string            `json:"sourceRevision,omitempty"`
		State          map[string]any    `json:"state"`
		StateSchema    *StoryStateSchema `json:"stateSchema,omitempty"`
	}
	StoryStateSchema struct {
		Version   int                  `json:"version"`
		Revision  int                  `json:"revision"`
		Templates []StoryStateTemplate `json:"templates"`
	}
	StoryStateTemplate struct {
		ID          string            `json:"id"`
		Name        string            `json:"name"`
		Description string            `json:"description,omitempty"`
		Fields      []StoryStateField `json:"fields"`
	}
	StoryStateField struct {
		Name        string   `json:"name"`
		Type        string   `json:"type"`
		Default     any      `json:"default,omitempty"`
		Min         *float64 `json:"min,omitempty"`
		Max         *float64 `json:"max,omitempty"`
		Options     []string `json:"options,omitempty"`
		Description string   `json:"description,omitempty"`
		Group       string   `json:"group,omitempty"`
		Display     string   `json:"display,omitempty"`
	}
	StoryStateChange struct {
		Op           string `json:"op"`
		ActorID      string `json:"actorId,omitempty"`
		FieldID      string `json:"fieldId,omitempty"`
		Path         string `json:"path,omitempty"`
		Value        any    `json:"value,omitempty"`
		Reason       string `json:"reason,omitempty"`
		SourceTurnID string `json:"sourceTurnId,omitempty"`
		SourceKind   string `json:"sourceKind,omitempty"`
		SourceID     string `json:"sourceId,omitempty"`
	}
	StoryScene struct {
		Turn         StoryTurn  `json:"turn"`
		PreviousTurn *StoryTurn `json:"previousTurn,omitempty"`
		State        StoryState `json:"state"`
	}
	StoryConfiguration struct {
		Origin             string              `json:"origin"`
		Protagonist        *StoryProtagonist   `json:"protagonist,omitempty"`
		ModuleRefs         *StoryModuleRefs    `json:"moduleRefs,omitempty"`
		PlanningTemplateID string              `json:"planningTemplateId,omitempty"`
		PlanningMode       string              `json:"planningMode,omitempty"`
		StateSchemaMode    string              `json:"stateSchemaMode,omitempty"`
		ReplyTargetChars   int                 `json:"replyTargetChars,omitempty"`
		ChoiceCount        int                 `json:"choiceCount,omitempty"`
		InitialActors      []StoryInitialActor `json:"initialActors,omitempty"`
		StatePreset        json.RawMessage     `json:"statePreset,omitempty"`
		RulePreset         json.RawMessage     `json:"rulePreset,omitempty"`
	}
	StoryProtagonist struct {
		Mode                string `json:"mode"`
		Name                string `json:"name,omitempty"`
		Profile             string `json:"profile,omitempty"`
		SourceLoreItemID    string `json:"sourceLoreItemId,omitempty"`
		SourceLoreUpdatedAt string `json:"sourceLoreUpdatedAt,omitempty"`
	}
	StoryInitialActor struct {
		ID          string         `json:"id"`
		Name        string         `json:"name"`
		TemplateID  string         `json:"templateId"`
		Role        string         `json:"role,omitempty"`
		Description string         `json:"description,omitempty"`
		State       map[string]any `json:"state,omitempty"`
	}
	StoryModuleRefs struct {
		NarrativeStyleID       string   `json:"narrativeStyleId,omitempty"`
		NarrativeStyleDisabled bool     `json:"narrativeStyleDisabled,omitempty"`
		EventPackageIDs        []string `json:"eventPackageIds,omitempty"`
		EventPackagesDisabled  bool     `json:"eventPackagesDisabled,omitempty"`
		RuleSystemID           string   `json:"ruleSystemId,omitempty"`
		RuleSystemDisabled     bool     `json:"ruleSystemDisabled,omitempty"`
		ActorStateID           string   `json:"actorStateId,omitempty"`
		ActorStateDisabled     bool     `json:"actorStateDisabled,omitempty"`
		ImagePresetID          string   `json:"imagePresetId,omitempty"`
		ImagePresetDisabled    bool     `json:"imagePresetDisabled,omitempty"`
	}
	StoryPreset struct {
		Kind        string `json:"kind"`
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Revision    string `json:"revision,omitempty"`
		Content     any    `json:"content"`
	}
	StoryPresetImport struct {
		Kind        string          `json:"kind"`
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Content     json.RawMessage `json:"content"`
	}
	StoryCommandKind string
	StoryCommand     struct {
		Kind           StoryCommandKind `json:"kind"`
		CommandID      string           `json:"commandId"`
		Message        string           `json:"message,omitempty"`
		Locale         string           `json:"locale,omitempty"`
		OperationID    string           `json:"operationId,omitempty"`
		InterruptionID string           `json:"interruptionId,omitempty"`
		BranchID       string           `json:"branchId,omitempty"`
		TurnID         string           `json:"turnId,omitempty"`
		VersionTurnID  string           `json:"versionTurnId,omitempty"`
		Title          string           `json:"title,omitempty"`
	}
	StoryRecord struct {
		Revision      uint64          `json:"revision"`
		SchemaVersion int             `json:"schemaVersion"`
		Value         json.RawMessage `json:"value"`
	}
	StoryRecordRequest struct {
		Key              string          `json:"key"`
		BranchID         string          `json:"branchId,omitempty"`
		TurnID           string          `json:"turnId,omitempty"`
		SourceRevision   string          `json:"sourceRevision,omitempty"`
		ExpectedRevision uint64          `json:"expectedRevision"`
		SchemaVersion    int             `json:"schemaVersion"`
		Value            json.RawMessage `json:"value"`
	}
	createStoryInput struct {
		CommandID string         `json:"commandId"`
		Title     string         `json:"title"`
		Setup     map[string]any `json:"setup"`
	}
	storyCreationRecord struct {
		Input    createStoryInput `json:"input"`
		Instance *Instance        `json:"instance,omitempty"`
	}
)

const (
	StoryAdvance       StoryCommandKind = "advance"
	StoryResume        StoryCommandKind = "resume"
	StoryRegenerate    StoryCommandKind = "regenerate"
	StoryStop          StoryCommandKind = "stop"
	StoryFork          StoryCommandKind = "fork"
	StorySwitchBranch  StoryCommandKind = "switchBranch"
	StorySwitchVersion StoryCommandKind = "switchVersion"
)

func (m *Manager) ConfigureStories(host StoryHost) { m.stories = host }

func boundStoryScope(caller *activation, branch string) Scope {
	scope := caller.context.Scope
	scope.BranchID = branch
	return scope
}

func storyRecordOwner(caller *activation) string {
	return string(caller.release.Ref.Package.Kind) + "/" + caller.release.Manifest.ID
}

func requireOwningStoryView(r *Runtime, caller *activation, what string) error {
	if caller != r.owner || r.hostOnly {
		return failure("PERMISSION_DENIED", "%s requires the owning Story view", what)
	}
	return nil
}

func registerStoryRoutes(handle apiRouteRegistrar) {
	handle("POST /story/instances", func(w http.ResponseWriter, req *http.Request, r *Runtime, c *activation) error {
		return r.serveCreateStory(w, req, c)
	})
	handle("GET /story/events", func(w http.ResponseWriter, req *http.Request, r *Runtime, c *activation) error {
		return r.serveStoryStream(w, req, boundStoryScope(c, ""))
	})
	handleRead(handle, "GET /story", func(req *http.Request, r *Runtime, c *activation) (any, error) {
		return r.manager.stories.Snapshot(req.Context(), boundStoryScope(c, ""))
	})
	handleRead(handle, "GET /story/state", func(req *http.Request, r *Runtime, c *activation) (any, error) {
		q := req.URL.Query()
		return r.manager.stories.State(req.Context(), boundStoryScope(c, q.Get("branchId")), q.Get("turnId"))
	})
	handleRead(handle, "GET /story/scene", func(req *http.Request, r *Runtime, c *activation) (any, error) {
		if err := requireOwningStoryView(r, c, "Scene inspection"); err != nil {
			return nil, err
		}
		q := req.URL.Query()
		for _, field := range []string{"branchId", "turnId", "sourceRevision"} {
			if v := q.Get(field); v == "" || len(v) > 256 || strings.TrimSpace(v) != v || len(q[field]) != 1 {
				return nil, failure("INVALID_ARGUMENT", "Scene inspection requires one exact %s", field)
			}
		}
		return r.manager.stories.Scene(req.Context(), boundStoryScope(c, q.Get("branchId")), q.Get("turnId"), q.Get("sourceRevision"))
	})
	handleRead(handle, "GET /story/presets", func(req *http.Request, r *Runtime, c *activation) (any, error) {
		return r.manager.stories.Presets(req.Context(), boundStoryScope(c, ""))
	})
	handleJSON(handle, "POST /story/presets/import", 0, func(req *http.Request, r *Runtime, c *activation, in StoryPresetImport) (any, error) {
		if err := requireOwningStoryView(r, c, "Preset imports"); err != nil {
			return nil, err
		}
		return r.manager.stories.ImportPreset(req.Context(), boundStoryScope(c, ""), in)
	})
	handleJSON(handle, "PUT /story/configuration", 0, func(req *http.Request, r *Runtime, c *activation, in StoryConfiguration) (any, error) {
		return r.manager.stories.Configure(req.Context(), boundStoryScope(c, ""), in)
	})
	handleJSON(handle, "PUT /story/pacing", 0, func(req *http.Request, r *Runtime, c *activation, in StoryPacing) (any, error) {
		return r.manager.stories.Tune(req.Context(), boundStoryScope(c, ""), in)
	})
	handleRead(handle, "GET /story/history", func(req *http.Request, r *Runtime, c *activation) (any, error) {
		q := req.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		return r.manager.stories.History(req.Context(), boundStoryScope(c, q.Get("branchId")), q.Get("beforeCursor"), limit)
	})
	handleJSON(handle, "POST /story/commands", 0, func(_ *http.Request, r *Runtime, c *activation, in StoryCommand) (any, error) {
		return r.manager.stories.Command(r.ctx, boundStoryScope(c, ""), in)
	})
	handleRead(handle, "GET /story/records", func(req *http.Request, r *Runtime, c *activation) (any, error) {
		q := req.URL.Query()
		in := StoryRecordRequest{Key: q.Get("key"), BranchID: q.Get("branchId"), TurnID: q.Get("turnId"), SourceRevision: q.Get("sourceRevision")}
		return r.manager.stories.ReadRecord(req.Context(), boundStoryScope(c, ""), storyRecordOwner(c), in)
	})
	handleJSON(handle, "PUT /story/records", 0, func(req *http.Request, r *Runtime, c *activation, in StoryRecordRequest) (any, error) {
		return r.manager.stories.WriteRecord(req.Context(), boundStoryScope(c, ""), storyRecordOwner(c), in)
	})
}

func (r *Runtime) serveStoryStream(w http.ResponseWriter, req *http.Request, scope Scope) error {
	started := false
	err := r.manager.stories.Stream(req.Context(), scope, req.URL.Query().Get("operationId"), func(event StoryStreamEvent) error {
		if event.Kind == "activity" && req.URL.Query().Get("includeActivity") != "true" {
			return nil
		}
		if !started {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			started = true
		}
		data, err := json.Marshal(event)
		if err != nil {
			return err
		}
		if _, err = fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return err
		}
		return http.NewResponseController(w).Flush()
	})
	if err != nil {
		slog.WarnContext(req.Context(), "platform_story_stream_failed", "story", scope.StoryID, "error", err)
		if !started {
			return err
		}
	}
	return nil
}

func (r *Runtime) serveCreateStory(w http.ResponseWriter, req *http.Request, caller *activation) error {
	scope := caller.context.Scope
	if caller != r.owner || r.hostOnly || !caller.hasGrant("stories.write") || !scope.boundStory() || scope.ProjectID == "" || caller.release.Ref.Package.Kind != Game || caller.release.Manifest.Game == nil || caller.release.Manifest.Game.Storage.Kind != "story" {
		return failure("PERMISSION_DENIED", "A bound owning Story view is required")
	}
	if r.manager.stories == nil {
		return failure("UNSUPPORTED", "Story host is unavailable")
	}
	input, err := readJSONBody[createStoryInput](req)
	if err != nil {
		return err
	}
	if input.CommandID == "" || len(input.CommandID) > 128 || strings.TrimSpace(input.CommandID) != input.CommandID {
		return failure("INVALID_ARGUMENT", "A stable creation commandId is required")
	}
	if input.Setup == nil {
		input.Setup = map[string]any{}
	}
	r.dataMu.Lock()
	defer r.dataMu.Unlock()
	owner := "denova.platform.creations/" + caller.release.Manifest.ID
	addr := StoryRecordRequest{Key: input.CommandID, SchemaVersion: 1}
	prev, err := r.manager.stories.ReadRecord(req.Context(), scope, owner, addr)
	if err != nil {
		return err
	}
	if prev.Revision != 0 {
		var receipt storyCreationRecord
		if err := json.Unmarshal(prev.Value, &receipt); err != nil {
			return err
		}
		if !reflect.DeepEqual(receipt.Input, input) {
			return failure("IDEMPOTENCY_CONFLICT", "Creation commandId belongs to different input")
		}
		if receipt.Instance == nil {
			return failure("IDEMPOTENCY_CONFLICT", "Creation was interrupted; inspect existing stories before starting another play")
		}
		return writeOK(w, receipt.Instance)
	}
	if _, err := validateTitle(input.Title); err != nil {
		return err
	}
	if _, err := r.manager.gameSetup(caller.release, input.Setup); err != nil {
		return err
	}
	receipt := storyCreationRecord{Input: input}
	if addr.Value, err = json.Marshal(receipt); err != nil {
		return err
	}
	admitted, err := r.manager.stories.WriteRecord(req.Context(), scope, owner, addr)
	if err != nil {
		return err
	}
	inst, err := r.manager.CreateInstance(CreateInstance{
		GameID: caller.release.Manifest.ID, ReleaseID: caller.release.Ref.ReleaseID,
		ProjectID: scope.ProjectID, Title: input.Title, Setup: input.Setup, Models: r.models,
	})
	if err != nil {
		return err
	}
	receipt.Instance, addr.ExpectedRevision = &inst, admitted.Revision
	if addr.Value, err = json.Marshal(receipt); err == nil {
		_, err = r.manager.stories.WriteRecord(r.ctx, scope, owner, addr)
	}
	if err != nil {
		return err
	}
	writeResponse(w, http.StatusCreated, inst)
	return nil
}
