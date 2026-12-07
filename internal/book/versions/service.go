package versions

import (
	"context"
	"sync"
	"time"
)

const defaultAutoVersionIdleDelay = 30 * time.Second

// SnapshotGuard wraps read-only workspace collection (e.g. workspacefs.WithReadLock)
// so background timed snapshots do not observe torn mid-write state.
type SnapshotGuard func(ctx context.Context, action func() error) error

// Service manages one Project's unified local go-git snapshot repository
// (manual/timer/backup versions and per-turn Agent checkpoints).
type Service struct {
	workspace     string
	repository    string
	snapshotGuard SnapshotGuard
	mu            sync.Mutex

	autoMu               sync.Mutex
	autoTimer            *time.Timer
	autoGeneration       uint64
	autoRunning          bool
	autoClosed           bool
	autoSettings         VersionAutoSettings
	autoVersionIdleDelay time.Duration
}

// NewService binds visible Project content to a Project-owned repository. The
// repository must live outside the content directory so history follows stable
// Project identity across directory relinks and never occupies user .git.
func NewService(workspace, repository string) *Service {
	return &Service{
		workspace:            workspace,
		repository:           repository,
		autoVersionIdleDelay: defaultAutoVersionIdleDelay,
	}
}

// SetSnapshotGuard attaches a read-lock callback used by background timed snapshots.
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
