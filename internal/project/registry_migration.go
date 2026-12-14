package project

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"denova/internal/portablepath"
)

func (registry *Registry) loadOrMigrateLocked() (registryData, bool, error) {
	data, changed, cached, err := registry.loadOrMigrateInternalLocked()
	if err != nil {
		return registryData{}, false, err
	}
	if cached {
		return cloneRegistryData(data), false, nil
	}
	return data, changed, nil
}

// loadOrMigrateViewLocked returns a read-only view of cached registry data
// while registry.mu is held. Callers must not mutate returned slices.
func (registry *Registry) loadOrMigrateViewLocked() (registryData, bool, error) {
	data, changed, _, err := registry.loadOrMigrateInternalLocked()
	return data, changed, err
}

func (registry *Registry) loadOrMigrateInternalLocked() (registryData, bool, bool, error) {
	if err := portablepath.CheckPath(registry.denovaDir, "projects.json"); err != nil {
		return registryData{}, false, false, fmt.Errorf("inspect Project Registry path: %w", err)
	}
	raw, err := os.ReadFile(registry.path)
	if err == nil {
		if cached := registry.readCache; cached != nil && bytes.Equal(raw, cached.raw) {
			return cached.data, false, true, nil
		}
		var data registryData
		if err := json.Unmarshal(raw, &data); err != nil {
			return registryData{}, false, false, fmt.Errorf("decode project registry: %w", err)
		}
		if data.Version != registryVersion {
			return registryData{}, false, false, fmt.Errorf(
				"project registry version %d does not match supported version %d",
				data.Version,
				registryVersion,
			)
		}
		if err := registry.normalizeRegistryData(&data); err != nil {
			return registryData{}, false, false, err
		}
		changed, err := registry.repairIncompleteBookRegistrations(&data, raw)
		if err != nil {
			return registryData{}, false, false, err
		}
		if !changed {
			registry.readCache = &registryReadCache{raw: raw, data: cloneRegistryData(data)}
		}
		return data, changed, false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return registryData{}, false, false, err
	}
	return registryData{Version: registryVersion, SortMode: SortRecent, Projects: []Record{}}, false, false, nil
}
