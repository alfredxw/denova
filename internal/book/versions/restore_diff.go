package versions

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"denova/internal/assetstore"
	"denova/internal/book/lore"
	"denova/internal/localfs"
	workspacefs "denova/internal/workspace/fs"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// --- Restore ---

func (s *Service) RestorePlan(id string, paths []string, settings VersionAutoSettings) (VersionRestorePlan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restorePlanLocked(id, paths, settings)
}

func (s *Service) Restore(id string, settings VersionAutoSettings) (VersionRestoreResult, error) {
	return s.RestoreWithPaths(id, nil, settings)
}

func (s *Service) RestoreWithPaths(id string, paths []string, settings VersionAutoSettings) (VersionRestoreResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return VersionRestoreResult{}, ErrVersionClosed
	}
	return s.applyRestoreLocked(id, paths, settings, false)
}

func (s *Service) restorePlanLocked(id string, paths []string, settings VersionAutoSettings) (VersionRestorePlan, error) {
	version, err := s.findVersion(id)
	if err != nil {
		return VersionRestorePlan{}, err
	}
	scope, normalizedPaths, err := normalizeRestorePaths(s.workspace, paths)
	if err != nil {
		return VersionRestorePlan{}, err
	}
	repo, err := s.openRepo(true)
	if err != nil {
		return VersionRestorePlan{}, err
	}
	if scope == VersionRestoreScopePaths {
		if normalizedPaths, err = loreRestorePaths(repo, version.ID, normalizedPaths); err != nil {
			return VersionRestorePlan{}, err
		}
	}
	settings = normalizeVersionAutoSettings(settings)
	status, err := s.statusLocked(context.Background(), settings)
	if err != nil {
		return VersionRestorePlan{}, err
	}
	changes, unmanagedOverwrites, err := s.restoreChanges(repo, version.ID, scope, normalizedPaths)
	if err != nil {
		return VersionRestorePlan{}, err
	}
	retainedMedia, filtered := []string{}, changes[:0]
	for _, ch := range changes {
		if ch.MissingInVersion && assetstore.IsRetained(ch.Path) {
			retainedMedia = append(retainedMedia, ch.Path)
		} else {
			filtered = append(filtered, ch)
		}
	}
	changes = filtered
	planPaths := normalizedPaths
	if scope == VersionRestoreScopeWorkspace {
		planPaths = make([]string, len(changes))
		for i, ch := range changes {
			planPaths[i] = ch.Path
		}
	}
	warnings := []string{}
	if len(changes) == 0 && len(retainedMedia) == 0 {
		warnings = append(warnings, "目标版本与当前工作区一致，无需恢复")
	}
	if scope == VersionRestoreScopePaths {
		warnings = append(warnings, "文件恢复会作为未保存变更应用，不会移动当前版本")
	}
	if len(unmanagedOverwrites) > 0 {
		warnings = append(warnings, fmt.Sprintf("目标版本将覆盖 %d 个当前未纳入版本管理的文件：%s", len(unmanagedOverwrites), strings.Join(unmanagedOverwrites, "、")))
	}
	willBackup, backupMsg := scope == VersionRestoreScopeWorkspace && !status.Clean, ""
	if willBackup {
		backupMsg = defaultSourceMessages[VersionSourceRollbackBackup]
	}
	return VersionRestorePlan{
		Target: version, Scope: scope, Paths: planPaths, Changes: changes,
		WillCreateBackup: willBackup, CurrentDirty: !status.Clean, BackupMessage: backupMsg, Warnings: warnings, RetainedMedia: retainedMedia,
	}, nil
}

func (s *Service) applyRestoreLocked(id string, paths []string, settings VersionAutoSettings, forceBackup bool) (VersionRestoreResult, error) {
	plan, err := s.restorePlanLocked(id, paths, settings)
	if err != nil {
		return VersionRestoreResult{}, err
	}
	var backupVersion *VersionEntry
	if (plan.Scope == VersionRestoreScopeWorkspace || forceBackup) && plan.CurrentDirty {
		backup, err := s.createLocked(defaultSourceMessages[VersionSourceRollbackBackup], VersionSourceRollbackBackup, settings, true)
		if err != nil && !errors.Is(err, ErrVersionClean) {
			return VersionRestoreResult{}, fmt.Errorf("create pre-restore backup: %w", err)
		}
		backupVersion = backup.Version
	}
	if err := s.applyManagedRestore(plan.Target.ID, plan.Paths, plan.Scope == VersionRestoreScopeWorkspace); err != nil {
		return VersionRestoreResult{}, err
	}
	restoredPaths := make([]string, len(plan.Changes))
	for i, ch := range plan.Changes {
		restoredPaths[i] = ch.Path
	}
	msg := "已恢复到所选版本"
	if plan.Scope == VersionRestoreScopePaths {
		msg = "已恢复所选文件"
	}
	target := plan.Target
	res := VersionRestoreResult{Message: msg, Target: target, Version: &target, BackupVersion: backupVersion, RestoredPaths: restoredPaths, Scope: plan.Scope}
	if nextStatus, err := s.statusLocked(context.Background(), settings); err == nil {
		res.Status = &nextStatus
	}
	return res, nil
}

func normalizeRestorePaths(workspace string, paths []string) (string, []string, error) {
	if len(paths) == 0 {
		return VersionRestoreScopeWorkspace, []string{}, nil
	}
	seen, out := map[string]bool{}, []string{}
	for _, p := range paths {
		if _, err := safeVisiblePath(workspace, p); err != nil {
			return "", nil, err
		}
		if clean := cleanSlashPath(p); !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
	}
	if len(out) == 0 {
		return "", nil, errors.New("restore paths cannot be empty")
	}
	slices.Sort(out)
	return VersionRestoreScopePaths, out, nil
}

func (s *Service) restoreChanges(repo *git.Repository, versionID, scope string, paths []string) ([]VersionRestoreChange, []string, error) {
	snap, err := s.scanWorkspace(context.Background(), nil)
	if err != nil {
		return nil, nil, err
	}
	target, err := commitFilesFromRepo(repo, versionID)
	if err != nil {
		return nil, nil, err
	}
	candidates := map[string]bool{}
	if scope == VersionRestoreScopePaths {
		for _, p := range paths {
			candidates[p] = true
		}
	} else {
		for p := range snap.byPath {
			candidates[p] = true
		}
		for p := range target {
			candidates[p] = true
		}
	}
	changes := []VersionRestoreChange{}
	var unmanagedOverwrites []string
	for _, p := range slices.Sorted(maps.Keys(candidates)) {
		cf, cok := snap.byPath[p]
		tf, tok := target[p]
		if (!cok && !tok) || (cok && tok && cf.Hash == tf.Hash) {
			continue
		}
		status := "modified"
		missingInWorkspace := !cok
		text := true
		if !tok {
			status = "deleted"
		} else if !cok {
			// Check whether an unmanaged/ignored/oversized file already exists on disk at the same path.
			if info, statErr := os.Lstat(filepath.Join(s.workspace, filepath.FromSlash(p))); statErr == nil {
				missingInWorkspace = false
				unmanagedOverwrites = append(unmanagedOverwrites, p)
				if info.Mode().IsRegular() && info.Size() <= MaxVersionFileBytes {
					if data, readErr := readFilePrefix(filepath.Join(s.workspace, filepath.FromSlash(p)), 8192); readErr == nil {
						text = isTextBytes(data)
					}
				} else {
					text = false
				}
			} else {
				status = "added"
			}
		}
		if cok {
			if data, err := readFilePrefix(cf.Abs, 8192); err == nil {
				text = isTextBytes(data)
			}
		}
		if text && tok {
			if data, err := readBlobPrefix(repo, tf.Hash, 8192); err == nil {
				text = isTextBytes(data)
			}
		}
		changes = append(changes, VersionRestoreChange{Path: p, Status: status, Text: text, Binary: !text, MissingInVersion: !tok, MissingInWorkspace: missingInWorkspace})
	}
	return changes, unmanagedOverwrites, nil
}

func readFilePrefix(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxBytes))
}

func readBlobPrefix(repo *git.Repository, hash string, maxBytes int64) ([]byte, error) {
	blob, err := repo.BlobObject(plumbing.NewHash(hash))
	if err != nil {
		return nil, err
	}
	rc, err := blob.Reader()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, maxBytes))
}

type managedRestoreEntry struct {
	rel          string
	targetExists bool
	targetHash   string
	targetMode   os.FileMode
	targetData   []byte // populated only when assetstore metadata must be merged
	before       bool
	beforeMode   os.FileMode
	backupFile   string // disk-backed pre-restore copy inside transaction stagingDir
}

// applyManagedRestore atomically applies the exact managed change set for both
// full-workspace and selective-path restores without touching untracked, ignored,
// oversized, symlink, or excluded files outside the managed scope.
func (s *Service) applyManagedRestore(id string, paths []string, updateCurrentRef bool) error {
	repo, err := s.openRepo(true)
	if err != nil {
		return err
	}
	target, err := commitFilesFromRepo(repo, id)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(s.workspace)
	if err != nil {
		return err
	}
	defer root.Close()

	// Determine managed paths scheduled for removal so file<->directory replacements
	// within the managed set validate and execute cleanly.
	deleting := make(map[string]bool)
	seen := make(map[string]bool, len(paths))
	normalized := make([]string, 0, len(paths))
	for _, p := range paths {
		if _, err := safeVisiblePath(s.workspace, p); err != nil {
			return err
		}
		rel := cleanSlashPath(p)
		if seen[rel] {
			continue
		}
		seen[rel] = true
		_, inTarget := target[rel]
		if !inTarget && assetstore.IsRetained(rel) {
			continue
		}
		normalized = append(normalized, rel)
		if !inTarget {
			deleting[rel] = true
		}
	}

	var deletions, writes []managedRestoreEntry
	for _, rel := range normalized {
		parentReplacingFile, err := validateRestoreParent(root, rel, deleting)
		if err != nil {
			return fmt.Errorf("invalid restore parent %s: %w", rel, err)
		}
		tf, inTarget := target[rel]
		e := managedRestoreEntry{rel: rel}
		if !parentReplacingFile {
			if info, statErr := root.Lstat(filepath.FromSlash(rel)); statErr == nil {
				if info.Mode()&os.ModeSymlink != 0 {
					return fmt.Errorf("restore target is not a regular file: %s", rel)
				}
				if info.IsDir() {
					if !inTarget || !hasDeletingDescendant(rel, deleting) {
						return fmt.Errorf("restore target is not a regular file: %s", rel)
					}
				} else if !info.Mode().IsRegular() {
					return fmt.Errorf("restore target is not a regular file: %s", rel)
				} else {
					e.before, e.beforeMode = true, info.Mode().Perm()
				}
			} else if !errors.Is(statErr, os.ErrNotExist) {
				return statErr
			}
		}
		if inTarget {
			if _, err := repo.BlobObject(plumbing.NewHash(tf.Hash)); err != nil {
				return fmt.Errorf("read target blob %s: %w", rel, err)
			}
			e.targetExists = true
			e.targetHash = tf.Hash
			e.targetMode = restoreFileMode(tf.Mode)
			if assetstore.IsMetadata(rel) && e.before {
				targetBytes, err := readBlobBytes(repo, tf.Hash)
				if err != nil {
					return err
				}
				beforeBytes, err := root.ReadFile(filepath.FromSlash(rel))
				if err != nil {
					return fmt.Errorf("read pre-restore metadata %s: %w", rel, err)
				}
				if _, err := assetstore.DecodeMetadata(targetBytes); err != nil {
					return fmt.Errorf("decode target metadata %s: %w", rel, err)
				}
				if merged, mergeErr := assetstore.MergeMetadata(targetBytes, beforeBytes); mergeErr != nil {
					slog.Warn("[versions] pre-restore asset metadata is invalid; restoring target snapshot metadata",
						"workspace", s.workspace, "path", rel, "error", mergeErr)
					e.targetData = targetBytes
				} else {
					e.targetData = merged
				}
			}
			writes = append(writes, e)
		} else if e.before {
			deletions = append(deletions, e)
		}
	}

	plan := make([]managedRestoreEntry, 0, len(deletions)+len(writes))
	plan = append(plan, deletions...)
	plan = append(plan, writes...)

	if len(plan) > 0 {
		stagingDir, err := createRestoreStagingDir(s.workspace, s.repository)
		if err != nil {
			return fmt.Errorf("create restore staging directory: %w", err)
		}
		keepStaging := false
		defer func() {
			if !keepStaging {
				_ = os.RemoveAll(stagingDir)
			}
		}()
		for i := range plan {
			if !plan[i].before {
				continue
			}
			backupPath := filepath.Join(stagingDir, fmt.Sprintf("%06d", i))
			if err := copyFromRootToFile(root, plan[i].rel, backupPath); err != nil {
				return fmt.Errorf("stage pre-restore file %s: %w", plan[i].rel, err)
			}
			plan[i].backupFile = backupPath
		}

		applied := make([]managedRestoreEntry, 0, len(plan))
		rollback := func(cause error) error {
			var rbErr error
			var removedPaths []string
			for i := len(applied) - 1; i >= 0; i-- {
				e := applied[i]
				if e.before {
					f, openErr := os.Open(e.backupFile)
					if openErr != nil {
						rbErr = errors.Join(rbErr, fmt.Errorf("open rollback backup %s: %w", e.rel, openErr))
						continue
					}
					writeErr := atomicWriteRestoreReader(root, e.rel, f, e.beforeMode)
					closeErr := f.Close()
					rbErr = errors.Join(rbErr, writeErr, closeErr)
				} else {
					if err := root.Remove(filepath.FromSlash(e.rel)); err != nil && !errors.Is(err, os.ErrNotExist) {
						rbErr = errors.Join(rbErr, err)
					} else {
						removedPaths = append(removedPaths, e.rel)
					}
				}
			}
			if rbErr != nil {
				keepStaging = true
				slog.ErrorContext(context.Background(), "[versions] restore rollback failed; pre-restore staging preserved",
					"workspace", s.workspace, "staging_dir", stagingDir, "error", rbErr)
				return errors.Join(cause, fmt.Errorf("rollback failed (pre-restore backup preserved at %s): %w", stagingDir, rbErr))
			}
			_ = removeEmptyParentDirs(root, removedPaths)
			return cause
		}

		deletedPaths := make([]string, 0, len(deletions))
		for _, e := range plan[:len(deletions)] {
			if err := root.Remove(filepath.FromSlash(e.rel)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return rollback(err)
			}
			applied = append(applied, e)
			deletedPaths = append(deletedPaths, e.rel)
		}
		if err := removeEmptyParentDirs(root, deletedPaths); err != nil {
			return rollback(err)
		}
		for _, e := range plan[len(deletions):] {
			if err := atomicWriteRestoreEntry(root, repo, e); err != nil {
				return rollback(err)
			}
			applied = append(applied, e)
		}
	}

	if updateCurrentRef {
		if err := repo.Storer.SetReference(plumbing.NewHashReference(versionCurrentReference, plumbing.NewHash(strings.TrimSpace(id)))); err != nil {
			return err
		}
	}
	return nil
}

func restoreFileMode(mode filemode.FileMode) os.FileMode {
	if mode == filemode.Executable {
		return 0o755
	}
	return 0o644
}

func hasDeletingDescendant(dir string, deleting map[string]bool) bool {
	prefix := dir + "/"
	for p := range deleting {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

func createRestoreStagingDir(workspace, repository string) (string, error) {
	if dir, err := os.MkdirTemp(filepath.Dir(workspace), ".denova-restore-staging-*"); err == nil {
		return dir, nil
	}
	return os.MkdirTemp(filepath.Dir(repository), ".denova-restore-staging-*")
}

func copyFromRootToFile(root *os.Root, rel, dst string) error {
	in, err := root.Open(filepath.FromSlash(rel))
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	syncErr := out.Sync()
	closeErr := out.Close()
	return errors.Join(copyErr, syncErr, closeErr)
}

func atomicWriteRestoreEntry(root *os.Root, repo *git.Repository, e managedRestoreEntry) error {
	if e.targetData != nil {
		return atomicWriteRestoreReader(root, e.rel, bytes.NewReader(e.targetData), e.targetMode)
	}
	blob, err := repo.BlobObject(plumbing.NewHash(e.targetHash))
	if err != nil {
		return err
	}
	rc, err := blob.Reader()
	if err != nil {
		return err
	}
	writeErr := atomicWriteRestoreReader(root, e.rel, rc, e.targetMode)
	closeErr := rc.Close()
	return errors.Join(writeErr, closeErr)
}

func validateRestoreParent(root *os.Root, rel string, deleting map[string]bool) (bool, error) {
	parent := path.Dir(filepath.ToSlash(rel))
	if parent == "." {
		return false, nil
	}
	curr := ""
	for _, part := range strings.Split(parent, "/") {
		curr = path.Join(curr, part)
		info, err := root.Lstat(filepath.FromSlash(curr))
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("%s is a symlink", curr)
		}
		if !info.IsDir() {
			if info.Mode().IsRegular() && deleting[curr] {
				return true, nil
			}
			return false, fmt.Errorf("%s is not a directory", curr)
		}
		child, err := root.OpenRoot(filepath.FromSlash(curr))
		if err != nil {
			return false, err
		}
		if err := child.Close(); err != nil {
			return false, err
		}
	}
	return false, nil
}

func atomicWriteRestoreReader(root *os.Root, rel string, src io.Reader, mode os.FileMode) error {
	if mode.Perm() == 0 {
		mode = 0o644
	}
	parent := path.Dir(filepath.ToSlash(rel))
	if parent != "." {
		if err := root.MkdirAll(filepath.FromSlash(parent), 0o755); err != nil {
			return err
		}
	}
	var rnd [8]byte
	if _, err := cryptorand.Read(rnd[:]); err != nil {
		return err
	}
	tmpPath := filepath.FromSlash(path.Join(parent, fmt.Sprintf(".%s.denova-%x.tmp", path.Base(rel), rnd[:])))
	f, err := root.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm())
	if err != nil {
		return err
	}
	removeTmp := true
	defer func() {
		_ = f.Close()
		if removeTmp {
			_ = root.Remove(tmpPath)
		}
	}()
	if _, err := io.Copy(f, src); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := root.Rename(tmpPath, filepath.FromSlash(rel)); err != nil {
		return err
	}
	removeTmp = false
	return localfs.SyncRootDirectory(root, parent)
}

func loreRestorePaths(repo *git.Repository, id string, paths []string) ([]string, error) {
	if !slices.Contains(paths, lore.ItemsRelativePath) {
		return paths, nil
	}
	target, err := commitFilesFromRepo(repo, id)
	if err != nil {
		return nil, err
	}
	if _, ok := target[lore.ItemsRelativePath]; !ok {
		return paths, nil
	}
	data, err := readCommitFileFromRepo(repo, id, lore.ItemsRelativePath)
	if err != nil {
		return nil, err
	}
	deps, err := lore.MaterialFilePaths(data)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(paths)
	for _, name := range deps {
		if _, ok := target[name]; !ok {
			return nil, fmt.Errorf("target version is missing lore material: %s", name)
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// removeEmptyParentDirs prunes only empty ancestor directories of paths removed
// during restore so unmanaged or ignored directories elsewhere are never touched.
func removeEmptyParentDirs(root *os.Root, deletedPaths []string) error {
	if len(deletedPaths) == 0 {
		return nil
	}
	seen := make(map[string]struct{})
	var dirs []string
	for _, rel := range deletedPaths {
		for dir := path.Dir(filepath.ToSlash(rel)); dir != "." && dir != "/" && dir != ""; dir = path.Dir(dir) {
			if isVersionExcludedRelPath(dir) || defaultIgnoredDirs[path.Base(dir)] {
				break
			}
			if _, ok := seen[dir]; ok {
				continue
			}
			seen[dir] = struct{}{}
			dirs = append(dirs, dir)
		}
	}
	slices.SortFunc(dirs, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(b, a)
	})
	for _, dir := range dirs {
		osDir := filepath.FromSlash(dir)
		info, err := root.Lstat(osDir)
		if errors.Is(err, os.ErrNotExist) || err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		f, err := root.Open(osDir)
		if err != nil {
			continue
		}
		entries, readErr := f.ReadDir(1)
		_ = f.Close()
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			continue
		}
		if len(entries) == 0 {
			if err := root.Remove(osDir); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTEMPTY) && !errors.Is(err, syscall.EEXIST) {
				return err
			}
		}
	}
	return nil
}

// --- Diff & file reading ---

func (s *Service) Diff(id string, options VersionDiffOptions) (VersionDiff, error) {
	pathFilter, comparison, baseOverride := strings.TrimSpace(options.Path), options.Comparison, strings.TrimSpace(options.BaseID)
	if comparison == "" {
		if baseOverride != "" {
			comparison = VersionDiffComparisonRange
		} else {
			comparison = VersionDiffComparisonWorkspace
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	version, err := s.findVersion(id)
	if err != nil {
		return VersionDiff{}, err
	}
	repo, err := s.openRepo(true)
	if err != nil {
		return VersionDiff{}, err
	}
	diff := VersionDiff{Version: version, Comparison: comparison, FilesComplete: true}
	var origReader, modReader func(string) ([]byte, error)
	switch comparison {
	case VersionDiffComparisonWorkspace:
		snap, err := s.scanWorkspace(context.Background(), nil)
		if err != nil {
			return VersionDiff{}, err
		}
		base, err := commitFilesFromRepo(repo, version.ID)
		if err != nil {
			return VersionDiff{}, err
		}
		diff.Changes = diffFileStates(base, snap.byPath)
		origReader = indexedFileReader(repo, base)
		modReader = func(rel string) ([]byte, error) {
			return os.ReadFile(filepath.Join(s.workspace, filepath.FromSlash(rel)))
		}
	case VersionDiffComparisonParent, VersionDiffComparisonRange:
		selected, err := commitFilesFromRepo(repo, version.ID)
		if err != nil {
			return VersionDiff{}, err
		}
		base := map[string]versionFileData{}
		if comparison == VersionDiffComparisonParent {
			baseID, baseVer, err := s.parentVersion(version.ID)
			if err != nil {
				return VersionDiff{}, err
			}
			diff.BaseVersion = baseVer
			if baseID != "" {
				if base, err = commitFilesFromRepo(repo, baseID); err != nil {
					return VersionDiff{}, err
				}
			}
		} else {
			if baseOverride == "" {
				return VersionDiff{}, errors.New("base snapshot id is required for range diff")
			}
			baseEntry, err := s.findVersion(baseOverride)
			if err != nil {
				return VersionDiff{}, err
			}
			diff.BaseVersion = &baseEntry
			if base, err = commitFilesFromRepo(repo, baseEntry.ID); err != nil {
				return VersionDiff{}, err
			}
		}
		diff.Changes = diffFileStates(base, selected)
		origReader, modReader = indexedFileReader(repo, base), indexedFileReader(repo, selected)
	default:
		return VersionDiff{}, errors.New("unsupported version diff comparison")
	}
	if len(options.Paths) > 0 {
		allowed := make(map[string]bool, len(options.Paths))
		for _, p := range options.Paths {
			if clean := cleanSlashPath(p); clean != "" && clean != "." {
				allowed[clean] = true
			}
		}
		diff.Changes = slices.DeleteFunc(diff.Changes, func(ch VersionChange) bool { return !allowed[ch.Path] })
	}
	if pathFilter == "" {
		changes := diff.Changes
		if options.Initial && len(changes) > 50 {
			changes, diff.FilesComplete = changes[:1], false
		}
		maxBytes := options.MaxTotalBytes
		if maxBytes <= 0 {
			maxBytes = defaultDiffMaxTotalBytes
		}
		diff.Files = make([]VersionFileDiff, 0, len(changes))
		totalBytes := 0
		for i, ch := range changes {
			f, err := readVersionFileDiff(s.workspace, ch.Path, ch.Status, origReader, modReader)
			if err != nil {
				return VersionDiff{}, err
			}
			sz := len(f.Original) + len(f.Modified)
			if i > 0 && totalBytes+sz > maxBytes {
				diff.FilesComplete = false
				break
			}
			totalBytes += sz
			diff.Files = append(diff.Files, f)
		}
		return diff, nil
	}
	cleanFilter, status := cleanSlashPath(pathFilter), ""
	if idx := slices.IndexFunc(diff.Changes, func(ch VersionChange) bool { return ch.Path == cleanFilter }); idx >= 0 {
		status = diff.Changes[idx].Status
	}
	f, err := readVersionFileDiff(s.workspace, pathFilter, status, origReader, modReader)
	if err != nil {
		return VersionDiff{}, err
	}
	diff.Path, diff.Original, diff.Modified = f.Path, f.Original, f.Modified
	diff.BeforeSHA256, diff.AfterSHA256, diff.Text, diff.Binary = f.BeforeSHA256, f.AfterSHA256, f.Text, f.Binary
	diff.MissingInOriginal, diff.MissingInModified = f.MissingInOriginal, f.MissingInModified
	return diff, nil
}

func indexedFileReader(repo *git.Repository, index map[string]versionFileData) func(string) ([]byte, error) {
	return func(rel string) ([]byte, error) {
		f, ok := index[rel]
		if !ok {
			return nil, object.ErrFileNotFound
		}
		return readBlobBytes(repo, f.Hash)
	}
}

func readVersionFileDiff(workspace, relPath, status string, origReader, modReader func(string) ([]byte, error)) (VersionFileDiff, error) {
	if _, err := safeVisiblePath(workspace, relPath); err != nil {
		return VersionFileDiff{}, err
	}
	f := VersionFileDiff{Path: cleanSlashPath(relPath), Status: status}
	orig, origErr := origReader(f.Path)
	mod, modErr := modReader(f.Path)
	if errors.Is(origErr, object.ErrFileNotFound) {
		f.MissingInOriginal = true
	} else if origErr != nil {
		return VersionFileDiff{}, origErr
	} else {
		f.BeforeSHA256 = workspacefs.Revision(orig)
	}
	if errors.Is(modErr, os.ErrNotExist) || errors.Is(modErr, object.ErrFileNotFound) {
		f.MissingInModified = true
	} else if modErr != nil {
		return VersionFileDiff{}, modErr
	} else {
		f.AfterSHA256 = workspacefs.Revision(mod)
	}
	if isTextBytes(orig) && isTextBytes(mod) {
		f.Text, f.Original, f.Modified = true, string(orig), string(mod)
		f.Additions, f.Deletions = countLineDiff(f.Original, f.Modified)
	} else {
		f.Binary = true
	}
	return f, nil
}

func (s *Service) parentVersion(id string) (string, *VersionEntry, error) {
	repo, commit, err := s.resolveCommit(id)
	if err != nil {
		return "", nil, err
	}
	if len(commit.ParentHashes) > 0 {
		if parent, err := repo.CommitObject(commit.ParentHashes[0]); err == nil {
			entry, err := versionEntryFromCommit(parent)
			return parent.Hash.String(), &entry, err
		} else if !errors.Is(err, plumbing.ErrObjectNotFound) {
			return "", nil, err
		}
	}
	history, err := s.loadVersionHistoryLocked(repo, 0)
	if err != nil {
		return "", nil, err
	}
	targetID := commit.Hash.String()
	for i := range history {
		if history[i].ID == targetID {
			if i+1 >= len(history) {
				return "", nil, nil
			}
			prev := history[i+1]
			return prev.ID, &prev, nil
		}
	}
	return "", nil, nil
}

func (s *Service) ReadFileAtVersion(id, relPath string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := safeVisiblePath(s.workspace, relPath); err != nil {
		return nil, err
	}
	_, commit, err := s.resolveCommit(id)
	if err != nil {
		return nil, err
	}
	file, err := commit.File(cleanSlashPath(relPath))
	if err != nil {
		return nil, err
	}
	return readCloser(file.Reader())
}

func diffFileStates(baseline, target map[string]versionFileData) []VersionChange {
	changes := make([]VersionChange, 0)
	for rel, f := range target {
		if old, ok := baseline[rel]; !ok {
			changes = append(changes, VersionChange{Path: rel, Status: "added"})
		} else if old.Hash != f.Hash || old.Mode != f.Mode {
			changes = append(changes, VersionChange{Path: rel, Status: "modified"})
		}
	}
	for rel := range baseline {
		if _, ok := target[rel]; !ok {
			changes = append(changes, VersionChange{Path: rel, Status: "deleted"})
		}
	}
	slices.SortStableFunc(changes, func(a, b VersionChange) int { return strings.Compare(a.Path, b.Path) })
	return changes
}

func snapshotFileStats(repo *git.Repository, baseline, target map[string]versionFileData, changes []VersionChange) ([]SnapshotFileStat, []string) {
	baseReader, headReader := indexedFileReader(repo, baseline), indexedFileReader(repo, target)
	stats, paths := make([]SnapshotFileStat, 0, len(changes)), make([]string, 0, len(changes))
	for _, ch := range changes {
		paths = append(paths, ch.Path)
		st := SnapshotFileStat{Path: ch.Path, Status: ch.Status}
		orig, _ := baseReader(ch.Path)
		mod, _ := headReader(ch.Path)
		if isTextBytes(orig) && isTextBytes(mod) {
			st.Additions, st.Deletions = countLineDiff(string(orig), string(mod))
		}
		stats = append(stats, st)
	}
	slices.Sort(paths)
	return stats, paths
}

func countLineDiff(before, after string) (int, int) {
	if before == after {
		return 0, 0
	}
	split := func(s string) []string {
		if s == "" {
			return nil
		}
		return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	}
	a, b := split(before), split(after)
	start, endA, endB := 0, len(a), len(b)
	for start < endA && start < endB && a[start] == b[start] {
		start++
	}
	for endA > start && endB > start && a[endA-1] == b[endB-1] {
		endA--
		endB--
	}
	a, b = a[start:endA], b[start:endB]
	if len(a) == 0 || len(b) == 0 || int64(len(a))*int64(len(b)) > 2_000_000 {
		return len(b), len(a)
	}
	prev, curr := make([]int, len(b)+1), make([]int, len(b)+1)
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			if a[i-1] == b[j-1] {
				curr[j] = prev[j-1] + 1
			} else {
				curr[j] = max(prev[j], curr[j-1])
			}
		}
		prev, curr = curr, prev
	}
	lcs := prev[len(b)]
	return len(b) - lcs, len(a) - lcs
}
