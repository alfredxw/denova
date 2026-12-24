package automation

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type legacyTaskStoreFile struct {
	Version int          `json:"version,omitempty"`
	Tasks   []legacyTask `json:"tasks"`
}

type legacyTriggerState struct {
	LastCheckedAt time.Time `json:"last_checked_at,omitempty"`
	LastMatchedAt time.Time `json:"last_matched_at,omitempty"`
}

type legacyTask struct {
	ID              string                        `json:"id"`
	Scope           string                        `json:"scope"`
	Target          ExecutionTarget               `json:"target"`
	Enabled         bool                          `json:"enabled"`
	Name            string                        `json:"name"`
	Template        string                        `json:"template"`
	Prompt          string                        `json:"prompt"`
	ModelProfileID  string                        `json:"model_profile_id,omitempty"`
	Schedule        Schedule                      `json:"schedule"`
	Triggers        []TriggerDefinition           `json:"triggers"`
	TriggerState    map[string]legacyTriggerState `json:"trigger_state,omitempty"`
	SessionStrategy string                        `json:"session_strategy"`
	LastRun         *legacyRunRecord              `json:"last_run,omitempty"`
	RecentRuns      []legacyRunRecord             `json:"recent_runs"`
	CreatedAt       time.Time                     `json:"created_at"`
	UpdatedAt       time.Time                     `json:"updated_at"`
	ArchivedAt      *time.Time                    `json:"archived_at,omitempty"`
}

type legacyRunRecord struct {
	ID                       string            `json:"id"`
	TaskID                   string            `json:"task_id"`
	DeliveryStatus           string            `json:"delivery_status,omitempty"`
	SessionID                string            `json:"session_id,omitempty"`
	SessionStrategy          string            `json:"session_strategy,omitempty"`
	TurnID                   string            `json:"turn_id,omitempty"`
	ProjectID                string            `json:"project_id,omitempty"`
	Trigger                  string            `json:"trigger"`
	TriggerEvidence          []TriggerEvidence `json:"trigger_evidence,omitempty"`
	RootRuntimeCommandID     string            `json:"root_runtime_command_id,omitempty"`
	RootRuntimeOperationID   string            `json:"root_runtime_operation_id,omitempty"`
	RootRuntimeReceiptCursor uint64            `json:"root_runtime_receipt_cursor,omitempty"`
	Status                   string            `json:"status,omitempty"`
	Summary                  string            `json:"summary,omitempty"`
	Error                    string            `json:"error,omitempty"`
	StartedAt                time.Time         `json:"started_at"`
	FinishedAt               time.Time         `json:"finished_at,omitzero"`
}

type legacyDurableRunFile struct {
	Revision uint64          `json:"revision,omitempty"`
	Run      legacyRunRecord `json:"run"`
}

// CleanupLegacyHostEffects removes the obsolete global host-effects outbox
// directory left by v0.9.0. Failures are logged and never block startup.
func CleanupLegacyHostEffects(dataDir string) {
	if dataDir = strings.TrimSpace(dataDir); dataDir == "" {
		return
	}
	legacyDir := filepath.Join(dataDir, "automations", "host-effects")
	if _, err := os.Stat(legacyDir); err == nil {
		if err := os.RemoveAll(legacyDir); err != nil {
			slog.Warn("[automation] failed to remove legacy host-effects directory", "path", legacyDir, "err", err)
		}
	}
}

// migrateDirV090Locked upgrades a v0.9.0 automation directory in place after
// creating a backup sibling directory (<parent>/automations.v0.9.0.bak).
// Callers must hold storePathLocks for dir.
func migrateDirV090Locked(dir, projectID string) error {
	tasksPath := filepath.Join(dir, "tasks.json")
	raw, err := os.ReadFile(tasksPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var legacy legacyTaskStoreFile
	if err := json.Unmarshal(raw, &legacy); err != nil {
		return fmt.Errorf("inspect automation tasks version: %w", err)
	}
	if legacy.Version >= storeFormatVersion {
		return nil
	}

	backupDir := filepath.Join(filepath.Dir(dir), "automations.v0.9.0.bak")
	if _, statErr := os.Stat(backupDir); os.IsNotExist(statErr) {
		if copyErr := copyDirTree(dir, backupDir); copyErr != nil {
			return fmt.Errorf("backup v0.9.0 automations directory: %w", copyErr)
		}
	}

	now := time.Now().UTC()
	activeTaskIDs := make(map[string]bool, len(legacy.Tasks))
	migratedTasks := make([]Task, 0, len(legacy.Tasks))
	mergedRuns, mergedRevisions := make(map[string]RunRecord), make(map[string]uint64)

	considerRun := func(rec legacyRunRecord, rev uint64) {
		id := strings.TrimSpace(rec.ID)
		if id == "" {
			return
		}
		converted := convertLegacyRun(rec, projectID, now)
		if existing, exists := mergedRuns[id]; exists {
			prevRev := mergedRevisions[id]
			if rev < prevRev || (rev == prevRev && existing.Status != RunStatusFailed && converted.Status == RunStatusFailed) {
				return
			}
		}
		mergedRuns[id], mergedRevisions[id] = converted, rev
	}

	for _, old := range legacy.Tasks {
		if old.ArchivedAt != nil {
			continue
		}
		watermarks := make(map[string]TriggerWatermark, len(old.TriggerState))
		for key, state := range old.TriggerState {
			triggerID := strings.TrimSpace(key)
			if idx := strings.Index(triggerID, "@workspace:"); idx > 0 {
				triggerID = triggerID[:idx]
			}
			if triggerID != "" {
				watermarks[triggerID] = TriggerWatermark{LastCheckedAt: state.LastCheckedAt, LastFiredAt: state.LastMatchedAt}
			}
		}
		normalized, normErr := normalizeTask(Task{
			ID: strings.TrimSpace(old.ID), Scope: ScopeWorkspace,
			Target:  ExecutionTarget{Kind: TargetKindWorkspace, ProjectID: firstNonEmpty(projectID, old.Target.ProjectID)},
			Enabled: old.Enabled, Name: old.Name, Template: old.Template, Prompt: old.Prompt,
			ModelProfileID: old.ModelProfileID, Schedule: old.Schedule, Triggers: old.Triggers,
			TriggerWatermarks: watermarks, SessionStrategy: old.SessionStrategy,
			CreatedAt: old.CreatedAt, UpdatedAt: old.UpdatedAt,
		})
		if normErr != nil {
			slog.Warn("[automation] skip invalid v0.9.0 task during migration", "task_id", old.ID, "err", normErr)
			continue
		}
		normalized.Target.Workspace, normalized.CatalogID, normalized.LastRun, normalized.RecentRuns = "", "", nil, nil
		activeTaskIDs[normalized.ID] = true
		migratedTasks = append(migratedTasks, normalized)
		for _, run := range old.RecentRuns {
			considerRun(run, 0)
		}
		if old.LastRun != nil {
			considerRun(*old.LastRun, 0)
		}
	}

	for _, subDir := range []string{"runs", "run-obligations"} {
		entries, _ := os.ReadDir(filepath.Join(dir, subDir))
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			if record, err := readJSONFile[legacyDurableRunFile](filepath.Join(dir, subDir, entry.Name()), "legacy run"); err == nil {
				considerRun(record.Run, record.Revision)
			}
		}
	}

	runs := make([]RunRecord, 0, len(mergedRuns))
	for _, run := range mergedRuns {
		if len(activeTaskIDs) == 0 || activeTaskIDs[run.TaskID] {
			runs = append(runs, run)
		}
	}
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].StartedAt.Before(runs[j].StartedAt) })
	if err := writeRunsJSONL(filepath.Join(dir, "runs.jsonl"), compactRuns(runs)); err != nil {
		return fmt.Errorf("write migrated automation runs: %w", err)
	}
	if err := migrateInboxV090Locked(dir, projectID); err != nil {
		return fmt.Errorf("migrate v0.9.0 automation inbox: %w", err)
	}
	if err := writeTasksFile(tasksPath, migratedTasks); err != nil {
		return fmt.Errorf("write migrated automation tasks: %w", err)
	}
	for _, obsolete := range []string{"runs", "run-obligations", ".run-leases", ".trigger-leases", "tasks.json.lock", "inbox.json.lock"} {
		_ = os.RemoveAll(filepath.Join(dir, obsolete))
	}
	slog.Info("[automation] migrated v0.9.0 automation store", "dir", dir, "tasks", len(migratedTasks), "runs", len(runs))
	return nil
}

func convertLegacyRun(old legacyRunRecord, projectID string, now time.Time) RunRecord {
	trigger := strings.TrimSpace(old.Trigger)
	switch trigger {
	case TriggerSchedule, TriggerChapterBatch, TriggerSemantic, TriggerManual:
	case "condition":
		trigger = TriggerSemantic
	default:
		trigger = TriggerManual
	}
	run := RunRecord{
		ID: strings.TrimSpace(old.ID), TaskID: strings.TrimSpace(old.TaskID),
		Trigger: trigger, SessionID: strings.TrimSpace(old.SessionID),
		SessionStrategy: normalizeSessionStrategy(old.SessionStrategy), TurnID: strings.TrimSpace(old.TurnID),
		ProjectID: firstNonEmpty(projectID, old.ProjectID), Summary: strings.TrimSpace(old.Summary),
		Error: strings.TrimSpace(old.Error), TriggerEvidence: old.TriggerEvidence,
		StartedAt: old.StartedAt, FinishedAt: old.FinishedAt,
	}
	hasReceipt := strings.TrimSpace(old.RootRuntimeCommandID) != "" ||
		strings.TrimSpace(old.RootRuntimeOperationID) != "" || old.RootRuntimeReceiptCursor > 0
	markFailed := func(defaultErr string) {
		run.Status = RunStatusFailed
		if run.Error == "" {
			run.Error = defaultErr
		}
		if run.FinishedAt.IsZero() {
			run.FinishedAt = now
		}
	}
	switch {
	case old.DeliveryStatus == "pending" && !hasReceipt:
		markFailed("Interrupted pending delivery migrated from v0.9.0")
	case old.DeliveryStatus == "accepted" || hasReceipt:
		run.Status = RunStatusAccepted
	case old.Status == RunStatusSuccess || old.Status == RunStatusFailed || old.Status == RunStatusAborted:
		run.Status = old.Status
	default:
		markFailed("Interrupted automation run migrated from v0.9.0")
	}
	return run
}

func migrateInboxV090Locked(dir, projectID string) error {
	inboxPath := filepath.Join(dir, "inbox.json")
	if _, err := os.Stat(inboxPath); os.IsNotExist(err) {
		return nil
	}
	old, err := readJSONFile[inboxFile](inboxPath, "v0.9.0 automation inbox")
	if err != nil {
		return err
	}
	items := make([]TriggerInboxItem, 0, len(old.Items))
	for _, entry := range old.Items {
		if entry.Status == "confirmed" {
			entry.Status = InboxStatusAutoRun
		}
		entry.ProjectID, entry.Workspace = firstNonEmpty(projectID, entry.ProjectID), ""
		if item, normErr := normalizeInboxItem(entry); normErr == nil {
			item.Workspace = ""
			items = append(items, item)
		}
	}
	if len(items) > maxInboxItems {
		items = items[:maxInboxItems]
	}
	return writeInboxFile(inboxPath, items)
}

func copyDirTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}
