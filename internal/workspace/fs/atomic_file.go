package workspacefs

import (
	cryptorand "crypto/rand"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"denova/internal/localfs"
)

const defaultVisibleFileMode os.FileMode = 0o644

func visibleParentRel(rel string) string {
	parent := path.Dir(filepath.ToSlash(rel))
	if parent == "" {
		return "."
	}
	return parent
}

func ensureVisibleParent(root *os.Root, parent string) error {
	if parent == "." || parent == "" {
		return nil
	}
	current := "."
	for _, component := range strings.Split(parent, "/") {
		if component == "" || component == "." {
			continue
		}
		next := path.Join(current, component)
		info, err := root.Lstat(filepath.FromSlash(next))
		if errors.Is(err, os.ErrNotExist) {
			if mkErr := root.Mkdir(filepath.FromSlash(next), 0o755); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
				return mkErr
			}
			_ = localfs.SyncRootDirectory(root, current)
			info, err = root.Lstat(filepath.FromSlash(next))
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return newError(ErrorCodeConflict, "workspace parent path is not a regular directory", map[string]any{"path": next, "workspace_mutated": false})
		}
		current = next
	}
	return nil
}

func (s *Service) atomicWriteVisibleFile(rel string, content []byte, requestedMode *os.FileMode) error {
	root, err := s.openWorkspaceRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	parent := visibleParentRel(rel)
	if err := ensureVisibleParent(root, parent); err != nil {
		return err
	}
	mode := defaultVisibleFileMode
	if requestedMode != nil {
		mode = requestedMode.Perm()
	} else if info, statErr := root.Lstat(filepath.FromSlash(rel)); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return newError(ErrorCodeConflict, "workspace path is not a regular file", map[string]any{"path": rel, "workspace_mutated": false})
		}
		mode = info.Mode().Perm()
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	var random [8]byte
	if _, err := cryptorand.Read(random[:]); err != nil {
		return err
	}
	tempRel := path.Join(parent, fmt.Sprintf(".%s.denova-%x.tmp", path.Base(rel), random[:]))
	tempPath := filepath.FromSlash(tempRel)
	file, err := root.OpenFile(tempPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	removeTemp := true
	defer func() {
		_ = file.Close()
		if removeTemp {
			_ = root.Remove(tempPath)
		}
	}()
	if requestedMode != nil {
		if err := file.Chmod(mode); err != nil {
			return err
		}
	}
	if _, err := file.Write(content); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := root.Rename(tempPath, filepath.FromSlash(rel)); err != nil {
		return err
	}
	removeTemp = false
	return localfs.SyncRootDirectory(root, parent)
}

func (s *Service) atomicRemoveVisibleFile(rel string) error {
	root, err := s.openWorkspaceRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.Remove(filepath.FromSlash(rel)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return localfs.SyncRootDirectory(root, visibleParentRel(rel))
}
