package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"denova/internal/book"
	"denova/internal/portablepath"
	"denova/internal/revisionfile"
)

const storeMigrationVersion = 4

type migrationReceipt struct {
	Version     int       `json:"version"`
	CompletedAt time.Time `json:"completed_at"`
	Copied      []string  `json:"copied"`
}

type preparedProjectStore struct {
	layout  Layout
	receipt string
}

func (registry *Registry) Layout(record Record) (Layout, error) {
	if registry == nil || strings.TrimSpace(registry.denovaDir) == "" {
		return Layout{}, fmt.Errorf("Denova data directory is required")
	}
	if err := ValidateID(record.ID); err != nil {
		return Layout{}, err
	}
	if err := validateStoreDirName(record.StoreDirName); err != nil {
		return Layout{}, err
	}
	workspace, err := registry.resolveLocation(record.Location)
	if err != nil {
		return Layout{}, err
	}
	storeRelative := storeDirectoryName + "/" + record.StoreDirName
	if record.Location.Kind == LocationManaged && record.Location.Path != "." {
		if err := portablepath.CheckPaths(registry.denovaDir, storeRelative, record.Location.Path); err != nil {
			return Layout{}, fmt.Errorf("inspect Project paths: %w", err)
		}
	} else if err := portablepath.CheckPath(registry.denovaDir, storeRelative); err != nil {
		return Layout{}, fmt.Errorf("inspect Project Store path: %w", err)
	}
	return Layout{
		ProjectID:   record.ID,
		Type:        record.Type,
		ContentRoot: workspace,
		StoreRoot:   filepath.Join(registry.denovaDir, storeDirectoryName, record.StoreDirName),
	}, nil
}

// EnsureStore creates the Project Store directory and writes its current schema receipt idempotently.
func (registry *Registry) EnsureStore(record Record) (Layout, error) {
	registry.storeMu.Lock()
	defer registry.storeMu.Unlock()

	layout, err := registry.Layout(record)
	if err != nil {
		return Layout{}, err
	}
	if err := portablepath.CheckPaths(layout.StoreRoot, "migration.json", "meta.json"); err != nil {
		return Layout{}, fmt.Errorf("inspect Project Store metadata: %w", err)
	}
	receiptPath := filepath.Join(layout.StoreRoot, "migration.json")
	if prepared, ok := registry.preparedStores[record.ID]; ok && prepared.layout == layout {
		if raw, err := os.ReadFile(receiptPath); err == nil && string(raw) == prepared.receipt {
			return layout, registry.prepareBookStore(layout)
		}
	}
	if err := os.MkdirAll(layout.StoreRoot, 0o700); err != nil {
		return Layout{}, fmt.Errorf("create Project Store: %w", err)
	}
	complete, err := ensureCurrentStoreMigrationReceipt(receiptPath)
	if err != nil {
		return Layout{}, err
	}
	if !complete {
		raw, err := json.MarshalIndent(migrationReceipt{Version: storeMigrationVersion, CompletedAt: time.Now().UTC(), Copied: []string{}}, "", "  ")
		if err != nil {
			return Layout{}, err
		}
		if err := writeFileAtomic(receiptPath, append(raw, '\n'), 0o600); err != nil {
			return Layout{}, fmt.Errorf("write Project Store migration receipt: %w", err)
		}
	}
	return layout, registry.prepareStore(layout)
}

func (registry *Registry) prepareStore(layout Layout) error {
	if err := registry.prepareBookStore(layout); err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(layout.StoreRoot, "migration.json"))
	if err != nil {
		return err
	}
	if registry.preparedStores == nil {
		registry.preparedStores = make(map[string]preparedProjectStore)
	}
	registry.preparedStores[layout.ProjectID] = preparedProjectStore{layout: layout, receipt: string(raw)}
	return nil
}

func (registry *Registry) prepareBookStore(layout Layout) error {
	if layout.Type != TypeBook {
		return nil
	}
	if _, err := os.Stat(filepath.Join(layout.StoreRoot, "meta.json")); err != nil {
		if err := book.NewMetaStore(registry.denovaDir).MigrateLegacy(layout.ContentRoot, layout.StoreRoot); err != nil {
			return fmt.Errorf("migrate Book metadata: %w", err)
		}
	}
	return nil
}

func ensureCurrentStoreMigrationReceipt(receiptPath string) (bool, error) {
	raw, err := os.ReadFile(receiptPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read Project Store migration receipt: %w", err)
	}
	var receipt migrationReceipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return false, fmt.Errorf("decode Project Store migration receipt: %w", err)
	}
	if receipt.Version != storeMigrationVersion {
		return false, fmt.Errorf("Project Store migration receipt version %d does not match supported version %d", receipt.Version, storeMigrationVersion)
	}
	return true, nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("state path is required")
	}
	if mode == 0 {
		mode = 0o600
	}
	_, err := revisionfile.Mutate(context.Background(), path, revisionfile.Options{FileMode: mode, DirectoryMode: 0o700}, func(revisionfile.Snapshot) ([]byte, error) {
		return data, nil
	})
	return err
}
