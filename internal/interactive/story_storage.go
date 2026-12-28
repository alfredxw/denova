package interactive

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"denova/internal/agents/conversationjournal"
	"denova/internal/agents/sessionjournal"
	"denova/internal/agents/toolartifact"
	"denova/internal/localfs"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

const (
	schemaVersion              = 1
	storyIndexSchemaVersion    = 1
	storyToolArtifactNamespace = "game"
	maxStoryLineBytes          = 16 * 1024 * 1024
	defaultFirstStoryTitle     = "新的开始"
	maxStoryOpeningTextRunes   = 4000

	DefaultStoryReplyTargetChars = 2000
	DefaultStoryChoiceCount      = 5
	MinStoryChoiceCount          = 2
	MaxStoryChoiceCount          = 10

	StoryOpeningModeAI     = "ai"
	StoryOpeningModePreset = "preset"
	StoryOpeningModeCustom = "custom"

	StoryImageModeManual   = "manual"
	StoryImageModeInterval = "interval"
)

// Store manages interactive story data inside a workspace.
type Store struct {
	root                    string
	novaDir                 string
	mu                      sync.Mutex
	writeIndex              func(Index) error
	lastStoryReplayByStory  map[string]StoryJournalReplayStats
	storyProjectionFailures map[string]error
	heldStoryLeases         map[string]int
	storyJournals           map[string]*storyJournalHandle
}

type storyJournalHandle struct {
	journal    *conversationjournal.Journal
	projection *storyJournalProjection
	recent     map[string]storyRecentCache
	snapshots  map[storySnapshotCacheKey]storySnapshotCache
}

type storyRecentCache struct {
	cursor  conversationjournal.Cursor
	meta    StoryMeta
	records []StoryEventRecord
}

type storySnapshotCacheKey struct {
	view     storyHistoryView
	branchID string
	limit    int
}

type storySnapshotCache struct {
	cursor   conversationjournal.Cursor
	meta     StoryMeta
	snapshot Snapshot
}

type StoryJournalReplayStats struct {
	BytesRead, RecordsRead, TransactionsRead, EventsRead int64
}

func NewStore(root string) *Store { return &Store{root: root} }
func NewStoreWithNovaDir(root, novaDir string) *Store {
	return &Store{root: root, novaDir: strings.TrimSpace(novaDir)}
}
func (s *Store) Root() string               { return s.root }
func (s *Store) storyDir() string           { return filepath.Join(s.root, "interactive", "story") }
func (s *Store) indexPath() string          { return filepath.Join(s.storyDir(), "index.json") }
func (s *Store) storyPath(id string) string { return filepath.Join(s.storyDir(), "story-"+id+".jsonl") }
func (s *Store) usageDir() string           { return filepath.Join(s.root, "interactive", "usage") }
func (s *Store) usagePath(id string) string { return filepath.Join(s.usageDir(), "usage-"+id+".jsonl") }
func (s *Store) actorStateSchemaPath(id string) string {
	return filepath.Join(s.root, "interactive", "story-schema", "story-"+id+"-actor-state.json")
}

func nowUTC() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func deterministicHashID(prefix string, parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return prefix + hex.EncodeToString(sum[:16])
}

func encodeCursorJSON(v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func decodeCursorJSON[T any](value string) (T, error) {
	var out T
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(value))
	if err != nil {
		return out, err
	}
	err = json.Unmarshal(data, &out)
	return out, err
}

func decodeRaw[T any](raw map[string]any) (T, error) {
	var out T
	err := mapToStruct(raw, &out)
	return out, err
}

func mapToStruct(raw map[string]any, out any) error {
	data, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func sameCanonicalJSON(a, b any) bool {
	aj, ae := json.Marshal(a)
	bj, be := json.Marshal(b)
	return ae == nil && be == nil && bytes.Equal(aj, bj)
}

func (s *Store) LastStoryJournalReplayStats(storyID string) StoryJournalReplayStats {
	if s == nil {
		return StoryJournalReplayStats{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastStoryReplayByStory[strings.TrimSpace(storyID)]
}

func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var err error
	for storyID := range s.storyJournals {
		err = errors.Join(err, s.evictStoryJournalLocked(storyID))
	}
	return err
}

func (s *Store) evictStoryJournalLocked(storyID string) error {
	if s.storyJournals == nil {
		return nil
	}
	storyID = strings.TrimSpace(storyID)
	h := s.storyJournals[storyID]
	delete(s.storyJournals, storyID)
	if h == nil || h.journal == nil {
		return nil
	}
	return h.journal.Close()
}

func (s *Store) evictStoryJournalBestEffortLocked(storyID, action string) {
	if err := s.evictStoryJournalLocked(storyID); err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-story] flush index on %s failed story_id=%s error=%v", action, storyID, err))
	}
}

func (s *Store) withStoryMutation(storyID string, fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	release, err := s.acquireStoryMutationLeaseLocked(storyID)
	if err != nil {
		return err
	}
	defer release()
	return fn()
}

func (s *Store) appendAndSyncLocked(storyID string, meta StoryMeta, events ...any) error {
	if err := s.appendStoryTransactionLocked(storyID, meta, events...); err != nil {
		return err
	}
	return s.syncStorySummaryLocked(storyID)
}

func (s *Store) commitWithCheckpointLocked(storyID string, meta StoryMeta, checkpoint agentcanonical.CanonicalCheckpoint, ownerID string, syncIndex bool, events ...any) error {
	agentRecs, err := sessionjournal.CheckpointRecords(&s.storyJournals[storyID].projection.AgentSessions, checkpoint, ownerID)
	if err != nil {
		return err
	}
	if err := s.appendStoryTransactionLocked(storyID, meta, append(events, agentRecs...)...); err != nil {
		return err
	}
	if syncIndex {
		s.syncStoryIndexProjectionLocked(storyID)
	}
	return nil
}

func (s *Store) acquireStoryMutationLeaseLocked(storyID string) (func(), error) {
	storyID = strings.TrimSpace(storyID)
	if storyID == "" {
		return nil, fmt.Errorf("story id is required for mutation lease")
	}
	if s.heldStoryLeases != nil && s.heldStoryLeases[storyID] > 0 {
		s.heldStoryLeases[storyID]++
		return func() { s.heldStoryLeases[storyID]-- }, nil
	}
	release, err := localfs.AcquireLease(context.Background(), s.storyPath(storyID)+".mutation.lock")
	if err != nil {
		return nil, fmt.Errorf("acquire story mutation lease: %w", err)
	}
	if s.heldStoryLeases == nil {
		s.heldStoryLeases = map[string]int{}
	}
	s.heldStoryLeases[storyID] = 1
	return func() {
		delete(s.heldStoryLeases, storyID)
		if err := release(); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-story] release mutation lease failed story_id=%s error=%v", storyID, err))
		}
	}, nil
}

func (s *Store) acquireStoryReadLeaseLocked(storyID string) (func(), error) {
	if s.heldStoryLeases != nil && s.heldStoryLeases[strings.TrimSpace(storyID)] > 0 {
		return func() {}, nil
	}
	return s.acquireStoryMutationLeaseLocked(storyID)
}

func NewStoryToolArtifactStore(workspaceRoot, storyID, branchID string) (*toolartifact.Store, error) {
	scope, err := toolartifact.NewWorkspaceScope(storyToolArtifactNamespace,
		toolartifact.WorkspaceScopeOwner{Kind: "story", ID: storyID},
		toolartifact.WorkspaceScopeOwner{Kind: "branch", ID: branchID},
	)
	if err != nil {
		return nil, err
	}
	return toolartifact.NewWorkspaceScopeStore(workspaceRoot, scope)
}

func (s *Store) removeToolArtifacts(owners ...toolartifact.WorkspaceScopeOwner) error {
	scope, err := toolartifact.NewWorkspaceScope(storyToolArtifactNamespace, owners...)
	if err != nil {
		return err
	}
	return toolartifact.RemoveWorkspaceScope(s.root, scope)
}

func (s *Store) openStoryJournalLocked(storyID string) (*storyJournalHandle, error) {
	storyID = strings.TrimSpace(storyID)
	if h := s.storyJournals[storyID]; h != nil {
		return h, nil
	}
	release, err := s.acquireStoryReadLeaseLocked(storyID)
	if err != nil {
		return nil, err
	}
	defer release()
	meta, err := readStoryJournalHeader(s.storyPath(storyID))
	if err != nil {
		return nil, err
	}
	gen := storyJournalGeneration(meta)
	proj := newStoryJournalProjection(storyID, gen)
	j, err := conversationjournal.Open(
		context.Background(), s.storyPath(storyID),
		conversationjournal.Identity{ID: storyID, Generation: gen}, proj,
		conversationjournal.Options{SparseEvery: storyHistoryScanTransactions, RecentRecords: storyHistoryScanTransactions * 2},
	)
	if err != nil {
		return nil, err
	}
	h := &storyJournalHandle{journal: j, projection: proj, recent: map[string]storyRecentCache{}, snapshots: map[storySnapshotCacheKey]storySnapshotCache{}}
	if err := s.ensureBranchStatesRebuiltLocked(h); err != nil {
		_ = j.Close()
		return nil, err
	}
	if s.storyJournals == nil {
		s.storyJournals = map[string]*storyJournalHandle{}
	}
	s.storyJournals[storyID] = h
	return h, nil
}

func readStoryJournalHeader(path string) (StoryMeta, error) {
	f, err := os.Open(path)
	if err != nil {
		return StoryMeta{}, err
	}
	defer f.Close()
	line, err := bufio.NewReaderSize(f, 64*1024).ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return StoryMeta{}, err
	}
	if line = bytes.TrimRight(line, "\r\n"); len(line) == 0 {
		return StoryMeta{}, fmt.Errorf("story file is empty: %s", path)
	}
	var meta StoryMeta
	if err := json.Unmarshal(line, &meta); err != nil {
		return StoryMeta{}, fmt.Errorf("parse story metadata: %w", err)
	}
	meta = normalizeStoryMeta(meta)
	return meta, validateStoryMeta(meta)
}

func (s *Store) readStoryJournalLocked(storyID string) (StoryMeta, []StoryEventRecord, error) {
	release, err := s.acquireStoryReadLeaseLocked(storyID)
	if err != nil {
		return StoryMeta{}, nil, err
	}
	defer release()
	h, err := s.refreshStoryJournalLocked(storyID, false)
	if err != nil {
		return StoryMeta{}, nil, err
	}
	records, err := h.journal.ReadRange(context.Background(), conversationjournal.Range{})
	if err != nil {
		delete(s.storyJournals, storyID)
		if h, err = s.openStoryJournalLocked(storyID); err != nil {
			return StoryMeta{}, nil, err
		}
		if records, err = h.journal.ReadRange(context.Background(), conversationjournal.Range{}); err != nil {
			return StoryMeta{}, nil, err
		}
	}
	meta, events := StoryMeta{}, make([]StoryEventRecord, 0)
	stats := StoryJournalReplayStats{BytesRead: h.journal.ReplayStats().LastRangeBytesRead}
	seenPhys, seenTx := map[conversationjournal.Cursor]bool{}, map[conversationjournal.Cursor]bool{}
	for _, r := range records {
		if !seenPhys[r.Location.Cursor] {
			seenPhys[r.Location.Cursor], stats.RecordsRead = true, stats.RecordsRead+1
		}
		dm, de, err := decodeStoryProjectionPayload(r.Payload)
		if err != nil {
			return StoryMeta{}, nil, fmt.Errorf("parse story event (cursor %d): %w", r.Location.Cursor, err)
		}
		if !r.Legacy && !seenTx[r.Location.Cursor] {
			seenTx[r.Location.Cursor], stats.TransactionsRead = true, stats.TransactionsRead+1
		}
		if dm.StoryID != "" {
			meta = dm
		}
		events, stats.EventsRead = append(events, de...), stats.EventsRead+int64(len(de))
	}
	if meta.StoryID == "" {
		meta = h.projection.Meta
	}
	if meta = normalizeStoryMeta(meta); validateStoryMeta(meta) != nil {
		return StoryMeta{}, nil, validateStoryMeta(meta)
	}
	s.rememberStoryReplayStats(storyID, stats)
	return meta, events, nil
}

func (s *Store) refreshStoryJournalLocked(storyID string, repairTornTail bool) (*storyJournalHandle, error) {
	h, err := s.openStoryJournalLocked(storyID)
	if err != nil {
		return nil, err
	}
	if _, err := h.journal.ReadRange(context.Background(), conversationjournal.Range{After: h.journal.Head().Cursor}); err != nil {
		delete(s.storyJournals, storyID)
		if h, err = s.openStoryJournalLocked(storyID); err != nil {
			return nil, err
		}
	}
	path := s.storyPath(storyID)
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if head := h.journal.Head(); info.Size() <= head.VerifiedBytes {
		return h, s.ensureBranchStatesRebuiltLocked(h)
	} else if !repairTornTail {
		return nil, fmt.Errorf("story journal has incomplete tail: verified=%d actual=%d", head.VerifiedBytes, info.Size())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	bf, err := os.OpenFile(fmt.Sprintf("%s.recovery.%d.%d.bak", path, time.Now().UTC().UnixNano(), os.Getpid()), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	_, wErr := bf.Write(data)
	if err := errors.Join(wErr, bf.Sync(), bf.Close(), localfs.SyncDirectory(filepath.Dir(path))); err != nil {
		return nil, err
	}
	if err := h.journal.RepairTail(context.Background()); err != nil {
		return h, err
	}
	return h, s.ensureBranchStatesRebuiltLocked(h)
}

func (s *Store) appendStoryTransactionLocked(storyID string, meta StoryMeta, newEvents ...any) error {
	storyID = strings.TrimSpace(storyID)
	if s.heldStoryLeases == nil || s.heldStoryLeases[storyID] <= 0 {
		return fmt.Errorf("story append transaction requires the cross-store mutation lease")
	}
	if len(newEvents) == 0 {
		return fmt.Errorf("story append transaction requires at least one event")
	}
	meta = normalizeStoryMeta(meta)
	if err := validateStoryMeta(meta); err != nil {
		return err
	}
	if meta.StoryID != storyID {
		return fmt.Errorf("story append metadata identity mismatch: have %q want %q", meta.StoryID, storyID)
	}
	events, eventRecords, payloads, upgrade := make([]map[string]any, 0, len(newEvents)), make([]StoryEventRecord, 0, len(newEvents)), make([]json.RawMessage, 0, len(newEvents)+1), ""
	for _, ev := range newEvents {
		if cp, ok := ev.(sessionjournal.Envelope); ok {
			p, err := json.Marshal(cp)
			if err != nil {
				return err
			}
			payloads = append(payloads, p)
			continue
		}
		rec, err := storyEventRecordForWrite(ev)
		if err != nil {
			return err
		}
		if rec.Envelope.Type == StoryEventTypeTurnDraft {
			upgrade = "resilience-v1"
		} else if rec.Envelope.Type == StoryEventTypeExtensionRecord {
			upgrade = "extensions-v1"
		}
		p, err := json.Marshal(rec.Raw)
		if err != nil {
			return err
		}
		events, eventRecords, payloads = append(events, rec.Raw), append(eventRecords, rec), append(payloads, p)
	}
	metaPayload, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	payloads = append(payloads, metaPayload)
	h, err := s.openStoryJournalLocked(storyID)
	if err != nil {
		return err
	}
	if _, err := h.journal.ReadRange(context.Background(), conversationjournal.Range{After: h.journal.Head().Cursor}); err != nil {
		return err
	}
	head := h.journal.Head()
	commit, appendErr := h.journal.AppendWithBackup(context.Background(), conversationjournal.Guard{Cursor: head.Cursor, RecordSHA256: head.RecordSHA256}, upgrade, payloads...)
	if appendErr == nil {
		if err := s.ensureBranchStatesRebuiltLocked(h); err != nil {
			return err
		}
		advanceStoryRecentCaches(h, commit.Head.Cursor, meta, eventRecords)
		return nil
	}
	if errors.Is(appendErr, conversationjournal.ErrCommitUnknown) {
		return appendErr
	}
	committed, recErr := s.reconcileStoryAppendLocked(storyID, meta, events)
	if recErr != nil {
		return errors.Join(appendErr, fmt.Errorf("reconcile ambiguous story append: %w", recErr))
	}
	if !committed {
		return appendErr
	}
	h.recent = map[string]storyRecentCache{}
	slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-story] reconciled shared journal append story_id=%s events=%d original_error=%v", storyID, len(events), appendErr))
	return nil
}

func (s *Store) reconcileStoryAppendLocked(storyID string, expectedMeta StoryMeta, expectedEvents []map[string]any) (bool, error) {
	meta, events, err := s.readStoryJournalLocked(storyID)
	if err != nil {
		return false, err
	}
	if !sameCanonicalJSON(meta, expectedMeta) {
		return false, nil
	}
	byID := eventsByID(events)
	for _, exp := range expectedEvents {
		rec, err := mapToStoryEventRecord(exp, false)
		if err != nil {
			return false, err
		}
		if act, ok := byID[rec.Envelope.ID]; !ok || act.Envelope.Type != rec.Envelope.Type || !sameCanonicalJSON(act.Raw, exp) {
			return false, nil
		}
	}
	return true, nil
}

func (s *Store) readIndexLocked() (Index, error) {
	data, err := os.ReadFile(s.indexPath())
	if os.IsNotExist(err) {
		return Index{Version: storyIndexSchemaVersion, Stories: []StorySummary{}}, nil
	}
	if err != nil {
		return Index{}, err
	}
	var index Index
	if err := json.Unmarshal(data, &index); err != nil {
		return Index{}, fmt.Errorf("parse interactive story index: %w", err)
	}
	if index.Version > storyIndexSchemaVersion {
		return Index{}, fmt.Errorf("unsupported interactive story index version: %d", index.Version)
	}
	if index.Version < storyIndexSchemaVersion {
		prev := index.Version
		stories := make([]StorySummary, 0, len(index.Stories))
		for _, indexed := range index.Stories {
			h, err := s.refreshStoryJournalLocked(indexed.ID, true)
			if err != nil {
				return Index{}, fmt.Errorf("rebuild story index failed story_id=%s: %w", indexed.ID, err)
			}
			stories = append(stories, storySummaryFromProjection(h.projection))
		}
		index.Version, index.Stories = storyIndexSchemaVersion, stories
		if err := s.writeIndexLocked(index); err != nil {
			return Index{}, err
		}
		slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-story] migrated story index schema from=%d to=%d stories=%d", prev, storyIndexSchemaVersion, len(stories)))
		return index, nil
	}
	if index.Stories == nil {
		index.Stories = []StorySummary{}
	}
	for i := range index.Stories {
		index.Stories[i] = normalizeStorySummary(index.Stories[i])
	}
	return index, nil
}

func (s *Store) writeIndexLocked(index Index) error {
	index.Version = storyIndexSchemaVersion
	if index.Stories == nil {
		index.Stories = []StorySummary{}
	}
	if s.writeIndex != nil {
		return s.writeIndex(index)
	}
	data, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomicBytes(s.indexPath(), append(data, '\n'), 0o644)
}

func (s *Store) publishStorySummaryLocked(storyID string) (StorySummary, error) {
	handle, err := s.refreshStoryJournalLocked(storyID, true)
	if err != nil {
		return StorySummary{}, err
	}
	summary := storySummaryFromProjection(handle.projection)
	index, err := s.readIndexLocked()
	if err != nil {
		return StorySummary{}, err
	}
	updated := false
	for i := range index.Stories {
		if index.Stories[i].ID == storyID {
			index.Stories[i], updated = summary, true
			break
		}
	}
	if !updated {
		index.Stories = append(index.Stories, summary)
		if strings.TrimSpace(index.CurrentStoryID) == "" && !summary.Preview {
			index.CurrentStoryID = storyID
		}
	}
	return summary, s.writeIndexLocked(index)
}

func (s *Store) syncStorySummaryLocked(storyID string) error {
	_, err := s.publishStorySummaryLocked(storyID)
	return err
}

func storySummaryFromProjection(p *storyJournalProjection) StorySummary {
	if p == nil {
		return StorySummary{}
	}
	turnCount := 0
	if b := p.Branches[p.Meta.CurrentBranch]; b != nil {
		turnCount = max(0, b.Depth)
	}
	m := p.Meta
	return normalizeStorySummary(StorySummary{
		Preview: m.Preview, ID: m.StoryID, Title: m.Title, TitleSource: m.TitleSource, Origin: m.Origin, Protagonist: m.Protagonist,
		StoryTellerID: m.StoryTellerID, PlanningTemplateID: normalizedGamePlanningTemplateID(m.PlanningTemplateID),
		ModuleRefs: cloneStoryDirectorModuleRefs(m.ModuleRefs), NarrativeStyleOverrides: cloneNarrativeStyleOverrides(m.NarrativeStyleOverrides),
		PlanningMode: m.PlanningMode, ReplyTargetChars: m.ReplyTargetChars, ChoiceCount: m.ChoiceCount,
		SpeechSettings: m.SpeechSettings, PresentationSettings: NormalizeStoryPresentationSettings(m.PresentationSettings),
		Opening: m.Opening, ImageSettings: m.ImageSettings, CheckSettings: m.CheckSettings,
		StateSchemaPolicy: cloneStoryStateSchemaPolicy(m.StateSchemaPolicy),
		CreatedAt:         m.CreatedAt, UpdatedAt: m.UpdatedAt, Branches: len(m.Branches), Events: p.EventCount, TurnCount: turnCount,
		ExtensionOwners: extensionOwnersFromProjection(p.ExtensionRecords),
	})
}

func extensionOwnersFromProjection(records map[string]conversationjournal.Cursor) *[]string {
	owners := []string{}
	if len(records) > 0 {
		seen := make(map[string]struct{}, len(records))
		for key := range records {
			var parts []string
			if json.Unmarshal([]byte(key), &parts) == nil && len(parts) == 5 && parts[1] == "main" && parts[2] == "" && parts[0] != "" {
				if _, ok := seen[parts[0]]; !ok {
					seen[parts[0]] = struct{}{}
					owners = append(owners, parts[0])
				}
			}
		}
		slices.Sort(owners)
	}
	return &owners
}

func (s *Store) rememberStoryReplayStats(storyID string, stats StoryJournalReplayStats) {
	if s.lastStoryReplayByStory == nil {
		s.lastStoryReplayByStory = map[string]StoryJournalReplayStats{}
	}
	s.lastStoryReplayByStory[strings.TrimSpace(storyID)] = stats
}

func (s *Store) freezeLegacyActorStateSchemaFromStateLocked(storyID string, meta *StoryMeta, state map[string]any) error {
	if meta == nil || meta.ActorStateSchema != nil {
		return nil
	}
	if data, err := os.ReadFile(s.actorStateSchemaPath(storyID)); err == nil {
		var snap ActorStateSchemaSnapshot
		if err := json.Unmarshal(data, &snap); err != nil {
			return fmt.Errorf("parse legacy frozen state schema: %w", err)
		}
		before, _ := json.Marshal(snap)
		enrichLegacyActorStateSchema(&snap, state)
		meta.ActorStateSchema = normalizeActorStateSchemaSnapshot(&snap)
		if after, _ := json.Marshal(meta.ActorStateSchema); bytes.Equal(before, after) {
			return nil
		}
		return s.writeActorStateSchemaSnapshot(storyID, meta.ActorStateSchema)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("read legacy frozen state schema: %w", err)
	}
	if strings.TrimSpace(s.novaDir) == "" {
		return nil
	}
	director := s.storyDirectorForMeta(*meta)
	if err := validateActorStateSystem(director.ActorState); err != nil {
		return fmt.Errorf("legacy story state schema requires manual migration: %w", err)
	}
	backupDir := filepath.Join(s.novaDir, "backups", "state-system-v6", time.Now().UTC().Format("20060102T150405.000000000Z"))
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		return err
	}
	data, err := os.ReadFile(s.storyPath(storyID))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(backupDir, filepath.Base(s.storyPath(storyID))), data, 0o644); err != nil {
		return err
	}
	meta.ActorStateSchema = FreezeActorStateSchemaWithRules(director.ActorState, director.TRPGSystem, true)
	enrichLegacyActorStateSchema(meta.ActorStateSchema, state)
	return s.writeActorStateSchemaSnapshot(storyID, meta.ActorStateSchema)
}

func (s *Store) writeActorStateSchemaSnapshot(storyID string, snapshot *ActorStateSchemaSnapshot) error {
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomicBytes(s.actorStateSchemaPath(storyID), append(data, '\n'), 0o644)
}

func writeJSONL(path string, lines []any) error {
	return writeAtomicFile(path, 0o644, func(f *os.File) error {
		enc := json.NewEncoder(f)
		enc.SetEscapeHTML(false)
		for _, line := range lines {
			if err := enc.Encode(line); err != nil {
				return err
			}
		}
		return nil
	})
}

func writeAtomicBytes(path string, data []byte, mode os.FileMode) error {
	return writeAtomicFile(path, mode, func(f *os.File) error { _, err := f.Write(data); return err })
}

func writeAtomicFile(path string, mode os.FileMode, writeFn func(*os.File) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := errors.Join(f.Chmod(mode), writeFn(f), f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return localfs.SyncDirectory(dir)
}
