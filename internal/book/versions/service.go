package versions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

const (
	DefaultTimedVersionIntervalMinutes = 10
	DefaultAutoVersionRetention        = 100
	DefaultTurnSnapshotRetention       = 50
	MaxVersionFileBytes                = 16 * 1024 * 1024
	defaultDiffMaxTotalBytes           = 16 * 1024 * 1024
	defaultAutoVersionIdleDelay        = 30 * time.Second

	VersionSourceManual         = "manual"
	VersionSourceTimer          = "timer"
	VersionSourceAgent          = "agent"
	VersionSourceRollbackBackup = "rollback_backup"
	VersionSourceTurn           = "turn"

	VersionRestoreScopeWorkspace = "workspace"
	VersionRestoreScopePaths     = "paths"

	versionSourceTrailer          = "Denova-Source:"
	legacyVersionSourceTrailer    = "Nova-Source:"
	versionMetadataTrailer        = "Denova-Metadata:"
	versionCommitMetadataSchema   = 1
	versionCommitMetadataSchemaV2 = 2
	snapshotRefPrefix             = "refs/denova/snapshots/"
	turnRefPrefix                 = "refs/denova/turns/"
	inFlightRefPrefix             = "refs/denova/in-flight/"

	defaultLooseObjectGrace  = time.Hour
	defaultGCBatchThreshold  = 10
	defaultGCCooldown        = 10 * time.Minute
	defaultInFlightRefMaxAge = 24 * time.Hour
)

type VersionDiffComparison string

const (
	VersionDiffComparisonWorkspace VersionDiffComparison = "workspace"
	VersionDiffComparisonParent    VersionDiffComparison = "parent"
	VersionDiffComparisonRange     VersionDiffComparison = "range"
)

var (
	ErrVersionNotFound            = errors.New("version not found")
	ErrVersionClean               = errors.New("workspace has no changes to save")
	ErrVersionClosed              = errors.New("version service is closed")
	versionHistoryReference       = plumbing.ReferenceName("refs/denova/history")
	versionLegacyHistoryReference = plumbing.ReferenceName("refs/denova/legacy-history")
	versionCurrentReference       = plumbing.ReferenceName("refs/denova/current")
	defaultSourceMessages   = map[string]string{
		VersionSourceTimer:          "Automatic version",
		VersionSourceAgent:          "Agent auto-save",
		VersionSourceRollbackBackup: "Pre-restore backup",
		VersionSourceTurn:           "Agent turn checkpoint",
		VersionSourceManual:         "Manual version",
	}
)

type SnapshotGuard func(ctx context.Context, action func() error) error

type Service struct {
	workspace, repository string
	snapshotGuard         SnapshotGuard
	mu                    sync.Mutex
	cachedRepo            *git.Repository
	cachedStat            *statCache
	cachedStatSize        int64
	cachedStatModTimeNano int64

	looseObjectGrace  time.Duration
	gcBatchThreshold  int
	gcCooldown        time.Duration
	inFlightRefMaxAge time.Duration
	pendingPruned     int
	lastGCAt          time.Time
	lastSnapshotOrder int64
	activePins        map[string]plumbing.Hash
	closed            bool

	autoMu               sync.Mutex
	autoTimer            *time.Timer
	autoGeneration       uint64
	autoRunning          bool
	autoClosed           bool
	autoSettings         VersionAutoSettings
	autoVersionIdleDelay time.Duration
}

type SnapshotFileStat struct {
	Path      string `json:"path"`
	Status    string `json:"status"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
}

type VersionEntry struct {
	ID                string             `json:"id"`
	Message           string             `json:"message"`
	CreatedAt         string             `json:"created_at"`
	Source            string             `json:"source"`
	FileCount         int                `json:"file_count"`
	TotalBytes        int64              `json:"total_bytes"`
	ChangedPaths      []string           `json:"changed_paths"`
	SessionID         string             `json:"session_id,omitempty"`
	RunID             string             `json:"run_id,omitempty"`
	BaseID            string             `json:"base_id,omitempty"`
	Dismissed         bool               `json:"dismissed,omitempty"`
	AgentTouchedPaths []string           `json:"agent_touched_paths,omitempty"`
	Files             []SnapshotFileStat `json:"files,omitempty"`
}

type SnapshotFilter struct {
	Source    string
	SessionID string
	Limit     int
}

type TurnCheckpointHandle struct {
	RunID      string
	SessionID  string
	BaseCommit string
	// PinID identifies the refs/denova/in-flight/<PinID> reference created by
	// BeginTurnCheckpoint so Finish/Cancel can unpin it even if RunID is later
	// reassigned to the runtime operation ID.
	PinID string
}

type VersionStatus struct {
	HasVersions bool            `json:"has_versions"`
	Clean       bool            `json:"clean"`
	Changes     []VersionChange `json:"changes"`
	Latest      *VersionEntry   `json:"latest,omitempty"`
	Auto        VersionAutoInfo `json:"auto"`
}

type VersionAutoInfo struct {
	TimedEnabled         bool   `json:"timed_enabled"`
	TimedIntervalMinutes int    `json:"timed_interval_minutes"`
	Retention            int    `json:"retention"`
	LastAutoAt           string `json:"last_auto_at,omitempty"`
}

type VersionChange struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}

type VersionCommandResult struct {
	Message string         `json:"message"`
	Version *VersionEntry  `json:"version,omitempty"`
	Status  *VersionStatus `json:"status,omitempty"`
}

type VersionRestorePlan struct {
	Target           VersionEntry           `json:"target"`
	Scope            string                 `json:"scope"`
	Paths            []string               `json:"paths"`
	Changes          []VersionRestoreChange `json:"changes"`
	WillCreateBackup bool                   `json:"will_create_backup"`
	CurrentDirty     bool                   `json:"current_dirty"`
	BackupMessage    string                 `json:"backup_message,omitempty"`
	Warnings         []string               `json:"warnings,omitempty"`
	RetainedMedia    []string               `json:"retained_media,omitempty"`
}

type VersionRestoreResult struct {
	Message       string         `json:"message"`
	Target        VersionEntry   `json:"target"`
	Version       *VersionEntry  `json:"version,omitempty"`
	BackupVersion *VersionEntry  `json:"backup_version,omitempty"`
	RestoredPaths []string       `json:"restored_paths"`
	Scope         string         `json:"scope"`
	Status        *VersionStatus `json:"status,omitempty"`
}

type VersionRestoreChange struct {
	Path               string `json:"path"`
	Status             string `json:"status"`
	Text               bool   `json:"text"`
	Binary             bool   `json:"binary"`
	MissingInVersion   bool   `json:"missing_in_version,omitempty"`
	MissingInWorkspace bool   `json:"missing_in_workspace,omitempty"`
}

type VersionDiff struct {
	FilesComplete     bool                  `json:"files_complete"`
	Version           VersionEntry          `json:"version"`
	BaseVersion       *VersionEntry         `json:"base_version,omitempty"`
	Comparison        VersionDiffComparison `json:"comparison"`
	Changes           []VersionChange       `json:"changes"`
	Files             []VersionFileDiff     `json:"files,omitempty"`
	Path              string                `json:"path,omitempty"`
	Original          string                `json:"original,omitempty"`
	Modified          string                `json:"modified,omitempty"`
	BeforeSHA256      string                `json:"before_sha256,omitempty"`
	AfterSHA256       string                `json:"after_sha256,omitempty"`
	Text              bool                  `json:"text"`
	Binary            bool                  `json:"binary"`
	MissingInOriginal bool                  `json:"missing_in_original,omitempty"`
	MissingInModified bool                  `json:"missing_in_modified,omitempty"`
}

type VersionDiffOptions struct {
	Path          string
	Paths         []string
	BaseID        string
	Comparison    VersionDiffComparison
	Initial       bool
	MaxTotalBytes int
}

type VersionFileDiff struct {
	Path              string `json:"path"`
	Status            string `json:"status"`
	Original          string `json:"original,omitempty"`
	Modified          string `json:"modified,omitempty"`
	BeforeSHA256      string `json:"before_sha256,omitempty"`
	AfterSHA256       string `json:"after_sha256,omitempty"`
	Additions         int    `json:"additions"`
	Deletions         int    `json:"deletions"`
	Text              bool   `json:"text"`
	Binary            bool   `json:"binary"`
	MissingInOriginal bool   `json:"missing_in_original,omitempty"`
	MissingInModified bool   `json:"missing_in_modified,omitempty"`
}

type VersionAutoSettings struct {
	TimedEnabled         bool
	TimedIntervalMinutes int
	Retention            int
}

type VersionAutoResult struct {
	Skipped    bool
	Reason     string
	Version    *VersionEntry
	RetryAfter time.Duration
}

type versionFileData struct {
	Path, Abs, Hash string
	Size            int64
	Mode            filemode.FileMode
}

type workspaceSnapshot struct {
	files      []versionFileData
	byPath     map[string]versionFileData
	totalBytes int64
}

type versionCommitMetadata struct {
	Schema            int                `json:"schema"`
	FileCount         int                `json:"file_count"`
	TotalBytes        int64              `json:"total_bytes"`
	ChangedPaths      []string           `json:"changed_paths"`
	LastAutoAt        string             `json:"last_auto_at,omitempty"`
	LastTimedAt       string             `json:"last_timed_at,omitempty"`
	SessionID         string             `json:"session_id,omitempty"`
	RunID             string             `json:"run_id,omitempty"`
	BaseID            string             `json:"base_id,omitempty"`
	AgentTouchedPaths []string           `json:"agent_touched_paths,omitempty"`
	Files             []SnapshotFileStat `json:"files,omitempty"`
}

func NewService(workspace, repository string) *Service {
	return &Service{
		workspace:            workspace,
		repository:           repository,
		looseObjectGrace:     defaultLooseObjectGrace,
		gcBatchThreshold:     defaultGCBatchThreshold,
		gcCooldown:           defaultGCCooldown,
		inFlightRefMaxAge:    defaultInFlightRefMaxAge,
		autoVersionIdleDelay: defaultAutoVersionIdleDelay,
	}
}

func DefaultAutoSettings() VersionAutoSettings {
	return VersionAutoSettings{TimedEnabled: true, TimedIntervalMinutes: DefaultTimedVersionIntervalMinutes, Retention: DefaultAutoVersionRetention}
}

func (s *Service) SetSnapshotGuard(guard SnapshotGuard) {
	if s == nil {
		return
	}
	s.autoMu.Lock()
	s.snapshotGuard = guard
	s.autoMu.Unlock()
}

func normalizeVersionAutoSettings(s VersionAutoSettings) VersionAutoSettings {
	d := DefaultAutoSettings()
	if s.TimedIntervalMinutes <= 0 {
		s.TimedIntervalMinutes = d.TimedIntervalMinutes
	}
	if s.Retention <= 0 {
		s.Retention = d.Retention
	}
	return s
}

func (s *Service) MaybeCreateTimed(settings VersionAutoSettings) (VersionAutoResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return VersionAutoResult{}, ErrVersionClosed
	}
	settings = normalizeVersionAutoSettings(settings)
	if !settings.TimedEnabled {
		return VersionAutoResult{Skipped: true, Reason: "automatic versions are disabled"}, nil
	}
	_, lastTimedAt, err := s.latestVersionTimes()
	if err != nil {
		return VersionAutoResult{}, err
	}
	if t, err := time.Parse(time.RFC3339, lastTimedAt); lastTimedAt != "" && err == nil {
		if retry := time.Duration(settings.TimedIntervalMinutes)*time.Minute - time.Since(t); retry > 0 {
			return VersionAutoResult{Skipped: true, Reason: "minimum automatic version interval not elapsed", RetryAfter: retry}, nil
		}
	}
	result, err := s.createLocked(fmt.Sprintf("Automatic version: %s", time.Now().Format("2006-01-02 15:04")), VersionSourceTimer, settings, false)
	if errors.Is(err, ErrVersionClean) {
		return VersionAutoResult{Skipped: true, Reason: "workspace has no changes"}, nil
	}
	if err != nil {
		return VersionAutoResult{}, err
	}
	return VersionAutoResult{Version: result.Version}, nil
}

func (s *Service) ScheduleAutoVersion(settings VersionAutoSettings) {
	s.updateAutoSchedule(settings, true)
}

func (s *Service) ConfigureAutoVersion(settings VersionAutoSettings) {
	s.updateAutoSchedule(settings, false)
}

func (s *Service) updateAutoSchedule(settings VersionAutoSettings, startIfIdle bool) {
	settings = normalizeVersionAutoSettings(settings)
	s.autoMu.Lock()
	defer s.autoMu.Unlock()
	if s.autoClosed {
		return
	}
	s.autoSettings = settings
	if !settings.TimedEnabled {
		s.autoGeneration++
		s.stopAutoTimerLocked()
		return
	}
	if startIfIdle || s.autoTimer != nil || s.autoRunning {
		s.autoGeneration++
		if !s.autoRunning {
			s.resetAutoTimerLocked(s.autoVersionIdleDelay, s.autoGeneration)
		}
	}
}

func (s *Service) Close() {
	s.autoMu.Lock()
	s.autoClosed = true
	s.autoGeneration++
	s.stopAutoTimerLocked()
	s.autoMu.Unlock()

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	if len(s.activePins) == 0 {
		return
	}
	repo, _ := s.openRepo(false)
	for pinID := range s.activePins {
		if repo != nil {
			if pinRef, err := inFlightRefName(pinID); err == nil {
				_ = repo.Storer.RemoveReference(pinRef)
			}
		}
		delete(s.activePins, pinID)
	}
}

func (s *Service) resetAutoTimerLocked(delay time.Duration, generation uint64) {
	s.stopAutoTimerLocked()
	if delay <= 0 {
		delay = defaultAutoVersionIdleDelay
	}
	s.autoTimer = time.AfterFunc(delay, func() { s.runScheduledAutoVersion(generation) })
}

func (s *Service) stopAutoTimerLocked() {
	if s.autoTimer != nil {
		s.autoTimer.Stop()
		s.autoTimer = nil
	}
}

func (s *Service) runScheduledAutoVersion(generation uint64) {
	started := false
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[versions] Automatic version background task panicked workspace=%q panic=%v", s.workspace, recovered))
			if started {
				s.finishScheduledAutoVersion(generation, 0)
			}
		}
	}()
	s.autoMu.Lock()
	if s.autoClosed || s.autoRunning || generation != s.autoGeneration {
		s.autoMu.Unlock()
		return
	}
	s.autoTimer, s.autoRunning, started = nil, true, true
	settings, guard := s.autoSettings, s.snapshotGuard
	s.autoMu.Unlock()

	var result VersionAutoResult
	run := func() error {
		var err error
		result, err = s.MaybeCreateTimed(settings)
		return err
	}
	var err error
	if guard != nil {
		err = guard(context.Background(), run)
	} else {
		err = run()
	}
	switch {
	case errors.Is(err, ErrVersionClosed):
		slog.DebugContext(context.Background(), fmt.Sprintf("[versions] Automatic version skipped because service closed workspace=%q", s.workspace))
	case err != nil:
		slog.ErrorContext(context.Background(), fmt.Sprintf("[versions] Automatic version creation failed workspace=%q err=%v", s.workspace, err))
	case result.Skipped:
		slog.WarnContext(context.Background(), fmt.Sprintf("[versions] Automatic version creation skipped workspace=%q reason=%q", s.workspace, result.Reason))
	case result.Version != nil:
		slog.InfoContext(context.Background(), fmt.Sprintf("[versions] Automatic version created workspace=%q id=%s", s.workspace, result.Version.ID))
	}
	s.finishScheduledAutoVersion(generation, result.RetryAfter)
}

func (s *Service) finishScheduledAutoVersion(generation uint64, retryAfter time.Duration) {
	s.autoMu.Lock()
	defer s.autoMu.Unlock()
	s.autoRunning = false
	if s.autoClosed || !s.autoSettings.TimedEnabled {
		return
	}
	if generation != s.autoGeneration {
		s.resetAutoTimerLocked(s.autoVersionIdleDelay, s.autoGeneration)
	} else if retryAfter > 0 {
		s.resetAutoTimerLocked(retryAfter, generation)
	}
}

// --- Snapshots, status, history, and turn checkpoints ---

func (s *Service) Create(message, source string, settings VersionAutoSettings) (VersionCommandResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.createLocked(message, source, settings, false)
}

func (s *Service) createLocked(message, source string, settings VersionAutoSettings, skipRetention bool) (VersionCommandResult, error) {
	if s.closed {
		return VersionCommandResult{}, ErrVersionClosed
	}
	source, message = normalizeVersionSource(source), strings.TrimSpace(message)
	if message == "" {
		message = defaultSourceMessages[source]
	}
	repo, err := s.openRepo(true)
	if err != nil {
		return VersionCommandResult{}, err
	}
	snapshot, err := s.scanWorkspace(context.Background(), repo.Storer)
	if err != nil {
		return VersionCommandResult{}, err
	}
	current, err := s.headVersion()
	if err != nil {
		return VersionCommandResult{}, err
	}
	var changes []VersionChange
	if current != nil {
		committed, err := commitFilesFromRepo(repo, current.ID)
		if err != nil {
			return VersionCommandResult{}, err
		}
		changes = diffFileStates(committed, snapshot.byPath)
		if len(changes) == 0 && source != VersionSourceRollbackBackup {
			return VersionCommandResult{}, ErrVersionClean
		}
	} else {
		for _, f := range snapshot.files {
			changes = append(changes, VersionChange{Path: f.Path, Status: "added"})
		}
	}
	now := time.Now()
	lastAutoAt, lastTimedAt, err := s.latestVersionTimes()
	if err != nil {
		return VersionCommandResult{}, err
	}
	if source == VersionSourceTimer {
		lastAutoAt, lastTimedAt = now.Format(time.RFC3339), now.Format(time.RFC3339)
	} else if source == VersionSourceAgent {
		lastAutoAt = now.Format(time.RFC3339)
	}
	changedPaths := make([]string, len(changes))
	for i, c := range changes {
		changedPaths[i] = c.Path
	}
	slices.Sort(changedPaths)
	meta := versionCommitMetadata{
		Schema: versionCommitMetadataSchema, FileCount: len(snapshot.files), TotalBytes: snapshot.totalBytes,
		ChangedPaths: changedPaths, LastAutoAt: strings.TrimSpace(lastAutoAt), LastTimedAt: strings.TrimSpace(lastTimedAt),
	}
	hash, err := s.commitWorkspaceSnapshot(repo, snapshot, message, source, meta, now)
	if err != nil {
		return VersionCommandResult{}, err
	}
	settings = normalizeVersionAutoSettings(settings)
	if !skipRetention && source != VersionSourceManual {
		if pruned := s.pruneExpiredAutoSnapshotsLocked(repo, settings); pruned > 0 {
			s.maybePruneLooseObjectsLocked(repo, pruned, nil)
		}
	}
	version := VersionEntry{
		ID: hash.String(), Message: message, CreatedAt: now.Format(time.RFC3339), Source: source,
		FileCount: len(snapshot.files), TotalBytes: snapshot.totalBytes, ChangedPaths: changedPaths,
	}
	status := VersionStatus{
		HasVersions: true, Clean: true, Changes: []VersionChange{}, Latest: &version,
		Auto: VersionAutoInfo{TimedEnabled: settings.TimedEnabled, TimedIntervalMinutes: settings.TimedIntervalMinutes, Retention: settings.Retention, LastAutoAt: lastAutoAt},
	}
	return VersionCommandResult{Message: "Version saved", Version: &version, Status: &status}, nil
}

func (s *Service) Status(ctx context.Context, settings VersionAutoSettings) (VersionStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.statusLocked(ctx, settings)
}

func (s *Service) statusLocked(ctx context.Context, settings VersionAutoSettings) (VersionStatus, error) {
	if err := ctx.Err(); err != nil {
		return VersionStatus{}, err
	}
	repo, commit, err := s.headCommit(versionCurrentReference)
	if err != nil {
		return VersionStatus{}, err
	}
	var current *VersionEntry
	baseline := map[string]versionFileData{}
	if commit != nil {
		entry, err := versionEntryFromCommit(commit)
		if err != nil {
			return VersionStatus{}, err
		}
		current = &entry
		if baseline, err = commitFilesFromRepo(repo, current.ID); err != nil {
			return VersionStatus{}, err
		}
	}
	changes, err := s.statusChanges(ctx, baseline)
	if err != nil {
		return VersionStatus{}, err
	}
	lastAutoAt, _, err := s.latestVersionTimes()
	if err != nil {
		return VersionStatus{}, err
	}
	settings = normalizeVersionAutoSettings(settings)
	return VersionStatus{
		HasVersions: current != nil, Clean: len(changes) == 0, Changes: changes, Latest: current,
		Auto: VersionAutoInfo{TimedEnabled: settings.TimedEnabled, TimedIntervalMinutes: settings.TimedIntervalMinutes, Retention: settings.Retention, LastAutoAt: lastAutoAt},
	}, nil
}

func (s *Service) History(limit int) ([]VersionEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadVersionHistory(clampLimit(limit, 30))
}

func (s *Service) ListSnapshots(filter SnapshotFilter) ([]VersionEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	source, sessionID, limit := strings.TrimSpace(filter.Source), strings.TrimSpace(filter.SessionID), clampLimit(filter.Limit, 50)
	dismissed := s.loadDismissedSet()
	if source == VersionSourceTurn {
		turns, err := s.loadTurnSnapshotsLocked(sessionID, dismissed)
		return turns[:min(len(turns), limit)], err
	}
	history, err := s.loadVersionHistory(limit)
	if err != nil {
		return nil, err
	}
	switch source {
	case "", "history":
		return history, nil
	case "all":
		turns, err := s.loadTurnSnapshotsLocked(sessionID, dismissed)
		if err != nil {
			return nil, err
		}
		combined := append(history, turns...)
		slices.SortStableFunc(combined, func(a, b VersionEntry) int {
			if c := strings.Compare(b.CreatedAt, a.CreatedAt); c != 0 {
				return c
			}
			return strings.Compare(b.ID, a.ID)
		})
		return combined[:min(len(combined), limit)], nil
	default:
		return slices.DeleteFunc(history, func(e VersionEntry) bool { return e.Source != source }), nil
	}
}

func (s *Service) DismissSnapshot(id string) (VersionEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return VersionEntry{}, ErrVersionClosed
	}
	entry, err := s.findVersion(id)
	if err != nil {
		return VersionEntry{}, err
	}
	dismissed := s.loadDismissedSet()
	key := entry.ID
	if entry.RunID != "" {
		key = entry.RunID
	}
	dismissed[key] = true
	if err := s.saveDismissedSet(dismissed); err != nil {
		return VersionEntry{}, err
	}
	entry.Dismissed = true
	return entry, nil
}

func scopedRefName(prefix, id, label string) (plumbing.ReferenceName, error) {
	clean := strings.TrimSpace(id)
	if clean == "" || strings.ContainsAny(clean, "/\\ \t\r\n:") || strings.Contains(clean, "..") {
		return "", fmt.Errorf("invalid %s %q", label, id)
	}
	return plumbing.ReferenceName(prefix + clean), nil
}

func turnRefName(runID string) (plumbing.ReferenceName, error) {
	return scopedRefName(turnRefPrefix, runID, "turn checkpoint id")
}

func inFlightRefName(pinID string) (plumbing.ReferenceName, error) {
	return scopedRefName(inFlightRefPrefix, pinID, "turn checkpoint pin id")
}

func snapshotRefName(orderKey int64, hash plumbing.Hash) plumbing.ReferenceName {
	return plumbing.ReferenceName(fmt.Sprintf("%s%020d-%s", snapshotRefPrefix, max(orderKey, 0), hash.String()))
}

func parseSnapshotRefOrder(refName string) (int64, bool) {
	suffix := strings.TrimPrefix(refName, snapshotRefPrefix)
	if suffix == refName {
		return 0, false
	}
	head, _, ok := strings.Cut(suffix, "-")
	if !ok {
		return 0, false
	}
	v, err := strconv.ParseInt(head, 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func (s *Service) BeginTurnCheckpoint(ctx context.Context, runID, sessionID string) (TurnCheckpointHandle, error) {
	if _, err := turnRefName(runID); err != nil {
		return TurnCheckpointHandle{}, err
	}
	cleanRunID := strings.TrimSpace(runID)
	pinRef, err := inFlightRefName(cleanRunID)
	if err != nil {
		return TurnCheckpointHandle{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return TurnCheckpointHandle{}, ErrVersionClosed
	}
	repo, err := s.openRepo(true)
	if err != nil {
		return TurnCheckpointHandle{}, err
	}
	handle := TurnCheckpointHandle{RunID: cleanRunID, SessionID: strings.TrimSpace(sessionID), PinID: cleanRunID}
	snapshot, err := s.scanWorkspace(ctx, repo.Storer)
	if err != nil {
		return TurnCheckpointHandle{}, err
	}
	var baseHash plumbing.Hash
	if currentHash, err := versionRefOrHead(repo, versionCurrentReference); err == nil {
		if baseline, err := commitFilesFromRepo(repo, currentHash.String()); err == nil && workspaceSnapshotMatchesBaseline(snapshot, baseline) {
			baseHash = currentHash
		}
	}
	if baseHash == plumbing.ZeroHash {
		msg, err := formatCommitMessage("Turn baseline", VersionSourceTurn, versionCommitMetadata{
			Schema: versionCommitMetadataSchemaV2, FileCount: len(snapshot.files), TotalBytes: snapshot.totalBytes,
			SessionID: handle.SessionID, RunID: handle.RunID,
		})
		if err != nil {
			return TurnCheckpointHandle{}, err
		}
		baseHash, err = writeSnapshotCommit(repo, snapshot, nil, msg, time.Now().UTC())
		if err != nil {
			return TurnCheckpointHandle{}, err
		}
	}
	if err := repo.Storer.SetReference(plumbing.NewHashReference(pinRef, baseHash)); err != nil {
		return TurnCheckpointHandle{}, err
	}
	if s.activePins == nil {
		s.activePins = map[string]plumbing.Hash{}
	}
	s.activePins[cleanRunID] = baseHash
	handle.BaseCommit = baseHash.String()
	return handle, nil
}

// CancelTurnCheckpoint releases the in-flight baseline pin for an aborted or
// unstarted turn so its temporary baseline commit can eventually be collected.
func (s *Service) CancelTurnCheckpoint(handle TurnCheckpointHandle) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrVersionClosed
	}
	repo, err := s.openRepo(false)
	if err != nil {
		s.releaseTurnPinLocked(nil, handle)
		return err
	}
	s.releaseTurnPinLocked(repo, handle)
	return nil
}

func (s *Service) releaseTurnPinLocked(repo *git.Repository, handle TurnCheckpointHandle) {
	pinID := strings.TrimSpace(handle.PinID)
	if pinID == "" {
		pinID = strings.TrimSpace(handle.RunID)
	}
	if pinID == "" {
		return
	}
	delete(s.activePins, pinID)
	if repo == nil {
		return
	}
	if pinRef, err := inFlightRefName(pinID); err == nil {
		_ = repo.Storer.RemoveReference(pinRef)
	}
}

func (s *Service) FinishTurnCheckpoint(ctx context.Context, handle TurnCheckpointHandle, agentTouchedPaths []string) (*VersionEntry, error) {
	refName, err := turnRefName(handle.RunID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(handle.BaseCommit) == "" {
		return nil, errors.New("turn checkpoint handle has empty base commit")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrVersionClosed
	}
	repo, err := s.openRepo(true)
	if err != nil {
		return nil, err
	}
	defer s.releaseTurnPinLocked(repo, handle)
	snapshot, err := s.scanWorkspace(ctx, repo.Storer)
	if err != nil {
		return nil, err
	}
	baseline, err := commitFilesFromRepo(repo, handle.BaseCommit)
	if err != nil {
		return nil, err
	}
	changes := diffFileStates(baseline, snapshot.byPath)
	if len(changes) == 0 {
		return nil, nil
	}
	fileStats, changedPaths := snapshotFileStats(repo, baseline, snapshot.byPath, changes)
	touched, now := dedupeSortedPaths(agentTouchedPaths), time.Now().UTC()
	meta := versionCommitMetadata{
		Schema: versionCommitMetadataSchemaV2, FileCount: len(snapshot.files), TotalBytes: snapshot.totalBytes,
		ChangedPaths: changedPaths, SessionID: strings.TrimSpace(handle.SessionID), RunID: strings.TrimSpace(handle.RunID),
		BaseID: strings.TrimSpace(handle.BaseCommit), AgentTouchedPaths: touched, Files: fileStats,
	}
	msg, err := formatCommitMessage(defaultSourceMessages[VersionSourceTurn], VersionSourceTurn, meta)
	if err != nil {
		return nil, err
	}
	headHash, err := writeSnapshotCommit(repo, snapshot, []plumbing.Hash{plumbing.NewHash(handle.BaseCommit)}, msg, now)
	if err != nil {
		return nil, err
	}
	if err := repo.Storer.SetReference(plumbing.NewHashReference(refName, headHash)); err != nil {
		return nil, err
	}
	if pruned := s.pruneTurnRefsLocked(repo, DefaultTurnSnapshotRetention); pruned > 0 {
		s.maybePruneLooseObjectsLocked(repo, pruned, nil)
	}
	return &VersionEntry{
		ID: headHash.String(), Message: defaultSourceMessages[VersionSourceTurn], CreatedAt: now.Format(time.RFC3339),
		Source: VersionSourceTurn, FileCount: len(snapshot.files), TotalBytes: snapshot.totalBytes,
		ChangedPaths: changedPaths, SessionID: meta.SessionID, RunID: meta.RunID, BaseID: meta.BaseID,
		AgentTouchedPaths: touched, Files: fileStats,
	}, nil
}

func (s *Service) UndoTurn(id string, paths []string, settings VersionAutoSettings) (VersionRestoreResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return VersionRestoreResult{}, ErrVersionClosed
	}
	entry, err := s.findVersion(id)
	if err != nil {
		return VersionRestoreResult{}, err
	}
	baseID := strings.TrimSpace(entry.BaseID)
	if baseID == "" {
		parentID, _, err := s.parentVersion(entry.ID)
		if err != nil || parentID == "" {
			return VersionRestoreResult{}, errors.New("turn snapshot has no base commit to restore")
		}
		baseID = parentID
	}
	if len(paths) == 0 {
		paths = entry.ChangedPaths
	}
	if len(paths) == 0 {
		return VersionRestoreResult{Message: "No changed files to restore", Target: entry, Version: &entry, RestoredPaths: []string{}, Scope: VersionRestoreScopePaths}, nil
	}
	return s.applyRestoreLocked(baseID, paths, settings, true)
}

// --- Commit lookup, trailers, and retention GC ---

func (s *Service) resolveCommit(id string) (*git.Repository, *object.Commit, error) {
	repo, err := s.openRepo(false)
	if err != nil {
		return nil, nil, err
	}
	clean := strings.TrimSpace(id)
	if repo == nil || clean == "" {
		return nil, nil, ErrVersionNotFound
	}
	var hash plumbing.Hash
	if refName, err := turnRefName(clean); err == nil {
		if ref, err := repo.Reference(refName, true); err == nil {
			hash = ref.Hash()
		}
	}
	if hash == plumbing.ZeroHash {
		if !plumbing.IsHash(clean) {
			return nil, nil, ErrVersionNotFound
		}
		hash = plumbing.NewHash(clean)
	}
	commit, err := repo.CommitObject(hash)
	if errors.Is(err, plumbing.ErrObjectNotFound) {
		return nil, nil, ErrVersionNotFound
	}
	return repo, commit, err
}

func versionRefOrHead(repo *git.Repository, name plumbing.ReferenceName) (plumbing.Hash, error) {
	if ref, err := repo.Reference(name, true); err == nil {
		return ref.Hash(), nil
	} else if !errors.Is(err, plumbing.ErrReferenceNotFound) {
		return plumbing.ZeroHash, err
	}
	head, err := repo.Head()
	if err != nil {
		return plumbing.ZeroHash, err
	}
	return head.Hash(), nil
}

func (s *Service) headCommit(refName plumbing.ReferenceName) (*git.Repository, *object.Commit, error) {
	repo, err := s.openRepo(false)
	if err != nil || repo == nil {
		return nil, nil, err
	}
	hash, err := versionRefOrHead(repo, refName)
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return repo, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	commit, err := repo.CommitObject(hash)
	return repo, commit, err
}

func walkFirstParents(repo *git.Repository, commit *object.Commit, fn func(*object.Commit) (bool, error)) error {
	for commit != nil {
		cont, err := fn(commit)
		if err != nil || !cont || len(commit.ParentHashes) == 0 {
			return err
		}
		if commit, err = repo.CommitObject(commit.ParentHashes[0]); err != nil {
			return err
		}
	}
	return nil
}

func eachTurnRef(repo *git.Repository, fn func(plumbing.ReferenceName, string, *object.Commit) error) error {
	refs, err := repo.References()
	if err != nil {
		return err
	}
	defer refs.Close()
	return refs.ForEach(func(ref *plumbing.Reference) error {
		name := string(ref.Name())
		if !strings.HasPrefix(name, turnRefPrefix) || ref.Type() != plumbing.HashReference {
			return nil
		}
		commit, _ := repo.CommitObject(ref.Hash())
		return fn(ref.Name(), strings.TrimPrefix(name, turnRefPrefix), commit)
	})
}

type snapshotRef struct {
	name     plumbing.ReferenceName
	orderKey int64
	hash     plumbing.Hash
}

func listSnapshotRefs(repo *git.Repository) ([]snapshotRef, error) {
	refs, err := repo.References()
	if err != nil {
		return nil, err
	}
	defer refs.Close()
	var out []snapshotRef
	err = refs.ForEach(func(ref *plumbing.Reference) error {
		if ref.Type() != plumbing.HashReference {
			return nil
		}
		if orderKey, ok := parseSnapshotRefOrder(string(ref.Name())); ok {
			out = append(out, snapshotRef{name: ref.Name(), orderKey: orderKey, hash: ref.Hash()})
		}
		return nil
	})
	return out, err
}

func sortSnapshotRefsDesc(snaps []snapshotRef) {
	slices.SortFunc(snaps, func(a, b snapshotRef) int {
		if a.orderKey != b.orderKey {
			if a.orderKey > b.orderKey {
				return -1
			}
			return 1
		}
		return strings.Compare(b.hash.String(), a.hash.String())
	})
}

// ensureLegacyHistoryPinnedLocked preserves pre-upgrade v0.9.0 linear history
// chains under refs/denova/legacy-history before refs/denova/history moves to a
// parentless snapshot commit, keeping existing commit SHA-1s intact and reachable.
func (s *Service) ensureLegacyHistoryPinnedLocked(repo *git.Repository) error {
	if _, err := repo.Reference(versionLegacyHistoryReference, true); err == nil {
		return nil
	} else if !errors.Is(err, plumbing.ErrReferenceNotFound) {
		return err
	}
	headHash, err := versionRefOrHead(repo, versionHistoryReference)
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	snaps, err := listSnapshotRefs(repo)
	if err != nil {
		return err
	}
	for _, snap := range snaps {
		if snap.hash == headHash {
			return nil
		}
	}
	return repo.Storer.SetReference(plumbing.NewHashReference(versionLegacyHistoryReference, headHash))
}

func (s *Service) nextSnapshotOrderKeyLocked(repo *git.Repository, now time.Time) int64 {
	next := max(now.UTC().UnixNano(), s.lastSnapshotOrder+1)
	if snaps, err := listSnapshotRefs(repo); err == nil {
		for _, snap := range snaps {
			if snap.orderKey >= next {
				next = snap.orderKey + 1
			}
		}
	}
	s.lastSnapshotOrder = next
	return next
}

func (s *Service) loadVersionHistory(limit int) ([]VersionEntry, error) {
	repo, err := s.openRepo(false)
	if err != nil || repo == nil {
		return []VersionEntry{}, err
	}
	return s.loadVersionHistoryLocked(repo, limit)
}

func (s *Service) loadVersionHistoryLocked(repo *git.Repository, limit int) ([]VersionEntry, error) {
	if repo == nil {
		return []VersionEntry{}, nil
	}
	snaps, err := listSnapshotRefs(repo)
	if err != nil {
		return nil, err
	}
	sortSnapshotRefsDesc(snaps)
	capHint := len(snaps)
	if limit > 0 && (capHint == 0 || limit < capHint) {
		capHint = limit
	}
	items := make([]VersionEntry, 0, capHint)
	seen := make(map[plumbing.Hash]bool, len(snaps))
	for _, snap := range snaps {
		if seen[snap.hash] {
			continue
		}
		c, err := repo.CommitObject(snap.hash)
		if err != nil {
			if errors.Is(err, plumbing.ErrObjectNotFound) {
				continue
			}
			return nil, err
		}
		entry, err := versionEntryFromCommit(c)
		if err != nil {
			return nil, err
		}
		seen[snap.hash] = true
		items = append(items, entry)
		if limit > 0 && len(items) >= limit {
			return items, nil
		}
	}
	var legacyHash plumbing.Hash
	if len(snaps) == 0 {
		legacyHash, err = versionRefOrHead(repo, versionHistoryReference)
	} else if ref, refErr := repo.Reference(versionLegacyHistoryReference, true); refErr == nil {
		legacyHash = ref.Hash()
	} else {
		err = refErr
	}
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return items, nil
	}
	if err != nil {
		return nil, err
	}
	legacyHead, err := repo.CommitObject(legacyHash)
	if err != nil {
		if errors.Is(err, plumbing.ErrObjectNotFound) {
			return items, nil
		}
		return nil, err
	}
	err = walkFirstParents(repo, legacyHead, func(c *object.Commit) (bool, error) {
		if seen[c.Hash] {
			return true, nil
		}
		entry, err := versionEntryFromCommit(c)
		if err != nil {
			return false, err
		}
		seen[c.Hash] = true
		items = append(items, entry)
		return limit <= 0 || len(items) < limit, nil
	})
	return items, err
}

func (s *Service) headVersion() (*VersionEntry, error) {
	_, commit, err := s.headCommit(versionCurrentReference)
	if err != nil || commit == nil {
		return nil, err
	}
	entry, err := versionEntryFromCommit(commit)
	return &entry, err
}

func (s *Service) findVersion(id string) (VersionEntry, error) {
	_, commit, err := s.resolveCommit(id)
	if err != nil {
		return VersionEntry{}, err
	}
	entry, err := versionEntryFromCommit(commit)
	if err != nil {
		return VersionEntry{}, err
	}
	dismissed := s.loadDismissedSet()
	entry.Dismissed = dismissed[entry.ID] || (entry.RunID != "" && dismissed[entry.RunID])
	return entry, nil
}

func versionEntryFromCommit(commit *object.Commit) (VersionEntry, error) {
	message, source, meta, hasMeta := parseVersionCommitMessage(commit.Message)
	if hasMeta {
		baseID := meta.BaseID
		if baseID == "" && len(commit.ParentHashes) > 0 {
			baseID = commit.ParentHashes[0].String()
		}
		return VersionEntry{
			ID: commit.Hash.String(), Message: message, CreatedAt: commit.Author.When.Format(time.RFC3339), Source: source,
			FileCount: meta.FileCount, TotalBytes: meta.TotalBytes, ChangedPaths: slices.Clone(meta.ChangedPaths),
			SessionID: meta.SessionID, RunID: meta.RunID, BaseID: baseID,
			AgentTouchedPaths: slices.Clone(meta.AgentTouchedPaths), Files: slices.Clone(meta.Files),
		}, nil
	}
	iter, err := commit.Files()
	if err != nil {
		return VersionEntry{}, err
	}
	var count int
	var totalBytes int64
	changedMap := map[string]bool{}
	if err := iter.ForEach(func(f *object.File) error { count++; totalBytes += f.Size; changedMap[f.Name] = true; return nil }); err != nil {
		return VersionEntry{}, err
	}
	if commit.NumParents() > 0 {
		parent, err := commit.Parent(0)
		if err != nil {
			return VersionEntry{}, err
		}
		pt, err := parent.Tree()
		if err != nil {
			return VersionEntry{}, err
		}
		ct, err := commit.Tree()
		if err != nil {
			return VersionEntry{}, err
		}
		changes, err := object.DiffTree(pt, ct)
		if err != nil {
			return VersionEntry{}, err
		}
		changedMap = map[string]bool{}
		for _, ch := range changes {
			if p := ch.To.Name; p != "" {
				changedMap[p] = true
			} else if ch.From.Name != "" {
				changedMap[ch.From.Name] = true
			}
		}
	}
	return VersionEntry{
		ID: commit.Hash.String(), Message: message, CreatedAt: commit.Author.When.Format(time.RFC3339), Source: source,
		FileCount: count, TotalBytes: totalBytes, ChangedPaths: slices.Sorted(maps.Keys(changedMap)),
	}, nil
}

func formatCommitMessage(message, source string, meta versionCommitMetadata) (string, error) {
	message, source = strings.TrimSpace(message), normalizeVersionSource(source)
	if message == "" {
		message = defaultSourceMessages[source]
	}
	encoded, err := json.Marshal(meta)
	if err != nil {
		return "", fmt.Errorf("encode version commit metadata: %w", err)
	}
	return message + "\n\n" + versionSourceTrailer + " " + source + "\n" + versionMetadataTrailer + " " + base64.RawURLEncoding.EncodeToString(encoded) + "\n", nil
}

func parseVersionCommitMessage(raw string) (string, string, versionCommitMetadata, bool) {
	lines, source, meta, hasMeta := strings.Split(strings.TrimSpace(raw), "\n"), VersionSourceManual, versionCommitMetadata{}, false
	for len(lines) > 0 {
		line := strings.TrimSpace(lines[len(lines)-1])
		switch {
		case line == "":
		case strings.HasPrefix(line, versionMetadataTrailer):
			if decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(strings.TrimPrefix(line, versionMetadataTrailer))); err == nil && json.Unmarshal(decoded, &meta) == nil && validVersionCommitMetadata(meta) {
				hasMeta = true
			}
		case strings.HasPrefix(line, versionSourceTrailer):
			source = normalizeVersionSource(strings.TrimPrefix(line, versionSourceTrailer))
		case strings.HasPrefix(line, legacyVersionSourceTrailer):
			source = normalizeVersionSource(strings.TrimPrefix(line, legacyVersionSourceTrailer))
		default:
			goto done
		}
		lines = lines[:len(lines)-1]
	}
done:
	msg := strings.TrimSpace(strings.Join(lines, "\n"))
	if msg == "" {
		msg = defaultSourceMessages[source]
	}
	return msg, source, meta, hasMeta
}

func validVersionCommitMetadata(m versionCommitMetadata) bool {
	if (m.Schema != versionCommitMetadataSchema && m.Schema != versionCommitMetadataSchemaV2) || m.FileCount < 0 || m.TotalBytes < 0 {
		return false
	}
	for _, ts := range []string{m.LastAutoAt, m.LastTimedAt} {
		if ts != "" {
			if _, err := time.Parse(time.RFC3339, ts); err != nil {
				return false
			}
		}
	}
	return true
}

func (s *Service) latestVersionTimes() (string, string, error) {
	repo, commit, err := s.headCommit(versionHistoryReference)
	if err != nil || commit == nil {
		return "", "", err
	}
	if _, _, meta, hasMeta := parseVersionCommitMessage(commit.Message); hasMeta {
		return meta.LastAutoAt, meta.LastTimedAt, nil
	}
	history, err := s.loadVersionHistoryLocked(repo, 0)
	if err != nil {
		return "", "", err
	}
	var lastAutoAt, lastTimedAt string
	for _, entry := range history {
		if entry.Source == VersionSourceTimer && lastTimedAt == "" {
			lastTimedAt = entry.CreatedAt
		}
		if (entry.Source == VersionSourceTimer || entry.Source == VersionSourceAgent) && lastAutoAt == "" {
			lastAutoAt = entry.CreatedAt
		}
		if lastAutoAt != "" && lastTimedAt != "" {
			break
		}
	}
	return lastAutoAt, lastTimedAt, nil
}

func (s *Service) loadTurnSnapshotsLocked(sessionID string, dismissed map[string]bool) ([]VersionEntry, error) {
	repo, err := s.openRepo(false)
	if err != nil || repo == nil {
		return []VersionEntry{}, err
	}
	items := []VersionEntry{}
	err = eachTurnRef(repo, func(_ plumbing.ReferenceName, runID string, commit *object.Commit) error {
		if commit == nil {
			return nil
		}
		entry, err := versionEntryFromCommit(commit)
		if err != nil {
			return nil
		}
		if entry.RunID == "" {
			entry.RunID = runID
		}
		if sessionID != "" && entry.SessionID != sessionID {
			return nil
		}
		entry.Dismissed = dismissed[entry.RunID] || dismissed[entry.ID]
		items = append(items, entry)
		return nil
	})
	slices.SortStableFunc(items, func(a, b VersionEntry) int {
		if c := strings.Compare(b.CreatedAt, a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(b.RunID, a.RunID)
	})
	return items, err
}

func (s *Service) dismissedPath() string {
	return filepath.Join(filepath.Dir(s.repository), "dismissed.json")
}

func (s *Service) loadDismissedSet() map[string]bool {
	out := map[string]bool{}
	var ids []string
	if data, err := os.ReadFile(s.dismissedPath()); err == nil && json.Unmarshal(data, &ids) == nil {
		for _, id := range ids {
			if strings.TrimSpace(id) != "" {
				out[id] = true
			}
		}
	}
	return out
}

func (s *Service) saveDismissedSet(set map[string]bool) error {
	ids := make([]string, 0, len(set))
	for id, ok := range set {
		if ok && strings.TrimSpace(id) != "" {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return writeAtomicJSON(s.dismissedPath(), ids)
}

func (s *Service) pruneTurnRefsLocked(repo *git.Repository, retention int) int {
	if retention <= 0 {
		return 0
	}
	type item struct {
		name      plumbing.ReferenceName
		runID     string
		createdAt int64
	}
	var list []item
	_ = eachTurnRef(repo, func(name plumbing.ReferenceName, runID string, c *object.Commit) error {
		var ts int64
		if c != nil {
			ts = c.Author.When.UnixNano()
		}
		list = append(list, item{name, runID, ts})
		return nil
	})
	if len(list) <= retention {
		return 0
	}
	slices.SortFunc(list, func(a, b item) int {
		if a.createdAt != b.createdAt {
			if a.createdAt > b.createdAt {
				return -1
			}
			return 1
		}
		return strings.Compare(b.runID, a.runID)
	})
	pruned, dismissed, dirty := 0, s.loadDismissedSet(), false
	for _, it := range list[retention:] {
		if repo.Storer.RemoveReference(it.name) == nil {
			pruned++
			if dismissed[it.runID] {
				delete(dismissed, it.runID)
				dirty = true
			}
		}
	}
	if dirty {
		_ = s.saveDismissedSet(dismissed)
	}
	return pruned
}

// pruneExpiredAutoSnapshotsLocked drops expired automatic snapshot references
// beyond settings.Retention without rewriting any surviving commit SHA-1.
func (s *Service) pruneExpiredAutoSnapshotsLocked(repo *git.Repository, settings VersionAutoSettings) int {
	if settings.Retention <= 0 {
		return 0
	}
	snaps, err := listSnapshotRefs(repo)
	if err != nil || len(snaps) <= settings.Retention {
		return 0
	}
	sortSnapshotRefsDesc(snaps)
	currentHash, _ := versionRefOrHead(repo, versionCurrentReference)
	keptAuto, pruned := 0, 0
	dismissed, dirty := s.loadDismissedSet(), false
	for _, snap := range snaps {
		c, err := repo.CommitObject(snap.hash)
		if err != nil {
			continue
		}
		if _, src, _, _ := parseVersionCommitMessage(c.Message); src == VersionSourceManual {
			continue
		}
		if snap.hash == currentHash || keptAuto < settings.Retention {
			keptAuto++
			continue
		}
		if repo.Storer.RemoveReference(snap.name) == nil {
			pruned++
			if dismissed[snap.hash.String()] {
				delete(dismissed, snap.hash.String())
				dirty = true
			}
		}
	}
	if dirty {
		_ = s.saveDismissedSet(dismissed)
	}
	return pruned
}

func (s *Service) maybePruneLooseObjectsLocked(repo *git.Repository, prunedRefs int, protected []plumbing.Hash) {
	if prunedRefs <= 0 {
		return
	}
	s.pendingPruned += prunedRefs
	threshold := s.gcBatchThreshold
	if threshold <= 0 {
		threshold = 1
	}
	if s.pendingPruned < threshold {
		return
	}
	if s.gcCooldown > 0 && !s.lastGCAt.IsZero() && time.Since(s.lastGCAt) < s.gcCooldown {
		return
	}
	removed := s.pruneUnreachableLooseObjectsLocked(repo, protected)
	s.lastGCAt = time.Now()
	if removed > 0 {
		s.cachedRepo = nil
		s.pendingPruned = 0
		slog.Info("[versions] pruned expired snapshot objects", "repository", s.repository, "removed_objects", removed)
	} else if s.pendingPruned > threshold {
		// Retain threshold eligibility so objects held by the grace window are
		// swept once the cooldown elapses after they age out.
		s.pendingPruned = threshold
	}
}

func (s *Service) sweepStaleInFlightRefsLocked(repo *git.Repository) {
	if s.inFlightRefMaxAge <= 0 {
		return
	}
	refs, err := repo.References()
	if err != nil {
		return
	}
	var stale []plumbing.ReferenceName
	_ = refs.ForEach(func(ref *plumbing.Reference) error {
		name := string(ref.Name())
		if !strings.HasPrefix(name, inFlightRefPrefix) || ref.Type() != plumbing.HashReference {
			return nil
		}
		pinID := strings.TrimPrefix(name, inFlightRefPrefix)
		if _, active := s.activePins[pinID]; active {
			return nil
		}
		refPath := filepath.Join(s.repository, filepath.FromSlash(name))
		if info, err := os.Stat(refPath); err == nil && time.Since(info.ModTime()) >= s.inFlightRefMaxAge {
			stale = append(stale, ref.Name())
		}
		return nil
	})
	refs.Close()
	for _, refName := range stale {
		_ = repo.Storer.RemoveReference(refName)
	}
}

func (s *Service) pruneUnreachableLooseObjectsLocked(repo *git.Repository, protected []plumbing.Hash) int {
	s.sweepStaleInFlightRefsLocked(repo)
	reachable := map[plumbing.Hash]bool{}
	var queue []plumbing.Hash
	refs, err := repo.References()
	if err != nil {
		return 0
	}
	_ = refs.ForEach(func(ref *plumbing.Reference) error {
		if ref.Type() == plumbing.HashReference {
			queue = append(queue, ref.Hash())
		}
		return nil
	})
	refs.Close()
	for _, h := range s.activePins {
		if h != plumbing.ZeroHash {
			queue = append(queue, h)
		}
	}
	for _, h := range protected {
		if h != plumbing.ZeroHash {
			queue = append(queue, h)
		}
	}
	var markTree func(plumbing.Hash)
	markTree = func(h plumbing.Hash) {
		if reachable[h] {
			return
		}
		reachable[h] = true
		if tree, err := repo.TreeObject(h); err == nil {
			for _, e := range tree.Entries {
				if e.Mode.IsFile() {
					reachable[e.Hash] = true
				} else {
					markTree(e.Hash)
				}
			}
		}
	}
	for len(queue) > 0 {
		h := queue[0]
		queue = queue[1:]
		if reachable[h] {
			continue
		}
		reachable[h] = true
		if c, err := repo.CommitObject(h); err == nil {
			markTree(c.TreeHash)
			queue = append(queue, c.ParentHashes...)
		}
	}
	objectsDir := filepath.Join(s.repository, "objects")
	fanouts, err := os.ReadDir(objectsDir)
	if err != nil {
		return 0
	}
	removed := 0
	grace := s.looseObjectGrace
	for _, f := range fanouts {
		if !f.IsDir() || len(f.Name()) != 2 || f.Name() == "info" || f.Name() == "pack" {
			continue
		}
		sub := filepath.Join(objectsDir, f.Name())
		entries, _ := os.ReadDir(sub)
		for _, e := range entries {
			hex := f.Name() + e.Name()
			if e.IsDir() || len(e.Name()) != 38 || !plumbing.IsHash(hex) || reachable[plumbing.NewHash(hex)] {
				continue
			}
			if grace > 0 {
				info, err := e.Info()
				if err != nil || time.Since(info.ModTime()) < grace {
					continue
				}
			}
			if os.Remove(filepath.Join(sub, e.Name())) == nil {
				removed++
			}
		}
	}
	return removed
}

func normalizeVersionSource(source string) string {
	if s := strings.TrimSpace(source); defaultSourceMessages[s] != "" {
		return s
	}
	return VersionSourceManual
}

func clampLimit(limit, def int) int {
	if limit <= 0 {
		return def
	}
	return min(limit, 200)
}

func dedupeSortedPaths(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	seen, out := make(map[string]bool, len(paths)), make([]string, 0, len(paths))
	for _, p := range paths {
		if clean := strings.TrimSpace(strings.ReplaceAll(p, "\\", "/")); clean != "" && !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
	}
	slices.Sort(out)
	return out
}
