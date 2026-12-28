// Package revisionfile serializes revisioned file mutations by canonical path
// and commits their bytes with an atomic, durable replacement.
package revisionfile

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"denova/internal/concurrency"
	"denova/internal/localfs"
)

const MissingRevision = "missing"

// ErrRevisionConflict identifies a compare-and-swap write whose base revision
// no longer matches the exact bytes on disk.
var ErrRevisionConflict = errors.New("file revision conflict")

var mutationLocks = concurrency.NewKeyedLock(canonicalPath)

// Options controls permissions used when a mutation creates a new path.
// Existing file permissions are preserved.
type Options struct {
	FileMode      os.FileMode
	DirectoryMode os.FileMode
}

// Snapshot is the exact byte state observed under the path mutation lock.
type Snapshot struct {
	Content  []byte
	Revision string
	Exists   bool
	Mode     os.FileMode
}

// Result describes the committed state after a mutation.
type Result struct {
	Revision string
	Changed  bool
}

// Mutator derives replacement bytes from the latest locked snapshot.
type Mutator func(Snapshot) ([]byte, error)

// ConflictError reports both sides of a failed compare-and-swap operation.
type ConflictError struct {
	Path     string
	Expected string
	Actual   string
}

func (e *ConflictError) Error() string {
	if e == nil {
		return ErrRevisionConflict.Error()
	}
	return fmt.Sprintf("%s: path=%s expected=%s actual=%s", ErrRevisionConflict, e.Path, e.Expected, e.Actual)
}

func (e *ConflictError) Unwrap() error { return ErrRevisionConflict }

// Revision returns the stable content-addressed revision used by file CAS.
func Revision(content []byte) string {
	sum := sha256.Sum256(content)
	return fmt.Sprintf("sha256:%x", sum[:])
}

// Read returns one exact snapshot while excluding in-process mutations of the
// same canonical path.
func Read(ctx context.Context, path string) (Snapshot, error) {
	if strings.TrimSpace(path) == "" {
		return Snapshot{}, errors.New("revision file path is empty")
	}
	unlock := mutationLocks.RLock(path)
	defer unlock()
	if err := nonNilContext(ctx).Err(); err != nil {
		return Snapshot{}, err
	}
	return readSnapshot(path)
}

// Mutate holds the canonical path lock across read, domain transformation and
// atomic replacement. The callback must not call Read or Mutate for this path.
func Mutate(ctx context.Context, path string, options Options, mutate Mutator) (Result, error) {
	if strings.TrimSpace(path) == "" {
		return Result{}, errors.New("revision file path is empty")
	}
	if mutate == nil {
		return Result{}, errors.New("revision file mutator is nil")
	}
	unlock := mutationLocks.Lock(path)
	defer unlock()
	if err := nonNilContext(ctx).Err(); err != nil {
		return Result{}, err
	}
	current, err := readSnapshot(path)
	if err != nil {
		return Result{}, err
	}
	next, err := mutate(current)
	if err != nil {
		return Result{}, err
	}
	if current.Exists && bytes.Equal(current.Content, next) {
		return Result{Revision: current.Revision, Changed: false}, nil
	}
	if err := atomicReplace(path, next, mutationMode(current, options), directoryMode(options)); err != nil {
		return Result{}, err
	}
	return Result{Revision: Revision(next), Changed: true}, nil
}

// ReplaceIfRevision atomically replaces a file when expectedRevision still
// matches. An empty expected revision intentionally performs a blind write.
func ReplaceIfRevision(ctx context.Context, path, expectedRevision string, content []byte, options Options) (Result, error) {
	return Mutate(ctx, path, options, func(current Snapshot) ([]byte, error) {
		if expectedRevision != "" && current.Revision != expectedRevision {
			return nil, &ConflictError{Path: path, Expected: expectedRevision, Actual: current.Revision}
		}
		return content, nil
	})
}

// LockedFiles holds the same canonical locks used by ordinary document writes.
// The caller owns durable transaction records and rollback; callbacks must not
// call Read or Mutate on these paths while the batch is locked.
type LockedFiles struct{ snapshots map[string]Snapshot }

func WithFiles(ctx context.Context, paths []string, operation func(*LockedFiles) error) error {
	keys := make([]string, 0, len(paths))
	for _, path := range paths {
		keys = append(keys, canonicalPath(path))
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	unlocks := make([]func(), 0, len(keys))
	defer func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}()
	for _, key := range keys {
		unlocks = append(unlocks, mutationLocks.Lock(key))
	}
	if err := nonNilContext(ctx).Err(); err != nil {
		return err
	}
	files := &LockedFiles{snapshots: make(map[string]Snapshot, len(keys))}
	for _, key := range keys {
		snapshot, err := readSnapshot(key)
		if err != nil {
			return err
		}
		files.snapshots[key] = snapshot
	}
	return operation(files)
}

func (f *LockedFiles) Snapshot(path string) (Snapshot, error) {
	snapshot, ok := f.snapshots[canonicalPath(path)]
	if !ok {
		return Snapshot{}, fmt.Errorf("path is outside locked batch")
	}
	return snapshot, nil
}

// Replace updates the locked snapshot even on a durability error, allowing the
// transaction owner to inspect/restore a rename that reached the filesystem.
func (f *LockedFiles) Replace(path string, content []byte, exists bool) error {
	key := canonicalPath(path)
	current, err := f.Snapshot(key)
	if err != nil {
		return err
	}
	if exists {
		err = atomicReplace(key, content, mutationMode(current, Options{}), directoryMode(Options{}))
	} else if current.Exists {
		if err = os.Remove(key); err == nil {
			err = localfs.SyncDirectory(filepath.Dir(key))
		}
	}
	if snapshot, readErr := readSnapshot(key); readErr == nil {
		f.snapshots[key] = snapshot
	} else if err == nil {
		return readErr
	}
	return err
}

func readSnapshot(path string) (Snapshot, error) {
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return Snapshot{Revision: MissingRevision}, nil
	}
	if err != nil {
		return Snapshot{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Snapshot{}, err
	}
	if !info.Mode().IsRegular() {
		return Snapshot{}, fmt.Errorf("revision file path is not a regular file: %s", path)
	}
	content, err := io.ReadAll(file)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Content: content, Revision: Revision(content), Exists: true, Mode: info.Mode()}, nil
}

func atomicReplace(path string, content []byte, fileMode, dirMode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".denova-*")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer func() {
		_ = temp.Close()
		_ = os.Remove(tempPath)
	}()
	if err := temp.Chmod(fileMode); err != nil {
		return err
	}
	if _, err := temp.Write(content); err != nil {
		return err
	}
	if err := temp.Sync(); err != nil {
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return err
	}
	if err := localfs.SyncDirectory(dir); err != nil {
		return fmt.Errorf("sync revision file directory: %w", err)
	}
	return nil
}

// canonicalPath resolves the longest existing prefix so symlink aliases share
// one lock even when the target file or one of its child directories is new.
func canonicalPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	abs = filepath.Clean(abs)
	prefix := abs
	var suffix []string
	for {
		if _, err := os.Lstat(prefix); err == nil {
			if resolved, err := filepath.EvalSymlinks(prefix); err == nil {
				for i := len(suffix) - 1; i >= 0; i-- {
					resolved = filepath.Join(resolved, suffix[i])
				}
				return filepath.Clean(resolved)
			}
			break
		}
		parent := filepath.Dir(prefix)
		if parent == prefix {
			break
		}
		suffix = append(suffix, filepath.Base(prefix))
		prefix = parent
	}
	return abs
}

func mutationMode(current Snapshot, options Options) os.FileMode {
	if current.Exists {
		return current.Mode.Perm()
	}
	return cmp.Or(options.FileMode.Perm(), os.FileMode(0o644))
}

func directoryMode(options Options) os.FileMode {
	return cmp.Or(options.DirectoryMode.Perm(), os.FileMode(0o755))
}

func nonNilContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
