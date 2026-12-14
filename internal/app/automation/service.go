package automationapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"denova/config"
	agentrun "denova/internal/agents/run"
	agenttoolruntime "denova/internal/agents/toolruntime"
	apptask "denova/internal/app/task"
	"denova/internal/automation"
	"denova/internal/book"
	projectdomain "denova/internal/project"
)

const (
	deferredDeliveryTTL = 30 * time.Minute
	recentCommandTTL    = 2 * time.Minute
)

var (
	ErrNoWorkspace     = errors.New("no workspace selected")
	ErrOperationActive = errors.New("project conversation is active")
	ErrOperationPaused = errors.New("project conversation is paused")
)

type Operation interface {
	Context() context.Context
	Release()
}

type ConversationRunProjection struct {
	Status, Summary, Error string
	FinishedAt             time.Time
}

type Runtime struct {
	ProjectID   string
	ProjectType projectdomain.Type
	StateRoot   string
	Workspace   string
	DataDir     string
	Config      config.Config
	BookState   *book.State
	BookService *book.Service
}

type Catalog struct {
	DataDir          string
	CurrentWorkspace string
	Projects         []automation.ProjectLocation
}

type ProjectCatalog struct {
	ProjectID string                        `json:"project_id"`
	Tasks     []automation.Task             `json:"tasks"`
	Inbox     []automation.TriggerInboxItem `json:"inbox"`
	Error     string                        `json:"error,omitempty"`
}

type ProjectConversationTurn struct {
	ProjectID, SessionID, CommandID, Message      string
	AutomationTaskID, RunID, SessionTitle         string
	ModelProfileID                                string
}

type ProjectConversationExecution interface {
	Receipt() agentrun.CommandReceipt
	Start() error
	Task() *apptask.Task
}

type Host interface {
	CurrentWorkspace() string
	CurrentRuntime() (Runtime, error)
	BaseRuntime() Runtime
	ResolveTarget(automation.ExecutionTarget) (automation.ExecutionTarget, error)
	RuntimeForTarget(context.Context, automation.ExecutionTarget) (Runtime, error)
	Catalog() (Catalog, error)
	AcquireRootOperation(context.Context) (Operation, error)
	AcquireProjectOperation(context.Context, string) (Operation, error)
	AcquireWorkspaceOperation(context.Context, string) (Operation, error)
	AcceptProjectConversationTurn(context.Context, ProjectConversationTurn) (ProjectConversationExecution, error)
	ProjectConversationRun(context.Context, Runtime, automation.Task, automation.RunRecord) (ConversationRunProjection, bool, error)
}

type deferredDelivery struct {
	taskID, projectID string
	run               automation.RunRecord
	queuedAt          time.Time
}

type recentCommandEntry struct {
	run      automation.RunRecord
	recorded time.Time
}

// Service owns single-process automation scheduling, level-triggered content
// evaluation, and Project Agent turn delivery.
type Service struct {
	host              Host
	mu                sync.RWMutex
	closed            bool
	triggers          *automationTriggerCoordinator
	schedulerCancel   context.CancelFunc
	schedulerWG       sync.WaitGroup
	schedulerStarted  bool
	wake              chan struct{}
	semanticEvaluator semanticTriggerEvaluationFunc

	dirtyMu        sync.Mutex
	dirtyProjects  map[string]struct{}
	deferredMu     sync.Mutex
	deferred       map[string]deferredDelivery
	recentCommands map[string]recentCommandEntry
}

func NewService(host Host) *Service {
	return &Service{
		host: host, triggers: newAutomationTriggerCoordinator(), wake: make(chan struct{}, 1),
		dirtyProjects: make(map[string]struct{}), deferred: make(map[string]deferredDelivery),
		recentCommands: make(map[string]recentCommandEntry),
	}
}

func (s *Service) StartScheduler(ctx context.Context) {
	if s == nil || s.host == nil {
		return
	}
	s.mu.Lock()
	if s.schedulerStarted || s.closed {
		s.mu.Unlock()
		return
	}
	op, err := s.host.AcquireRootOperation(ctx)
	if err != nil {
		s.mu.Unlock()
		slog.ErrorContext(ctx, "[automation] scheduler admission failed", "err", err)
		return
	}
	schedCtx, cancel := context.WithCancel(op.Context())
	s.schedulerStarted, s.schedulerCancel = true, cancel
	s.schedulerWG.Add(1)
	s.mu.Unlock()

	if base := s.host.BaseRuntime(); base.DataDir != "" {
		automation.CleanupLegacyHostEffects(base.DataDir)
	}
	go func() {
		defer s.schedulerWG.Done()
		defer op.Release()
		defer cancel()
		defer func() {
			if rec := recover(); rec != nil {
				slog.ErrorContext(context.Background(), "[automation] scheduler panic recovered", "err", rec)
			}
		}()
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		s.runSchedulerTick(schedCtx, time.Now().UTC())
		for {
			select {
			case <-schedCtx.Done():
				slog.InfoContext(context.Background(), "[automation] scheduler stopped", "err", schedCtx.Err())
				return
			case now := <-ticker.C:
				s.runSchedulerTick(schedCtx, now.UTC())
			case <-s.wake:
				s.drainDirtyProjects(schedCtx)
				s.flushDeferredDeliveries(schedCtx)
			}
		}
	}()
}

func (s *Service) NotifyToolMutation(_ context.Context, committed agenttoolruntime.CommittedToolMutation) error {
	if s == nil || !isChapterContentMutationPath(committed.Mutation.Target) {
		return nil
	}
	pid := strings.TrimSpace(committed.Binding.ProjectID)
	if pid == "" {
		pid = strings.TrimSpace(committed.Origin.ProjectID)
	}
	if pid != "" {
		s.dirtyMu.Lock()
		s.dirtyProjects[pid] = struct{}{}
		s.dirtyMu.Unlock()
	}
	return nil
}

func (s *Service) NotifyWorkspaceIdle() {
	if s == nil || s.wake == nil {
		return
	}
	s.dirtyMu.Lock()
	hasDirty := len(s.dirtyProjects) > 0
	s.dirtyMu.Unlock()
	s.deferredMu.Lock()
	hasDeferred := len(s.deferred) > 0
	s.deferredMu.Unlock()
	if hasDirty || hasDeferred {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

func (s *Service) Close(_ context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	cancel := s.schedulerCancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if s.triggers != nil {
		s.triggers.Close()
	}
	s.schedulerWG.Wait()
	return nil
}

func (s *Service) runSchedulerTick(ctx context.Context, now time.Time) {
	defer func() {
		if rec := recover(); rec != nil {
			slog.ErrorContext(ctx, "[automation] scheduler tick panic recovered", "err", rec)
		}
	}()
	s.drainDirtyProjects(ctx)
	s.flushDeferredDeliveries(ctx)
	s.RunDue(ctx, now)
}

func (s *Service) drainDirtyProjects(ctx context.Context) {
	s.dirtyMu.Lock()
	if len(s.dirtyProjects) == 0 {
		s.dirtyMu.Unlock()
		return
	}
	projects := make([]string, 0, len(s.dirtyProjects))
	for pid := range s.dirtyProjects {
		projects = append(projects, pid)
	}
	clear(s.dirtyProjects)
	s.dirtyMu.Unlock()

	for _, pid := range projects {
		if ctx.Err() != nil {
			return
		}
		if !s.projectHasEnabledContentTriggers(pid) {
			continue
		}
		rt, op, err := s.acquireTargetRuntime(ctx, automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, ProjectID: pid})
		if err != nil {
			slog.WarnContext(ctx, "[automation] skip content trigger check for unavailable project", "project_id", pid, "err", err)
			continue
		}
		if s.triggers != nil {
			_ = s.triggers.Enqueue(s, rt, "agent_turn_settled")
		}
		op.Release()
	}
}

func (s *Service) RunDue(ctx context.Context, now time.Time) []automation.RunResult {
	tasks, err := s.catalogStore().List()
	if err != nil {
		slog.ErrorContext(ctx, "[automation] list scheduler targets failed", "err", err)
		return nil
	}
	targets := make(map[string]automation.ExecutionTarget)
	for _, t := range tasks {
		if pid := strings.TrimSpace(t.Target.ProjectID); t.Enabled && pid != "" {
			targets[pid] = t.Target
		}
	}
	results := []automation.RunResult{}
	for _, target := range targets {
		if ctx.Err() != nil {
			break
		}
		rt, op, err := s.acquireTargetRuntime(ctx, target)
		if err != nil {
			slog.WarnContext(ctx, "[automation] resolve scheduler target failed", "project_id", target.ProjectID, "err", err)
			continue
		}
		_, runs := s.processTriggersMatching(op.Context(), rt, "", now.UTC(), "scheduler", nil)
		results = append(results, runs...)
		op.Release()
	}
	return results
}

func (s *Service) List() ([]automation.Task, error) { return s.projectTasks(s.catalogStore().List()) }

func (s *Service) ListForProject(projectID, workspace string) ([]automation.Task, error) {
	return s.projectTasks(s.catalogStore().ListForTarget(automation.ExecutionTarget{
		Kind: automation.TargetKindWorkspace, ProjectID: strings.TrimSpace(projectID), Workspace: strings.TrimSpace(workspace),
	}))
}

func (s *Service) Templates(locale string) []automation.TaskTemplate {
	return automation.BuiltinTaskTemplates(locale)
}

func (s *Service) CatalogSnapshot() ([]ProjectCatalog, error) {
	catalog, err := s.host.Catalog()
	if err != nil {
		return nil, err
	}
	groups := make([]ProjectCatalog, len(catalog.Projects))
	var reads errgroup.Group
	reads.SetLimit(8)
	for idx, loc := range catalog.Projects {
		reads.Go(func() error {
			g := &groups[idx]
			*g = ProjectCatalog{ProjectID: loc.ProjectID, Tasks: []automation.Task{}, Inbox: []automation.TriggerInboxItem{}}
			defer func() {
				if rec := recover(); rec != nil {
					g.Tasks, g.Inbox, g.Error = []automation.Task{}, []automation.TriggerInboxItem{}, fmt.Sprintf("read Project automation catalog panic: %v", rec)
					slog.Error("[automation] failed to read Project catalog", "project_id", loc.ProjectID, "err", g.Error)
				}
			}()
			store := automation.NewProjectStore(catalog.DataDir, loc.ProjectID, loc.Workspace, loc.StateRoot)
			var err error
			g.Tasks, err = s.projectTasks(store.ListForTarget(automation.ExecutionTarget{
				Kind: automation.TargetKindWorkspace, ProjectID: loc.ProjectID, Workspace: loc.Workspace,
			}))
			if err == nil {
				g.Inbox, err = store.ListInbox()
			}
			if err != nil {
				g.Tasks, g.Inbox, g.Error = []automation.Task{}, []automation.TriggerInboxItem{}, fmt.Sprintf("read Project automation catalog: %v", err)
				slog.Error("[automation] failed to read Project catalog", "project_id", loc.ProjectID, "err", err)
			}
			return nil
		})
	}
	_ = reads.Wait()
	return groups, nil
}

func (s *Service) Create(def automation.TaskDefinition) (automation.Task, error) {
	if def.Target.Kind != "" && def.Target.Kind != automation.TargetKindWorkspace {
		return automation.Task{}, errors.New("automation tasks must target a Project")
	}
	if s == nil || s.host == nil {
		return automation.Task{}, fmt.Errorf("automation app is unavailable")
	}
	target, err := s.host.ResolveTarget(def.Target)
	if err != nil {
		return automation.Task{}, fmt.Errorf("resolve automation project: %w", err)
	}
	def.Scope, def.Target = automation.ScopeWorkspace, target
	return s.catalogStore().Create(def)
}

func (s *Service) Update(id string, task automation.Task) (automation.Task, error) {
	if task.Target.Kind != "" && task.Target.Kind != automation.TargetKindWorkspace {
		return automation.Task{}, errors.New("automation tasks must target a Project")
	}
	updated, err := s.catalogStore().Update(id, task)
	if err != nil {
		return automation.Task{}, err
	}
	if projected, err := s.projectTasks([]automation.Task{updated}, nil); err != nil || len(projected) == 0 {
		return updated, err
	} else {
		return projected[0], nil
	}
}

func (s *Service) Delete(id string) error {
	store := s.catalogStore()
	task, err := store.Get(id)
	if err != nil {
		return err
	}
	taskKey := automationTaskStoreID(task)
	s.deferredMu.Lock()
	delete(s.deferred, taskKey)
	s.deferredMu.Unlock()
	return store.Delete(taskKey)
}

func (s *Service) StartTask(ctx context.Context, id, commandID string, evidence []automation.TriggerEvidence) (automation.RunRecord, error) {
	task, err := s.catalogStore().Get(id)
	if err != nil {
		return automation.RunRecord{}, err
	}
	taskKey, commandID := automationTaskStoreID(task), strings.TrimSpace(commandID)
	if commandID != "" {
		if cached, ok := s.lookupRecentCommand(taskKey, commandID); ok {
			return cached, nil
		}
	}
	rt, op, err := s.acquireTargetRuntime(ctx, task.Target)
	if err != nil {
		return automation.RunRecord{}, err
	}
	defer op.Release()

	store := storeForRuntime(rt)
	run := s.newRunRecord(rt, task, "", automation.TriggerManual, evidence)
	if commandID != "" {
		run.TurnID = automationCommandTurnID(taskKey, commandID)
		if existing, found, err := store.FindRunByTurnID(task.ID, run.TurnID); err == nil && found {
			projected := s.projectRun(op.Context(), rt, task, existing)
			s.rememberRecentCommand(taskKey, commandID, projected)
			return projected, nil
		}
		s.deferredMu.Lock()
		if queued, ok := s.deferred[taskKey]; ok && queued.run.TurnID == run.TurnID {
			run = queued.run
		}
		s.deferredMu.Unlock()
	}
	delivered, deferred, deliverErr := s.deliverRun(op.Context(), rt, task, run, true)
	if !deferred {
		s.clearDeferred(taskKey, run.ID)
	}
	if deliverErr == nil && !deferred && commandID != "" {
		s.rememberRecentCommand(taskKey, commandID, delivered)
	}
	return delivered, deliverErr
}

func (s *Service) deliverRun(ctx context.Context, rt *Runtime, task automation.Task, run automation.RunRecord, deferIfBusy bool) (automation.RunRecord, bool, error) {
	store, taskKey := storeForRuntime(rt), automationTaskStoreID(task)
	accepted, err := s.host.AcceptProjectConversationTurn(ctx, ProjectConversationTurn{
		ProjectID: rt.ProjectID, SessionID: run.SessionID, CommandID: run.TurnID,
		Message: automation.BuildRunUserMessage(task, run), ModelProfileID: task.ModelProfileID,
		SessionTitle: task.Name, AutomationTaskID: task.ID, RunID: run.ID,
	})
	if err != nil {
		if deferIfBusy && (errors.Is(err, ErrOperationActive) || errors.Is(err, ErrOperationPaused)) {
			run.Status = automation.RunStatusQueued
			s.deferredMu.Lock()
			queuedAt := time.Now().UTC()
			if cur, ok := s.deferred[taskKey]; ok && cur.run.ID == run.ID {
				queuedAt = cur.queuedAt
			}
			s.deferred[taskKey] = deferredDelivery{taskID: taskKey, projectID: rt.ProjectID, run: run, queuedAt: queuedAt}
			s.deferredMu.Unlock()
			slog.InfoContext(ctx, "[automation] conversation busy; deferred run in memory", "task_id", task.ID, "run_id", run.ID)
			return run, true, nil
		}
		run.Status, run.Error, run.FinishedAt = automation.RunStatusFailed, err.Error(), time.Now().UTC()
		if appendErr := store.AppendRun(taskKey, run); appendErr != nil {
			slog.WarnContext(ctx, "[automation] record failed run error", "task_id", task.ID, "run_id", run.ID, "err", appendErr)
		}
		slog.WarnContext(ctx, "[automation] delivery failed; marked terminal failed", "task_id", task.ID, "run_id", run.ID, "err", err)
		return run, false, err
	}
	run.Status, run.Error = automation.RunStatusAccepted, ""
	if appendErr := store.AppendRun(taskKey, run); appendErr != nil {
		slog.WarnContext(ctx, "[automation] persist accepted run index failed", "task_id", task.ID, "run_id", run.ID, "err", appendErr)
	}
	if startErr := accepted.Start(); startErr != nil {
		slog.WarnContext(ctx, "[automation] start accepted worker failed", "task_id", task.ID, "run_id", run.ID, "err", startErr)
		return run, false, startErr
	}
	slog.InfoContext(ctx, "[automation] delivered run to Project Agent", "task_id", task.ID, "run_id", run.ID, "session_id", run.SessionID)
	return s.projectRun(ctx, rt, task, run), false, nil
}

func (s *Service) flushDeferredDeliveries(ctx context.Context) {
	s.deferredMu.Lock()
	if len(s.deferred) == 0 {
		s.deferredMu.Unlock()
		return
	}
	pending := make([]deferredDelivery, 0, len(s.deferred))
	for _, entry := range s.deferred {
		pending = append(pending, entry)
	}
	s.deferredMu.Unlock()

	now := time.Now().UTC()
	for _, entry := range pending {
		if ctx.Err() != nil {
			return
		}
		task, err := s.catalogStore().Get(entry.taskID)
		if err != nil {
			s.clearDeferred(entry.taskID, entry.run.ID)
			continue
		}
		rt, op, err := s.acquireTargetRuntime(ctx, task.Target)
		if err != nil {
			s.clearDeferred(entry.taskID, entry.run.ID)
			continue
		}
		if now.Sub(entry.queuedAt) > deferredDeliveryTTL {
			expired := entry.run
			expired.Status, expired.Error, expired.FinishedAt = automation.RunStatusFailed, "Timed out waiting for busy conversation", now
			_ = storeForRuntime(rt).AppendRun(entry.taskID, expired)
			s.clearDeferred(entry.taskID, entry.run.ID)
		} else if _, stillDeferred, _ := s.deliverRun(op.Context(), rt, task, entry.run, true); !stillDeferred {
			s.clearDeferred(entry.taskID, entry.run.ID)
		}
		op.Release()
	}
}

func (s *Service) clearDeferred(taskKey, runID string) {
	s.deferredMu.Lock()
	if cur, ok := s.deferred[taskKey]; ok && cur.run.ID == runID {
		delete(s.deferred, taskKey)
	}
	s.deferredMu.Unlock()
}

func (s *Service) projectRun(ctx context.Context, rt *Runtime, task automation.Task, run automation.RunRecord) automation.RunRecord {
	if (run.Status == automation.RunStatusFailed && run.Error != "" && !run.FinishedAt.IsZero()) ||
		s.host == nil || rt == nil || strings.TrimSpace(run.TurnID) == "" {
		return run
	}
	view, found, err := s.host.ProjectConversationRun(ctx, *rt, task, run)
	if err == nil && found {
		run.Status, run.Summary, run.Error, run.FinishedAt = view.Status, trimForTriggerSnippet(view.Summary, 8*1024), view.Error, view.FinishedAt
	} else if err != nil {
		slog.WarnContext(ctx, "[automation] Project Agent result unavailable", "run_id", run.ID, "err", err)
	}
	return run
}

func (s *Service) projectTasks(tasks []automation.Task, err error) ([]automation.Task, error) {
	if err != nil {
		return nil, err
	}
	type rtRes struct {
		rt  Runtime
		err error
	}
	runtimes := make(map[string]rtRes)
	for i := range tasks {
		t := &tasks[i]
		key := automationTaskStoreID(*t)
		s.deferredMu.Lock()
		def, hasDef := s.deferred[key]
		s.deferredMu.Unlock()
		if hasDef {
			q := def.run
			q.Status, q.Workspace = automation.RunStatusQueued, t.Target.Workspace
			t.RecentRuns = prependUniqueRun(t.RecentRuns, q)
			latest := q
			t.LastRun = &latest
		}
		if len(t.RecentRuns) == 0 && t.LastRun == nil {
			continue
		}
		res, ok := runtimes[t.Target.ProjectID]
		if !ok {
			rt, rtErr := s.host.RuntimeForTarget(context.Background(), t.Target)
			res = rtRes{rt: rt, err: rtErr}
			runtimes[t.Target.ProjectID] = res
			if rtErr != nil {
				slog.Warn("[automation] Project Agent runtime unavailable", "project_id", t.Target.ProjectID, "err", rtErr)
			}
		}
		if res.err != nil {
			continue
		}
		for j := range t.RecentRuns {
			if t.RecentRuns[j].Status == automation.RunStatusQueued && hasDef && t.RecentRuns[j].ID == def.run.ID {
				continue
			}
			t.RecentRuns[j] = s.projectRun(context.Background(), &res.rt, *t, t.RecentRuns[j])
		}
		if len(t.RecentRuns) > 0 {
			latest := t.RecentRuns[0]
			t.LastRun = &latest
		}
	}
	return tasks, nil
}

func prependUniqueRun(runs []automation.RunRecord, head automation.RunRecord) []automation.RunRecord {
	out := make([]automation.RunRecord, 0, len(runs)+1)
	out = append(out, head)
	for _, r := range runs {
		if r.ID != head.ID {
			out = append(out, r)
		}
	}
	if len(out) > automation.MaxRecentRuns {
		out = out[:automation.MaxRecentRuns]
	}
	return out
}

func (s *Service) ActiveAutomationRuns() []automation.ActiveRun {
	tasks, err := s.List()
	if err != nil {
		return nil
	}
	var active []automation.ActiveRun
	for _, t := range tasks {
		for _, r := range t.RecentRuns {
			if r.Status == automation.RunStatusRunning {
				active = append(active, automation.ActiveRun{Run: r, TaskID: automationTaskStoreID(t)})
			}
		}
	}
	return active
}

func (s *Service) acquireTargetRuntime(ctx context.Context, target automation.ExecutionTarget) (*Runtime, Operation, error) {
	if s == nil || s.host == nil {
		return nil, nil, fmt.Errorf("automation app is unavailable")
	}
	resolved, err := s.host.ResolveTarget(target)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve automation project: %w", err)
	}
	pid := strings.TrimSpace(resolved.ProjectID)
	if pid == "" {
		return nil, nil, fmt.Errorf("automation tasks must target a registered Project")
	}
	op, err := s.host.AcquireProjectOperation(ctx, pid)
	if err != nil {
		return nil, nil, err
	}
	rt, err := s.host.RuntimeForTarget(op.Context(), resolved)
	if err != nil {
		op.Release()
		return nil, nil, err
	}
	return &rt, op, nil
}

func (s *Service) lookupRecentCommand(taskKey, commandID string) (automation.RunRecord, bool) {
	s.deferredMu.Lock()
	defer s.deferredMu.Unlock()
	e, ok := s.recentCommands[taskKey+"\x00"+commandID]
	if !ok || time.Since(e.recorded) > recentCommandTTL {
		return automation.RunRecord{}, false
	}
	return e.run, true
}

func (s *Service) rememberRecentCommand(taskKey, commandID string, run automation.RunRecord) {
	now := time.Now().UTC()
	s.deferredMu.Lock()
	defer s.deferredMu.Unlock()
	for k, v := range s.recentCommands {
		if now.Sub(v.recorded) > recentCommandTTL {
			delete(s.recentCommands, k)
		}
	}
	s.recentCommands[taskKey+"\x00"+commandID] = recentCommandEntry{run: run, recorded: now}
}

func (s *Service) catalogStore() *automation.Store {
	if s == nil || s.host == nil {
		return automation.NewCatalogStore()
	}
	cat, err := s.host.Catalog()
	if err != nil {
		slog.ErrorContext(context.Background(), "[automation] resolve Project catalog failed", "err", err)
		return automation.NewCatalogStore()
	}
	return automation.NewCatalogStore(cat.Projects...)
}

func storeForRuntime(rt *Runtime) *automation.Store {
	if rt == nil {
		return automation.NewCatalogStore()
	}
	return automation.NewProjectStore(rt.DataDir, rt.ProjectID, rt.Workspace, rt.StateRoot)
}

func (s *Service) projectHasEnabledContentTriggers(projectID string) bool {
	tasks, err := s.catalogStore().ListForTarget(automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, ProjectID: strings.TrimSpace(projectID)})
	if err != nil {
		return false
	}
	for _, t := range tasks {
		if !t.Enabled {
			continue
		}
		for _, tr := range t.Triggers {
			if tr.Enabled && (tr.Type == automation.TriggerTypeChapterBatch || tr.Type == automation.TriggerTypeSemantic) {
				return true
			}
		}
	}
	return false
}

func automationTaskStoreID(t automation.Task) string {
	if cid := strings.TrimSpace(t.CatalogID); cid != "" {
		return cid
	}
	return automation.CatalogTaskID(t.Target.ProjectID, t.ID)
}

func (s *Service) newRunRecord(rt *Runtime, task automation.Task, triggerID, trigger string, evidence []automation.TriggerEvidence) automation.RunRecord {
	runID := automation.NewRunID()
	switch strings.TrimSpace(trigger) {
	case automation.TriggerSchedule, automation.TriggerChapterBatch, automation.TriggerSemantic:
		trigger = strings.TrimSpace(trigger)
	default:
		trigger = automation.TriggerManual
	}
	sessionID := "automation-run-" + runID
	if task.SessionStrategy == automation.SessionStrategyPerTask {
		id := automationTaskStoreID(task)
		if id == "" {
			id = task.ID
		}
		sum := sha256.Sum256([]byte(id))
		sessionID = "automation-task-" + hex.EncodeToString(sum[:12])
	}
	return automation.RunRecord{
		ID: runID, TaskID: task.ID, TriggerID: strings.TrimSpace(triggerID), Trigger: trigger,
		SessionID: sessionID, SessionStrategy: task.SessionStrategy, TurnID: "automation-turn-" + runID,
		ProjectID: rt.ProjectID, Workspace: rt.Workspace, Status: automation.RunStatusQueued,
		TriggerEvidence: boundedRunTriggerEvidence(evidence), StartedAt: time.Now().UTC(),
	}
}

func boundedRunTriggerEvidence(evidence []automation.TriggerEvidence) []automation.TriggerEvidence {
	if len(evidence) == 0 {
		return nil
	}
	limit := min(len(evidence), 12)
	out := make([]automation.TriggerEvidence, limit)
	for i := 0; i < limit; i++ {
		e := evidence[i]
		out[i] = automation.TriggerEvidence{
			Source: trimForTriggerSnippet(e.Source, 80), Title: trimForTriggerSnippet(e.Title, 160),
			Ref: trimForTriggerSnippet(e.Ref, 240), Snippet: trimForTriggerSnippet(e.Snippet, 600),
		}
	}
	return out
}

func automationCommandTurnID(taskKey, commandID string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(taskKey) + "\x00" + strings.TrimSpace(commandID)))
	return "automation-cmd-" + hex.EncodeToString(sum[:12])
}

func canonicalAutomationWorkspace(ws string) string {
	if ws = strings.TrimSpace(ws); ws == "" {
		return ""
	}
	if abs, err := filepath.Abs(ws); err == nil {
		ws = abs
	}
	if resolved, err := filepath.EvalSymlinks(ws); err == nil {
		ws = resolved
	}
	return filepath.Clean(ws)
}
