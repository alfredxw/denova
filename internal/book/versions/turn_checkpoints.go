package versions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

const turnRefPrefix = "refs/denova/turns/"

func turnRefName(runID string) (plumbing.ReferenceName, error) {
	clean := strings.TrimSpace(runID)
	if clean == "" || strings.ContainsAny(clean, "/\\ \t\r\n:") || strings.Contains(clean, "..") {
		return "", fmt.Errorf("invalid turn checkpoint id %q", runID)
	}
	return plumbing.ReferenceName(turnRefPrefix + clean), nil
}

// BeginTurnCheckpoint captures the workspace baseline before an Agent turn runs.
// When the workspace already matches refs/denova/current, no new commit is created.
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
	handle := TurnCheckpointHandle{
		RunID:     strings.TrimSpace(runID),
		SessionID: strings.TrimSpace(sessionID),
	}
	if currentHash, refErr := versionCurrentHeadHash(repo); refErr == nil {
		if baseline, idxErr := s.commitFileIndex(currentHash.String()); idxErr == nil {
			if changes, statusErr := s.statusChanges(ctx, baseline); statusErr == nil && len(changes) == 0 {
				handle.BaseCommit = currentHash.String()
				return handle, nil
			}
		}
	}
	snapshot, err := s.collectWorkspaceSnapshotCtx(ctx, repo.Storer)
	if err != nil {
		return TurnCheckpointHandle{}, err
	}
	meta := versionCommitMetadata{
		Schema:     versionCommitMetadataSchemaV2,
		FileCount:  len(snapshot.files),
		TotalBytes: snapshot.totalBytes,
		SessionID:  handle.SessionID,
		RunID:      handle.RunID,
	}
	msg, err := formatCommitMessage("Turn baseline", VersionSourceTurn, meta)
	if err != nil {
		return TurnCheckpointHandle{}, err
	}
	baseHash, err := writeDetachedSnapshotCommit(repo, snapshot, nil, msg, time.Now().UTC())
	if err != nil {
		return TurnCheckpointHandle{}, err
	}
	handle.BaseCommit = baseHash.String()
	return handle, nil
}

// FinishTurnCheckpoint compares the current workspace against handle.BaseCommit
// and stores refs/denova/turns/<run_id> only when files actually changed.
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

	baseReader, err := s.indexedFileReader(baseline)
	if err != nil {
		return nil, err
	}
	headReader, err := s.indexedFileReader(snapshot.byPath)
	if err != nil {
		return nil, err
	}
	fileStats := make([]SnapshotFileStat, 0, len(changes))
	changedPaths := make([]string, 0, len(changes))
	for _, change := range changes {
		changedPaths = append(changedPaths, change.Path)
		stat := SnapshotFileStat{Path: change.Path, Status: change.Status}
		orig, _ := baseReader(change.Path)
		mod, _ := headReader(change.Path)
		if isTextBytes(orig) && isTextBytes(mod) {
			stat.Additions, stat.Deletions = countLineDiff(string(orig), string(mod))
		}
		fileStats = append(fileStats, stat)
	}
	sort.Strings(changedPaths)
	touched := dedupeSortedPaths(agentTouchedPaths)

	now := time.Now().UTC()
	meta := versionCommitMetadata{
		Schema:            versionCommitMetadataSchemaV2,
		FileCount:         len(snapshot.files),
		TotalBytes:        snapshot.totalBytes,
		ChangedPaths:      changedPaths,
		SessionID:         strings.TrimSpace(handle.SessionID),
		RunID:             strings.TrimSpace(handle.RunID),
		BaseID:            strings.TrimSpace(handle.BaseCommit),
		AgentTouchedPaths: touched,
		Files:             fileStats,
	}
	msg, err := formatCommitMessage(defaultVersionMessage(VersionSourceTurn), VersionSourceTurn, meta)
	if err != nil {
		return nil, err
	}
	headHash, err := writeDetachedSnapshotCommit(repo, snapshot, []plumbing.Hash{plumbing.NewHash(handle.BaseCommit)}, msg, now)
	if err != nil {
		return nil, err
	}
	if err := repo.Storer.SetReference(plumbing.NewHashReference(refName, headHash)); err != nil {
		return nil, err
	}
	if pruned := s.pruneTurnRefsLocked(repo, DefaultTurnSnapshotRetention); pruned > 0 {
		_ = pruneUnreachableLooseObjects(repo, s.repository)
	}
	entry := VersionEntry{
		ID:                headHash.String(),
		Message:           defaultVersionMessage(VersionSourceTurn),
		CreatedAt:         now.Format(time.RFC3339),
		Source:            VersionSourceTurn,
		FileCount:         len(snapshot.files),
		TotalBytes:        snapshot.totalBytes,
		ChangedPaths:      changedPaths,
		SessionID:         meta.SessionID,
		RunID:             meta.RunID,
		BaseID:            meta.BaseID,
		AgentTouchedPaths: touched,
		Files:             fileStats,
	}
	return &entry, nil
}

// ListSnapshots lists history versions, turn checkpoints, or both.
func (s *Service) ListSnapshots(filter SnapshotFilter) ([]VersionEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	source := strings.TrimSpace(filter.Source)
	sessionID := strings.TrimSpace(filter.SessionID)
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	dismissed := s.loadDismissedSet()

	if source == VersionSourceTurn {
		turns, err := s.loadTurnSnapshotsLocked(sessionID, dismissed)
		if err != nil {
			return nil, err
		}
		if len(turns) > limit {
			turns = turns[:limit]
		}
		return turns, nil
	}
	if source == "all" {
		history, err := s.loadVersionHistory(limit)
		if err != nil {
			return nil, err
		}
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
		if len(combined) > limit {
			combined = combined[:limit]
		}
		return combined, nil
	}
	history, err := s.loadVersionHistory(limit)
	if err != nil {
		return nil, err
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

// DismissSnapshot marks a turn checkpoint or snapshot as reviewed/dismissed.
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

// UndoTurn restores a turn checkpoint's changed paths (or explicit subset) back
// to its base commit after creating a rollback_backup if the workspace is dirty.
func (s *Service) UndoTurn(id string, paths []string, settings VersionAutoSettings) (VersionRestoreResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, err := s.findVersion(id)
	if err != nil {
		return VersionRestoreResult{}, err
	}
	baseID := strings.TrimSpace(entry.BaseID)
	if baseID == "" {
		parentID, _, parentErr := s.parentVersion(entry.ID)
		if parentErr != nil || parentID == "" {
			return VersionRestoreResult{}, errors.New("turn snapshot has no base commit to restore")
		}
		baseID = parentID
	}
	targetPaths := paths
	if len(targetPaths) == 0 {
		targetPaths = entry.ChangedPaths
	}
	if len(targetPaths) == 0 {
		return VersionRestoreResult{
			Message:       "No changed files to restore",
			Target:        entry,
			Version:       &entry,
			RestoredPaths: []string{},
			Scope:         VersionRestoreScopePaths,
		}, nil
	}
	var backupVersion *VersionEntry
	settings = normalizeVersionAutoSettings(settings)
	if status, statusErr := s.statusLocked(context.Background(), settings); statusErr == nil && !status.Clean {
		backup, bErr := s.createLocked(defaultVersionMessage(VersionSourceRollbackBackup), VersionSourceRollbackBackup, settings)
		if bErr == nil {
			backupVersion = backup.Version
		}
	}
	res, err := s.restorePlanner().ApplyLocked(baseID, targetPaths, settings)
	if err != nil {
		return VersionRestoreResult{}, err
	}
	if backupVersion != nil && res.BackupVersion == nil {
		res.BackupVersion = backupVersion
	}
	return res, nil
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
		commit, cErr := repo.CommitObject(ref.Hash())
		if cErr != nil {
			return nil
		}
		entry, eErr := versionEntryFromCommit(commit)
		if eErr != nil {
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
	if err != nil {
		return nil, err
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].CreatedAt == items[j].CreatedAt {
			return items[i].RunID > items[j].RunID
		}
		return items[i].CreatedAt > items[j].CreatedAt
	})
	return items, nil
}

func (s *Service) resolveSnapshotHash(repo *git.Repository, id string) (plumbing.Hash, error) {
	clean := strings.TrimSpace(id)
	if clean == "" {
		return plumbing.ZeroHash, ErrVersionNotFound
	}
	if refName, err := turnRefName(clean); err == nil {
		if ref, refErr := repo.Reference(refName, true); refErr == nil {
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
	data, err := os.ReadFile(s.dismissedPath())
	if err != nil {
		return out
	}
	var ids []string
	if json.Unmarshal(data, &ids) == nil {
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

// writeDetachedSnapshotCommit encodes a tree & commit directly into repo.Storer
// without altering the worktree index, HEAD, refs/denova/history, or refs/denova/current.
func writeDetachedSnapshotCommit(repo *git.Repository, snapshot workspaceSnapshot, parents []plumbing.Hash, message string, now time.Time) (plumbing.Hash, error) {
	treeHash, err := writeSnapshotTree(repo, snapshot.files)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	sig := object.Signature{Name: "Denova", Email: "denova@local", When: now}
	commit := &object.Commit{
		Author:       sig,
		Committer:    sig,
		Message:      message,
		TreeHash:     treeHash,
		ParentHashes: parents,
	}
	encoded := repo.Storer.NewEncodedObject()
	if err := commit.Encode(encoded); err != nil {
		return plumbing.ZeroHash, err
	}
	return repo.Storer.SetEncodedObject(encoded)
}

type treeNode struct {
	files   []object.TreeEntry
	subdirs map[string]*treeNode
}

func writeSnapshotTree(repo *git.Repository, files []versionFileData) (plumbing.Hash, error) {
	root := &treeNode{subdirs: map[string]*treeNode{}}
	for _, f := range files {
		clean := path.Clean(filepath.ToSlash(f.Path))
		parts := strings.Split(clean, "/")
		curr := root
		for _, dir := range parts[:len(parts)-1] {
			child := curr.subdirs[dir]
			if child == nil {
				child = &treeNode{subdirs: map[string]*treeNode{}}
				curr.subdirs[dir] = child
			}
			curr = child
		}
		curr.files = append(curr.files, object.TreeEntry{
			Name: parts[len(parts)-1],
			Mode: f.Mode,
			Hash: plumbing.NewHash(f.Hash),
		})
	}
	var encodeNode func(node *treeNode) (plumbing.Hash, error)
	encodeNode = func(node *treeNode) (plumbing.Hash, error) {
		entries := make([]object.TreeEntry, 0, len(node.files)+len(node.subdirs))
		entries = append(entries, node.files...)
		for name, child := range node.subdirs {
			childHash, err := encodeNode(child)
			if err != nil {
				return plumbing.ZeroHash, err
			}
			entries = append(entries, object.TreeEntry{
				Name: name,
				Mode: filemode.Dir,
				Hash: childHash,
			})
		}
		// Git sorts tree entries as if directory names end with '/'.
		sort.Slice(entries, func(i, j int) bool {
			left := entries[i].Name
			if entries[i].Mode == filemode.Dir {
				left += "/"
			}
			right := entries[j].Name
			if entries[j].Mode == filemode.Dir {
				right += "/"
			}
			return left < right
		})
		tree := &object.Tree{Entries: entries}
		encoded := repo.Storer.NewEncodedObject()
		if err := tree.Encode(encoded); err != nil {
			return plumbing.ZeroHash, err
		}
		return repo.Storer.SetEncodedObject(encoded)
	}
	return encodeNode(root)
}

func dedupeSortedPaths(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(paths))
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		clean := strings.TrimSpace(filepath.ToSlash(p))
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	sort.Strings(out)
	return out
}

// countLineDiff returns (additions, deletions) between two UTF-8 strings using
// prefix/suffix trimming and bounded Myers/LCS DP without external dependencies.
func countLineDiff(before, after string) (int, int) {
	if before == after {
		return 0, 0
	}
	a := splitLinesForDiff(before)
	b := splitLinesForDiff(after)
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	endA, endB := len(a), len(b)
	for endA > start && endB > start && a[endA-1] == b[endB-1] {
		endA--
		endB--
	}
	a = a[start:endA]
	b = b[start:endB]
	if len(a) == 0 {
		return len(b), 0
	}
	if len(b) == 0 {
		return 0, len(a)
	}
	// Bound worst-case DP work on huge files so snapshots stay fast.
	if int64(len(a))*int64(len(b)) > 2_000_000 {
		return len(b), len(a)
	}
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			if a[i-1] == b[j-1] {
				curr[j] = prev[j-1] + 1
			} else if prev[j] >= curr[j-1] {
				curr[j] = prev[j]
			} else {
				curr[j] = curr[j-1]
			}
		}
		prev, curr = curr, prev
	}
	lcs := prev[len(b)]
	return len(b) - lcs, len(a) - lcs
}

func splitLinesForDiff(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}
