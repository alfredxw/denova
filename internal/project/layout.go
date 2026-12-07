package project

import (
	"fmt"
	"path/filepath"
	"strings"

	"denova/internal/portablepath"
)

const (
	storeDirectoryName              = "stores"
	legacyProjectStateDirectoryName = "project-state"
)

func joinStore(root string, elements ...string) string {
	parts := append([]string{root}, elements...)
	return filepath.Join(parts...)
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

func ValidateID(id string) error {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		return fmt.Errorf("invalid project ID")
	}
	for _, char := range id {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') ||
			(char >= '0' && char <= '9') || char == '-' || char == '_' {
			continue
		}
		return fmt.Errorf("invalid project ID %q", id)
	}
	return nil
}
