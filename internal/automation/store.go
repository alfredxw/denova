package automation

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"denova/internal/concurrency"
)

// storePathLocks serializes read-modify-write cycles on the same automation
// directory across short-lived Store instances in this process.
var storePathLocks = concurrency.NewKeyedLock(canonicalStorePath)

type taskStoreFile struct {
	Version int    `json:"version"`
	Tasks   []Task `json:"tasks"`
}

type inboxFile struct {
	Items []TriggerInboxItem `json:"items"`
}

// Store manages Project-owned automation definitions, run indexes, and inbox
// notifications under <projectStore>/automations/. Host workspace paths are
// projected at runtime and never persisted.
type Store struct{ locations []ProjectLocation }

func NewProjectStore(_, projectID, workspace, stateRoot string) *Store {
	return &Store{locations: []ProjectLocation{{
		ProjectID: strings.TrimSpace(projectID),
		Workspace: canonicalStoreRoot(strings.TrimSpace(workspace)),
		StateRoot: strings.TrimSpace(stateRoot),
	}}}
}

func NewCatalogStore(projects ...ProjectLocation) *Store {
	seen, out := make(map[string]bool, len(projects)), make([]ProjectLocation, 0, len(projects))
	for _, p := range projects {
		p.ProjectID, p.Workspace, p.StateRoot = strings.TrimSpace(p.ProjectID), canonicalStoreRoot(strings.TrimSpace(p.Workspace)), strings.TrimSpace(p.StateRoot)
		if p.StateRoot == "" {
			continue
		}
		key := firstNonEmpty(p.ProjectID, p.StateRoot)
		if !seen[key] {
			seen[key] = true
			out = append(out, p)
		}
	}
	return &Store{locations: out}
}

func (loc ProjectLocation) automationDir() string { return filepath.Join(loc.StateRoot, "automations") }

func (s *Store) withLockedLocation(loc ProjectLocation, fn func(dir string) error) error {
	dir := loc.automationDir()
	unlock := storePathLocks.Lock(dir)
	defer unlock()
	if err := migrateDirV090Locked(dir, loc.ProjectID); err != nil {
		return err
	}
	return fn(dir)
}

func (s *Store) locationForTarget(target ExecutionTarget) (ProjectLocation, error) {
	pid, ws := strings.TrimSpace(target.ProjectID), canonicalStoreRoot(strings.TrimSpace(target.Workspace))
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
	sort.SliceStable(all, func(i, j int) bool { return all[i].UpdatedAt.After(all[j].UpdatedAt) })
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
	tasks, err := s.ListInScope(scope)
	if err != nil {
		return Task{}, err
	}
	return findTaskByID(tasks, id)
}

func (s *Store) Get(id string) (Task, error) {
	if id = strings.TrimSpace(id); id == "" {
		return Task{}, fmt.Errorf("task id is required")
	}
	for _, loc := range s.locations {
		tasks, err := s.listInLocation(loc)
		if err != nil {
			return Task{}, err
		}
		if task, err := findTaskByID(tasks, id); err == nil {
			return task, nil
		}
	}
	return Task{}, fmt.Errorf("%w: %s", ErrTaskNotFound, id)
}

func findTaskByID(tasks []Task, id string) (Task, error) {
	for _, t := range tasks {
		if TaskMatchesID(t, id) {
			return t, nil
		}
	}
	return Task{}, fmt.Errorf("%w: %s", ErrTaskNotFound, strings.TrimSpace(id))
}

func (s *Store) Create(def TaskDefinition) (Task, error) {
	loc, err := s.locationForTarget(def.Target)
	if err != nil {
		return Task{}, err
	}
	now := time.Now().UTC()
	normalized, err := NormalizeTask(Task{
		ID: newID("auto"), Scope: ScopeWorkspace,
		Target: ExecutionTarget{Kind: TargetKindWorkspace, ProjectID: loc.ProjectID},
		Enabled: def.Enabled, Name: def.Name, Template: def.Template, Prompt: def.Prompt,
		ModelProfileID: def.ModelProfileID, Schedule: def.Schedule, Triggers: def.Triggers,
		SessionStrategy: def.SessionStrategy, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		return Task{}, err
	}
	if err := s.withLockedLocation(loc, func(dir string) error {
		path := filepath.Join(dir, "tasks.json")
		tasks, err := readTasksFile(path)
		if err != nil {
			return err
		}
		return writeTasksFile(path, append(tasks, normalized))
	}); err != nil {
		return Task{}, err
	}
	return projectTask(normalized, loc, nil), nil
}

func (s *Store) Update(id string, patch Task) (Task, error) { return s.updateTask(id, patch, "") }

func (s *Store) UpdateIfDefinitionRevision(id string, patch Task, expectedRev string) (Task, error) {
	if expectedRev = strings.TrimSpace(expectedRev); expectedRev == "" {
		return Task{}, fmt.Errorf("expected automation revision is required")
	}
	return s.updateTask(id, patch, expectedRev)
}

func (s *Store) Delete(id string) error { return s.deleteTask(id, "") }

func (s *Store) DeleteIfDefinitionRevision(id, expectedRev string) error {
	if expectedRev = strings.TrimSpace(expectedRev); expectedRev == "" {
		return fmt.Errorf("expected automation revision is required")
	}
	return s.deleteTask(id, expectedRev)
}

func (s *Store) mutateTaskByID(id, expectedRev string, mutate func(loc ProjectLocation, dir string, tasks []Task, i int) ([]Task, error)) error {
	if id = strings.TrimSpace(id); id == "" {
		return fmt.Errorf("task id is required")
	}
	for _, loc := range s.locations {
		matched := false
		if err := s.withLockedLocation(loc, func(dir string) error {
			path := filepath.Join(dir, "tasks.json")
			tasks, err := readTasksFile(path)
			if err != nil {
				return err
			}
			for i := range tasks {
				projected := projectTask(tasks[i], loc, nil)
				if !TaskMatchesID(projected, id) {
					continue
				}
				matched = true
				if expectedRev != "" {
					if actual := TaskDefinitionRevision(projected); actual != expectedRev {
						return fmt.Errorf("%w: task_id=%s expected=%s actual=%s", ErrRevisionConflict, id, expectedRev, actual)
					}
				}
				updated, err := mutate(loc, dir, tasks, i)
				if err != nil {
					return err
				}
				if updated != nil {
					return writeTasksFile(path, updated)
				}
				return nil
			}
			return nil
		}); err != nil {
			return err
		}
		if matched {
			return nil
		}
	}
	return fmt.Errorf("%w: %s", ErrTaskNotFound, id)
}

func (s *Store) updateTask(id string, patch Task, expectedRev string) (Task, error) {
	var result Task
	err := s.mutateTaskByID(id, expectedRev, func(loc ProjectLocation, dir string, tasks []Task, i int) ([]Task, error) {
		next := mergeEditableFields(tasks[i], patch)
		next.Scope, next.Target, next.UpdatedAt = ScopeWorkspace, ExecutionTarget{Kind: TargetKindWorkspace, ProjectID: loc.ProjectID}, time.Now().UTC()
		normalized, err := NormalizeTask(next)
		if err != nil {
			return nil, err
		}
		tasks[i] = normalized
		runs, _ := readRunsJSONL(filepath.Join(dir, "runs.jsonl"))
		result = projectTask(normalized, loc, runsByTaskID(runs)[normalized.ID])
		return tasks, nil
	})
	return result, err
}

func (s *Store) deleteTask(id, expectedRev string) error {
	return s.mutateTaskByID(id, expectedRev, func(_ ProjectLocation, _ string, tasks []Task, i int) ([]Task, error) {
		return append(tasks[:i], tasks[i+1:]...), nil
	})
}

func (s *Store) UpdateWatermark(id, triggerID string, wm TriggerWatermark) error {
	if strings.TrimSpace(id) == "" || strings.TrimSpace(triggerID) == "" {
		return fmt.Errorf("task id and trigger id are required")
	}
	return s.mutateTaskByID(id, "", func(_ ProjectLocation, _ string, tasks []Task, i int) ([]Task, error) {
		if tasks[i].TriggerWatermarks == nil {
			tasks[i].TriggerWatermarks = map[string]TriggerWatermark{}
		}
		tasks[i].TriggerWatermarks[strings.TrimSpace(triggerID)] = wm
		return tasks, nil
	})
}

// AppendRun appends a run record to runs.jsonl, compacting beyond MaxPersistedRuns.
func (s *Store) AppendRun(taskID string, run RunRecord) error {
	if strings.TrimSpace(taskID) == "" || strings.TrimSpace(run.ID) == "" {
		return fmt.Errorf("task id and run id are required")
	}
	return s.mutateTaskByID(taskID, "", func(loc ProjectLocation, dir string, tasks []Task, i int) ([]Task, error) {
		run.TaskID, run.ProjectID, run.Workspace = tasks[i].ID, loc.ProjectID, ""
		runsPath := filepath.Join(dir, "runs.jsonl")
		runs, err := readRunsJSONL(runsPath)
		if err != nil {
			return nil, err
		}
		idx := slices.IndexFunc(runs, func(r RunRecord) bool { return r.ID == run.ID })
		if idx >= 0 {
			runs[idx] = run
		} else if len(runs)+1 <= MaxPersistedRuns {
			return nil, appendRunLine(runsPath, run)
		} else {
			runs = append(runs, run)
		}
		return nil, writeRunsJSONL(runsPath, compactRuns(runs))
	})
}

func (s *Store) FindRunByTurnID(taskID, turnID string) (RunRecord, bool, error) {
	if turnID = strings.TrimSpace(turnID); turnID == "" {
		return RunRecord{}, false, nil
	}
	for _, loc := range s.locations {
		var runs []RunRecord
		if err := s.withLockedLocation(loc, func(dir string) error {
			var err error
			runs, err = readRunsJSONL(filepath.Join(dir, "runs.jsonl"))
			return err
		}); err != nil {
			return RunRecord{}, false, err
		}
		for i := len(runs) - 1; i >= 0; i-- {
			if runs[i].TurnID == turnID && (taskID == "" || runs[i].TaskID == taskID || CatalogTaskID(loc.ProjectID, runs[i].TaskID) == taskID) {
				return projectRun(runs[i], loc), true, nil
			}
		}
	}
	return RunRecord{}, false, nil
}

func (s *Store) ListInbox() ([]TriggerInboxItem, error) {
	all := []TriggerInboxItem{}
	for _, loc := range s.locations {
		var items []TriggerInboxItem
		if err := s.withLockedLocation(loc, func(dir string) error {
			var err error
			items, err = readInboxFile(filepath.Join(dir, "inbox.json"))
			return err
		}); err != nil {
			return nil, err
		}
		for _, item := range items {
			item.ProjectID, item.Workspace = loc.ProjectID, loc.Workspace
			all = append(all, item)
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].CreatedAt.After(all[j].CreatedAt) })
	return all, nil
}

func (s *Store) CreateInboxItem(item TriggerInboxItem) (TriggerInboxItem, error) {
	loc, err := s.locationForTarget(ExecutionTarget{Kind: TargetKindWorkspace, ProjectID: item.ProjectID, Workspace: item.Workspace})
	if err != nil {
		return TriggerInboxItem{}, err
	}
	item.ProjectID, item.Workspace = loc.ProjectID, ""
	normalized, err := NormalizeInboxItem(item)
	if err != nil {
		return TriggerInboxItem{}, err
	}
	if err := s.withLockedLocation(loc, func(dir string) error {
		inboxPath := filepath.Join(dir, "inbox.json")
		items, err := readInboxFile(inboxPath)
		if err != nil {
			return err
		}
		items = append([]TriggerInboxItem{normalized}, items...)
		if len(items) > MaxInboxItems {
			items = items[:MaxInboxItems]
		}
		return writeInboxFile(inboxPath, items)
	}); err != nil {
		return TriggerInboxItem{}, err
	}
	normalized.Workspace = loc.Workspace
	return normalized, nil
}

func (s *Store) DismissInboxItem(id string) (TriggerInboxItem, error) {
	return s.mutateInboxItem(id, func(item *TriggerInboxItem, now time.Time) {
		item.Status, item.UpdatedAt = InboxStatusDismissed, now
		if item.ReadAt == nil {
			item.ReadAt = &now
		}
	})
}

func (s *Store) MarkInboxItemRead(id string) (TriggerInboxItem, error) {
	return s.mutateInboxItem(id, func(item *TriggerInboxItem, now time.Time) {
		item.UpdatedAt = now
		if item.ReadAt == nil {
			item.ReadAt = &now
		}
	})
}

func (s *Store) mutateInboxItem(id string, mutate func(*TriggerInboxItem, time.Time)) (TriggerInboxItem, error) {
	if id = strings.TrimSpace(id); id == "" {
		return TriggerInboxItem{}, fmt.Errorf("inbox item id is required")
	}
	for _, loc := range s.locations {
		var result TriggerInboxItem
		matched := false
		if err := s.withLockedLocation(loc, func(dir string) error {
			inboxPath := filepath.Join(dir, "inbox.json")
			items, err := readInboxFile(inboxPath)
			if err != nil {
				return err
			}
			for i := range items {
				if items[i].ID != id {
					continue
				}
				matched = true
				mutate(&items[i], time.Now().UTC())
				if err := writeInboxFile(inboxPath, items); err != nil {
					return err
				}
				result = items[i]
				result.ProjectID, result.Workspace = loc.ProjectID, loc.Workspace
				return nil
			}
			return nil
		}); err != nil {
			return TriggerInboxItem{}, err
		}
		if matched {
			return result, nil
		}
	}
	return TriggerInboxItem{}, fmt.Errorf("%w: %s", ErrInboxItemNotFound, id)
}

func (s *Store) listInLocation(loc ProjectLocation) ([]Task, error) {
	var out []Task
	err := s.withLockedLocation(loc, func(dir string) error {
		tasks, err := readTasksFile(filepath.Join(dir, "tasks.json"))
		if err != nil {
			return err
		}
		runs, err := readRunsJSONL(filepath.Join(dir, "runs.jsonl"))
		if err != nil {
			return err
		}
		byTask := runsByTaskID(runs)
		out = make([]Task, 0, len(tasks))
		for _, t := range tasks {
			out = append(out, projectTask(t, loc, byTask[t.ID]))
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
		return nil
	})
	return out, err
}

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
	task.Scope, task.Target.Kind = ScopeWorkspace, TargetKindWorkspace
	task.Target.ProjectID, task.Target.Workspace = strings.TrimSpace(task.Target.ProjectID), strings.TrimSpace(task.Target.Workspace)
	task.Name = firstNonEmpty(task.Name, "Automation")
	task.Template = firstNonEmpty(task.Template, TemplateCustomPrompt)
	switch task.Template {
	case TemplateMemoryConsolidation, TemplateReview, TemplateContinueWriting, TemplateCustomPrompt:
	default:
		return Task{}, fmt.Errorf("invalid template %q", task.Template)
	}
	task.ModelProfileID, task.SessionStrategy, task.Prompt = strings.TrimSpace(task.ModelProfileID), normalizeSessionStrategy(task.SessionStrategy), strings.TrimSpace(task.Prompt)
	sched, err := NormalizeSchedule(task.Schedule)
	if err != nil {
		return Task{}, err
	}
	task.Schedule = sched
	task.Triggers = normalizeTriggers(task.Triggers, sched)
	if len(task.Triggers) == 0 {
		task.Triggers = []TriggerDefinition{defaultScheduleTrigger(sched)}
	}
	for _, tr := range task.Triggers {
		if tr.Type == TriggerTypeSchedule {
			task.Schedule = tr.Schedule
			break
		}
	}
	if task.TriggerWatermarks == nil {
		task.TriggerWatermarks = map[string]TriggerWatermark{}
	}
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

func mergeEditableFields(cur, patch Task) Task {
	cur.Enabled, cur.Prompt, cur.ModelProfileID = patch.Enabled, patch.Prompt, patch.ModelProfileID
	if strings.TrimSpace(patch.Name) != "" {
		cur.Name = patch.Name
	}
	if strings.TrimSpace(patch.Template) != "" {
		cur.Template = patch.Template
	}
	if patch.Schedule.Kind != "" {
		cur.Schedule = patch.Schedule
	}
	if patch.Triggers != nil {
		cur.Triggers = patch.Triggers
	}
	if patch.SessionStrategy != "" {
		cur.SessionStrategy = patch.SessionStrategy
	}
	return cur
}

func projectTask(task Task, loc ProjectLocation, runs []RunRecord) Task {
	task.Scope = ScopeWorkspace
	task.Target = ExecutionTarget{Kind: TargetKindWorkspace, ProjectID: loc.ProjectID, Workspace: loc.Workspace}
	task.CatalogID = CatalogTaskID(loc.ProjectID, task.ID)
	if task.TriggerWatermarks == nil {
		task.TriggerWatermarks = map[string]TriggerWatermark{}
	}
	recent := make([]RunRecord, 0, len(runs))
	for _, run := range runs {
		recent = append(recent, projectRun(run, loc))
	}
	task.RecentRuns, task.LastRun = recent, nil
	if len(recent) > 0 {
		latest := recent[0]
		task.LastRun = &latest
	}
	return task
}

func projectRun(run RunRecord, loc ProjectLocation) RunRecord {
	run.ProjectID, run.Workspace = loc.ProjectID, loc.Workspace
	return run
}

func readJSONFile[T any](path, label string) (T, error) {
	var zero T
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return zero, nil
	}
	if err != nil {
		return zero, err
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return zero, fmt.Errorf("decode %s: %w", label, err)
	}
	return out, nil
}

func writeJSONFile(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(path, append(data, '\n'), 0o644)
}

func readTasksFile(path string) ([]Task, error) {
	file, err := readJSONFile[taskStoreFile](path, "automation tasks")
	if err != nil || file.Tasks == nil {
		return []Task{}, err
	}
	return file.Tasks, nil
}

func writeTasksFile(path string, tasks []Task) error {
	persisted := make([]Task, len(tasks))
	for i, t := range tasks {
		t.Scope, t.Target.Kind, t.Target.Workspace, t.CatalogID, t.LastRun, t.RecentRuns = ScopeWorkspace, TargetKindWorkspace, "", "", nil, nil
		persisted[i] = t
	}
	return writeJSONFile(path, taskStoreFile{Version: StoreFormatVersion, Tasks: persisted})
}

func readInboxFile(path string) ([]TriggerInboxItem, error) {
	file, err := readJSONFile[inboxFile](path, "automation inbox")
	if err != nil || file.Items == nil {
		return []TriggerInboxItem{}, err
	}
	return file.Items, nil
}

func writeInboxFile(path string, items []TriggerInboxItem) error {
	persisted := make([]TriggerInboxItem, len(items))
	for i, item := range items {
		item.Workspace = ""
		persisted[i] = item
	}
	return writeJSONFile(path, inboxFile{Items: persisted})
}

func runsByTaskID(runs []RunRecord) map[string][]RunRecord {
	grouped := make(map[string][]RunRecord)
	for i := len(runs) - 1; i >= 0; i-- {
		if r := runs[i]; len(grouped[r.TaskID]) < MaxRecentRuns {
			grouped[r.TaskID] = append(grouped[r.TaskID], r)
		}
	}
	return grouped
}

func compactRuns(runs []RunRecord) []RunRecord {
	counts, kept := make(map[string]int), make([]RunRecord, 0, min(len(runs), MaxPersistedRuns))
	for i := len(runs) - 1; i >= 0; i-- {
		if r := runs[i]; counts[r.TaskID] < MaxRecentRuns {
			counts[r.TaskID]++
			kept = append(kept, r)
		}
	}
	slices.Reverse(kept)
	return kept
}

func readRunsJSONL(path string) ([]RunRecord, error) {
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return []RunRecord{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	runs := []RunRecord{}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); line != "" {
			var run RunRecord
			if json.Unmarshal([]byte(line), &run) == nil {
				runs = append(runs, run)
			}
		}
	}
	return runs, scanner.Err()
}

func appendRunLine(path string, run RunRecord) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	run.Workspace = ""
	line, err := json.Marshal(run)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func normalizeSessionStrategy(s string) string {
	if strings.TrimSpace(s) == SessionStrategyPerTask {
		return SessionStrategyPerTask
	}
	return SessionStrategyPerRun
}

func newID(prefix string) string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	}
	return prefix + "-" + hex.EncodeToString(b[:])
}

func NewRunID() string { return newID("run") }

func canonicalStorePath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	abs = filepath.Clean(abs)
	prefix := abs
	var suffix []string
	for {
		if _, err := os.Lstat(prefix); err == nil {
			if resolved, err := filepath.EvalSymlinks(prefix); err == nil {
				for i := len(suffix) - 1; i >= 0; i-- {
					resolved = filepath.Join(resolved, suffix[i])
				}
				return filepath.Clean(resolved)
			}
			break
		}
		parent := filepath.Dir(prefix)
		if parent == prefix {
			break
		}
		suffix = append(suffix, filepath.Base(prefix))
		prefix = parent
	}
	return abs
}

func canonicalStoreRoot(path string) string {
	if path == "" {
		return ""
	}
	return canonicalStorePath(path)
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}()
	if err = tmp.Chmod(perm); err != nil {
		return err
	}
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}
