package project

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"denova/internal/book"
	"denova/internal/portablepath"
	"denova/internal/revisionfile"
	workspacelayout "denova/internal/workspace"
)

const storeMigrationVersion = 4

type migrationReceipt struct {
	Version     int       `json:"version"`
	CompletedAt time.Time `json:"completed_at"`
	Copied      []string  `json:"copied"`
}

type preparedProjectStore struct {
	layout             Layout
	storeDirName       string
	receipt            string
	receiptSize        int64
	receiptModTimeNano int64
	bookMetaReady      bool
}

func (r *Registry) Layout(record Record) (Layout, error) {
	if r == nil || strings.TrimSpace(r.denovaDir) == "" {
		return Layout{}, fmt.Errorf("Denova data directory is required")
	}
	if err := ValidateID(record.ID); err != nil {
		return Layout{}, err
	}
	if err := validateStoreDirName(record.StoreDirName); err != nil {
		return Layout{}, err
	}
	workspace, err := r.resolveLocation(record.Location)
	if err != nil {
		return Layout{}, err
	}
	r.storeMu.Lock()
	prepared, ok := r.preparedStores[record.ID]
	r.storeMu.Unlock()
	if ok && prepared.layout.Type == record.Type && prepared.storeDirName == record.StoreDirName && prepared.layout.ContentRoot == workspace {
		return prepared.layout, nil
	}
	return r.buildLayout(record, workspace)
}

func (r *Registry) layoutUnlocked(record Record) (Layout, error) {
	if r == nil || strings.TrimSpace(r.denovaDir) == "" {
		return Layout{}, fmt.Errorf("Denova data directory is required")
	}
	if err := ValidateID(record.ID); err != nil {
		return Layout{}, err
	}
	if err := validateStoreDirName(record.StoreDirName); err != nil {
		return Layout{}, err
	}
	workspace, err := r.resolveLocation(record.Location)
	if err != nil {
		return Layout{}, err
	}
	return r.buildLayout(record, workspace)
}

func (r *Registry) buildLayout(record Record, workspace string) (Layout, error) {
	paths := []string{storeDirectoryName + "/" + record.StoreDirName}
	if record.Location.Kind == LocationManaged && record.Location.Path != "." {
		paths = append(paths, record.Location.Path)
	}
	if err := portablepath.CheckPaths(r.denovaDir, paths...); err != nil {
		return Layout{}, fmt.Errorf("inspect Project paths: %w", err)
	}
	return Layout{
		ProjectID: record.ID, Type: record.Type, ContentRoot: workspace,
		StoreRoot: filepath.Join(r.denovaDir, storeDirectoryName, record.StoreDirName),
	}, nil
}

// EnsureStore creates the Project Store directory and writes its current schema receipt idempotently.
func (r *Registry) EnsureStore(record Record) (Layout, error) {
	r.storeMu.Lock()
	defer r.storeMu.Unlock()

	if prepared, ok := r.preparedStores[record.ID]; ok &&
		prepared.layout.Type == record.Type &&
		prepared.storeDirName == record.StoreDirName {
		if workspace, err := r.resolveLocation(record.Location); err == nil && workspace == prepared.layout.ContentRoot {
			receiptPath := filepath.Join(prepared.layout.StoreRoot, "migration.json")
			if info, err := os.Stat(receiptPath); err == nil &&
				prepared.receiptSize > 0 &&
				info.Size() == prepared.receiptSize &&
				info.ModTime().UnixNano() == prepared.receiptModTimeNano {
				if record.Type != TypeBook || prepared.bookMetaReady {
					return prepared.layout, nil
				}
				if err := r.prepareBookStore(prepared.layout); err == nil {
					prepared.bookMetaReady = true
					r.preparedStores[record.ID] = prepared
					return prepared.layout, nil
				}
			} else if raw, err := os.ReadFile(receiptPath); err == nil && string(raw) == prepared.receipt {
				if info, statErr := os.Stat(receiptPath); statErr == nil {
					prepared.receiptSize, prepared.receiptModTimeNano = info.Size(), info.ModTime().UnixNano()
					r.preparedStores[record.ID] = prepared
				}
				if record.Type != TypeBook || prepared.bookMetaReady {
					return prepared.layout, nil
				}
				if err := r.prepareBookStore(prepared.layout); err == nil {
					prepared.bookMetaReady = true
					r.preparedStores[record.ID] = prepared
					return prepared.layout, nil
				}
			}
		}
	}

	layout, err := r.layoutUnlocked(record)
	if err != nil {
		return Layout{}, err
	}
	if err := portablepath.CheckPaths(layout.StoreRoot, "migration.json", "meta.json"); err != nil {
		return Layout{}, fmt.Errorf("inspect Project Store metadata: %w", err)
	}
	receiptPath := filepath.Join(layout.StoreRoot, "migration.json")
	if prepared, ok := r.preparedStores[record.ID]; ok && prepared.layout == layout {
		if raw, err := os.ReadFile(receiptPath); err == nil && string(raw) == prepared.receipt {
			if err := r.prepareBookStore(layout); err != nil {
				return Layout{}, err
			}
			prepared.storeDirName = record.StoreDirName
			prepared.bookMetaReady = record.Type == TypeBook
			r.preparedStores[record.ID] = prepared
			return layout, nil
		}
	}
	if err := os.MkdirAll(layout.StoreRoot, 0o700); err != nil {
		return Layout{}, fmt.Errorf("create Project Store: %w", err)
	}
	raw, err := os.ReadFile(receiptPath)
	if errors.Is(err, os.ErrNotExist) {
		encoded, err := json.MarshalIndent(migrationReceipt{Version: storeMigrationVersion, CompletedAt: time.Now().UTC(), Copied: []string{}}, "", "  ")
		if err != nil {
			return Layout{}, err
		}
		raw = append(encoded, '\n')
		if err := writeFileAtomic(receiptPath, raw, 0o600); err != nil {
			return Layout{}, fmt.Errorf("write Project Store migration receipt: %w", err)
		}
	} else if err != nil {
		return Layout{}, fmt.Errorf("read Project Store migration receipt: %w", err)
	} else {
		var receipt migrationReceipt
		if err := json.Unmarshal(raw, &receipt); err != nil {
			return Layout{}, fmt.Errorf("decode Project Store migration receipt: %w", err)
		}
		if receipt.Version != storeMigrationVersion {
			return Layout{}, fmt.Errorf("Project Store migration receipt version %d does not match supported version %d", receipt.Version, storeMigrationVersion)
		}
	}
	if err := r.prepareBookStore(layout); err != nil {
		return Layout{}, err
	}
	if r.preparedStores == nil {
		r.preparedStores = make(map[string]preparedProjectStore)
	}
	var receiptSize, receiptModTimeNano int64
	if info, statErr := os.Stat(receiptPath); statErr == nil {
		receiptSize, receiptModTimeNano = info.Size(), info.ModTime().UnixNano()
	}
	r.preparedStores[layout.ProjectID] = preparedProjectStore{
		layout: layout, storeDirName: record.StoreDirName,
		receipt: string(raw), receiptSize: receiptSize, receiptModTimeNano: receiptModTimeNano,
		bookMetaReady: record.Type == TypeBook,
	}
	return layout, nil
}

func (r *Registry) prepareBookStore(layout Layout) error {
	if layout.Type != TypeBook {
		return nil
	}
	if _, err := os.Stat(filepath.Join(layout.StoreRoot, "meta.json")); err != nil {
		if err := book.NewMetaStore(r.denovaDir).MigrateLegacy(layout.ContentRoot, layout.StoreRoot); err != nil {
			return fmt.Errorf("migrate Book metadata: %w", err)
		}
	}
	return nil
}

// repairIncompleteBookRegistrations corrects only failed registrations caused
// by mistaking a user data root for Book-private state. Completed Book Stores
// and directories with actual Book markers retain their explicit type.
func (r *Registry) repairIncompleteBookRegistrations(data *registryData, original []byte) (bool, error) {
	var repaired []string
	for i := range data.Projects {
		rec := &data.Projects[i]
		if rec.Type != TypeBook || isBookWorkspace(rec.WorkspacePath) || !workspacelayout.IsUserDataRoot(workspacelayout.Dir(rec.WorkspacePath)) {
			continue
		}
		layout, err := r.Layout(*rec)
		if err != nil {
			return false, err
		}
		if err := portablepath.CheckPath(layout.StoreRoot, "migration.json"); err != nil {
			return false, err
		}
		if _, err := os.Lstat(filepath.Join(layout.StoreRoot, "migration.json")); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("inspect incomplete Project Store migration: %w", err)
		}
		rec.Type, rec.UpdatedAt = TypeGeneral, time.Now().UTC()
		if data.CurrentBookID == rec.ID {
			data.CurrentBookID = ""
		}
		repaired = append(repaired, rec.ID)
	}
	if len(repaired) == 0 {
		return false, nil
	}
	digest := sha256.Sum256(original)
	relative := fmt.Sprintf("backups/project-classification-v1/projects-%x.json", digest[:8])
	if err := portablepath.CheckPath(r.denovaDir, relative); err != nil {
		return false, err
	}
	backup := filepath.Join(r.denovaDir, filepath.FromSlash(relative))
	if existing, err := os.ReadFile(backup); errors.Is(err, os.ErrNotExist) {
		if err := writeFileAtomic(backup, original, 0o600); err != nil {
			return false, fmt.Errorf("back up Project Registry before classification repair: %w", err)
		}
	} else if err != nil {
		return false, err
	} else if !bytes.Equal(existing, original) {
		return false, fmt.Errorf("Project classification backup does not match original registry")
	}
	slog.Info("Repairing incomplete Book registrations as General Projects", "project_ids", repaired, "backup", relative)
	return true, nil
}

func writeFileAtomic(p string, data []byte, mode os.FileMode) error {
	if strings.TrimSpace(p) == "" {
		return fmt.Errorf("state path is required")
	}
	_, err := revisionfile.Mutate(context.Background(), p, revisionfile.Options{FileMode: cmp.Or(mode, os.FileMode(0o600)), DirectoryMode: 0o700}, func(revisionfile.Snapshot) ([]byte, error) {
		return data, nil
	})
	return err
}
