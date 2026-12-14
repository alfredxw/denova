package versions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

func (s *Service) MaybeCreateTimed(settings VersionAutoSettings) (VersionAutoResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	settings = normalizeVersionAutoSettings(settings)
	if !settings.TimedEnabled {
		return VersionAutoResult{Skipped: true, Reason: "automatic versions are disabled"}, nil
	}
	_, lastTimedAt, err := s.latestVersionTimes()
	if err != nil {
		return VersionAutoResult{}, err
	}
	if retry := timedVersionRetryAfterTimestamp(lastTimedAt, settings.TimedIntervalMinutes, time.Now()); retry > 0 {
		return VersionAutoResult{Skipped: true, Reason: "minimum automatic version interval not elapsed", RetryAfter: retry}, nil
	}
	result, err := s.createLocked(fmt.Sprintf("Automatic version: %s", time.Now().Format("2006-01-02 15:04")), VersionSourceTimer, settings)
	if errors.Is(err, ErrVersionClean) {
		return VersionAutoResult{Skipped: true, Reason: "workspace has no changes"}, nil
	}
	if err != nil {
		return VersionAutoResult{}, err
	}
	return VersionAutoResult{Version: result.Version}, nil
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

func timedVersionRetryAfterTimestamp(createdAt string, intervalMinutes int, now time.Time) time.Duration {
	if createdAt == "" {
		return 0
	}
	if intervalMinutes <= 0 {
		intervalMinutes = DefaultTimedVersionIntervalMinutes
	}
	t, err := time.Parse(time.RFC3339, createdAt)
	if err != nil {
		return 0
	}
	return max(0, time.Duration(intervalMinutes)*time.Minute-now.Sub(t))
}

func (s *Service) ScheduleAutoVersion(settings VersionAutoSettings) {
	settings = normalizeVersionAutoSettings(settings)
	s.autoMu.Lock()
	defer s.autoMu.Unlock()
	if s.autoClosed {
		return
	}
	s.autoGeneration++
	s.autoSettings = settings
	if !settings.TimedEnabled {
		s.stopAutoTimerLocked()
		return
	}
	if !s.autoRunning {
		s.resetAutoTimerLocked(s.autoVersionIdleDelay, s.autoGeneration)
	}
}

func (s *Service) ConfigureAutoVersion(settings VersionAutoSettings) {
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
	if s.autoTimer != nil || s.autoRunning {
		s.autoGeneration++
		if !s.autoRunning {
			s.resetAutoTimerLocked(s.autoVersionIdleDelay, s.autoGeneration)
		}
	}
}

func (s *Service) Close() {
	s.autoMu.Lock()
	defer s.autoMu.Unlock()
	s.autoClosed = true
	s.autoGeneration++
	s.stopAutoTimerLocked()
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
	settings := s.autoSettings
	s.autoMu.Unlock()

	var result VersionAutoResult
	err := s.runWithSnapshotGuard(context.Background(), func() error {
		var createErr error
		result, createErr = s.MaybeCreateTimed(settings)
		return createErr
	})
	switch {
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
