package automation

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type taskStoreFile struct {
	Version int    `json:"version"`
	Tasks   []Task `json:"tasks"`
}

// Store manages Project-owned automation definitions, run indexes, and inbox
// notifications under <projectStore>/automations/. All state is portable:
// host workspace paths are projected at runtime and never persisted.
type Store struct {
	locations []ProjectLocation
}

// NewProjectStore binds one Project to its central Project Store.
func NewProjectStore(_, projectID, workspace, stateRoot string) *Store {
	return &Store{
		locations: []ProjectLocation{{
			ProjectID: strings.TrimSpace(projectID),
			Workspace: canonicalStoreRoot(strings.TrimSpace(workspace)),
			StateRoot: strings.TrimSpace(stateRoot),
		}},
	}
}

// NewCatalogStore builds a read/write catalog spanning registered Projects.
func NewCatalogStore(projects ...ProjectLocation) *Store {
	seen := make(map[string]bool, len(projects))
	out := make([]ProjectLocation, 0, len(projects))
	for _, p := range projects {
		p.ProjectID = strings.TrimSpace(p.ProjectID)
		p.Workspace = canonicalStoreRoot(strings.TrimSpace(p.Workspace))
		p.StateRoot = strings.TrimSpace(p.StateRoot)
		if p.StateRoot == "" {
			continue
		}
		key := p.ProjectID
		if key == "" {
			key = p.StateRoot
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, p)
	}
	return &Store{locations: out}
}

func (loc ProjectLocation) automationDir() string {
	return filepath.Join(loc.StateRoot, "automations")
}

func (s *Store) locationForTarget(target ExecutionTarget) (ProjectLocation, error) {
	pid := strings.TrimSpace(target.ProjectID)
	ws := canonicalStoreRoot(strings.TrimSpace(target.Workspace))
	for _, loc := range s.locations {
		if pid != "" && loc.ProjectID == pid {
			return loc, nil
		}
	}
	if ws != "" {
		for _, loc := range s.locations {
			if loc.Workspace == ws {
				return loc, nil
			}
		}
	}
	if len(s.locations) == 1 && pid == "" && ws == "" {
		return s.locations[0], nil
	}
	return ProjectLocation{}, fmt.Errorf("automation project store not found (project_id=%q)", pid)
}

func (s *Store) List() ([]Task, error) {
	all := []Task{}
	for _, loc := range s.locations {
		tasks, err := s.listInLocation(loc)
		if err != nil {
			return nil, err
		}
		all = append(all, tasks...)
	}
	sort.SliceStable(all, func(i, j int) bool {
		return all[i].UpdatedAt.After(all[j].UpdatedAt)
	})
	return all, nil
}

func (s *Store) ListForTarget(target ExecutionTarget) ([]Task, error) {
	loc, err := s.locationForTarget(target)
	if err != nil {
		return nil, err
	}
	return s.listInLocation(loc)
}

func (s *Store) ListInScope(scope string) ([]Task, error) {
	if strings.TrimSpace(scope) != ScopeWorkspace {
		return nil, fmt.Errorf("unsupported automation scope %q", scope)
	}
	if len(s.locations) != 1 {
		return nil, fmt.Errorf("scoped automation read requires a single Project store")
	}
	return s.listInLocation(s.locations[0])
}

func (s *Store) GetInScope(scope, id string) (Task, error) {
	if strings.TrimSpace(scope) != ScopeWorkspace {
		return Task{}, fmt.Errorf("unsupported automation scope %q", scope)
	}
	if len(s.locations) != 1 {
		return Task{}, fmt.Errorf("scoped automation read requires a single Project store")
	}
	tasks, err := s.listInLocation(s.locations[0])
	if err != nil {
		return Task{}, err
	}
	for _, task := range tasks {
		if TaskMatchesID(task, id) {
			return task, nil
		}
	}
	return Task{}, fmt.Errorf("%w: %s", ErrTaskNotFound, strings.TrimSpace(id))
}

func (s *Store) Get(id string) (Task, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Task{}, fmt.Errorf("task id is required")
	}
	for _, loc := range s.locations {
		tasks, err := s.listInLocation(loc)
		if err != nil {
			return Task{}, err
		}
		for _, task := range tasks {
			if TaskMatchesID(task, id) {
				return task, nil
			}
		}
	}
	return Task{}, fmt.Errorf("%w: %s", ErrTaskNotFound, id)
}

func (s *Store) Create(definition TaskDefinition) (Task, error) {
	loc, err := s.locationForTarget(definition.Target)
	if err != nil {
		return Task{}, err
	}
	now := time.Now().UTC()
	task := Task{
		ID:              newID("auto"),
		Scope:           ScopeWorkspace,
		Target:          ExecutionTarget{Kind: TargetKindWorkspace, ProjectID: loc.ProjectID},
		Enabled:         definition.Enabled,
		Name:            definition.Name,
		Template:        definition.Template,
		Prompt:          definition.Prompt,
		ModelProfileID:  definition.ModelProfileID,
		Schedule:        definition.Schedule,
		Triggers:        definition.Triggers,
		SessionStrategy: definition.SessionStrategy,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	normalized, err := NormalizeTask(task)
	if err != nil {
		return Task{}, err
	}

	dir := loc.automationDir()
	unlock := storePathLocks.Lock(dir)
	defer unlock()
	if err := migrateDirV090Locked(dir, loc.ProjectID); err != nil {
		return Task{}, err
	}
	tasks, err := readTasksFile(filepath.Join(dir, "tasks.json"))
	if err != nil {
		return Task{}, err
	}
	tasks = append(tasks, normalized)
	if err := writeTasksFile(filepath.Join(dir, "tasks.json"), tasks); err != nil {
		return Task{}, err
	}
	return projectTask(normalized, loc, nil), nil
}

// Update updates user-editable fields of a task while preserving scheduler watermarks.
func (s *Store) Update(id string, patch Task) (Task, error) {
	return s.updateTask(id, patch, "")
}

// UpdateIfDefinitionRevision verifies the derived definition revision before
// applying an update. Used by config_apply to keep optimistic concurrency
// without persisting revision fields in tasks.json.
func (s *Store) UpdateIfDefinitionRevision(id string, patch Task, expectedRevision string) (Task, error) {
	expectedRevision = strings.TrimSpace(expectedRevision)
	if expectedRevision == "" {
		return Task{}, fmt.Errorf("expected automation revision is required")
	}
	return s.updateTask(id, patch, expectedRevision)
}

func (s *Store) updateTask(id string, patch Task, expectedRevision string) (Task, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Task{}, fmt.Errorf("task id is required")
	}
	for _, loc := range s.locations {
		dir := loc.automationDir()
		unlock := storePathLocks.Lock(dir)
		if err := migrateDirV090Locked(dir, loc.ProjectID); err != nil {
			unlock()
			return Task{}, err
		}
		tasksPath := filepath.Join(dir, "tasks.json")
		tasks, err := readTasksFile(tasksPath)
		if err != nil {
			unlock()
			return Task{}, err
		}
		for i := range tasks {
			projected := projectTask(tasks[i], loc, nil)
			if !TaskMatchesID(projected, id) {
				continue
			}
			if expectedRevision != "" {
				actual := TaskDefinitionRevision(projected)
				if actual != expectedRevision {
					unlock()
					return Task{}, fmt.Errorf("%w: task_id=%s expected=%s actual=%s", ErrRevisionConflict, id, expectedRevision, actual)
				}
			}
			next := mergeEditableFields(tasks[i], patch)
			next.Scope = ScopeWorkspace
			next.Target = ExecutionTarget{Kind: TargetKindWorkspace, ProjectID: loc.ProjectID}
			next.UpdatedAt = time.Now().UTC()
			normalized, normErr := NormalizeTask(next)
			if normErr != nil {
				unlock()
				return Task{}, normErr
			}
			tasks[i] = normalized
			if writeErr := writeTasksFile(tasksPath, tasks); writeErr != nil {
				unlock()
				return Task{}, writeErr
			}
			runs, _ := readRunsJSONL(filepath.Join(dir, "runs.jsonl"))
			unlock()
			return projectTask(normalized, loc, runsByTaskID(runs)[normalized.ID]), nil
		}
		unlock()
	}
	return Task{}, fmt.Errorf("%w: %s", ErrTaskNotFound, id)
}

// Delete removes the task definition immediately. Active runs already accepted
// by Project Agent keep running independently.
func (s *Store) Delete(id string) error {
	return s.deleteTask(id, "")
}

// DeleteIfDefinitionRevision verifies the derived definition revision before
// deleting a task for config_apply.
func (s *Store) DeleteIfDefinitionRevision(id, expectedRevision string) error {
	expectedRevision = strings.TrimSpace(expectedRevision)
	if expectedRevision == "" {
		return fmt.Errorf("expected automation revision is required")
	}
	return s.deleteTask(id, expectedRevision)
}

func (s *Store) deleteTask(id, expectedRevision string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("task id is required")
	}
	for _, loc := range s.locations {
		dir := loc.automationDir()
		unlock := storePathLocks.Lock(dir)
		if err := migrateDirV090Locked(dir, loc.ProjectID); err != nil {
			unlock()
			return err
		}
		tasksPath := filepath.Join(dir, "tasks.json")
		tasks, err := readTasksFile(tasksPath)
		if err != nil {
			unlock()
			return err
		}
		for i := range tasks {
			projected := projectTask(tasks[i], loc, nil)
			if !TaskMatchesID(projected, id) {
				continue
			}
			if expectedRevision != "" {
				actual := TaskDefinitionRevision(projected)
				if actual != expectedRevision {
					unlock()
					return fmt.Errorf("%w: task_id=%s expected=%s actual=%s", ErrRevisionConflict, id, expectedRevision, actual)
				}
			}
			tasks = append(tasks[:i], tasks[i+1:]...)
			writeErr := writeTasksFile(tasksPath, tasks)
			unlock()
			return writeErr
		}
		unlock()
	}
	return fmt.Errorf("%w: %s", ErrTaskNotFound, id)
}

// UpdateWatermark updates scheduler dedupe state for a single trigger without
// touching user-editable task fields.
func (s *Store) UpdateWatermark(id, triggerID string, watermark TriggerWatermark) error {
	id = strings.TrimSpace(id)
	triggerID = strings.TrimSpace(triggerID)
	if id == "" || triggerID == "" {
		return fmt.Errorf("task id and trigger id are required")
	}
	for _, loc := range s.locations {
		dir := loc.automationDir()
		unlock := storePathLocks.Lock(dir)
		if err := migrateDirV090Locked(dir, loc.ProjectID); err != nil {
			unlock()
			return err
		}
		tasksPath := filepath.Join(dir, "tasks.json")
		tasks, err := readTasksFile(tasksPath)
		if err != nil {
			unlock()
			return err
		}
		for i := range tasks {
			if !TaskMatchesID(projectTask(tasks[i], loc, nil), id) {
				continue
			}
			if tasks[i].TriggerWatermarks == nil {
				tasks[i].TriggerWatermarks = map[string]TriggerWatermark{}
			}
			tasks[i].TriggerWatermarks[triggerID] = watermark
			writeErr := writeTasksFile(tasksPath, tasks)
			unlock()
			return writeErr
		}
		unlock()
	}
	return fmt.Errorf("%w: %s", ErrTaskNotFound, id)
}

func (s *Store) listInLocation(loc ProjectLocation) ([]Task, error) {
	dir := loc.automationDir()
	unlock := storePathLocks.Lock(dir)
	defer unlock()
	if err := migrateDirV090Locked(dir, loc.ProjectID); err != nil {
		return nil, err
	}
	tasks, err := readTasksFile(filepath.Join(dir, "tasks.json"))
	if err != nil {
		return nil, err
	}
	runs, err := readRunsJSONL(filepath.Join(dir, "runs.jsonl"))
	if err != nil {
		return nil, err
	}
	byTask := runsByTaskID(runs)
	out := make([]Task, 0, len(tasks))
	for _, task := range tasks {
		out = append(out, projectTask(task, loc, byTask[task.ID]))
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out, nil
}

// TaskDefinitionRevision derives a lightweight revision token from editable
// definition fields on demand. It is never persisted to tasks.json and is only
// used to satisfy the config_apply optimistic concurrency contract.
func TaskDefinitionRevision(task Task) string {
	def := task.Definition()
	def.Target.Workspace = ""
	data, err := json.Marshal(def)
	if err != nil {
		return task.UpdatedAt.UTC().Format(time.RFC3339Nano)
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:16])
}

func NormalizeTask(task Task) (Task, error) {
	task.Scope = ScopeWorkspace
	task.Target.Kind = TargetKindWorkspace
	task.Target.ProjectID = strings.TrimSpace(task.Target.ProjectID)
	task.Target.Workspace = strings.TrimSpace(task.Target.Workspace)
	task.Name = strings.TrimSpace(task.Name)
	if task.Name == "" {
		task.Name = "Automation"
	}
	task.Template = strings.TrimSpace(task.Template)
	if task.Template == "" {
		task.Template = TemplateCustomPrompt
	}
	if !validTemplate(task.Template) {
		return Task{}, fmt.Errorf("invalid template %q", task.Template)
	}
	task.ModelProfileID = strings.TrimSpace(task.ModelProfileID)
	task.SessionStrategy = normalizeSessionStrategy(task.SessionStrategy)
	schedule, err := NormalizeSchedule(task.Schedule)
	if err != nil {
		return Task{}, err
	}
	task.Schedule = schedule
	task.Triggers = normalizeTriggers(task.Triggers, task.Schedule)
	if len(task.Triggers) == 0 {
		task.Triggers = []TriggerDefinition{defaultScheduleTrigger(task.Schedule)}
	}
	if firstSchedule, ok := firstScheduleTrigger(task.Triggers); ok {
		task.Schedule = firstSchedule.Schedule
	}
	if task.TriggerWatermarks == nil {
		task.TriggerWatermarks = map[string]TriggerWatermark{}
	}
	task.Prompt = strings.TrimSpace(task.Prompt)
	if task.CreatedAt.IsZero() {
		task.CreatedAt = time.Now().UTC()
	}
	if task.UpdatedAt.IsZero() {
		task.UpdatedAt = task.CreatedAt
	}
	if task.RecentRuns == nil {
		task.RecentRuns = []RunRecord{}
	}
	return task, nil
}

func mergeEditableFields(current, patch Task) Task {
	next := current
	next.Enabled = patch.Enabled
	if strings.TrimSpace(patch.Name) != "" {
		next.Name = patch.Name
	}
	if strings.TrimSpace(patch.Template) != "" {
		next.Template = patch.Template
	}
	next.Prompt = patch.Prompt
	next.ModelProfileID = patch.ModelProfileID
	if patch.Schedule.Kind != "" {
		next.Schedule = patch.Schedule
	}
	if patch.Triggers != nil {
		next.Triggers = patch.Triggers
	}
	if patch.SessionStrategy != "" {
		next.SessionStrategy = patch.SessionStrategy
	}
	return next
}

func projectTask(task Task, loc ProjectLocation, runs []RunRecord) Task {
	task.Scope = ScopeWorkspace
	task.Target = ExecutionTarget{
		Kind:      TargetKindWorkspace,
		ProjectID: loc.ProjectID,
		Workspace: loc.Workspace,
	}
	task.CatalogID = CatalogTaskID(loc.ProjectID, task.ID)
	if task.TriggerWatermarks == nil {
		task.TriggerWatermarks = map[string]TriggerWatermark{}
	}
	recent := make([]RunRecord, 0, len(runs))
	for _, run := range runs {
		recent = append(recent, projectRun(run, loc))
	}
	task.RecentRuns = recent
	if len(recent) > 0 {
		latest := recent[0]
		task.LastRun = &latest
	} else {
		task.LastRun = nil
	}
	return task
}

func projectRun(run RunRecord, loc ProjectLocation) RunRecord {
	run.ProjectID = loc.ProjectID
	run.Workspace = loc.Workspace
	return run
}

func readTasksFile(path string) ([]Task, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return []Task{}, nil
	}
	if err != nil {
		return nil, err
	}
	var file taskStoreFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("decode automation tasks: %w", err)
	}
	if file.Tasks == nil {
		return []Task{}, nil
	}
	return file.Tasks, nil
}

func writeTasksFile(path string, tasks []Task) error {
	persisted := make([]Task, len(tasks))
	for i, task := range tasks {
		task.Scope = ScopeWorkspace
		task.Target.Kind = TargetKindWorkspace
		task.Target.Workspace = ""
		task.CatalogID = ""
		task.LastRun = nil
		task.RecentRuns = nil
		persisted[i] = task
	}
	data, err := json.MarshalIndent(taskStoreFile{Version: StoreFormatVersion, Tasks: persisted}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(path, append(data, '\n'), 0o644)
}

func normalizeSessionStrategy(strategy string) string {
	if strings.TrimSpace(strategy) == SessionStrategyPerTask {
		return SessionStrategyPerTask
	}
	return SessionStrategyPerRun
}

func validTemplate(template string) bool {
	switch template {
	case TemplateMemoryConsolidation, TemplateReview, TemplateContinueWriting, TemplateCustomPrompt:
		return true
	default:
		return false
	}
}

func newID(prefix string) string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	}
	return prefix + "-" + hex.EncodeToString(b[:])
}

func NewRunID() string {
	return newID("run")
}
