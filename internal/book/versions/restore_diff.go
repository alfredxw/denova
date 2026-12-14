package versions

import (
	"context"
	cryptorand "crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"

	"denova/internal/assetstore"
	"denova/internal/book/lore"
	"denova/internal/localfs"
	"denova/internal/revisionfile"
	workspacefs "denova/internal/workspace/fs"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// --- Restore ---

type restorePlanner struct{ service *Service }

func (s *Service) restorePlanner() restorePlanner { return restorePlanner{s} }

func (s *Service) RestorePlan(id string, paths []string, settings VersionAutoSettings) (VersionRestorePlan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restorePlanner().PlanLocked(id, paths, settings)
}

func (s *Service) Restore(id string, settings VersionAutoSettings) (VersionRestoreResult, error) {
	return s.RestoreWithPaths(id, nil, settings)
}

func (s *Service) RestoreWithPaths(id string, paths []string, settings VersionAutoSettings) (VersionRestoreResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.restorePlanner().applyLocked(id, paths, settings, false)
}

func (p restorePlanner) PlanLocked(id string, paths []string, settings VersionAutoSettings) (VersionRestorePlan, error) {
	s := p.service
	version, err := s.findVersion(id)
	if err != nil {
		return VersionRestorePlan{}, err
	}
	scope, normalizedPaths, err := normalizeRestorePaths(s.workspace, paths)
	if err != nil {
		return VersionRestorePlan{}, err
	}
	if scope == VersionRestoreScopePaths {
		if normalizedPaths, err = s.loreRestorePaths(version.ID, normalizedPaths); err != nil {
			return VersionRestorePlan{}, err
		}
	}
	settings = normalizeVersionAutoSettings(settings)
	status, err := s.statusLocked(context.Background(), settings)
	if err != nil {
		return VersionRestorePlan{}, err
	}
	changes, err := s.restoreChanges(version, scope, normalizedPaths)
	if err != nil {
		return VersionRestorePlan{}, err
	}
	planPaths := normalizedPaths
	if scope == VersionRestoreScopeWorkspace {
		planPaths = make([]string, 0, len(changes))
		for _, ch := range changes {
			planPaths = append(planPaths, ch.Path)
		}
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
	warnings := []string{}
	if len(changes) == 0 && len(retainedMedia) == 0 {
		warnings = append(warnings, "目标版本与当前工作区一致，无需恢复")
	}
	if scope == VersionRestoreScopePaths {
		warnings = append(warnings, "文件恢复会作为未保存变更应用，不会移动当前版本")
	}
	willBackup, backupMsg := scope == VersionRestoreScopeWorkspace && !status.Clean, ""
	if willBackup {
		backupMsg = defaultVersionMessage(VersionSourceRollbackBackup)
	}
	return VersionRestorePlan{
		Target: version, Scope: scope, Paths: planPaths, Changes: changes,
		WillCreateBackup: willBackup, CurrentDirty: !status.Clean, BackupMessage: backupMsg, Warnings: warnings, RetainedMedia: retainedMedia,
	}, nil
}

func (p restorePlanner) applyLocked(id string, paths []string, settings VersionAutoSettings, forceBackup bool) (VersionRestoreResult, error) {
	s := p.service
	plan, err := p.PlanLocked(id, paths, settings)
	if err != nil {
		return VersionRestoreResult{}, err
	}
	var backupVersion *VersionEntry
	if (plan.Scope == VersionRestoreScopeWorkspace || forceBackup) && plan.CurrentDirty {
		backup, err := s.createLocked(defaultVersionMessage(VersionSourceRollbackBackup), VersionSourceRollbackBackup, settings)
		if err != nil && !errors.Is(err, ErrVersionClean) {
			return VersionRestoreResult{}, fmt.Errorf("create pre-restore backup: %w", err)
		}
		backupVersion = backup.Version
	}
	if plan.Scope == VersionRestoreScopeWorkspace {
		if err := s.restoreCommitToWorkspace(plan.Target.ID); err != nil {
			return VersionRestoreResult{}, err
		}
	} else if err := s.restorePathsFromCommit(plan.Target.ID, plan.Paths); err != nil {
		return VersionRestoreResult{}, err
	}
	restoredPaths := make([]string, 0, len(plan.Changes))
	for _, ch := range plan.Changes {
		restoredPaths = append(restoredPaths, ch.Path)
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
		clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(p))))
		if !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
	}
	if len(out) == 0 {
		return "", nil, errors.New("restore paths cannot be empty")
	}
	sort.Strings(out)
	return VersionRestoreScopePaths, out, nil
}

func (s *Service) restoreChanges(version VersionEntry, scope string, paths []string) ([]VersionRestoreChange, error) {
	currentFiles, err := s.collectVisibleFiles()
	if err != nil {
		return nil, err
	}
	current := make(map[string]versionFileData, len(currentFiles))
	for _, f := range currentFiles {
		current[f.Path] = f
	}
	target, err := s.commitFiles(version.ID)
	if err != nil {
		return nil, err
	}
	candidates := map[string]bool{}
	if scope == VersionRestoreScopePaths {
		for _, p := range paths {
			candidates[p] = true
		}
	} else {
		for p := range current {
			candidates[p] = true
		}
		for p := range target {
			candidates[p] = true
		}
	}
	sorted := make([]string, 0, len(candidates))
	for p := range candidates {
		sorted = append(sorted, p)
	}
	sort.Strings(sorted)
	changes := []VersionRestoreChange{}
	for _, p := range sorted {
		cf, cok := current[p]
		tf, tok := target[p]
		if (!cok && !tok) || (cok && tok && cf.Hash == tf.Hash) {
			continue
		}
		status := "modified"
		if !tok {
			status = "deleted"
		} else if !cok {
			status = "added"
		}
		text := (!cok || cf.Text) && (!tok || tf.Text)
		changes = append(changes, VersionRestoreChange{Path: p, Status: status, Text: text, Binary: !text, MissingInVersion: !tok, MissingInWorkspace: !cok})
	}
	return changes, nil
}

func (s *Service) restoreCommitToWorkspace(id string) error {
	repo, err := s.openVersionRepo()
	if err != nil {
		return err
	}
	if err := s.withProtectedExcludedWorkspaceDirs(func() error {
		return s.preservingNewerLoreMedia(id, func() error { return s.gitStore().CheckoutWhole(repo, id) })
	}); err != nil {
		return err
	}
	if err := removeVersionExcludedIndexEntries(repo); err != nil {
		return err
	}
	if err := s.removeVisibleFilesAbsentFromCommit(id); err != nil {
		return err
	}
	return repo.Storer.SetReference(plumbing.NewHashReference(versionCurrentReference, plumbing.NewHash(strings.TrimSpace(id))))
}

func (s *Service) restorePathsFromCommit(id string, paths []string) error {
	target, err := s.commitFiles(id)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(s.workspace)
	if err != nil {
		return err
	}
	defer root.Close()
	type entry struct {
		rel                    string
		targetData, beforeData []byte
		beforeMode             os.FileMode
		targetExists, before   bool
	}
	plan := make([]entry, 0, len(paths))
	for _, p := range paths {
		if _, err := safeVisiblePath(s.workspace, p); err != nil {
			return err
		}
		rel := filepath.ToSlash(filepath.Clean(filepath.FromSlash(p)))
		if err := validateSelectiveRestoreParent(root, rel); err != nil {
			return fmt.Errorf("invalid restore parent %s: %w", rel, err)
		}
		e := entry{rel: rel}
		_, inTarget := target[rel]
		if !inTarget && assetstore.IsRetained(rel) {
			continue
		}
		if inTarget {
			e.targetExists = true
			if e.targetData, err = s.readCommitFile(id, rel); err != nil {
				return err
			}
		}
		if info, statErr := root.Lstat(filepath.FromSlash(rel)); statErr == nil {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("restore target is not a regular file: %s", rel)
			}
			e.before, e.beforeMode = true, info.Mode().Perm()
			if e.beforeData, err = root.ReadFile(filepath.FromSlash(rel)); err != nil {
				return fmt.Errorf("read pre-restore file %s: %w", rel, err)
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
		if assetstore.IsMetadata(rel) && e.targetExists && e.before {
			if e.targetData, err = assetstore.MergeMetadata(e.targetData, e.beforeData); err != nil {
				return err
			}
		}
		plan = append(plan, e)
	}
	applied := make([]entry, 0, len(plan))
	rollback := func(cause error) error {
		var rbErr error
		for i := len(applied) - 1; i >= 0; i-- {
			e := applied[i]
			if e.before {
				rbErr = errors.Join(rbErr, atomicWriteRestoreFile(root, e.rel, e.beforeData, e.beforeMode))
			} else if err := root.Remove(filepath.FromSlash(e.rel)); err != nil && !errors.Is(err, os.ErrNotExist) {
				rbErr = errors.Join(rbErr, err)
			}
		}
		return errors.Join(cause, rbErr)
	}
	for _, e := range plan {
		applied = append(applied, e)
		if !e.targetExists {
			if err := root.Remove(filepath.FromSlash(e.rel)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return rollback(err)
			}
			continue
		}
		if err := atomicWriteRestoreFile(root, e.rel, e.targetData, 0o644); err != nil {
			return rollback(err)
		}
	}
	if err := s.removeEmptyVisibleDirs(); err != nil {
		return rollback(err)
	}
	return nil
}

func validateSelectiveRestoreParent(root *os.Root, rel string) error {
	parent := path.Dir(filepath.ToSlash(rel))
	if parent == "." {
		return nil
	}
	curr := ""
	for _, part := range strings.Split(parent, "/") {
		curr = path.Join(curr, part)
		info, err := root.Lstat(filepath.FromSlash(curr))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("%s is not a directory", curr)
		}
		child, err := root.OpenRoot(filepath.FromSlash(curr))
		if err != nil {
			return err
		}
		if err := child.Close(); err != nil {
			return err
		}
	}
	return nil
}

func atomicWriteRestoreFile(root *os.Root, rel string, data []byte, mode os.FileMode) error {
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
	if _, err := f.Write(data); err != nil {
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

func (s *Service) loreRestorePaths(id string, paths []string) ([]string, error) {
	if !slices.Contains(paths, lore.ItemsRelativePath) {
		return paths, nil
	}
	target, err := s.commitFiles(id)
	if err != nil {
		return nil, err
	}
	if _, ok := target[lore.ItemsRelativePath]; !ok {
		return paths, nil
	}
	data, err := s.readCommitFile(id, lore.ItemsRelativePath)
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

func (s *Service) preservingNewerLoreMedia(id string, restore func() error) (result error) {
	target, err := s.commitFiles(id)
	if err != nil {
		return err
	}
	files, err := s.collectVisibleFiles()
	if err != nil {
		return err
	}
	saved, err := os.MkdirTemp(filepath.Dir(s.workspace), ".denova-media-restore-")
	if err != nil {
		return err
	}
	var names []string
	for _, f := range files {
		if !assetstore.IsRetained(f.Path) {
			continue
		}
		if _, ok := target[f.Path]; ok && !assetstore.IsMetadata(f.Path) {
			continue
		}
		if err := copyRestoreMedia(f.Abs, filepath.Join(saved, filepath.FromSlash(f.Path))); err != nil {
			_ = os.RemoveAll(saved)
			return err
		}
		names = append(names, f.Path)
	}
	defer func() {
		var rErr error
		for _, name := range names {
			src, dst := filepath.Join(saved, filepath.FromSlash(name)), filepath.Join(s.workspace, filepath.FromSlash(name))
			if assetstore.IsMetadata(name) {
				if prev, err := os.ReadFile(src); err != nil {
					rErr = errors.Join(rErr, err)
				} else {
					_, merr := revisionfile.Mutate(context.Background(), dst, revisionfile.Options{}, func(snap revisionfile.Snapshot) ([]byte, error) {
						return assetstore.MergeMetadata(snap.Content, prev)
					})
					rErr = errors.Join(rErr, merr)
				}
			} else {
				rErr = errors.Join(rErr, copyRestoreMedia(src, dst))
			}
		}
		if rErr != nil {
			result = errors.Join(result, fmt.Errorf("restore retained media from %s: %w", saved, rErr))
			return
		}
		result = errors.Join(result, os.RemoveAll(saved))
	}()
	return restore()
}

func copyRestoreMedia(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, cerr := io.Copy(out, in)
	return errors.Join(cerr, out.Close())
}

func (s *Service) removeVisibleFilesAbsentFromCommit(id string) error {
	target, err := s.commitFiles(id)
	if err != nil {
		return err
	}
	files, err := s.collectVisibleFiles()
	if err != nil {
		return err
	}
	for _, f := range files {
		if assetstore.IsRetained(f.Path) {
			continue
		}
		if _, ok := target[f.Path]; !ok {
			if err := os.Remove(f.Abs); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return s.removeEmptyVisibleDirs()
}

func (s *Service) withProtectedExcludedWorkspaceDirs(fn func() error) error {
	temp, err := os.MkdirTemp(filepath.Dir(s.workspace), ".denova-version-restore-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	type dirMove struct{ src, dst string }
	var moves []dirMove
	restoreMoves := func() error {
		for i := len(moves) - 1; i >= 0; i-- {
			if err := os.MkdirAll(filepath.Dir(moves[i].src), 0o755); err != nil {
				return err
			}
			if err := os.RemoveAll(moves[i].src); err != nil {
				return err
			}
			if err := os.Rename(moves[i].dst, moves[i].src); err != nil {
				return err
			}
		}
		return nil
	}
	for i, rel := range versionProtectedExcludedDirs() {
		src := filepath.Join(s.workspace, filepath.FromSlash(rel))
		info, err := os.Stat(src)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			_ = restoreMoves()
			return err
		}
		if !info.IsDir() {
			continue
		}
		dst := filepath.Join(temp, fmt.Sprintf("%02d", i))
		if err := os.Rename(src, dst); err != nil {
			_ = restoreMoves()
			return err
		}
		moves = append(moves, dirMove{src, dst})
	}
	return errors.Join(fn(), restoreMoves())
}

func (s *Service) removeEmptyVisibleDirs() error {
	var dirs []string
	err := filepath.WalkDir(s.workspace, func(p string, e os.DirEntry, walkErr error) error {
		if walkErr != nil || p == s.workspace || !e.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(s.workspace, p)
		if err != nil {
			return nil
		}
		if isVersionExcludedRelPath(filepath.ToSlash(rel)) {
			return filepath.SkipDir
		}
		dirs = append(dirs, p)
		return nil
	})
	if err != nil {
		return err
	}
	sort.SliceStable(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, d := range dirs {
		if entries, err := os.ReadDir(d); err == nil && len(entries) == 0 {
			if err := os.Remove(d); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTEMPTY) && !errors.Is(err, syscall.EEXIST) {
				return err
			}
		}
	}
	return nil
}

// --- Diff & file reading ---

func (s *Service) Diff(id string, options VersionDiffOptions) (VersionDiff, error) {
	pathFilter, comparison, baseOverride := strings.TrimSpace(options.Path), options.Comparison, strings.TrimSpace(options.BaseID)
	if baseOverride != "" && comparison == "" {
		comparison = VersionDiffComparisonRange
	}
	if comparison == "" {
		comparison = VersionDiffComparisonWorkspace
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	version, err := s.findVersion(id)
	if err != nil {
		return VersionDiff{}, err
	}
	diff := VersionDiff{Version: version, Comparison: comparison, FilesComplete: true}
	var origReader, modReader func(string) ([]byte, error)
	switch comparison {
	case VersionDiffComparisonWorkspace:
		snap, err := s.collectWorkspaceSnapshot(nil)
		if err != nil {
			return VersionDiff{}, err
		}
		base, err := s.commitFileIndex(version.ID)
		if err != nil {
			return VersionDiff{}, err
		}
		diff.Changes = diffFileStates(base, snap.byPath)
		if origReader, err = s.indexedFileReader(base); err != nil {
			return VersionDiff{}, err
		}
		modReader = func(rel string) ([]byte, error) { return os.ReadFile(filepath.Join(s.workspace, filepath.FromSlash(rel))) }
	case VersionDiffComparisonParent, VersionDiffComparisonRange:
		selected, err := s.commitFileIndex(version.ID)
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
				if base, err = s.commitFileIndex(baseID); err != nil {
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
			if base, err = s.commitFileIndex(baseEntry.ID); err != nil {
				return VersionDiff{}, err
			}
		}
		diff.Changes = diffFileStates(base, selected)
		if origReader, err = s.indexedFileReader(base); err != nil {
			return VersionDiff{}, err
		}
		if modReader, err = s.indexedFileReader(selected); err != nil {
			return VersionDiff{}, err
		}
	default:
		return VersionDiff{}, errors.New("unsupported version diff comparison")
	}
	if len(options.Paths) > 0 {
		allowed := make(map[string]bool, len(options.Paths))
		for _, p := range options.Paths {
			if clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(p)))); clean != "" && clean != "." {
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
	cleanFilter := filepath.ToSlash(filepath.Clean(filepath.FromSlash(pathFilter)))
	status := ""
	for _, ch := range diff.Changes {
		if ch.Path == cleanFilter {
			status = ch.Status
			break
		}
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

func (s *Service) indexedFileReader(index map[string]versionFileData) (func(string) ([]byte, error), error) {
	repo, err := s.openVersionRepo()
	if err != nil {
		return nil, err
	}
	return func(rel string) ([]byte, error) {
		f, ok := index[rel]
		if !ok {
			return nil, object.ErrFileNotFound
		}
		blob, err := repo.BlobObject(plumbing.NewHash(f.Hash))
		if err != nil {
			return nil, err
		}
		r, err := blob.Reader()
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return io.ReadAll(r)
	}, nil
}

func readVersionFileDiff(workspace, relPath, status string, origReader, modReader func(string) ([]byte, error)) (VersionFileDiff, error) {
	if _, err := safeVisiblePath(workspace, relPath); err != nil {
		return VersionFileDiff{}, err
	}
	f := VersionFileDiff{Path: filepath.ToSlash(filepath.Clean(filepath.FromSlash(relPath))), Status: status}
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
	repo, err := s.openExistingVersionRepo()
	if err != nil {
		return "", nil, err
	}
	if repo == nil {
		return "", nil, ErrVersionNotFound
	}
	hash, err := s.resolveSnapshotHash(repo, id)
	if err != nil {
		return "", nil, err
	}
	commit, err := repo.CommitObject(hash)
	if err != nil {
		if errors.Is(err, plumbing.ErrObjectNotFound) {
			return "", nil, ErrVersionNotFound
		}
		return "", nil, err
	}
	if len(commit.ParentHashes) == 0 {
		return "", nil, nil
	}
	parent, err := repo.CommitObject(commit.ParentHashes[0])
	if err != nil {
		return "", nil, err
	}
	entry, err := versionEntryFromCommit(parent)
	return parent.Hash.String(), &entry, err
}

func (s *Service) ReadFileAtVersion(id, relPath string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := safeVisiblePath(s.workspace, relPath); err != nil {
		return nil, err
	}
	repo, err := s.openExistingVersionRepo()
	if err != nil {
		return nil, err
	}
	if repo == nil {
		return nil, ErrVersionNotFound
	}
	hash, err := s.resolveSnapshotHash(repo, id)
	if err != nil {
		return nil, err
	}
	return s.readCommitFile(hash.String(), filepath.ToSlash(filepath.Clean(filepath.FromSlash(relPath))))
}

func (s *Service) diffChangesFromSnapshot(current workspaceSnapshot, versionID string) ([]VersionChange, error) {
	committed, err := s.commitFileIndex(versionID)
	if err != nil {
		return nil, err
	}
	return diffFileStates(committed, current.byPath), nil
}

func diffFileStates(baseline, target map[string]versionFileData) []VersionChange {
	changes, seen := make([]VersionChange, 0), map[string]bool{}
	for rel, f := range target {
		seen[rel] = true
		if old, ok := baseline[rel]; !ok {
			changes = append(changes, VersionChange{Path: rel, Status: "added"})
		} else if old.Hash != f.Hash || old.Mode != f.Mode {
			changes = append(changes, VersionChange{Path: rel, Status: "modified"})
		}
	}
	for rel := range baseline {
		if !seen[rel] {
			changes = append(changes, VersionChange{Path: rel, Status: "deleted"})
		}
	}
	sort.SliceStable(changes, func(i, j int) bool { return changes[i].Path < changes[j].Path })
	return changes
}

func (s *Service) snapshotFileStats(baseline, target map[string]versionFileData, changes []VersionChange) ([]SnapshotFileStat, []string, error) {
	baseReader, err := s.indexedFileReader(baseline)
	if err != nil {
		return nil, nil, err
	}
	headReader, err := s.indexedFileReader(target)
	if err != nil {
		return nil, nil, err
	}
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
	sort.Strings(paths)
	return stats, paths, nil
}

func countLineDiff(before, after string) (int, int) {
	if before == after {
		return 0, 0
	}
	split := func(s string) []string {
		if s == "" {
			return nil
		}
		lines := strings.Split(s, "\n")
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		return lines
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
