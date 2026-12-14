package automationapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	agenttoolruntime "denova/internal/agents/toolruntime"
	"denova/internal/automation"
)

const (
	deferredDeliveryTTL = 30 * time.Minute
	recentCommandTTL    = 2 * time.Minute
)

type deferredDelivery struct {
	taskID    string
	projectID string
	run       automation.RunRecord
	queuedAt  time.Time
}

type recentCommandEntry struct {
	run      automation.RunRecord
	recorded time.Time
}

// Service owns single-process automation scheduling, level-triggered content
// evaluation, and Project Agent turn delivery. Execution, pause, resume, and
// recovery are owned by Project Agent.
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

	dirtyMu       sync.Mutex
	dirtyProjects map[string]struct{}

	deferredMu     sync.Mutex
	deferred       map[string]deferredDelivery
	recentCommands map[string]recentCommandEntry
}

func NewService(host Host) *Service {
	return &Service{
		host:           host,
		triggers:       newAutomationTriggerCoordinator(),
		wake:           make(chan struct{}, 1),
		dirtyProjects:  make(map[string]struct{}),
		deferred:       make(map[string]deferredDelivery),
		recentCommands: make(map[string]recentCommandEntry),
	}
}

// StartScheduler cleans up obsolete v0.9.0 host-effects directories, performs
// an initial level-triggered scan, and starts the one-minute scheduler loop.
func (s *Service) StartScheduler(ctx context.Context) {
	if s == nil || s.host == nil {
		return
	}
	s.mu.Lock()
	if s.schedulerStarted || s.closed {
		s.mu.Unlock()
		return
	}
	operation, err := s.host.AcquireRootOperation(ctx)
	if err != nil {
		s.mu.Unlock()
		slog.ErrorContext(ctx, "[automation] scheduler admission failed", "err", err)
		return
	}
	schedulerCtx, cancel := context.WithCancel(operation.Context())
	s.schedulerStarted = true
	s.schedulerCancel = cancel
	s.schedulerWG.Add(1)
	s.mu.Unlock()

	if base := s.host.BaseRuntime(); base.DataDir != "" {
		automation.CleanupLegacyHostEffects(base.DataDir)
	}

	go func() {
		defer s.schedulerWG.Done()
		defer operation.Release()
		defer cancel()
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.ErrorContext(context.Background(), "[automation] scheduler panic recovered", "err", recovered)
			}
		}()
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()

		s.runSchedulerTick(schedulerCtx, time.Now().UTC())
		for {
			select {
			case <-schedulerCtx.Done():
				slog.InfoContext(context.Background(), "[automation] scheduler stopped", "err", schedulerCtx.Err())
				return
			case now := <-ticker.C:
				s.runSchedulerTick(schedulerCtx, now.UTC())
			case <-s.wake:
				s.drainDirtyProjects(schedulerCtx)
				s.flushDeferredDeliveries(schedulerCtx)
			}
		}
	}()
}

// NotifyToolMutation is an in-memory, zero-I/O observer attached to the Agent
// tool runtime. Non-chapter mutations return immediately without locking or
// touching disk; chapter mutations merely mark their Project dirty so content
// triggers evaluate once the turn settles.
func (s *Service) NotifyToolMutation(_ context.Context, committed agenttoolruntime.CommittedToolMutation) error {
	if s == nil || !isChapterContentMutationPath(committed.Mutation.Target) {
		return nil
	}
	projectID := strings.TrimSpace(committed.Binding.ProjectID)
	if projectID == "" {
		projectID = strings.TrimSpace(committed.Origin.ProjectID)
	}
	if projectID == "" {
		return nil
	}
	s.dirtyMu.Lock()
	s.dirtyProjects[projectID] = struct{}{}
	s.dirtyMu.Unlock()
	return nil
}

// NotifyWorkspaceIdle wakes the scheduler when a workspace task finishes so
// pending chapter checks and in-memory deferred deliveries proceed immediately.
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
	if !hasDirty && !hasDeferred {
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) Close(ctx context.Context) error {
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
		if recovered := recover(); recovered != nil {
			slog.ErrorContext(ctx, "[automation] scheduler tick panic recovered", "err", recovered)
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
	for projectID := range s.dirtyProjects {
		projects = append(projects, projectID)
	}
	clear(s.dirtyProjects)
	s.dirtyMu.Unlock()

	for _, projectID := range projects {
		if ctx.Err() != nil {
			return
		}
		if !s.projectHasEnabledContentTriggers(projectID) {
			continue
		}
		snap, operation, err := s.acquireTargetRuntime(ctx, automation.ExecutionTarget{
			Kind:      automation.TargetKindWorkspace,
			ProjectID: projectID,
		})
		if err != nil {
			slog.WarnContext(ctx, "[automation] skip content trigger check for unavailable project", "project_id", projectID, "err", err)
			continue
		}
		if s.triggers != nil {
			_ = s.triggers.Enqueue(s, snap, "agent_turn_settled", []string{"chapters/"})
		}
		operation.Release()
	}
}

func (s *Service) RunDue(ctx context.Context, now time.Time) []automation.RunResult {
	tasks, err := s.catalogStore().List()
	if err != nil {
		slog.ErrorContext(ctx, "[automation] list scheduler targets failed", "err", err)
		return nil
	}
	targets := make(map[string]automation.ExecutionTarget)
	for _, task := range tasks {
		if !task.Enabled {
			continue
		}
		pid := strings.TrimSpace(task.Target.ProjectID)
		if pid == "" {
			continue
		}
		targets[pid] = task.Target
	}
	results := []automation.RunResult{}
	for _, target := range targets {
		if ctx.Err() != nil {
			break
		}
		snap, operation, err := s.acquireTargetRuntime(ctx, target)
		if err != nil {
			slog.WarnContext(ctx, "[automation] resolve scheduler target failed", "project_id", target.ProjectID, "err", err)
			continue
		}
		_, runs := s.processTriggers(operation.Context(), snap, "", now.UTC(), "scheduler")
		results = append(results, runs...)
		operation.Release()
	}
	return results
}

func (s *Service) List() ([]automation.Task, error) {
	return s.projectTasks(s.catalogStore().List())
}

func (s *Service) ListForProject(projectID, workspace string) ([]automation.Task, error) {
	return s.projectTasks(s.catalogStore().ListForTarget(automation.ExecutionTarget{
		Kind:      automation.TargetKindWorkspace,
		ProjectID: strings.TrimSpace(projectID),
		Workspace: strings.TrimSpace(workspace),
	}))
}

func (s *Service) Templates(locale string) []automation.TaskTemplate {
	return automation.BuiltinTaskTemplates(locale)
}

func (s *Service) Create(definition automation.TaskDefinition) (automation.Task, error) {
	if definition.Target.Kind != "" && definition.Target.Kind != automation.TargetKindWorkspace {
		return automation.Task{}, errors.New("automation tasks must target a Project")
	}
	target, err := s.resolveAutomationProjectTarget(definition.Target)
	if err != nil {
		return automation.Task{}, err
	}
	definition.Scope = automation.ScopeWorkspace
	definition.Target = target
	return s.catalogStore().Create(definition)
}

func (s *Service) Update(id string, task automation.Task) (automation.Task, error) {
	if task.Target.Kind != "" && task.Target.Kind != automation.TargetKindWorkspace {
		return automation.Task{}, errors.New("automation tasks must target a Project")
	}
	updated, err := s.catalogStore().Update(id, task)
	if err != nil {
		return automation.Task{}, err
	}
	projected, projErr := s.projectTasks([]automation.Task{updated}, nil)
	if projErr != nil || len(projected) == 0 {
		return updated, projErr
	}
	return projected[0], nil
}

// Delete removes the task definition immediately and discards any in-memory
// deferred delivery for it. Already-accepted Project Agent runs keep running.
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

// StartTask starts a manual automation run. An optional commandID deduplicates
// rapid retries or replays an already-accepted run for the same TurnID.
func (s *Service) StartTask(ctx context.Context, id, commandID string, evidence []automation.TriggerEvidence) (automation.RunRecord, error) {
	task, err := s.catalogStore().Get(id)
	if err != nil {
		return automation.RunRecord{}, err
	}
	taskKey := automationTaskStoreID(task)
	commandID = strings.TrimSpace(commandID)
	if commandID != "" {
		if cached, ok := s.lookupRecentCommand(taskKey, commandID); ok {
			return cached, nil
		}
	}
	snap, operation, err := s.acquireTargetRuntime(ctx, task.Target)
	if err != nil {
		return automation.RunRecord{}, err
	}
	defer operation.Release()

	store := storeForSnapshot(snap)
	run := s.newRunRecord(snap, task, "", automation.TriggerManual, evidence)
	if commandID != "" {
		run.TurnID = automationCommandTurnID(taskKey, commandID)
		if existing, found, findErr := store.FindRunByTurnID(task.ID, run.TurnID); findErr == nil && found {
			projected := s.projectRun(operation.Context(), snap, task, existing)
			s.rememberRecentCommand(taskKey, commandID, projected)
			return projected, nil
		}
		// If this command is already waiting in the in-memory deferred queue,
		// reuse its run ID and attempt immediate delivery now.
		s.deferredMu.Lock()
		if queued, ok := s.deferred[taskKey]; ok && queued.run.TurnID == run.TurnID {
			run = queued.run
		}
		s.deferredMu.Unlock()
	}
	delivered, deferred, deliverErr := s.deliverRunWithDisposition(operation.Context(), snap, task, run, true)
	if !deferred {
		s.clearDeferred(taskKey, run.ID)
	}
	if deliverErr == nil && !deferred && commandID != "" {
		s.rememberRecentCommand(taskKey, commandID, delivered)
	}
	return delivered, deliverErr
}

func automationCommandTurnID(taskKey, commandID string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(taskKey) + "\x00" + strings.TrimSpace(commandID)))
	return "automation-cmd-" + hex.EncodeToString(sum[:12])
}

func (s *Service) lookupRecentCommand(taskKey, commandID string) (automation.RunRecord, bool) {
	key := taskKey + "\x00" + commandID
	now := time.Now().UTC()
	s.deferredMu.Lock()
	defer s.deferredMu.Unlock()
	entry, ok := s.recentCommands[key]
	if !ok || now.Sub(entry.recorded) > recentCommandTTL {
		return automation.RunRecord{}, false
	}
	return entry.run, true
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
	catalog, err := s.host.Catalog()
	if err != nil {
		slog.ErrorContext(context.Background(), "[automation] resolve Project catalog failed", "err", err)
		return automation.NewCatalogStore()
	}
	return automation.NewCatalogStore(catalog.Projects...)
}

func storeForSnapshot(snap *automationWorkspaceSnapshot) *automation.Store {
	if snap == nil {
		return automation.NewCatalogStore()
	}
	return automation.NewProjectStore(snap.novaDir, snap.projectID, snap.workspace, snap.stateRoot)
}

func (s *Service) projectHasEnabledContentTriggers(projectID string) bool {
	tasks, err := s.catalogStore().ListForTarget(automation.ExecutionTarget{
		Kind:      automation.TargetKindWorkspace,
		ProjectID: strings.TrimSpace(projectID),
	})
	if err != nil {
		return false
	}
	for _, task := range tasks {
		if !task.Enabled {
			continue
		}
		for _, trigger := range task.Triggers {
			if trigger.Enabled && (trigger.Type == automation.TriggerTypeChapterBatch || trigger.Type == automation.TriggerTypeSemantic) {
				return true
			}
		}
	}
	return false
}

func automationTaskStoreID(task automation.Task) string {
	if catalogID := strings.TrimSpace(task.CatalogID); catalogID != "" {
		return catalogID
	}
	return automation.CatalogTaskID(task.Target.ProjectID, task.ID)
}

func (s *Service) newRunRecord(snap *automationWorkspaceSnapshot, task automation.Task, triggerID, trigger string, evidence []automation.TriggerEvidence) automation.RunRecord {
	runID := automation.NewRunID()
	return automation.RunRecord{
		ID:              runID,
		TaskID:          task.ID,
		TriggerID:       strings.TrimSpace(triggerID),
		Trigger:         normalizeAutomationTrigger(trigger),
		SessionID:       automationSessionID(task, runID),
		SessionStrategy: task.SessionStrategy,
		TurnID:          "automation-turn-" + runID,
		ProjectID:       snap.projectID,
		Workspace:       snap.workspace,
		Status:          automation.RunStatusQueued,
		TriggerEvidence: boundedRunTriggerEvidence(evidence),
		StartedAt:       time.Now().UTC(),
	}
}

func automationSessionID(task automation.Task, runID string) string {
	if task.SessionStrategy != automation.SessionStrategyPerTask {
		return "automation-run-" + runID
	}
	identity := automationTaskStoreID(task)
	if identity == "" {
		identity = task.ID
	}
	sum := sha256.Sum256([]byte(identity))
	return "automation-task-" + hex.EncodeToString(sum[:12])
}
