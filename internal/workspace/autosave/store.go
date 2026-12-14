package autosave

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"denova/internal/localfs"
	"denova/internal/workspace"
)

const (
	directoryName = "conflicts"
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

func (s *Store) Append(ctx context.Context, in Input) (AppendResult, error) {
	if ctx != nil && ctx.Err() != nil {
		return AppendResult{}, ctx.Err()
	}
	in.Resource, in.Scope = strings.TrimSpace(in.Resource), strings.TrimSpace(in.Scope)
	in.ID, in.Strategy = strings.TrimSpace(in.ID), strings.TrimSpace(in.Strategy)
	for _, snap := range []*Snapshot{&in.Base, &in.Local, &in.External, &in.Merged} {
		snap.Revision = strings.TrimSpace(snap.Revision)
	}
	if err := validateInput(s.dataDir, in); err != nil {
		return AppendResult{}, err
	}
	paths := make([][]string, len(in.ConflictPaths))
	for i, p := range in.ConflictPaths {
		paths[i] = slices.Clone(p)
	}
	cloneSnap := func(sn Snapshot) Snapshot { return Snapshot{Revision: sn.Revision, Value: bytes.Clone(sn.Value)} }
	record := Record{
		Version: recordVersion, ID: "autosave-conflict-" + cryptorand.Text(),
		CreatedAt: time.Now().UTC(), Resource: in.Resource, Scope: in.Scope, ResourceID: in.ID,
		Base: cloneSnap(in.Base), Local: cloneSnap(in.Local), External: cloneSnap(in.External), Merged: cloneSnap(in.Merged),
		Strategy: in.Strategy, ConflictPaths: paths,
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return AppendResult{}, fmt.Errorf("encode autosave conflict: %w", err)
	}
	name := record.ID + ".json"
	if err := writeConflictRecord(ctx, s.dataDir, name, append(data, '\n')); err != nil {
		return AppendResult{}, err
	}
	return AppendResult{Record: record, Path: filepath.Join(s.dataDir, directoryName, name)}, nil
}

func validateInput(dataDir string, in Input) error {
	if dataDir == "" {
		return fmt.Errorf("%w: data directory is required", ErrInvalidInput)
	}
	for _, f := range [][2]string{{"resource", in.Resource}, {"scope", in.Scope}, {"id", in.ID}, {"strategy", in.Strategy}} {
		if f[1] == "" {
			return fmt.Errorf("%w: %s is required", ErrInvalidInput, f[0])
		}
	}
	for _, s := range []struct {
		k string
		v json.RawMessage
	}{{"base", in.Base.Value}, {"local", in.Local.Value}, {"external", in.External.Value}, {"merged", in.Merged.Value}} {
		if len(s.v) == 0 || !json.Valid(s.v) {
			return fmt.Errorf("%w: %s.value must be valid JSON", ErrInvalidInput, s.k)
		}
	}
	if len(in.ConflictPaths) == 0 {
		return fmt.Errorf("%w: conflict_paths must contain at least one path", ErrInvalidInput)
	}
	return nil
}

func writeConflictRecord(ctx context.Context, dataDir, name string, data []byte) error {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return fmt.Errorf("create Denova data directory: %w", err)
	}
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return fmt.Errorf("open Denova data directory: %w", err)
	}
	defer root.Close()
	info, err := root.Lstat(directoryName)
	if errors.Is(err, os.ErrNotExist) {
		if mkErr := root.Mkdir(directoryName, 0o700); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
			return fmt.Errorf("create autosave conflict directory: %w", mkErr)
		}
		info, err = root.Lstat(directoryName)
	}
	if err != nil {
		return fmt.Errorf("inspect autosave conflict directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("autosave conflict path is not a real directory")
	}
	if err := root.Chmod(directoryName, 0o700); err != nil {
		return fmt.Errorf("secure autosave conflict directory: %w", err)
	}
	if err := localfs.SyncRootDirectory(root, "."); err != nil {
		return fmt.Errorf("sync Denova data directory: %w", err)
	}
	conflictRoot, err := root.OpenRoot(directoryName)
	if err != nil {
		return fmt.Errorf("open autosave conflict directory: %w", err)
	}
	defer conflictRoot.Close()
	if err := workspace.WriteRootFileAtomic(ctx, conflictRoot, name, data, workspace.RootWriteOptions{
		Mode: 0o600, ForceMode: true, Exclusive: true,
	}); err != nil {
		return fmt.Errorf("commit autosave conflict record: %w", err)
	}
	return nil
}
