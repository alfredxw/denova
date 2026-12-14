package automation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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

type legacyInboxFile struct {
	Items []legacyInboxItem `json:"items"`
}

type legacyInboxItem struct {
	ID           string            `json:"id"`
	TaskID       string            `json:"task_id"`
	TriggerID    string            `json:"trigger_id"`
	ProjectID    string            `json:"project_id,omitempty"`
	Status       string            `json:"status"`
	NotifyPolicy string            `json:"notify_policy"`
	Title        string            `json:"title"`
	Summary      string            `json:"summary"`
	Evidence     []TriggerEvidence `json:"evidence"`
	RunID        string            `json:"run_id,omitempty"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
	ReadAt       *time.Time        `json:"read_at,omitempty"`
}

// CleanupLegacyHostEffects removes the obsolete global host-effects outbox
// directory left by v0.9.0. Failures are logged and never block startup.
func CleanupLegacyHostEffects(dataDir string) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return
	}
	legacyDir := filepath.Join(dataDir, "automations", "host-effects")
	if _, err := os.Stat(legacyDir); err != nil {
		return
	}
	if err := os.RemoveAll(legacyDir); err != nil {
		slog.Warn("[automation] failed to remove legacy host-effects directory", "path", legacyDir, "err", err)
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
	var header struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(raw, &header); err != nil {
		return fmt.Errorf("inspect automation tasks version: %w", err)
	}
	if header.Version >= StoreFormatVersion {
		return nil
	}

	backupDir := filepath.Join(filepath.Dir(dir), "automations.v0.9.0.bak")
	if _, statErr := os.Stat(backupDir); os.IsNotExist(statErr) {
		if copyErr := copyDirTree(dir, backupDir); copyErr != nil {
			return fmt.Errorf("backup v0.9.0 automations directory: %w", copyErr)
		}
	}

	var legacy legacyTaskStoreFile
	if err := json.Unmarshal(raw, &legacy); err != nil {
		return fmt.Errorf("decode v0.9.0 automation tasks: %w", err)
	}

	now := time.Now().UTC()
	activeTaskIDs := make(map[string]bool, len(legacy.Tasks))
	migratedTasks := make([]Task, 0, len(legacy.Tasks))
	mergedRuns := make(map[string]RunRecord)
	mergedRevisions := make(map[string]uint64)

	considerRun := func(rec legacyRunRecord, rev uint64) {
		id := strings.TrimSpace(rec.ID)
		if id == "" {
			return
		}
		converted := convertLegacyRun(rec, projectID, now)
		if existing, exists := mergedRuns[id]; exists {
			prevRev := mergedRevisions[id]
			if rev < prevRev {
				return
			}
			if rev == prevRev && existing.Status != RunStatusFailed && converted.Status == RunStatusFailed {
				return
			}
		}
		mergedRuns[id] = converted
		mergedRevisions[id] = rev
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
			if triggerID == "" {
				continue
			}
			watermarks[triggerID] = TriggerWatermark{
				LastCheckedAt: state.LastCheckedAt,
				LastFiredAt:   state.LastMatchedAt,
			}
		}
		task := Task{
			ID:                strings.TrimSpace(old.ID),
			Scope:             ScopeWorkspace,
			Target:            ExecutionTarget{Kind: TargetKindWorkspace, ProjectID: strings.TrimSpace(projectID)},
			Enabled:           old.Enabled,
			Name:              old.Name,
			Template:          old.Template,
			Prompt:            old.Prompt,
			ModelProfileID:    old.ModelProfileID,
			Schedule:          old.Schedule,
			Triggers:          old.Triggers,
			TriggerWatermarks: watermarks,
			SessionStrategy:   old.SessionStrategy,
			CreatedAt:         old.CreatedAt,
			UpdatedAt:         old.UpdatedAt,
		}
		if task.Target.ProjectID == "" {
			task.Target.ProjectID = strings.TrimSpace(old.Target.ProjectID)
		}
		normalized, normErr := NormalizeTask(task)
		if normErr != nil {
			slog.Warn("[automation] skip invalid v0.9.0 task during migration", "task_id", old.ID, "err", normErr)
			continue
		}
		normalized.Target.Workspace = ""
		normalized.CatalogID = ""
		normalized.LastRun = nil
		normalized.RecentRuns = nil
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
		entries, readErr := os.ReadDir(filepath.Join(dir, subDir))
		if readErr != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			data, fileErr := os.ReadFile(filepath.Join(dir, subDir, entry.Name()))
			if fileErr != nil {
				continue
			}
			var record legacyDurableRunFile
			if jsonErr := json.Unmarshal(data, &record); jsonErr != nil {
				continue
			}
			considerRun(record.Run, record.Revision)
		}
	}

	runs := make([]RunRecord, 0, len(mergedRuns))
	for _, run := range mergedRuns {
		if len(activeTaskIDs) > 0 && !activeTaskIDs[run.TaskID] {
			continue
		}
		runs = append(runs, run)
	}
	sort.SliceStable(runs, func(i, j int) bool {
		return runs[i].StartedAt.Before(runs[j].StartedAt)
	})
	if err := writeRunsJSONL(filepath.Join(dir, "runs.jsonl"), compactRuns(runs)); err != nil {
		return fmt.Errorf("write migrated automation runs: %w", err)
	}

	if err := migrateInboxV090Locked(dir, projectID); err != nil {
		return fmt.Errorf("migrate v0.9.0 automation inbox: %w", err)
	}

	if err := writeTasksFile(tasksPath, migratedTasks); err != nil {
		return fmt.Errorf("write migrated automation tasks: %w", err)
	}

	for _, obsolete := range []string{
		"runs",
		"run-obligations",
		".run-leases",
		".trigger-leases",
		"tasks.json.lock",
		"inbox.json.lock",
	} {
		_ = os.RemoveAll(filepath.Join(dir, obsolete))
	}
	slog.Info("[automation] migrated v0.9.0 automation store", "dir", dir, "tasks", len(migratedTasks), "runs", len(runs))
	return nil
}

func convertLegacyRun(old legacyRunRecord, projectID string, now time.Time) RunRecord {
	pid := strings.TrimSpace(projectID)
	if pid == "" {
		pid = strings.TrimSpace(old.ProjectID)
	}
	run := RunRecord{
		ID:              strings.TrimSpace(old.ID),
		TaskID:          strings.TrimSpace(old.TaskID),
		Trigger:         normalizeLegacyTrigger(old.Trigger),
		SessionID:       strings.TrimSpace(old.SessionID),
		SessionStrategy: normalizeSessionStrategy(old.SessionStrategy),
		TurnID:          strings.TrimSpace(old.TurnID),
		ProjectID:       pid,
		Summary:         strings.TrimSpace(old.Summary),
		Error:           strings.TrimSpace(old.Error),
		TriggerEvidence: old.TriggerEvidence,
		StartedAt:       old.StartedAt,
		FinishedAt:      old.FinishedAt,
	}
	hasReceipt := strings.TrimSpace(old.RootRuntimeCommandID) != "" ||
		strings.TrimSpace(old.RootRuntimeOperationID) != "" ||
		old.RootRuntimeReceiptCursor > 0
	switch {
	case old.DeliveryStatus == "pending" && !hasReceipt:
		run.Status = RunStatusFailed
		if run.Error == "" {
			run.Error = "Interrupted pending delivery migrated from v0.9.0"
		}
		if run.FinishedAt.IsZero() {
			run.FinishedAt = now
		}
	case old.DeliveryStatus == "accepted" || hasReceipt:
		run.Status = RunStatusAccepted
	case old.Status == RunStatusSuccess || old.Status == RunStatusFailed || old.Status == RunStatusAborted:
		run.Status = old.Status
	default:
		run.Status = RunStatusFailed
		if run.Error == "" {
			run.Error = "Interrupted automation run migrated from v0.9.0"
		}
		if run.FinishedAt.IsZero() {
			run.FinishedAt = now
		}
	}
	return run
}

func normalizeLegacyTrigger(trigger string) string {
	switch strings.TrimSpace(trigger) {
	case TriggerSchedule, TriggerChapterBatch, TriggerSemantic, TriggerManual:
		return strings.TrimSpace(trigger)
	case "condition":
		return TriggerSemantic
	default:
		return TriggerManual
	}
}

func migrateInboxV090Locked(dir, projectID string) error {
	inboxPath := filepath.Join(dir, "inbox.json")
	raw, err := os.ReadFile(inboxPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var old legacyInboxFile
	if err := json.Unmarshal(raw, &old); err != nil {
		return err
	}
	items := make([]TriggerInboxItem, 0, len(old.Items))
	for _, entry := range old.Items {
		status := entry.Status
		if status == "confirmed" {
			status = InboxStatusAutoRun
		}
		item, normErr := NormalizeInboxItem(TriggerInboxItem{
			ID:           entry.ID,
			TaskID:       entry.TaskID,
			TriggerID:    entry.TriggerID,
			ProjectID:    firstNonEmpty(projectID, entry.ProjectID),
			Status:       status,
			NotifyPolicy: entry.NotifyPolicy,
			Title:        entry.Title,
			Summary:      entry.Summary,
			Evidence:     entry.Evidence,
			RunID:        entry.RunID,
			CreatedAt:    entry.CreatedAt,
			UpdatedAt:    entry.UpdatedAt,
			ReadAt:       entry.ReadAt,
		})
		if normErr != nil {
			continue
		}
		item.Workspace = ""
		items = append(items, item)
	}
	if len(items) > MaxInboxItems {
		items = items[:MaxInboxItems]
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
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		return out.Close()
	})
}

func writeRunsJSONL(path string, runs []RunRecord) error {
	var buf bytes.Buffer
	for _, run := range runs {
		persisted := run
		persisted.Workspace = ""
		line, err := json.Marshal(persisted)
		if err != nil {
			return err
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	return atomicWriteFile(path, buf.Bytes(), 0o644)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
