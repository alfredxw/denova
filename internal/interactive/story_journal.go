package interactive

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"denova/internal/agents/conversationjournal"
	"denova/internal/agents/sessionjournal"
	"denova/internal/localfs"
)

type StoryJournalReplayStats struct {
	BytesRead, RecordsRead, TransactionsRead, EventsRead int64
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
	line = bytes.TrimRight(line, "\r\n")
	if len(line) == 0 {
		return StoryMeta{}, fmt.Errorf("story file is empty: %s", path)
	}
	var meta StoryMeta
	if err := json.Unmarshal(line, &meta); err != nil {
		return StoryMeta{}, fmt.Errorf("parse story metadata: %w", err)
	}
	meta = normalizeStoryMeta(meta)
	return meta, validateStoryMeta(meta)
}

func (s *Store) readStoryConversationJournalLocked(storyID string, repairTornTail bool) (StoryMeta, []StoryEventRecord, error) {
	h, err := s.refreshStoryJournalLocked(storyID, repairTornTail)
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
			seenPhys[r.Location.Cursor] = true
			stats.RecordsRead++
		}
		dm, de, err := decodeStoryProjectionPayload(r.Payload)
		if err != nil {
			return StoryMeta{}, nil, fmt.Errorf("parse story event (cursor %d): %w", r.Location.Cursor, err)
		}
		if !r.Legacy && !seenTx[r.Location.Cursor] {
			seenTx[r.Location.Cursor] = true
			stats.TransactionsRead++
		}
		if dm.StoryID != "" {
			meta = dm
		}
		events = append(events, de...)
		stats.EventsRead += int64(len(de))
	}
	if meta.StoryID == "" {
		meta = h.projection.Meta
	}
	meta = normalizeStoryMeta(meta)
	if err := validateStoryMeta(meta); err != nil {
		return StoryMeta{}, nil, err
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
		return h, nil
	} else if !repairTornTail {
		return nil, fmt.Errorf("story journal has incomplete tail: verified=%d actual=%d", head.VerifiedBytes, info.Size())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	backupPath := fmt.Sprintf("%s.recovery.%d.%d.bak", path, time.Now().UTC().UnixNano(), os.Getpid())
	bf, err := os.OpenFile(backupPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	_, wErr := bf.Write(data)
	if err := errors.Join(wErr, bf.Sync(), bf.Close(), localfs.SyncDirectory(filepath.Dir(path))); err != nil {
		return nil, err
	}
	return h, h.journal.RepairTail(context.Background())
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
		rec, err := mapToStoryEventRecord(exp)
		if err != nil {
			return false, err
		}
		if act, ok := byID[rec.Envelope.ID]; !ok || act.Envelope.Type != rec.Envelope.Type || !sameCanonicalJSON(act.Raw, exp) {
			return false, nil
		}
	}
	return true, nil
}

func sameCanonicalJSON(a, b any) bool {
	aj, ae := json.Marshal(a)
	bj, be := json.Marshal(b)
	return ae == nil && be == nil && bytes.Equal(aj, bj)
}
