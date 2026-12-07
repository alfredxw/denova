package versions

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	workspacefs "denova/internal/workspace/fs"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func (s *Service) Diff(id string, options VersionDiffOptions) (VersionDiff, error) {
	pathFilter, comparison := strings.TrimSpace(options.Path), options.Comparison
	baseOverride := strings.TrimSpace(options.BaseID)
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
	var originalReader func(string) ([]byte, error)
	var modifiedReader func(string) ([]byte, error)

	switch comparison {
	case VersionDiffComparisonWorkspace:
		snapshot, snapshotErr := s.collectWorkspaceSnapshot(nil)
		if snapshotErr != nil {
			return VersionDiff{}, snapshotErr
		}
		baseline, indexErr := s.commitFileIndex(version.ID)
		if indexErr != nil {
			return VersionDiff{}, indexErr
		}
		diff.Changes = diffFileStates(baseline, snapshot.byPath)
		originalReader, err = s.indexedFileReader(baseline)
		if err != nil {
			return VersionDiff{}, err
		}
		modifiedReader = func(rel string) ([]byte, error) {
			return os.ReadFile(filepath.Join(s.workspace, filepath.FromSlash(rel)))
		}
	case VersionDiffComparisonParent:
		selected, indexErr := s.commitFileIndex(version.ID)
		if indexErr != nil {
			return VersionDiff{}, indexErr
		}
		baseID, baseVersion, parentErr := s.parentVersion(version.ID)
		if parentErr != nil {
			return VersionDiff{}, parentErr
		}
		baseline := map[string]versionFileData{}
		if baseID != "" {
			baseline, indexErr = s.commitFileIndex(baseID)
			if indexErr != nil {
				return VersionDiff{}, indexErr
			}
		}
		diff.BaseVersion = baseVersion
		diff.Changes = diffFileStates(baseline, selected)
		originalReader, err = s.indexedFileReader(baseline)
		if err != nil {
			return VersionDiff{}, err
		}
		modifiedReader, err = s.indexedFileReader(selected)
		if err != nil {
			return VersionDiff{}, err
		}
	case VersionDiffComparisonRange:
		if baseOverride == "" {
			return VersionDiff{}, errors.New("base snapshot id is required for range diff")
		}
		baseEntry, baseErr := s.findVersion(baseOverride)
		if baseErr != nil {
			return VersionDiff{}, baseErr
		}
		// When caller passes a turn checkpoint id as base, allow direct commit comparison.
		baseline, indexErr := s.commitFileIndex(baseEntry.ID)
		if indexErr != nil {
			return VersionDiff{}, indexErr
		}
		selected, indexErr := s.commitFileIndex(version.ID)
		if indexErr != nil {
			return VersionDiff{}, indexErr
		}
		diff.BaseVersion = &baseEntry
		diff.Changes = diffFileStates(baseline, selected)
		originalReader, err = s.indexedFileReader(baseline)
		if err != nil {
			return VersionDiff{}, err
		}
		modifiedReader, err = s.indexedFileReader(selected)
		if err != nil {
			return VersionDiff{}, err
		}
	default:
		return VersionDiff{}, errors.New("unsupported version diff comparison")
	}

	if len(options.Paths) > 0 {
		allowed := make(map[string]bool, len(options.Paths))
		for _, p := range options.Paths {
			clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(p))))
			if clean != "" && clean != "." {
				allowed[clean] = true
			}
		}
		filtered := make([]VersionChange, 0, len(diff.Changes))
		for _, ch := range diff.Changes {
			if allowed[ch.Path] {
				filtered = append(filtered, ch)
			}
		}
		diff.Changes = filtered
	}

	if pathFilter == "" {
		changes := diff.Changes
		if options.Initial && len(changes) > 50 {
			changes = changes[:1]
			diff.FilesComplete = false
		}
		maxBytes := options.MaxTotalBytes
		if maxBytes <= 0 {
			maxBytes = defaultDiffMaxTotalBytes
		}
		diff.Files = make([]VersionFileDiff, 0, len(changes))
		totalBytes := 0
		for idx, change := range changes {
			file, fileErr := readVersionFileDiff(s.workspace, change.Path, change.Status, originalReader, modifiedReader)
			if fileErr != nil {
				return VersionDiff{}, fileErr
			}
			size := len(file.Original) + len(file.Modified)
			if idx > 0 && totalBytes+size > maxBytes {
				diff.FilesComplete = false
				break
			}
			totalBytes += size
			diff.Files = append(diff.Files, file)
		}
		return diff, nil
	}
	file, err := readVersionFileDiff(s.workspace, pathFilter, versionChangeStatus(diff.Changes, pathFilter), originalReader, modifiedReader)
	if err != nil {
		return VersionDiff{}, err
	}
	diff.Path = file.Path
	diff.Original = file.Original
	diff.Modified = file.Modified
	diff.BeforeSHA256 = file.BeforeSHA256
	diff.AfterSHA256 = file.AfterSHA256
	diff.Text = file.Text
	diff.Binary = file.Binary
	diff.MissingInOriginal = file.MissingInOriginal
	diff.MissingInModified = file.MissingInModified
	return diff, nil
}

func (s *Service) indexedFileReader(index map[string]versionFileData) (func(string) ([]byte, error), error) {
	repo, err := s.openVersionRepo()
	if err != nil {
		return nil, err
	}
	return func(rel string) ([]byte, error) {
		file, found := index[rel]
		if !found {
			return nil, object.ErrFileNotFound
		}
		blob, err := repo.BlobObject(plumbing.NewHash(file.Hash))
		if err != nil {
			return nil, err
		}
		reader, err := blob.Reader()
		if err != nil {
			return nil, err
		}
		defer reader.Close()
		return io.ReadAll(reader)
	}, nil
}

func readVersionFileDiff(workspace, relPath, status string, originalReader, modifiedReader func(string) ([]byte, error)) (VersionFileDiff, error) {
	if _, err := safeVisiblePath(workspace, relPath); err != nil {
		return VersionFileDiff{}, err
	}
	file := VersionFileDiff{
		Path:   filepath.ToSlash(filepath.Clean(filepath.FromSlash(relPath))),
		Status: status,
	}
	original, originalErr := originalReader(file.Path)
	modified, modifiedErr := modifiedReader(file.Path)
	if errors.Is(originalErr, object.ErrFileNotFound) {
		file.MissingInOriginal = true
	} else if originalErr != nil {
		return VersionFileDiff{}, originalErr
	} else {
		file.BeforeSHA256 = workspacefs.Revision(original)
	}
	if errors.Is(modifiedErr, os.ErrNotExist) || errors.Is(modifiedErr, object.ErrFileNotFound) {
		file.MissingInModified = true
	} else if modifiedErr != nil {
		return VersionFileDiff{}, modifiedErr
	} else {
		file.AfterSHA256 = workspacefs.Revision(modified)
	}
	if isTextBytes(original) && isTextBytes(modified) {
		file.Text = true
		file.Original = string(original)
		file.Modified = string(modified)
		file.Additions, file.Deletions = countLineDiff(file.Original, file.Modified)
	} else {
		file.Binary = true
	}
	return file, nil
}

func versionChangeStatus(changes []VersionChange, relPath string) string {
	cleanPath := filepath.ToSlash(filepath.Clean(filepath.FromSlash(relPath)))
	for _, change := range changes {
		if change.Path == cleanPath {
			return change.Status
		}
	}
	return ""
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
	if err != nil {
		return "", nil, err
	}
	return parent.Hash.String(), &entry, nil
}

// ReadFileAtVersion reads one file directly from a snapshot commit (or turn run_id).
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
	changes := make([]VersionChange, 0)
	seen := map[string]bool{}
	for rel, file := range target {
		seen[rel] = true
		oldFile, ok := baseline[rel]
		if !ok {
			changes = append(changes, VersionChange{Path: rel, Status: "added"})
			continue
		}
		if oldFile.Hash != file.Hash || oldFile.Mode != file.Mode {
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
