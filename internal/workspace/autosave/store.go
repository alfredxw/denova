package autosave

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"denova/internal/localfs"
)

const (
	DirectoryName = "conflicts"
	recordVersion = 1
)

var ErrInvalidInput = errors.New("invalid autosave conflict input")

type Snapshot struct {
	Revision string          `json:"revision,omitempty"`
	Value    json.RawMessage `json:"value"`
}

type Input struct {
	Resource      string     `json:"resource"`
	Scope         string     `json:"scope"`
	ID            string     `json:"id"`
	Base          Snapshot   `json:"base"`
	Local         Snapshot   `json:"local"`
	External      Snapshot   `json:"external"`
	Merged        Snapshot   `json:"merged"`
	Strategy      string     `json:"strategy"`
	ConflictPaths [][]string `json:"conflict_paths"`
}

type Record struct {
	Version       int        `json:"version"`
	ID            string     `json:"record_id"`
	CreatedAt     time.Time  `json:"created_at"`
	Resource      string     `json:"resource"`
	Scope         string     `json:"scope"`
	ResourceID    string     `json:"id"`
	Base          Snapshot   `json:"base"`
	Local         Snapshot   `json:"local"`
	External      Snapshot   `json:"external"`
	Merged        Snapshot   `json:"merged"`
	Strategy      string     `json:"strategy"`
	ConflictPaths [][]string `json:"conflict_paths"`
}

type AppendResult struct {
	Record Record
	Path   string
}

// Store appends immutable autosave conflict records under one Denova data dir.
type Store struct{ dataDir string }

func NewStore(dataDir string) *Store { return &Store{dataDir: strings.TrimSpace(dataDir)} }

func (s *Store) Append(ctx context.Context, input Input) (AppendResult, error) {
	if err := ctx.Err(); err != nil {
		return AppendResult{}, err
	}
	input.Resource, input.Scope = strings.TrimSpace(input.Resource), strings.TrimSpace(input.Scope)
	input.ID, input.Strategy = strings.TrimSpace(input.ID), strings.TrimSpace(input.Strategy)
	for _, snap := range []*Snapshot{&input.Base, &input.Local, &input.External, &input.Merged} {
		snap.Revision = strings.TrimSpace(snap.Revision)
	}
	if err := validateInput(s.dataDir, input); err != nil {
		return AppendResult{}, err
	}
	var raw [16]byte
	if _, err := cryptorand.Read(raw[:]); err != nil {
		return AppendResult{}, fmt.Errorf("generate autosave conflict id: %w", err)
	}
	paths := make([][]string, len(input.ConflictPaths))
	for i, p := range input.ConflictPaths {
		paths[i] = slices.Clone(p)
	}
	record := Record{
		Version: recordVersion, ID: "autosave-conflict-" + hex.EncodeToString(raw[:]),
		CreatedAt: time.Now().UTC(), Resource: input.Resource, Scope: input.Scope, ResourceID: input.ID,
		Base: cloneSnap(input.Base), Local: cloneSnap(input.Local),
		External: cloneSnap(input.External), Merged: cloneSnap(input.Merged),
		Strategy: input.Strategy, ConflictPaths: paths,
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return AppendResult{}, fmt.Errorf("encode autosave conflict: %w", err)
	}
	root, conflictRoot, err := openConflictRoot(s.dataDir)
	if err != nil {
		return AppendResult{}, err
	}
	defer root.Close()
	defer conflictRoot.Close()

	name := record.ID + ".json"
	if err := writeAtomicRecord(ctx, conflictRoot, name, append(data, '\n')); err != nil {
		return AppendResult{}, err
	}
	return AppendResult{Record: record, Path: filepath.Join(s.dataDir, DirectoryName, name)}, nil
}

func validateInput(dataDir string, input Input) error {
	if strings.TrimSpace(dataDir) == "" {
		return fmt.Errorf("%w: data directory is required", ErrInvalidInput)
	}
	for field, value := range map[string]string{"resource": input.Resource, "scope": input.Scope, "id": input.ID, "strategy": input.Strategy} {
		if value == "" {
			return fmt.Errorf("%w: %s is required", ErrInvalidInput, field)
		}
	}
	for field, snap := range map[string]Snapshot{"base": input.Base, "local": input.Local, "external": input.External, "merged": input.Merged} {
		if len(snap.Value) == 0 || !json.Valid(snap.Value) {
			return fmt.Errorf("%w: %s.value must be valid JSON", ErrInvalidInput, field)
		}
	}
	if len(input.ConflictPaths) == 0 {
		return fmt.Errorf("%w: conflict_paths must contain at least one path", ErrInvalidInput)
	}
	return nil
}

func openConflictRoot(dataDir string) (*os.Root, *os.Root, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, nil, fmt.Errorf("create Denova data directory: %w", err)
	}
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return nil, nil, fmt.Errorf("open Denova data directory: %w", err)
	}
	closeRoot := true
	defer func() {
		if closeRoot {
			_ = root.Close()
		}
	}()
	info, err := root.Lstat(DirectoryName)
	if errors.Is(err, os.ErrNotExist) {
		if mkErr := root.Mkdir(DirectoryName, 0o700); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
			return nil, nil, fmt.Errorf("create autosave conflict directory: %w", mkErr)
		}
		info, err = root.Lstat(DirectoryName)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("inspect autosave conflict directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, nil, fmt.Errorf("autosave conflict path is not a real directory")
	}
	if err := root.Chmod(DirectoryName, 0o700); err != nil {
		return nil, nil, fmt.Errorf("secure autosave conflict directory: %w", err)
	}
	if err := localfs.SyncRootDirectory(root, "."); err != nil {
		return nil, nil, fmt.Errorf("sync Denova data directory: %w", err)
	}
	conflictRoot, err := root.OpenRoot(DirectoryName)
	if err != nil {
		return nil, nil, fmt.Errorf("open autosave conflict directory: %w", err)
	}
	closeRoot = false
	return root, conflictRoot, nil
}

func writeAtomicRecord(ctx context.Context, root *os.Root, name string, data []byte) error {
	var raw [12]byte
	if _, err := cryptorand.Read(raw[:]); err != nil {
		return fmt.Errorf("generate autosave conflict temp name: %w", err)
	}
	tmpName := ".autosave-conflict-" + hex.EncodeToString(raw[:]) + ".tmp"
	f, err := root.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create autosave conflict temp file: %w", err)
	}
	removeTmp := true
	defer func() {
		_ = f.Close()
		if removeTmp {
			_ = root.Remove(tmpName)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return fmt.Errorf("secure autosave conflict temp file: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("write autosave conflict temp file: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync autosave conflict temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close autosave conflict temp file: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := root.Lstat(name); err == nil {
		return fmt.Errorf("autosave conflict record already exists: %s", name)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect autosave conflict target: %w", err)
	}
	if err := root.Rename(tmpName, name); err != nil {
		return fmt.Errorf("commit autosave conflict record: %w", err)
	}
	removeTmp = false
	return localfs.SyncRootDirectory(root, ".")
}

func cloneSnap(s Snapshot) Snapshot {
	return Snapshot{Revision: s.Revision, Value: bytes.Clone(s.Value)}
}
