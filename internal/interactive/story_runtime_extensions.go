package interactive

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"denova/config"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/conversationjournal"
	"denova/internal/agents/sessionjournal"
	"denova/internal/localfs"

	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

const StoryEventTypeExtensionRecord = "extension_record"

type ExtensionRecord struct {
	Owner          string          `json:"owner"`
	Key            string          `json:"key"`
	TurnID         string          `json:"turn_id,omitempty"`
	SourceRevision string          `json:"source_revision,omitempty"`
	SchemaVersion  int             `json:"schema_version"`
	Value          json.RawMessage `json:"value"`
}

type extensionRecordEvent struct {
	V        int    `json:"v"`
	Type     string `json:"type"`
	ID       string `json:"id"`
	ParentID string `json:"parent_id"`
	BranchID string `json:"branch_id"`
	Ts       string `json:"ts"`
	ExtensionRecord
}

func extensionRecordKey(branchID string, rec ExtensionRecord) string {
	raw, _ := json.Marshal([]string{rec.Owner, branchID, rec.TurnID, rec.SourceRevision, rec.Key})
	return string(raw)
}

func validateExtensionRecord(rec ExtensionRecord) error {
	if strings.TrimSpace(rec.Owner) == "" || len(rec.Owner) > 256 || strings.TrimSpace(rec.Key) == "" || len(rec.Key) > 256 {
		return fmt.Errorf("extension record owner and key must contain 1..256 bytes")
	}
	if (rec.TurnID == "") != (rec.SourceRevision == "") || len(rec.TurnID) > 256 || len(rec.SourceRevision) > 256 {
		return fmt.Errorf("extension turn record requires an exact source revision")
	}
	if rec.SchemaVersion < 1 || len(rec.Value) > 1<<20 || !json.Valid(rec.Value) {
		return fmt.Errorf("extension record requires a positive schema version and at most 1 MiB of valid JSON")
	}
	return nil
}

func TurnNarrativeRevision(turn TurnEvent) string {
	if turn.NarrativeRevision != "" {
		return turn.NarrativeRevision
	}
	return turn.ID
}

func (s *Store) ExtensionRecord(ctx context.Context, storyID, branchID string, addr ExtensionRecord) (ExtensionRecord, uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	handle, err := s.refreshStoryJournalLocked(storyID, true)
	if err != nil {
		return ExtensionRecord{}, 0, err
	}
	if branchID == "" {
		branchID = "main"
	}
	cursor := handle.projection.ExtensionRecords[extensionRecordKey(branchID, addr)]
	if cursor == 0 {
		return ExtensionRecord{}, 0, nil
	}
	recs, err := handle.journal.ReadRange(ctx, conversationjournal.Range{After: cursor - 1, Through: cursor})
	if err != nil {
		return ExtensionRecord{}, 0, err
	}
	wantKey := extensionRecordKey(branchID, addr)
	for _, r := range recs {
		var ev extensionRecordEvent
		if err := json.Unmarshal(r.Payload, &ev); err != nil {
			return ExtensionRecord{}, 0, err
		}
		if ev.Type == StoryEventTypeExtensionRecord && extensionRecordKey(ev.BranchID, ev.ExtensionRecord) == wantKey {
			return ev.ExtensionRecord, uint64(cursor), nil
		}
	}
	return ExtensionRecord{}, 0, fmt.Errorf("extension record locator is invalid")
}

func (s *Store) SetExtensionRecord(ctx context.Context, storyID, branchID string, expected uint64, rec ExtensionRecord) (uint64, error) {
	if err := validateExtensionRecord(rec); err != nil {
		return 0, err
	}
	var rev uint64
	err := s.withStoryMutation(storyID, func() error {
		handle, err := s.refreshStoryJournalLocked(storyID, true)
		if err != nil {
			return err
		}
		if branchID == "" {
			branchID = "main"
		}
		branch, ok := handle.projection.Meta.Branches[branchID]
		if !ok {
			return fmt.Errorf("extension record branch is unavailable")
		}
		key := extensionRecordKey(branchID, rec)
		if uint64(handle.projection.ExtensionRecords[key]) != expected {
			return fmt.Errorf("%w: extension record changed", conversationjournal.ErrConflict)
		}
		if rec.TurnID != "" {
			found := false
			for cursor := ""; !found; {
				page, err := s.readStoryHistoryPageLocked(storyID, branchID, cursor, maxStoryHistoryPageTurns, true)
				if err != nil {
					return err
				}
				for _, t := range page.page.Turns {
					if t.ID != rec.TurnID {
						continue
					}
					if TurnNarrativeRevision(t) != rec.SourceRevision {
						return fmt.Errorf("%w: source turn revision changed", conversationjournal.ErrConflict)
					}
					found = true
					break
				}
				if found || !page.page.HasMore {
					break
				}
				cursor = page.page.BeforeCursor
			}
			if !found {
				return fmt.Errorf("%w: source turn is no longer on this branch", conversationjournal.ErrConflict)
			}
		}
		ev := extensionRecordEvent{V: schemaVersion, Type: StoryEventTypeExtensionRecord, ID: newID("ext"), ParentID: branch.Head, BranchID: branchID, Ts: time.Now().UTC().Format(time.RFC3339Nano), ExtensionRecord: rec}
		if err := s.appendStoryTransactionLocked(storyID, handle.projection.Meta, ev); err != nil {
			return err
		}
		rev = uint64(handle.projection.ExtensionRecords[key])
		return nil
	})
	return rev, err
}

func (s *Store) ExtensionRecordAddresses(storyID, owner string) ([]ExtensionRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	handle, err := s.refreshStoryJournalLocked(storyID, true)
	if err != nil {
		return nil, err
	}
	res := []ExtensionRecord{}
	for key := range handle.projection.ExtensionRecords {
		var parts []string
		if json.Unmarshal([]byte(key), &parts) != nil || len(parts) != 5 {
			return nil, fmt.Errorf("invalid extension record address")
		}
		if parts[0] == owner && parts[1] == "main" && parts[2] == "" {
			res = append(res, ExtensionRecord{Owner: owner, Key: parts[4]})
		}
	}
	return res, nil
}

func (s *Store) ExportJournal(ctx context.Context, storyID string, w io.Writer) error {
	return s.withStoryMutation(storyID, func() error {
		if _, err := s.refreshStoryJournalLocked(storyID, true); err != nil {
			return err
		}
		f, err := os.Open(s.storyPath(storyID))
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(w, f)
		return err
	})
}

func (s *Store) BranchRuntimeConfig(storyID, branchID string) (conversationconfig.Snapshot, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta, snap, err := s.boundedStorySnapshotWithLimitLocked(storyID, branchID, 1)
	if err != nil {
		return conversationconfig.Snapshot{}, false, err
	}
	return branchRuntimeConfigSnapshot(meta.Branches[snap.BranchID])
}

func (s *Store) EnsureBranchRuntimeConfig(storyID, branchID string, seed conversationconfig.Config) (conversationconfig.Snapshot, error) {
	if err := conversationconfig.ValidateShape(seed, config.AgentKindInteractiveStory); err != nil {
		return conversationconfig.Snapshot{}, err
	}
	var out conversationconfig.Snapshot
	err := s.withStoryMutation(storyID, func() error {
		meta, snap, err := s.boundedStorySnapshotWithLimitLocked(storyID, branchID, 1)
		if err != nil {
			return err
		}
		bid := snap.BranchID
		b := meta.Branches[bid]
		if existing, ok, err := branchRuntimeConfigSnapshot(b); err != nil || ok {
			out = existing
			return err
		}
		now, val := time.Now().UTC().Format(time.RFC3339Nano), seed
		b.RuntimeConfig, b.RuntimeConfigRevision = &val, 1
		meta.Branches[bid], meta.UpdatedAt = b, now
		ev := StoryConfigUpdatedEvent{V: schemaVersion, Type: StoryEventTypeStoryConfigUpdated, ID: newID("scu"), ParentID: b.Head, BranchID: bid, Ts: now, Fields: []string{"runtime_config"}}
		if err := s.appendStoryTransactionLocked(storyID, meta, ev); err != nil {
			return err
		}
		s.syncStoryIndexProjectionLocked(storyID)
		out = conversationconfig.Snapshot{Config: val, Revision: 1}
		return nil
	})
	return out, err
}

func (s *Store) SetBranchRuntimeConfig(storyID, branchID string, next conversationconfig.Config, expectedRevision uint64) (conversationconfig.Snapshot, error) {
	return s.SetBranchRuntimeConfigWithCapabilities(storyID, branchID, next, expectedRevision, agentsession.Key{}, nil)
}

func (s *Store) SetBranchRuntimeConfigWithCapabilities(storyID, branchID string, next conversationconfig.Config, expectedRevision uint64, key agentsession.Key, update func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error)) (conversationconfig.Snapshot, error) {
	if err := conversationconfig.ValidateShape(next, config.AgentKindInteractiveStory); err != nil {
		return conversationconfig.Snapshot{}, err
	}
	var out conversationconfig.Snapshot
	err := s.withStoryMutation(storyID, func() error {
		if update != nil {
			if _, err := s.refreshStoryJournalLocked(storyID, true); err != nil {
				return err
			}
		}
		meta, snap, err := s.boundedStorySnapshotWithLimitLocked(storyID, branchID, 1)
		if err != nil {
			return err
		}
		bid := snap.BranchID
		b := meta.Branches[bid]
		if b.RuntimeConfig == nil || b.RuntimeConfigRevision == 0 {
			return conversationconfig.ErrNotInitialized
		}
		if next.CustomAgentID != b.RuntimeConfig.CustomAgentID {
			return fmt.Errorf("conversation custom Agent is immutable; create a new branch to switch Agents")
		}
		if expectedRevision == 0 || b.RuntimeConfigRevision != expectedRevision {
			return fmt.Errorf("%w: have=%d want=%d", conversationconfig.ErrRevisionConflict, b.RuntimeConfigRevision, expectedRevision)
		}
		rev, now, val := b.RuntimeConfigRevision+1, time.Now().UTC().Format(time.RFC3339Nano), next
		b.RuntimeConfig, b.RuntimeConfigRevision = &val, rev
		meta.Branches[bid], meta.UpdatedAt = b, now
		newEvents := []any{StoryConfigUpdatedEvent{V: schemaVersion, Type: StoryEventTypeStoryConfigUpdated, ID: newID("scu"), ParentID: b.Head, BranchID: bid, Ts: now, Fields: []string{"runtime_config"}}}
		if update != nil {
			h, err := s.refreshStoryJournalLocked(storyID, true)
			if err != nil {
				return err
			}
			recs, err := h.projection.AgentSessions.CapabilityChanges(key, update)
			if err != nil {
				return err
			}
			for _, r := range recs {
				newEvents = append(newEvents, *r)
			}
		}
		if err := s.appendStoryTransactionLocked(storyID, meta, newEvents...); err != nil {
			return err
		}
		s.syncStoryIndexProjectionLocked(storyID)
		out = conversationconfig.Snapshot{Config: val, Revision: rev}
		return nil
	})
	return out, err
}

func (s *Store) RecentRuntimeConfig(excludeStoryID string) (conversationconfig.Config, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	index, err := s.readIndexLocked()
	if err != nil {
		return conversationconfig.Config{}, false, err
	}
	stories := append([]StorySummary(nil), index.Stories...)
	sort.SliceStable(stories, func(i, j int) bool { return stories[i].UpdatedAt > stories[j].UpdatedAt })
	for _, st := range stories {
		if st.Preview || strings.TrimSpace(st.ID) == strings.TrimSpace(excludeStoryID) {
			continue
		}
		meta, snap, err := s.boundedStorySnapshotWithLimitLocked(st.ID, "", 1)
		if err != nil {
			return conversationconfig.Config{}, false, err
		}
		if b := meta.Branches[snap.BranchID]; b.RuntimeConfig != nil && b.RuntimeConfigRevision > 0 {
			return *b.RuntimeConfig, true, nil
		}
	}
	return conversationconfig.Config{}, false, nil
}

func branchRuntimeConfigSnapshot(b BranchMeta) (conversationconfig.Snapshot, bool, error) {
	if b.RuntimeConfig == nil {
		if b.RuntimeConfigRevision != 0 {
			return conversationconfig.Snapshot{}, false, fmt.Errorf("branch runtime config revision exists without a config")
		}
		return conversationconfig.Snapshot{}, false, nil
	}
	if b.RuntimeConfigRevision == 0 {
		return conversationconfig.Snapshot{}, false, fmt.Errorf("branch runtime config revision is missing")
	}
	return conversationconfig.Snapshot{Config: *b.RuntimeConfig, Revision: b.RuntimeConfigRevision}, true, nil
}

func (s *Store) LoadCapability(ctx context.Context, storyID string, key agentsession.Key, capability string) (json.RawMessage, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	h, err := s.refreshStoryJournalLocked(storyID, false)
	if err != nil {
		return nil, false, err
	}
	return h.projection.AgentSessions.Capability(key, capability)
}

func (s *Store) UpdateCapabilities(ctx context.Context, storyID string, key agentsession.Key, upgrade string, update func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error)) error {
	return s.withStoryMutation(storyID, func() error {
		h, err := s.refreshStoryJournalLocked(storyID, true)
		if err != nil {
			return err
		}
		recs, err := h.projection.AgentSessions.CapabilityChanges(key, update)
		if err != nil || len(recs) == 0 {
			return err
		}
		payloads := make([]json.RawMessage, len(recs))
		for i, r := range recs {
			if payloads[i], err = json.Marshal(r); err != nil {
				return err
			}
		}
		head := h.journal.Head()
		_, err = h.journal.AppendWithBackup(ctx, conversationjournal.Guard{Cursor: head.Cursor, RecordSHA256: head.RecordSHA256}, upgrade, payloads...)
		return err
	})
}

func (s *Store) CanonicalHistoryHead(ctx context.Context, storyID, branchID string) (agentcanonical.CanonicalHistoryHead, error) {
	if err := ctx.Err(); err != nil {
		return agentcanonical.CanonicalHistoryHead{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	release, err := s.acquireStoryReadLeaseLocked(storyID)
	if err != nil {
		return agentcanonical.CanonicalHistoryHead{}, err
	}
	defer release()
	h, err := s.refreshStoryJournalLocked(storyID, false)
	if err != nil {
		return agentcanonical.CanonicalHistoryHead{}, err
	}
	if branchID == "" {
		branchID = h.projection.Meta.CurrentBranch
	}
	b, ok := h.projection.Branches[branchID]
	if !ok {
		return agentcanonical.CanonicalHistoryHead{}, fmt.Errorf("story branch %q is unavailable", branchID)
	}
	rev := firstNonEmptyString(b.HistoryRevision, "empty")
	return agentcanonical.CanonicalHistoryHead{
		Identity: fmt.Sprintf("%s/%s/%s/%s", h.projection.StoryID, h.projection.Generation, branchID, b.HistoryEpoch),
		Revision: rev,
	}, nil
}

func OpenAgentLog(ctx context.Context, contentRoot, novaDir, storyID string, key agentsession.Key) (agentsession.Log, error) {
	canonical, err := agentsession.CanonicalKey(key)
	if err != nil {
		return nil, err
	}
	store := NewStoreWithNovaDir(contentRoot, novaDir)
	digest := sha256.Sum256([]byte(canonical))
	release, err := localfs.AcquireLease(ctx, store.storyPath(storyID)+".agent-"+hex.EncodeToString(digest[:16])+".lock")
	if err != nil {
		return nil, fmt.Errorf("acquire embedded game Agent Session lease: %w", err)
	}
	store.mu.Lock()
	h, err := store.openStoryJournalLocked(storyID)
	store.mu.Unlock()
	if err != nil {
		_ = release()
		return nil, err
	}
	log, err := sessionjournal.NewLog(h.journal, &h.projection.AgentSessions, key, true, func() { _ = release() })
	if err != nil {
		_ = h.journal.Close()
		_ = release()
		return nil, err
	}
	return log, nil
}

func AgentSessionKeys(contentRoot, novaDir, storyID string) ([]agentsession.Key, error) {
	store := NewStoreWithNovaDir(contentRoot, novaDir)
	store.mu.Lock()
	h, err := store.openStoryJournalLocked(storyID)
	store.mu.Unlock()
	if err != nil {
		return nil, err
	}
	defer h.journal.Close()
	return h.projection.AgentSessions.Keys(), nil
}

func OpenAgentReader(ctx context.Context, contentRoot, novaDir, storyID string, key agentsession.Key) (agentsession.Log, error) {
	path := NewStoreWithNovaDir(contentRoot, novaDir).storyPath(storyID)
	meta, err := readStoryJournalHeader(path)
	if err != nil {
		return nil, err
	}
	return sessionjournal.OpenCurrent(ctx, path, conversationjournal.Identity{ID: storyID, Generation: storyJournalGeneration(meta)}, key)
}
