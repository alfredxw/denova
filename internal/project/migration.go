package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"denova/internal/book"
	"denova/internal/portablepath"
)

const storeMigrationVersion = 4

type migrationReceipt struct {
	Version     int       `json:"version"`
	CompletedAt time.Time `json:"completed_at"`
	Copied      []string  `json:"copied"`
}

// EnsureStore creates the user-owned Project Store directory and records its
// current schema receipt. Subsequent calls are idempotent.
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
		if raw, readErr := os.ReadFile(receiptPath); readErr == nil && string(raw) == prepared.receipt {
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
	if complete {
		return layout, registry.prepareStore(layout)
	}
	receipt := migrationReceipt{
		Version:     storeMigrationVersion,
		CompletedAt: time.Now().UTC(),
		Copied:      []string{},
	}
	raw, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		return Layout{}, err
	}
	if err := writeFileAtomic(receiptPath, append(raw, '\n'), 0o600); err != nil {
		return Layout{}, fmt.Errorf("write Project Store migration receipt: %w", err)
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
	if _, statErr := os.Stat(filepath.Join(layout.StoreRoot, "meta.json")); statErr != nil {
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
		return false, fmt.Errorf(
			"Project Store migration receipt version %d does not match supported version %d",
			receipt.Version,
			storeMigrationVersion,
		)
	}
	return true, nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("state path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".state-*.tmp")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	removeTemp := true
	defer func() {
		_ = temp.Close()
		if removeTemp {
			_ = os.Remove(tempPath)
		}
	}()
	if mode == 0 {
		mode = 0o600
	}
	if err := temp.Chmod(mode); err != nil {
		return err
	}
	if _, err := temp.Write(data); err != nil {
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
	removeTemp = false
	return nil
}
