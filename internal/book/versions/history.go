package versions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

const (
	versionSourceTrailer          = "Denova-Source:"
	legacyVersionSourceTrailer    = "Nova-Source:"
	versionMetadataTrailer        = "Denova-Metadata:"
	versionCommitMetadataSchema   = 1
	versionCommitMetadataSchemaV2 = 2
	turnRefPrefix                 = "refs/denova/turns/"
)

var (
	versionHistoryReference = plumbing.ReferenceName("refs/denova/history")
	versionCurrentReference = plumbing.ReferenceName("refs/denova/current")
)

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

func (s *Service) Create(message, source string, settings VersionAutoSettings) (VersionCommandResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.createLocked(message, source, settings)
}

func (s *Service) createLocked(message, source string, settings VersionAutoSettings) (VersionCommandResult, error) {
	source, message = normalizeVersionSource(source), strings.TrimSpace(message)
	if message == "" {
		message = defaultVersionMessage(source)
	}
	repo, err := s.openVersionRepo()
	if err != nil {
		return VersionCommandResult{}, err
	}
	snapshot, err := s.collectWorkspaceSnapshot(repo.Storer)
	if err != nil {
		return VersionCommandResult{}, err
	}
	current, err := s.headVersion()
	if err != nil {
		return VersionCommandResult{}, err
	}
	changes := make([]VersionChange, 0, len(snapshot.files))
	if current != nil {
		if changes, err = s.diffChangesFromSnapshot(snapshot, current.ID); err != nil {
			return VersionCommandResult{}, err
		}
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
	changedPaths := make([]string, 0, len(changes))
	for _, c := range changes {
		changedPaths = append(changedPaths, c.Path)
	}
	sort.Strings(changedPaths)
	meta := versionCommitMetadata{
		Schema: versionCommitMetadataSchema, FileCount: len(snapshot.files), TotalBytes: snapshot.totalBytes,
		ChangedPaths: changedPaths, LastAutoAt: strings.TrimSpace(lastAutoAt), LastTimedAt: strings.TrimSpace(lastTimedAt),
	}
	hash, err := s.commitWorkspaceSnapshot(repo, snapshot, message, source, meta, now)
	if err != nil {
		return VersionCommandResult{}, err
	}
	settings = normalizeVersionAutoSettings(settings)
	if source != VersionSourceManual {
		s.enforceHistoryRetentionLocked(repo, settings)
	}
	version := VersionEntry{ID: hash.String(), Message: message, CreatedAt: now.Format(time.RFC3339), Source: source, FileCount: len(snapshot.files), TotalBytes: snapshot.totalBytes, ChangedPaths: changedPaths}
	status := VersionStatus{HasVersions: true, Clean: true, Changes: []VersionChange{}, Latest: &version, Auto: VersionAutoInfo{TimedEnabled: settings.TimedEnabled, TimedIntervalMinutes: settings.TimedIntervalMinutes, Retention: settings.Retention, LastAutoAt: lastAutoAt}}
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
	current, err := s.headVersion()
	if err != nil {
		return VersionStatus{}, err
	}
	baseline := map[string]versionFileData{}
	if current != nil {
		if baseline, err = s.commitFileIndex(current.ID); err != nil {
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
	if limit <= 0 {
		limit = 30
	} else if limit > 200 {
		limit = 200
	}
	return s.loadVersionHistory(limit)
}

func (s *Service) ListSnapshots(filter SnapshotFilter) ([]VersionEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	source, sessionID := strings.TrimSpace(filter.Source), strings.TrimSpace(filter.SessionID)
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	} else if limit > 200 {
		limit = 200
	}
	dismissed := s.loadDismissedSet()
	if source == VersionSourceTurn {
		turns, err := s.loadTurnSnapshotsLocked(sessionID, dismissed)
		if err != nil {
			return nil, err
		}
		return turns[:min(len(turns), limit)], nil
	}
	history, err := s.loadVersionHistory(limit)
	if err != nil {
		return nil, err
	}
	if source == "all" {
		turns, err := s.loadTurnSnapshotsLocked(sessionID, dismissed)
		if err != nil {
			return nil, err
		}
		combined := append(history, turns...)
		sort.SliceStable(combined, func(i, j int) bool {
			if combined[i].CreatedAt == combined[j].CreatedAt {
				return combined[i].ID > combined[j].ID
			}
			return combined[i].CreatedAt > combined[j].CreatedAt
		})
		return combined[:min(len(combined), limit)], nil
	}
	if source == "" || source == "history" {
		return history, nil
	}
	filtered := make([]VersionEntry, 0, len(history))
	for _, entry := range history {
		if entry.Source == source {
			filtered = append(filtered, entry)
		}
	}
	return filtered, nil
}

func (s *Service) DismissSnapshot(id string) (VersionEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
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

// --- Turn checkpoints ---

func turnRefName(runID string) (plumbing.ReferenceName, error) {
	clean := strings.TrimSpace(runID)
	if clean == "" || strings.ContainsAny(clean, "/\\ \t\r\n:") || strings.Contains(clean, "..") {
		return "", fmt.Errorf("invalid turn checkpoint id %q", runID)
	}
	return plumbing.ReferenceName(turnRefPrefix + clean), nil
}

func (s *Service) BeginTurnCheckpoint(ctx context.Context, runID, sessionID string) (TurnCheckpointHandle, error) {
	if _, err := turnRefName(runID); err != nil {
		return TurnCheckpointHandle{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	repo, err := s.openVersionRepo()
	if err != nil {
		return TurnCheckpointHandle{}, err
	}
	handle := TurnCheckpointHandle{RunID: strings.TrimSpace(runID), SessionID: strings.TrimSpace(sessionID)}
	if currentHash, err := versionCurrentHeadHash(repo); err == nil {
		if baseline, err := s.commitFileIndex(currentHash.String()); err == nil {
			if changes, err := s.statusChanges(ctx, baseline); err == nil && len(changes) == 0 {
				handle.BaseCommit = currentHash.String()
				return handle, nil
			}
		}
	}
	snapshot, err := s.collectWorkspaceSnapshotCtx(ctx, repo.Storer)
	if err != nil {
		return TurnCheckpointHandle{}, err
	}
	msg, err := formatCommitMessage("Turn baseline", VersionSourceTurn, versionCommitMetadata{
		Schema: versionCommitMetadataSchemaV2, FileCount: len(snapshot.files), TotalBytes: snapshot.totalBytes,
		SessionID: handle.SessionID, RunID: handle.RunID,
	})
	if err != nil {
		return TurnCheckpointHandle{}, err
	}
	baseHash, err := writeSnapshotCommit(repo, snapshot, nil, msg, time.Now().UTC())
	if err != nil {
		return TurnCheckpointHandle{}, err
	}
	handle.BaseCommit = baseHash.String()
	return handle, nil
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
	repo, err := s.openVersionRepo()
	if err != nil {
		return nil, err
	}
	snapshot, err := s.collectWorkspaceSnapshotCtx(ctx, repo.Storer)
	if err != nil {
		return nil, err
	}
	baseline, err := s.commitFileIndex(handle.BaseCommit)
	if err != nil {
		return nil, err
	}
	changes := diffFileStates(baseline, snapshot.byPath)
	if len(changes) == 0 {
		return nil, nil
	}
	fileStats, changedPaths, err := s.snapshotFileStats(baseline, snapshot.byPath, changes)
	if err != nil {
		return nil, err
	}
	touched, now := dedupeSortedPaths(agentTouchedPaths), time.Now().UTC()
	meta := versionCommitMetadata{
		Schema: versionCommitMetadataSchemaV2, FileCount: len(snapshot.files), TotalBytes: snapshot.totalBytes,
		ChangedPaths: changedPaths, SessionID: strings.TrimSpace(handle.SessionID), RunID: strings.TrimSpace(handle.RunID),
		BaseID: strings.TrimSpace(handle.BaseCommit), AgentTouchedPaths: touched, Files: fileStats,
	}
	msg, err := formatCommitMessage(defaultVersionMessage(VersionSourceTurn), VersionSourceTurn, meta)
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
	if s.pruneTurnRefsLocked(repo, DefaultTurnSnapshotRetention) > 0 {
		_ = pruneUnreachableLooseObjects(repo, s.repository)
	}
	return &VersionEntry{
		ID: headHash.String(), Message: defaultVersionMessage(VersionSourceTurn), CreatedAt: now.Format(time.RFC3339),
		Source: VersionSourceTurn, FileCount: len(snapshot.files), TotalBytes: snapshot.totalBytes,
		ChangedPaths: changedPaths, SessionID: meta.SessionID, RunID: meta.RunID, BaseID: meta.BaseID,
		AgentTouchedPaths: touched, Files: fileStats,
	}, nil
}

func (s *Service) UndoTurn(id string, paths []string, settings VersionAutoSettings) (VersionRestoreResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, err := s.findVersion(id)
	if err != nil {
		return VersionRestoreResult{}, err
	}
	baseID := strings.TrimSpace(entry.BaseID)
	if baseID == "" {
		if parentID, _, err := s.parentVersion(entry.ID); err != nil || parentID == "" {
			return VersionRestoreResult{}, errors.New("turn snapshot has no base commit to restore")
		} else {
			baseID = parentID
		}
	}
	targetPaths := paths
	if len(targetPaths) == 0 {
		targetPaths = entry.ChangedPaths
	}
	if len(targetPaths) == 0 {
		return VersionRestoreResult{Message: "No changed files to restore", Target: entry, Version: &entry, RestoredPaths: []string{}, Scope: VersionRestoreScopePaths}, nil
	}
	return s.restorePlanner().applyLocked(baseID, targetPaths, settings, true)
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
	sort.Strings(out)
	return out
}

// --- Commit lookup, trailers, and retention GC ---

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

func versionHistoryHeadHash(repo *git.Repository) (plumbing.Hash, error) {
	return versionRefOrHead(repo, versionHistoryReference)
}
func versionCurrentHeadHash(repo *git.Repository) (plumbing.Hash, error) {
	return versionRefOrHead(repo, versionCurrentReference)
}

func (s *Service) loadVersionHistory(limit int) ([]VersionEntry, error) {
	repo, err := s.openExistingVersionRepo()
	if err != nil || repo == nil {
		return []VersionEntry{}, err
	}
	hash, err := versionHistoryHeadHash(repo)
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return []VersionEntry{}, nil
	}
	if err != nil {
		return nil, err
	}
	commit, err := repo.CommitObject(hash)
	if err != nil {
		return nil, err
	}
	items := make([]VersionEntry, 0, limit)
	for commit != nil && (limit <= 0 || len(items) < limit) {
		entry, err := versionEntryFromCommit(commit)
		if err != nil {
			return nil, err
		}
		items = append(items, entry)
		if len(commit.ParentHashes) == 0 || (limit > 0 && len(items) >= limit) {
			break
		}
		if commit, err = repo.CommitObject(commit.ParentHashes[0]); err != nil {
			return nil, err
		}
	}
	return items, nil
}

func (s *Service) headVersion() (*VersionEntry, error) {
	repo, err := s.openExistingVersionRepo()
	if err != nil || repo == nil {
		return nil, err
	}
	hash, err := versionCurrentHeadHash(repo)
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	commit, err := repo.CommitObject(hash)
	if err != nil {
		return nil, err
	}
	entry, err := versionEntryFromCommit(commit)
	return &entry, err
}

func (s *Service) findVersion(id string) (VersionEntry, error) {
	repo, err := s.openExistingVersionRepo()
	if err != nil {
		return VersionEntry{}, err
	}
	if repo == nil {
		return VersionEntry{}, ErrVersionNotFound
	}
	hash, err := s.resolveSnapshotHash(repo, id)
	if err != nil {
		return VersionEntry{}, err
	}
	commit, err := repo.CommitObject(hash)
	if err != nil {
		if errors.Is(err, plumbing.ErrObjectNotFound) {
			return VersionEntry{}, ErrVersionNotFound
		}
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
			FileCount: meta.FileCount, TotalBytes: meta.TotalBytes, ChangedPaths: append([]string(nil), meta.ChangedPaths...),
			SessionID: meta.SessionID, RunID: meta.RunID, BaseID: baseID,
			AgentTouchedPaths: append([]string(nil), meta.AgentTouchedPaths...), Files: append([]SnapshotFileStat(nil), meta.Files...),
		}, nil
	}
	iter, err := commit.Files()
	if err != nil {
		return VersionEntry{}, err
	}
	var count int
	var totalBytes int64
	allFiles := map[string]bool{}
	if err := iter.ForEach(func(f *object.File) error { count++; totalBytes += f.Size; allFiles[f.Name] = true; return nil }); err != nil {
		return VersionEntry{}, err
	}
	changedMap := allFiles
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
			if name := ch.To.Name; name != "" {
				changedMap[name] = true
			} else if ch.From.Name != "" {
				changedMap[ch.From.Name] = true
			}
		}
	}
	paths := make([]string, 0, len(changedMap))
	for p := range changedMap {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return VersionEntry{ID: commit.Hash.String(), Message: message, CreatedAt: commit.Author.When.Format(time.RFC3339), Source: source, FileCount: count, TotalBytes: totalBytes, ChangedPaths: paths}, nil
}

func formatCommitMessage(message, source string, meta versionCommitMetadata) (string, error) {
	message, source = strings.TrimSpace(message), normalizeVersionSource(source)
	if message == "" {
		message = defaultVersionMessage(source)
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
		msg = defaultVersionMessage(source)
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
	repo, err := s.openExistingVersionRepo()
	if err != nil || repo == nil {
		return "", "", err
	}
	hash, err := versionHistoryHeadHash(repo)
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	commit, err := repo.CommitObject(hash)
	if err != nil {
		return "", "", err
	}
	var lastAutoAt, lastTimedAt string
	for commit != nil {
		_, source, meta, hasMeta := parseVersionCommitMessage(commit.Message)
		if hasMeta {
			return meta.LastAutoAt, meta.LastTimedAt, nil
		}
		createdAt := commit.Author.When.Format(time.RFC3339)
		if source == VersionSourceTimer && lastTimedAt == "" {
			lastTimedAt = createdAt
		}
		if (source == VersionSourceTimer || source == VersionSourceAgent) && lastAutoAt == "" {
			lastAutoAt = createdAt
		}
		if (lastAutoAt != "" && lastTimedAt != "") || len(commit.ParentHashes) == 0 {
			return lastAutoAt, lastTimedAt, nil
		}
		if commit, err = repo.CommitObject(commit.ParentHashes[0]); err != nil {
			return "", "", err
		}
	}
	return lastAutoAt, lastTimedAt, nil
}

func normalizeVersionSource(source string) string {
	switch s := strings.TrimSpace(source); s {
	case VersionSourceTimer, VersionSourceAgent, VersionSourceRollbackBackup, VersionSourceTurn:
		return s
	default:
		return VersionSourceManual
	}
}

func defaultVersionMessage(source string) string {
	switch source {
	case VersionSourceTimer:
		return "Automatic version"
	case VersionSourceAgent:
		return "Agent auto-save"
	case VersionSourceRollbackBackup:
		return "Pre-restore backup"
	case VersionSourceTurn:
		return "Agent turn checkpoint"
	default:
		return "Manual version"
	}
}

func (s *Service) loadTurnSnapshotsLocked(sessionID string, dismissed map[string]bool) ([]VersionEntry, error) {
	repo, err := s.openExistingVersionRepo()
	if err != nil || repo == nil {
		return []VersionEntry{}, err
	}
	refs, err := repo.References()
	if err != nil {
		return nil, err
	}
	defer refs.Close()
	items := []VersionEntry{}
	err = refs.ForEach(func(ref *plumbing.Reference) error {
		name := string(ref.Name())
		if !strings.HasPrefix(name, turnRefPrefix) || ref.Type() != plumbing.HashReference {
			return nil
		}
		commit, err := repo.CommitObject(ref.Hash())
		if err != nil {
			return nil
		}
		entry, err := versionEntryFromCommit(commit)
		if err != nil {
			return nil
		}
		if entry.RunID == "" {
			entry.RunID = strings.TrimPrefix(name, turnRefPrefix)
		}
		if sessionID != "" && entry.SessionID != sessionID {
			return nil
		}
		entry.Dismissed = dismissed[entry.RunID] || dismissed[entry.ID]
		items = append(items, entry)
		return nil
	})
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].CreatedAt == items[j].CreatedAt {
			return items[i].RunID > items[j].RunID
		}
		return items[i].CreatedAt > items[j].CreatedAt
	})
	return items, err
}

func (s *Service) resolveSnapshotHash(repo *git.Repository, id string) (plumbing.Hash, error) {
	clean := strings.TrimSpace(id)
	if clean == "" {
		return plumbing.ZeroHash, ErrVersionNotFound
	}
	if refName, err := turnRefName(clean); err == nil {
		if ref, err := repo.Reference(refName, true); err == nil {
			return ref.Hash(), nil
		}
	}
	if !plumbing.IsHash(clean) {
		return plumbing.ZeroHash, ErrVersionNotFound
	}
	return plumbing.NewHash(clean), nil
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
	sort.Strings(ids)
	if err := os.MkdirAll(filepath.Dir(s.dismissedPath()), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	tmp := s.dismissedPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.dismissedPath()); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (s *Service) pruneTurnRefsLocked(repo *git.Repository, retention int) int {
	if retention <= 0 {
		return 0
	}
	refs, err := repo.References()
	if err != nil {
		return 0
	}
	type item struct {
		name      plumbing.ReferenceName
		runID     string
		createdAt int64
	}
	var list []item
	_ = refs.ForEach(func(ref *plumbing.Reference) error {
		name := string(ref.Name())
		if !strings.HasPrefix(name, turnRefPrefix) || ref.Type() != plumbing.HashReference {
			return nil
		}
		var ts int64
		if c, err := repo.CommitObject(ref.Hash()); err == nil {
			ts = c.Author.When.UnixNano()
		}
		list = append(list, item{ref.Name(), strings.TrimPrefix(name, turnRefPrefix), ts})
		return nil
	})
	refs.Close()
	if len(list) <= retention {
		return 0
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].createdAt == list[j].createdAt {
			return list[i].runID > list[j].runID
		}
		return list[i].createdAt > list[j].createdAt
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

func (s *Service) enforceHistoryRetentionLocked(repo *git.Repository, settings VersionAutoSettings) {
	retention := settings.Retention
	if retention <= 0 {
		return
	}
	headHash, err := versionHistoryHeadHash(repo)
	if err != nil {
		return
	}
	currentHash, _ := versionCurrentHeadHash(repo)
	var chain []*object.Commit
	autoCount := 0
	for curr, err := repo.CommitObject(headHash); err == nil && curr != nil; {
		chain = append(chain, curr)
		if _, src, _, _ := parseVersionCommitMessage(curr.Message); src != VersionSourceManual {
			autoCount++
		}
		if len(curr.ParentHashes) == 0 {
			break
		}
		if curr, err = repo.CommitObject(curr.ParentHashes[0]); err != nil {
			return
		}
	}
	if autoCount <= retention {
		return
	}
	keep, keptAuto := make([]bool, len(chain)), 0
	for i, c := range chain {
		if _, src, _, _ := parseVersionCommitMessage(c.Message); src == VersionSourceManual {
			keep[i] = true
		} else if c.Hash == currentHash || keptAuto < retention {
			keep[i] = true
			keptAuto++
		}
	}
	var prevHash, newCurrent plumbing.Hash
	hasPrev, rebuilt := false, false
	for i := len(chain) - 1; i >= 0; i-- {
		if !keep[i] {
			rebuilt = true
			continue
		}
		c, targetHash := chain[i], chain[i].Hash
		if rebuilt {
			var parents []plumbing.Hash
			if hasPrev {
				parents = []plumbing.Hash{prevHash}
			}
			enc := repo.Storer.NewEncodedObject()
			if (&object.Commit{Author: c.Author, Committer: c.Committer, Message: c.Message, TreeHash: c.TreeHash, ParentHashes: parents}).Encode(enc) != nil {
				return
			}
			h, err := repo.Storer.SetEncodedObject(enc)
			if err != nil {
				return
			}
			targetHash = h
		}
		if c.Hash == currentHash {
			newCurrent = targetHash
		}
		prevHash, hasPrev = targetHash, true
	}
	if !rebuilt || !hasPrev || repo.Storer.SetReference(plumbing.NewHashReference(versionHistoryReference, prevHash)) != nil {
		return
	}
	if newCurrent != plumbing.ZeroHash {
		_ = repo.Storer.SetReference(plumbing.NewHashReference(versionCurrentReference, newCurrent))
	}
	if headRef, err := repo.Reference(plumbing.HEAD, false); err == nil && headRef.Type() == plumbing.SymbolicReference {
		_ = repo.Storer.SetReference(plumbing.NewHashReference(headRef.Target(), prevHash))
	}
	if removed := pruneUnreachableLooseObjects(repo, s.repository); removed > 0 {
		slog.Info("[versions] pruned expired snapshot objects", "repository", s.repository, "removed_objects", removed)
	}
}

func pruneUnreachableLooseObjects(repo *git.Repository, repositoryDir string) int {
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
	objectsDir := filepath.Join(repositoryDir, "objects")
	fanouts, err := os.ReadDir(objectsDir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, f := range fanouts {
		if !f.IsDir() || len(f.Name()) != 2 || f.Name() == "info" || f.Name() == "pack" {
			continue
		}
		sub := filepath.Join(objectsDir, f.Name())
		entries, _ := os.ReadDir(sub)
		for _, e := range entries {
			hex := f.Name() + e.Name()
			if !e.IsDir() && len(e.Name()) == 38 && plumbing.IsHash(hex) && !reachable[plumbing.NewHash(hex)] && os.Remove(filepath.Join(sub, e.Name())) == nil {
				removed++
			}
		}
	}
	return removed
}
