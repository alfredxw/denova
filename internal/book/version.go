package book

import "denova/internal/book/versions"

const (
	DefaultTimedVersionIntervalMinutes = versions.DefaultTimedVersionIntervalMinutes
	DefaultAutoVersionRetention        = versions.DefaultAutoVersionRetention
	DefaultTurnSnapshotRetention       = versions.DefaultTurnSnapshotRetention
	MaxVersionFileBytes                = versions.MaxVersionFileBytes
)

const (
	VersionSourceManual         = versions.VersionSourceManual
	VersionSourceTimer          = versions.VersionSourceTimer
	VersionSourceAgent          = versions.VersionSourceAgent
	VersionSourceRollbackBackup = versions.VersionSourceRollbackBackup
	VersionSourceTurn           = versions.VersionSourceTurn
)

const (
	VersionRestoreScopeWorkspace = versions.VersionRestoreScopeWorkspace
	VersionRestoreScopePaths     = versions.VersionRestoreScopePaths
)

const (
	VersionDiffComparisonWorkspace = versions.VersionDiffComparisonWorkspace
	VersionDiffComparisonParent    = versions.VersionDiffComparisonParent
	VersionDiffComparisonRange     = versions.VersionDiffComparisonRange
)

var (
	ErrVersionNotFound = versions.ErrVersionNotFound
	ErrVersionClean    = versions.ErrVersionClean
)

type SnapshotFileStat = versions.SnapshotFileStat
type SnapshotFilter = versions.SnapshotFilter
type TurnCheckpointHandle = versions.TurnCheckpointHandle
type VersionEntry = versions.VersionEntry
type VersionStatus = versions.VersionStatus
type VersionAutoInfo = versions.VersionAutoInfo
type VersionChange = versions.VersionChange
type VersionCommandResult = versions.VersionCommandResult
type VersionRestorePlan = versions.VersionRestorePlan
type VersionRestoreResult = versions.VersionRestoreResult
type VersionRestoreChange = versions.VersionRestoreChange
type VersionDiffComparison = versions.VersionDiffComparison
type VersionDiff = versions.VersionDiff
type VersionFileDiff = versions.VersionFileDiff
type VersionDiffOptions = versions.VersionDiffOptions
type VersionAutoSettings = versions.VersionAutoSettings
type VersionAutoResult = versions.VersionAutoResult
type VersionService = versions.Service

func NewVersionService(workspace, repository string) *VersionService {
	return versions.NewService(workspace, repository)
}

func DefaultVersionAutoSettings() VersionAutoSettings {
	return versions.DefaultAutoSettings()
}
