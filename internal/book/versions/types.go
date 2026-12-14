package versions

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/go-git/go-git/v5/plumbing/filemode"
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
)

type VersionDiffComparison string

const (
	VersionDiffComparisonWorkspace VersionDiffComparison = "workspace"
	VersionDiffComparisonParent    VersionDiffComparison = "parent"
	VersionDiffComparisonRange     VersionDiffComparison = "range"
)

var (
	ErrVersionNotFound = errors.New("version not found")
	ErrVersionClean    = errors.New("workspace has no changes to save")
)

type SnapshotGuard func(ctx context.Context, action func() error) error

type Service struct {
	workspace, repository string
	snapshotGuard         SnapshotGuard
	mu                    sync.Mutex

	autoMu               sync.Mutex
	autoTimer            *time.Timer
	autoGeneration       uint64
	autoRunning          bool
	autoClosed           bool
	autoSettings         VersionAutoSettings
	autoVersionIdleDelay time.Duration
}

func NewService(workspace, repository string) *Service {
	return &Service{workspace: workspace, repository: repository, autoVersionIdleDelay: defaultAutoVersionIdleDelay}
}

func (s *Service) SetSnapshotGuard(guard SnapshotGuard) {
	if s == nil {
		return
	}
	s.autoMu.Lock()
	s.snapshotGuard = guard
	s.autoMu.Unlock()
}

func (s *Service) runWithSnapshotGuard(ctx context.Context, action func() error) error {
	s.autoMu.Lock()
	guard := s.snapshotGuard
	s.autoMu.Unlock()
	if guard == nil {
		return action()
	}
	return guard(ctx, action)
}

func DefaultAutoSettings() VersionAutoSettings {
	return VersionAutoSettings{
		TimedEnabled:         true,
		TimedIntervalMinutes: DefaultTimedVersionIntervalMinutes,
		Retention:            DefaultAutoVersionRetention,
	}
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
	Chars           int
	Text            bool
	Mode            filemode.FileMode
	ModifiedAt      time.Time
}

type workspaceSnapshot struct {
	files      []versionFileData
	byPath     map[string]versionFileData
	totalBytes int64
}
