package automation

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type inboxFile struct {
	Items []TriggerInboxItem `json:"items"`
}

// ListInbox returns notifications across all visible Project Stores, newest first.
func (s *Store) ListInbox() ([]TriggerInboxItem, error) {
	all := []TriggerInboxItem{}
	for _, loc := range s.locations {
		dir := loc.automationDir()
		unlock := storePathLocks.Lock(dir)
		if err := migrateDirV090Locked(dir, loc.ProjectID); err != nil {
			unlock()
			return nil, err
		}
		items, err := readInboxFile(filepath.Join(dir, "inbox.json"))
		unlock()
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			item.ProjectID = loc.ProjectID
			item.Workspace = loc.Workspace
			all = append(all, item)
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		return all[i].CreatedAt.After(all[j].CreatedAt)
	})
	return all, nil
}

func (s *Store) CreateInboxItem(item TriggerInboxItem) (TriggerInboxItem, error) {
	loc, err := s.locationForTarget(ExecutionTarget{Kind: TargetKindWorkspace, ProjectID: item.ProjectID, Workspace: item.Workspace})
	if err != nil {
		return TriggerInboxItem{}, err
	}
	item.ProjectID = loc.ProjectID
	item.Workspace = ""
	normalized, err := NormalizeInboxItem(item)
	if err != nil {
		return TriggerInboxItem{}, err
	}

	dir := loc.automationDir()
	unlock := storePathLocks.Lock(dir)
	defer unlock()
	if err := migrateDirV090Locked(dir, loc.ProjectID); err != nil {
		return TriggerInboxItem{}, err
	}
	inboxPath := filepath.Join(dir, "inbox.json")
	items, err := readInboxFile(inboxPath)
	if err != nil {
		return TriggerInboxItem{}, err
	}
	items = append([]TriggerInboxItem{normalized}, items...)
	if len(items) > MaxInboxItems {
		items = items[:MaxInboxItems]
	}
	if err := writeInboxFile(inboxPath, items); err != nil {
		return TriggerInboxItem{}, err
	}
	normalized.Workspace = loc.Workspace
	return normalized, nil
}

func (s *Store) DismissInboxItem(id string) (TriggerInboxItem, error) {
	return s.mutateInboxItem(id, func(item *TriggerInboxItem, now time.Time) {
		item.Status = InboxStatusDismissed
		if item.ReadAt == nil {
			item.ReadAt = &now
		}
		item.UpdatedAt = now
	})
}

func (s *Store) MarkInboxItemRead(id string) (TriggerInboxItem, error) {
	return s.mutateInboxItem(id, func(item *TriggerInboxItem, now time.Time) {
		if item.ReadAt == nil {
			item.ReadAt = &now
		}
		item.UpdatedAt = now
	})
}

func (s *Store) mutateInboxItem(id string, mutate func(*TriggerInboxItem, time.Time)) (TriggerInboxItem, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return TriggerInboxItem{}, fmt.Errorf("inbox item id is required")
	}
	for _, loc := range s.locations {
		dir := loc.automationDir()
		unlock := storePathLocks.Lock(dir)
		if err := migrateDirV090Locked(dir, loc.ProjectID); err != nil {
			unlock()
			return TriggerInboxItem{}, err
		}
		inboxPath := filepath.Join(dir, "inbox.json")
		items, err := readInboxFile(inboxPath)
		if err != nil {
			unlock()
			return TriggerInboxItem{}, err
		}
		for i := range items {
			if items[i].ID != id {
				continue
			}
			mutate(&items[i], time.Now().UTC())
			if writeErr := writeInboxFile(inboxPath, items); writeErr != nil {
				unlock()
				return TriggerInboxItem{}, writeErr
			}
			updated := items[i]
			updated.ProjectID = loc.ProjectID
			updated.Workspace = loc.Workspace
			unlock()
			return updated, nil
		}
		unlock()
	}
	return TriggerInboxItem{}, fmt.Errorf("%w: %s", ErrInboxItemNotFound, id)
}

func readInboxFile(path string) ([]TriggerInboxItem, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return []TriggerInboxItem{}, nil
	}
	if err != nil {
		return nil, err
	}
	var file inboxFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("decode automation inbox: %w", err)
	}
	if file.Items == nil {
		return []TriggerInboxItem{}, nil
	}
	return file.Items, nil
}

func writeInboxFile(path string, items []TriggerInboxItem) error {
	persisted := make([]TriggerInboxItem, len(items))
	for i, item := range items {
		item.Workspace = ""
		persisted[i] = item
	}
	data, err := json.MarshalIndent(inboxFile{Items: persisted}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(path, append(data, '\n'), 0o644)
}
