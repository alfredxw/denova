package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// StoryHost adapts the existing interactive Story service. Callers are bound
// to one authorized Story; implementations must fence Project transitions and
// use that Story's canonical journal for all extension recovery facts.
type StoryHost interface {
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

func (m *Manager) ConfigureStories(host StoryHost) { m.stories = host }

type StoryBindingOptions struct {
	Origin       string
	ModelProfile string
}

type StoryStreamEvent struct {
	Kind   string `json:"kind"`
	Text   string `json:"text,omitempty"`
	Phase  string `json:"phase,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type StoryPacing struct {
	ReplyTargetChars int `json:"replyTargetChars"`
}

type StoryTurn struct {
	ID           string             `json:"id"`
	Revision     string             `json:"revision"`
	User         string             `json:"user"`
	Narrative    string             `json:"narrative"`
	Choices      []string           `json:"choices"`
	Versions     []string           `json:"versions"`
	StateChanges []StoryStateChange `json:"stateChanges"`
	StateStatus  string             `json:"stateStatus,omitempty"`
}

type StoryBranch struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	Current        bool   `json:"current"`
	ParentBranchID string `json:"parentBranchId,omitempty"`
	ParentTurnID   string `json:"parentTurnId,omitempty"`
}

type StorySnapshot struct {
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

type StoryHistory struct {
	Turns        []StoryTurn `json:"turns"`
	BeforeCursor string      `json:"beforeCursor,omitempty"`
	HasMore      bool        `json:"hasMore"`
}

type StoryState struct {
	StoryID        string            `json:"storyId"`
	BranchID       string            `json:"branchId"`
	TurnID         string            `json:"turnId,omitempty"`
	SourceRevision string            `json:"sourceRevision,omitempty"`
	State          map[string]any    `json:"state"`
	StateSchema    *StoryStateSchema `json:"stateSchema,omitempty"`
}

type StoryStateSchema struct {
	Version   int                  `json:"version"`
	Revision  int                  `json:"revision"`
	Templates []StoryStateTemplate `json:"templates"`
}

type StoryStateTemplate struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	Fields      []StoryStateField `json:"fields"`
}

type StoryStateField struct {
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

type StoryStateChange struct {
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

type StoryScene struct {
	Turn         StoryTurn  `json:"turn"`
	PreviousTurn *StoryTurn `json:"previousTurn,omitempty"`
	State        StoryState `json:"state"`
}

type StoryConfiguration struct {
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

type StoryProtagonist struct {
	Mode                string `json:"mode"`
	Name                string `json:"name,omitempty"`
	Profile             string `json:"profile,omitempty"`
	SourceLoreItemID    string `json:"sourceLoreItemId,omitempty"`
	SourceLoreUpdatedAt string `json:"sourceLoreUpdatedAt,omitempty"`
}

type StoryInitialActor struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	TemplateID  string         `json:"templateId"`
	Role        string         `json:"role,omitempty"`
	Description string         `json:"description,omitempty"`
	State       map[string]any `json:"state,omitempty"`
}

type StoryModuleRefs struct {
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

type StoryPreset struct {
	Kind        string `json:"kind"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Revision    string `json:"revision,omitempty"`
	Content     any    `json:"content"`
}

type StoryPresetImport struct {
	Kind        string          `json:"kind"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Content     json.RawMessage `json:"content"`
}

type StoryCommandKind string

const (
	StoryAdvance       StoryCommandKind = "advance"
	StoryResume        StoryCommandKind = "resume"
	StoryRegenerate    StoryCommandKind = "regenerate"
	StoryStop          StoryCommandKind = "stop"
	StoryFork          StoryCommandKind = "fork"
	StorySwitchBranch  StoryCommandKind = "switchBranch"
	StorySwitchVersion StoryCommandKind = "switchVersion"
)

type StoryCommand struct {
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

type StoryRecord struct {
	Revision      uint64          `json:"revision"`
	SchemaVersion int             `json:"schemaVersion"`
	Value         json.RawMessage `json:"value"`
}

type StoryRecordRequest struct {
	Key              string          `json:"key"`
	BranchID         string          `json:"branchId,omitempty"`
	TurnID           string          `json:"turnId,omitempty"`
	SourceRevision   string          `json:"sourceRevision,omitempty"`
	ExpectedRevision uint64          `json:"expectedRevision"`
	SchemaVersion    int             `json:"schemaVersion"`
	Value            json.RawMessage `json:"value"`
}

type createStoryInput struct {
	CommandID string         `json:"commandId"`
	Title     string         `json:"title"`
	Setup     map[string]any `json:"setup"`
}

type storyCreationRecord struct {
	Input    createStoryInput `json:"input"`
	Instance *Instance        `json:"instance,omitempty"`
}

func boundStoryScope(caller *activation) Scope {
	scope := caller.context.Scope
	scope.BranchID = ""
	return scope
}

func (r *Runtime) serveStory(w http.ResponseWriter, request *http.Request, caller *activation, route string) {
	r.serveAPI(w, request, caller, route)
}

func registerStoryRoutes(handle apiRouteRegistrar) {
	handle("POST /story/instances", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		return r.serveCreateStory(w, req, caller)
	})
	handle("GET /story", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		res, err := r.manager.stories.Snapshot(req.Context(), boundStoryScope(caller))
		return writeJSONResult(w, res, err)
	})
	handle("GET /story/events", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		return r.serveStoryStream(w, req, boundStoryScope(caller))
	})
	handle("GET /story/state", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		scope := boundStoryScope(caller)
		scope.BranchID = req.URL.Query().Get("branchId")
		res, err := r.manager.stories.State(req.Context(), scope, req.URL.Query().Get("turnId"))
		return writeJSONResult(w, res, err)
	})
	handle("GET /story/scene", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		if caller != r.owner || r.hostOnly {
			return failure("PERMISSION_DENIED", "Scene inspection requires the owning Story view")
		}
		q := req.URL.Query()
		for _, field := range []string{"branchId", "turnId", "sourceRevision"} {
			v := q.Get(field)
			if v == "" || len(v) > 256 || strings.TrimSpace(v) != v || len(q[field]) != 1 {
				return failure("INVALID_ARGUMENT", "Scene inspection requires one exact %s", field)
			}
		}
		scope := boundStoryScope(caller)
		scope.BranchID = q.Get("branchId")
		res, err := r.manager.stories.Scene(req.Context(), scope, q.Get("turnId"), q.Get("sourceRevision"))
		return writeJSONResult(w, res, err)
	})
	handle("GET /story/presets", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		res, err := r.manager.stories.Presets(req.Context(), boundStoryScope(caller))
		return writeJSONResult(w, res, err)
	})
	handle("POST /story/presets/import", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		if caller != r.owner || r.hostOnly {
			return failure("PERMISSION_DENIED", "Preset imports require the owning Story view")
		}
		input, err := readJSONBody[StoryPresetImport](req)
		if err != nil {
			return err
		}
		res, err := r.manager.stories.ImportPreset(req.Context(), boundStoryScope(caller), input)
		return writeJSONResult(w, res, err)
	})
	handle("PUT /story/configuration", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		input, err := readJSONBody[StoryConfiguration](req)
		if err != nil {
			return err
		}
		res, err := r.manager.stories.Configure(req.Context(), boundStoryScope(caller), input)
		return writeJSONResult(w, res, err)
	})
	handle("PUT /story/pacing", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		input, err := readJSONBody[StoryPacing](req)
		if err != nil {
			return err
		}
		res, err := r.manager.stories.Tune(req.Context(), boundStoryScope(caller), input)
		return writeJSONResult(w, res, err)
	})
	handle("GET /story/history", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		scope := boundStoryScope(caller)
		scope.BranchID = req.URL.Query().Get("branchId")
		limit, _ := strconv.Atoi(req.URL.Query().Get("limit"))
		res, err := r.manager.stories.History(req.Context(), scope, req.URL.Query().Get("beforeCursor"), limit)
		return writeJSONResult(w, res, err)
	})
	handle("POST /story/commands", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		input, err := readJSONBody[StoryCommand](req)
		if err != nil {
			return err
		}
		res, err := r.manager.stories.Command(r.ctx, boundStoryScope(caller), input)
		return writeJSONResult(w, res, err)
	})
	handle("GET /story/records", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		q := req.URL.Query()
		input := StoryRecordRequest{Key: q.Get("key"), BranchID: q.Get("branchId"), TurnID: q.Get("turnId"), SourceRevision: q.Get("sourceRevision")}
		res, err := r.manager.stories.ReadRecord(req.Context(), boundStoryScope(caller), string(caller.release.Ref.Package.Kind)+"/"+caller.release.Manifest.ID, input)
		return writeJSONResult(w, res, err)
	})
	handle("PUT /story/records", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		input, err := readJSONBody[StoryRecordRequest](req)
		if err != nil {
			return err
		}
		res, err := r.manager.stories.WriteRecord(req.Context(), boundStoryScope(caller), string(caller.release.Ref.Package.Kind)+"/"+caller.release.Manifest.ID, input)
		return writeJSONResult(w, res, err)
	})
}

func (r *Runtime) serveStoryStream(w http.ResponseWriter, request *http.Request, scope Scope) error {
	started := false
	err := r.manager.stories.Stream(request.Context(), scope, request.URL.Query().Get("operationId"), func(event StoryStreamEvent) error {
		if event.Kind == "activity" && request.URL.Query().Get("includeActivity") != "true" {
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
		slog.WarnContext(request.Context(), "platform_story_stream_failed", "story", scope.StoryID, "error", err)
		if !started {
			return err
		}
	}
	return nil
}

func (r *Runtime) serveCreateStory(w http.ResponseWriter, request *http.Request, caller *activation) error {
	scope := caller.context.Scope
	if caller != r.owner || r.hostOnly || !slices.Contains(caller.grants, "stories.write") || scope.Kind != "game-instance" || scope.ProjectID == "" || scope.StoryID == "" || scope.InstanceID == "" || caller.release.Ref.Package.Kind != Game || caller.release.Manifest.Game == nil || caller.release.Manifest.Game.Storage.Kind != "story" {
		return failure("PERMISSION_DENIED", "A bound owning Story view is required")
	}
	if r.manager.stories == nil {
		return failure("UNSUPPORTED", "Story host is unavailable")
	}
	input, err := readJSONBody[createStoryInput](request)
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
	address := StoryRecordRequest{Key: input.CommandID, SchemaVersion: 1}
	previous, err := r.manager.stories.ReadRecord(request.Context(), scope, owner, address)
	if err != nil {
		return err
	}
	if previous.Revision != 0 {
		var receipt storyCreationRecord
		if err := json.Unmarshal(previous.Value, &receipt); err != nil {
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
	if strings.TrimSpace(input.Title) == "" || len(input.Title) > 512 {
		return failure("INVALID_ARGUMENT", "Instance title must contain 1..512 bytes")
	}
	if _, err := r.manager.gameSetup(caller.release, input.Setup); err != nil {
		return err
	}
	receipt := storyCreationRecord{Input: input}
	if address.Value, err = json.Marshal(receipt); err != nil {
		return err
	}
	admitted, err := r.manager.stories.WriteRecord(request.Context(), scope, owner, address)
	if err != nil {
		return err
	}
	instance, err := r.manager.CreateInstance(CreateInstance{
		GameID: caller.release.Manifest.ID, ReleaseID: caller.release.Ref.ReleaseID,
		ProjectID: scope.ProjectID, Title: input.Title, Setup: input.Setup, Models: r.models,
	})
	if err != nil {
		return err
	}
	receipt.Instance = &instance
	address.ExpectedRevision = admitted.Revision
	if address.Value, err = json.Marshal(receipt); err == nil {
		_, err = r.manager.stories.WriteRecord(r.ctx, scope, owner, address)
	}
	if err != nil {
		return err
	}
	writeResponse(w, http.StatusCreated, instance)
	return nil
}
