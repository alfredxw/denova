package automation

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"denova/internal/concurrency"
	"denova/internal/revisionfile"
	"denova/internal/workspace"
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
	return NewCatalogStore(ProjectLocation{ProjectID: projectID, Workspace: workspace, StateRoot: stateRoot})
}

func NewCatalogStore(projects ...ProjectLocation) *Store {
	seen, out := make(map[string]bool, len(projects)), make([]ProjectLocation, 0, len(projects))
	for _, p := range projects {
		p.ProjectID, p.Workspace, p.StateRoot = strings.TrimSpace(p.ProjectID), canonicalStorePath(strings.TrimSpace(p.Workspace)), strings.TrimSpace(p.StateRoot)
		if p.StateRoot == "" {
			continue
		}
		if key := firstNonEmpty(p.ProjectID, p.StateRoot); !seen[key] {
			seen[key] = true
			out = append(out, p)
		}
	}
	return &Store{locations: out}
}

func (s *Store) withLockedLocation(loc ProjectLocation, fn func(dir string) error) error {
	dir := filepath.Join(loc.StateRoot, "automations")
	unlock := storePathLocks.Lock(dir)
	defer unlock()
	if err := migrateDirV090Locked(dir, loc.ProjectID); err != nil {
		return err
	}
	return fn(dir)
}

func (s *Store) locationForTarget(target ExecutionTarget) (ProjectLocation, error) {
	pid, ws := strings.TrimSpace(target.ProjectID), canonicalStorePath(strings.TrimSpace(target.Workspace))
	for _, loc := range s.locations {
		if (pid != "" && loc.ProjectID == pid) || (pid == "" && ws != "" && loc.Workspace == ws) {
			return loc, nil
		}
	}
	if pid != "" && ws != "" {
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
		return nil, errors.New("scoped automation read requires a single Project store")
	}
	return s.listInLocation(s.locations[0])
}

func (s *Store) GetInScope(scope, id string) (Task, error) {
	tasks, err := s.ListInScope(scope)
	if err != nil {
		return Task{}, err
	}
	if idx := slices.IndexFunc(tasks, func(t Task) bool { return TaskMatchesID(t, id) }); idx >= 0 {
		return tasks[idx], nil
	}
	return Task{}, fmt.Errorf("%w: %s", ErrTaskNotFound, strings.TrimSpace(id))
}

func (s *Store) Get(id string) (Task, error) {
	if id = strings.TrimSpace(id); id == "" {
		return Task{}, errors.New("task id is required")
	}
	for _, loc := range s.locations {
		tasks, err := s.listInLocation(loc)
		if err != nil {
			return Task{}, err
		}
		if idx := slices.IndexFunc(tasks, func(t Task) bool { return TaskMatchesID(t, id) }); idx >= 0 {
			return tasks[idx], nil
		}
	}
	return Task{}, fmt.Errorf("%w: %s", ErrTaskNotFound, id)
}

func (s *Store) Create(def TaskDefinition) (Task, error) {
	loc, err := s.locationForTarget(def.Target)
	if err != nil {
		return Task{}, err
	}
	now := time.Now().UTC()
	norm, err := normalizeTask(Task{
		ID: newID("auto"), Scope: ScopeWorkspace,
		Target:  ExecutionTarget{Kind: TargetKindWorkspace, ProjectID: loc.ProjectID},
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
		return writeTasksFile(path, append(tasks, norm))
	}); err != nil {
		return Task{}, err
	}
	return projectTask(norm, loc, nil), nil
}

func (s *Store) Update(id string, patch Task) (Task, error) { return s.updateTask(id, patch, "") }

func (s *Store) UpdateIfDefinitionRevision(id string, patch Task, expectedRev string) (Task, error) {
	if expectedRev = strings.TrimSpace(expectedRev); expectedRev == "" {
		return Task{}, errors.New("expected automation revision is required")
	}
	return s.updateTask(id, patch, expectedRev)
}

func (s *Store) Delete(id string) error { return s.deleteTask(id, "") }

func (s *Store) DeleteIfDefinitionRevision(id, expectedRev string) error {
	if expectedRev = strings.TrimSpace(expectedRev); expectedRev == "" {
		return errors.New("expected automation revision is required")
	}
	return s.deleteTask(id, expectedRev)
}

func (s *Store) deleteTask(id, expectedRev string) error {
	return s.mutateTaskByID(id, expectedRev, func(_ ProjectLocation, _ string, tasks []Task, i int) ([]Task, error) {
		return append(tasks[:i], tasks[i+1:]...), nil
	})
}

func (s *Store) updateTask(id string, patch Task, expectedRev string) (Task, error) {
	var result Task
	err := s.mutateTaskByID(id, expectedRev, func(loc ProjectLocation, dir string, tasks []Task, i int) ([]Task, error) {
		cur := tasks[i]
		cur.Enabled, cur.Prompt, cur.ModelProfileID = patch.Enabled, patch.Prompt, patch.ModelProfileID
		cur.Name, cur.Template = firstNonEmpty(patch.Name, cur.Name), firstNonEmpty(patch.Template, cur.Template)
		if patch.Schedule.Kind != "" {
			cur.Schedule = patch.Schedule
		}
		if patch.Triggers != nil {
			cur.Triggers = patch.Triggers
		}
		if patch.SessionStrategy != "" {
			cur.SessionStrategy = patch.SessionStrategy
		}
		cur.Scope, cur.Target, cur.UpdatedAt = ScopeWorkspace, ExecutionTarget{Kind: TargetKindWorkspace, ProjectID: loc.ProjectID}, time.Now().UTC()
		norm, err := normalizeTask(cur)
		if err != nil {
			return nil, err
		}
		tasks[i] = norm
		runs, _ := readRunsJSONL(filepath.Join(dir, "runs.jsonl"))
		result = projectTask(norm, loc, runsByTaskID(runs)[norm.ID])
		return tasks, nil
	})
	return result, err
}

func (s *Store) mutateTaskByID(id, expectedRev string, mutate func(loc ProjectLocation, dir string, tasks []Task, i int) ([]Task, error)) error {
	if id = strings.TrimSpace(id); id == "" {
		return errors.New("task id is required")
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
				if err != nil || updated == nil {
					return err
				}
				return writeTasksFile(path, updated)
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

func (s *Store) UpdateWatermark(id, triggerID string, wm TriggerWatermark) error {
	if strings.TrimSpace(id) == "" || strings.TrimSpace(triggerID) == "" {
		return errors.New("task id and trigger id are required")
	}
	return s.mutateTaskByID(id, "", func(_ ProjectLocation, _ string, tasks []Task, i int) ([]Task, error) {
		if tasks[i].TriggerWatermarks == nil {
			tasks[i].TriggerWatermarks = map[string]TriggerWatermark{}
		}
		tasks[i].TriggerWatermarks[strings.TrimSpace(triggerID)] = wm
		return tasks, nil
	})
}

// AppendRun records or updates a run record in runs.jsonl, retaining at most MaxRecentRuns per task.
func (s *Store) AppendRun(taskID string, run RunRecord) error {
	if strings.TrimSpace(taskID) == "" || strings.TrimSpace(run.ID) == "" {
		return errors.New("task id and run id are required")
	}
	return s.mutateTaskByID(taskID, "", func(loc ProjectLocation, dir string, tasks []Task, i int) ([]Task, error) {
		run.TaskID, run.ProjectID, run.Workspace = tasks[i].ID, loc.ProjectID, ""
		runsPath := filepath.Join(dir, "runs.jsonl")
		runs, err := readRunsJSONL(runsPath)
		if err != nil {
			return nil, err
		}
		if idx := slices.IndexFunc(runs, func(r RunRecord) bool { return r.ID == run.ID }); idx >= 0 {
			runs[idx] = run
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
		if err := s.withLockedLocation(loc, func(dir string) (err error) {
			runs, err = readRunsJSONL(filepath.Join(dir, "runs.jsonl"))
			return err
		}); err != nil {
			return RunRecord{}, false, err
		}
		for i := len(runs) - 1; i >= 0; i-- {
			if runs[i].TurnID == turnID && (taskID == "" || runs[i].TaskID == taskID || CatalogTaskID(loc.ProjectID, runs[i].TaskID) == taskID) {
				runs[i].ProjectID, runs[i].Workspace = loc.ProjectID, loc.Workspace
				return runs[i], true, nil
			}
		}
	}
	return RunRecord{}, false, nil
}

func (s *Store) ListInbox() ([]TriggerInboxItem, error) {
	all := []TriggerInboxItem{}
	for _, loc := range s.locations {
		items, err := s.listInboxInLocation(loc)
		if err != nil {
			return nil, err
		}
		all = append(all, items...)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].CreatedAt.After(all[j].CreatedAt) })
	return all, nil
}

func (s *Store) ListInboxForTarget(target ExecutionTarget) ([]TriggerInboxItem, error) {
	loc, err := s.locationForTarget(target)
	if err != nil {
		return []TriggerInboxItem{}, nil
	}
	items, err := s.listInboxInLocation(loc)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].CreatedAt.After(items[j].CreatedAt) })
	return items, nil
}

func (s *Store) listInboxInLocation(loc ProjectLocation) ([]TriggerInboxItem, error) {
	var items []TriggerInboxItem
	err := s.withLockedLocation(loc, func(dir string) (err error) {
		items, err = readInboxFile(filepath.Join(dir, "inbox.json"))
		return err
	})
	for i := range items {
		items[i].ProjectID, items[i].Workspace = loc.ProjectID, loc.Workspace
	}
	return items, err
}

func (s *Store) CreateInboxItem(item TriggerInboxItem) (TriggerInboxItem, error) {
	loc, err := s.locationForTarget(ExecutionTarget{Kind: TargetKindWorkspace, ProjectID: item.ProjectID, Workspace: item.Workspace})
	if err != nil {
		return TriggerInboxItem{}, err
	}
	item.ProjectID, item.Workspace = loc.ProjectID, ""
	norm, err := normalizeInboxItem(item)
	if err != nil {
		return TriggerInboxItem{}, err
	}
	if err := s.withLockedLocation(loc, func(dir string) error {
		inboxPath := filepath.Join(dir, "inbox.json")
		items, err := readInboxFile(inboxPath)
		if err != nil {
			return err
		}
		items = append([]TriggerInboxItem{norm}, items...)
		if len(items) > maxInboxItems {
			items = items[:maxInboxItems]
		}
		return writeInboxFile(inboxPath, items)
	}); err != nil {
		return TriggerInboxItem{}, err
	}
	norm.Workspace = loc.Workspace
	return norm, nil
}

func (s *Store) DismissInboxItem(id string) (TriggerInboxItem, error) {
	return s.mutateInboxItem(id, true)
}

func (s *Store) MarkInboxItemRead(id string) (TriggerInboxItem, error) {
	return s.mutateInboxItem(id, false)
}

func (s *Store) mutateInboxItem(id string, dismiss bool) (TriggerInboxItem, error) {
	if id = strings.TrimSpace(id); id == "" {
		return TriggerInboxItem{}, errors.New("inbox item id is required")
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
			idx := slices.IndexFunc(items, func(it TriggerInboxItem) bool { return it.ID == id })
			if idx < 0 {
				return nil
			}
			matched = true
			now := time.Now().UTC()
			if dismiss {
				items[idx].Status = InboxStatusDismissed
			}
			items[idx].UpdatedAt = now
			if items[idx].ReadAt == nil {
				items[idx].ReadAt = &now
			}
			if err := writeInboxFile(inboxPath, items); err != nil {
				return err
			}
			result = items[idx]
			result.ProjectID, result.Workspace = loc.ProjectID, loc.Workspace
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
		out = make([]Task, len(tasks))
		for i, t := range tasks {
			out[i] = projectTask(t, loc, byTask[t.ID])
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

func normalizeTask(task Task) (Task, error) {
	task.Scope, task.Target.Kind = ScopeWorkspace, TargetKindWorkspace
	task.Target.ProjectID, task.Target.Workspace = strings.TrimSpace(task.Target.ProjectID), strings.TrimSpace(task.Target.Workspace)
	task.Name, task.Template = firstNonEmpty(task.Name, "Automation"), firstNonEmpty(task.Template, TemplateCustomPrompt)
	switch task.Template {
	case TemplateMemoryConsolidation, TemplateReview, TemplateContinueWriting, TemplateCustomPrompt:
	default:
		return Task{}, fmt.Errorf("invalid template %q", task.Template)
	}
	task.ModelProfileID, task.SessionStrategy, task.Prompt = strings.TrimSpace(task.ModelProfileID), normalizeSessionStrategy(task.SessionStrategy), strings.TrimSpace(task.Prompt)
	sched, err := normalizeSchedule(task.Schedule)
	if err != nil {
		return Task{}, err
	}
	task.Schedule, task.Triggers = sched, normalizeTriggers(task.Triggers, sched)
	if len(task.Triggers) == 0 {
		task.Triggers = []TriggerDefinition{defaultScheduleTrigger(sched)}
	}
	for _, tr := range task.Triggers {
		if tr.Type == TriggerSchedule {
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

func projectTask(task Task, loc ProjectLocation, runs []RunRecord) Task {
	task.Scope = ScopeWorkspace
	task.Target = ExecutionTarget{Kind: TargetKindWorkspace, ProjectID: loc.ProjectID, Workspace: loc.Workspace}
	task.CatalogID = CatalogTaskID(loc.ProjectID, task.ID)
	if task.TriggerWatermarks == nil {
		task.TriggerWatermarks = map[string]TriggerWatermark{}
	}
	recent := make([]RunRecord, len(runs))
	for i, run := range runs {
		run.ProjectID, run.Workspace = loc.ProjectID, loc.Workspace
		recent[i] = run
	}
	task.RecentRuns, task.LastRun = recent, nil
	if len(recent) > 0 {
		latest := recent[0]
		task.LastRun = &latest
	}
	return task
}

func readJSONFile[T any](path, label string) (T, error) {
	var out T
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("decode %s: %w", label, err)
	}
	return out, nil
}

func writeAtomic(path string, data []byte) error {
	_, err := revisionfile.ReplaceIfRevision(context.Background(), path, "", data, revisionfile.Options{FileMode: 0o644, DirectoryMode: 0o755})
	return err
}

func writeJSONFile(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(path, append(data, '\n'))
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
	return writeJSONFile(path, taskStoreFile{Version: storeFormatVersion, Tasks: persisted})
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
	grouped := map[string][]RunRecord{}
	for i := len(runs) - 1; i >= 0; i-- {
		if r := runs[i]; len(grouped[r.TaskID]) < MaxRecentRuns {
			grouped[r.TaskID] = append(grouped[r.TaskID], r)
		}
	}
	return grouped
}

func compactRuns(runs []RunRecord) []RunRecord {
	counts, kept := map[string]int{}, make([]RunRecord, 0, len(runs))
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

func writeRunsJSONL(path string, runs []RunRecord) error {
	var buf bytes.Buffer
	for _, run := range runs {
		run.Workspace = ""
		line, err := json.Marshal(run)
		if err != nil {
			return err
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	return writeAtomic(path, buf.Bytes())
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
	if path == "" {
		return ""
	}
	if resolved, err := workspace.CanonicalPath(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}
