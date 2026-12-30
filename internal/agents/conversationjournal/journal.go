// Package conversationjournal provides the durable append-only substrate for
// user-visible conversations. Product domains keep their event schemas and
// projections; this package owns only physical journal correctness.
package conversationjournal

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
	"sync"
	"time"

	"denova/internal/localfs"
	agentsession "github.com/alfredxw/denova/agent/session"
)

const (
	// TransactionKind is the canonical discriminator for append transaction lines.
	TransactionKind      = "denova.conversation.append"
	transactionKind      = TransactionKind
	transactionVersion   = 1
	indexVersion         = 1
	defaultFlushEvery    = 128
	defaultSparseEvery   = 64
	defaultRecentRecords = 200
)

var (
	ErrConflict                         = errors.New("conversation journal revision conflict")
	ErrCommitUnknown                    = agentsession.ErrCommitUnknown
	ErrProjectionCheckpointIncompatible = errors.New("conversation projection checkpoint is incompatible")
)

type Cursor uint64

type Identity struct {
	ID         string `json:"id"`
	Generation string `json:"generation"`
}

type Head struct {
	Identity         Identity `json:"identity"`
	Cursor           Cursor   `json:"cursor"`
	RecordSHA256     string   `json:"record_sha256,omitempty"`
	VerifiedBytes    int64    `json:"verified_bytes"`
	TransactionCount int64    `json:"transaction_count"`
}

type Guard struct {
	Cursor       Cursor
	RecordSHA256 string
}

type Location struct {
	Cursor      Cursor `json:"cursor"`
	Offset      int64  `json:"offset"`
	Length      int    `json:"length"`
	RecordIndex int    `json:"record_index,omitempty"`
}

type Record struct {
	Location Location
	Payload  json.RawMessage
	Legacy   bool
}

type Commit struct {
	Head    Head
	Records []Record
}

type Range struct {
	After   Cursor
	Through Cursor
	Limit   int
}

type ReplayStats struct {
	IndexLoaded        bool  `json:"index_loaded"`
	IndexRebuilt       bool  `json:"index_rebuilt"`
	BytesRead          int64 `json:"bytes_read"`
	TransactionsRead   int64 `json:"transactions_read"`
	DomainRecordsRead  int64 `json:"domain_records_read"`
	TailBytesRead      int64 `json:"tail_bytes_read"`
	TailRecordsRead    int64 `json:"tail_records_read"`
	LastRangeBytesRead int64 `json:"last_range_bytes_read"`
	RangeBytesRead     int64 `json:"range_bytes_read"`
}

type Reducer interface {
	Reset() error
	Restore(json.RawMessage) error
	Apply(Record) error
	Checkpoint() (json.RawMessage, error)
}

type Options struct {
	FlushEvery    int
	SparseEvery   int
	RecentRecords int
}

func posOr(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

func (o Options) normalized() Options {
	return Options{
		FlushEvery:    posOr(o.FlushEvery, defaultFlushEvery),
		SparseEvery:   posOr(o.SparseEvery, defaultSparseEvery),
		RecentRecords: posOr(o.RecentRecords, defaultRecentRecords),
	}
}

type ConflictError struct {
	Expected Guard
	Actual   Head
}

func (err *ConflictError) Error() string {
	return fmt.Sprintf("%v: expected_cursor=%d actual_cursor=%d", ErrConflict, err.Expected.Cursor, err.Actual.Cursor)
}

func (err *ConflictError) Unwrap() error { return ErrConflict }

// SidecarPath returns the rebuildable index path for a canonical journal.
func SidecarPath(journalPath string) string { return sidecarPath(journalPath) }

func bgCtx(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// Journal is a concurrency-safe handle to one canonical conversation file.
type Journal struct {
	path        string
	indexPath   string
	currentOnly bool
	identity    Identity
	reducer     Reducer
	options     Options

	mu                  sync.Mutex
	head                Head
	journalSize         int64
	lastStat            os.FileInfo
	validOffset         int64
	needsNewline        bool
	tornTail            []byte
	initialRecordSHA256 string
	sparse              []Location
	recent              []Location
	dirtyTransactions   int
	indexDirty          bool
	stats               ReplayStats
	closed              bool
	projectionInvalid   bool
	backupUpgrades      map[string]bool
}

func Open(ctx context.Context, path string, identity Identity, reducer Reducer, options Options) (*Journal, error) {
	return open(ctx, path, identity, reducer, options, false)
}

func OpenCurrent(ctx context.Context, path string, identity Identity, reducer Reducer) (*Journal, error) {
	return open(ctx, path, identity, reducer, Options{}, true)
}

func open(ctx context.Context, path string, identity Identity, reducer Reducer, options Options, currentOnly bool) (*Journal, error) {
	started := time.Now()
	if strings.TrimSpace(identity.ID) == "" || strings.TrimSpace(identity.Generation) == "" {
		return nil, fmt.Errorf("conversation journal identity and generation are required")
	}
	if reducer == nil {
		return nil, fmt.Errorf("conversation journal reducer is required")
	}
	ctx = bgCtx(ctx)
	release, err := localfs.AcquireLease(ctx, path+".domain.lock")
	leaseWait := time.Since(started)
	if err != nil {
		slog.WarnContext(ctx, "[conversation-journal] recovery lease failed",
			"path", path, "current_only", currentOnly, "lease_wait_ms", leaseWait.Milliseconds(), "error", err)
		return nil, fmt.Errorf("acquire conversation journal open lease: %w", err)
	}
	defer release()

	indexPath := sidecarPath(path)
	if currentOnly {
		indexPath = currentSidecarPath(path)
	}
	journal := &Journal{
		path: path, indexPath: indexPath, currentOnly: currentOnly,
		identity: identity, reducer: reducer, options: options.normalized(),
	}
	journal.mu.Lock()
	err = journal.loadLocked(ctx)
	journal.mu.Unlock()
	if err != nil || time.Since(started) >= time.Second {
		slog.WarnContext(ctx, "[conversation-journal] recovery",
			"path", path, "current_only", currentOnly, "lease_wait_ms", leaseWait.Milliseconds(),
			"index_loaded", journal.stats.IndexLoaded, "index_rebuilt", journal.stats.IndexRebuilt,
			"bytes_read", journal.stats.BytesRead, "transactions_read", journal.stats.TransactionsRead,
			"duration_ms", time.Since(started).Milliseconds(), "error", err)
	}
	if err != nil {
		return nil, err
	}
	return journal, nil
}

func (journal *Journal) Path() string {
	if journal == nil {
		return ""
	}
	return journal.path
}

func (journal *Journal) Head() Head {
	if journal == nil {
		return Head{}
	}
	journal.mu.Lock()
	defer journal.mu.Unlock()
	return journal.head
}

func (journal *Journal) ReplayStats() ReplayStats {
	if journal == nil {
		return ReplayStats{}
	}
	journal.mu.Lock()
	defer journal.mu.Unlock()
	return journal.stats
}

func (journal *Journal) loadLocked(ctx context.Context) error {
	info, err := os.Stat(journal.path)
	if err != nil {
		return fmt.Errorf("stat conversation journal: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("conversation journal is not a regular file: %s", journal.path)
	}
	journal.journalSize = info.Size()
	journal.lastStat = info

	if loaded, indexErr := journal.restoreIndexLocked(); loaded {
		journal.stats.IndexLoaded = true
		beforeBytes, beforeRecords := journal.stats.BytesRead, journal.stats.TransactionsRead
		if err := journal.scanLocked(ctx, journal.validOffset); err == nil {
			journal.stats.TailBytesRead = journal.stats.BytesRead - beforeBytes
			journal.stats.TailRecordsRead = journal.stats.TransactionsRead - beforeRecords
			if journal.indexDirty {
				if err := journal.persistIndexLocked(); err != nil {
					slog.ErrorContext(ctx, fmt.Sprintf("[conversation-journal] tail checkpoint deferred path=%s error=%v", journal.indexPath, err))
				}
			}
			return nil
		}
		_ = journal.reducer.Reset()
	} else if indexErr != nil && !errors.Is(indexErr, os.ErrNotExist) {
		if errors.Is(indexErr, ErrProjectionCheckpointIncompatible) {
			slog.InfoContext(ctx, fmt.Sprintf("[conversation-journal] rebuild stale index path=%s error=%v", journal.indexPath, indexErr))
		} else {
			slog.ErrorContext(ctx, fmt.Sprintf("[conversation-journal] rebuild invalid index path=%s error=%v", journal.indexPath, indexErr))
		}
	}
	if err := journal.reducer.Reset(); err != nil {
		return fmt.Errorf("reset conversation projection: %w", err)
	}
	journal.head = Head{Identity: journal.identity}
	journal.validOffset, journal.needsNewline, journal.tornTail = 0, false, nil
	journal.initialRecordSHA256, journal.sparse, journal.recent = "", nil, nil
	journal.stats.BytesRead, journal.stats.TransactionsRead, journal.stats.DomainRecordsRead = 0, 0, 0
	if err := journal.scanLocked(ctx, 0); err != nil {
		return err
	}
	journal.stats.IndexRebuilt = true
	if err := journal.persistIndexLocked(); err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[conversation-journal] initial index write deferred path=%s error=%v", journal.indexPath, err))
	}
	return nil
}

func (journal *Journal) scanLocked(ctx context.Context, startOffset int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := os.Open(journal.path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size() < startOffset {
		return fmt.Errorf("conversation journal shrank: indexed=%d actual=%d", startOffset, info.Size())
	}
	if _, err := file.Seek(startOffset, io.SeekStart); err != nil {
		return err
	}
	reader := bufio.NewReaderSize(file, 64*1024)
	readOffset, firstSegment := startOffset, true
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		lineStart := readOffset
		line, readErr := reader.ReadBytes('\n')
		if len(line) == 0 && errors.Is(readErr, io.EOF) {
			break
		}
		readOffset += int64(len(line))
		journal.stats.BytesRead += int64(len(line))
		newlineTerminated := len(line) > 0 && line[len(line)-1] == '\n'
		trimmed := trimRecord(line)

		if firstSegment && startOffset > 0 && journal.needsNewline && newlineTerminated && len(trimmed) == 0 {
			journal.validOffset, journal.needsNewline, firstSegment = readOffset, false, false
			continue
		}
		firstSegment = false
		if len(bytes.TrimSpace(trimmed)) == 0 {
			return fmt.Errorf("conversation journal contains an empty record at line %d offset %d", journal.head.Cursor+1, lineStart)
		}
		if !json.Valid(trimmed) {
			if errors.Is(readErr, io.EOF) && !newlineTerminated {
				journal.tornTail, journal.journalSize = bytes.Clone(line), info.Size()
				break
			}
			return fmt.Errorf("conversation journal contains invalid JSON at line %d offset %d", journal.head.Cursor+1, lineStart)
		}
		if err := journal.applyLineLocked(trimmed, lineStart, len(trimmed), readOffset, newlineTerminated); err != nil {
			return err
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	finalInfo, err := file.Stat()
	if err != nil {
		return err
	}
	if finalInfo.Size() != info.Size() || readOffset != info.Size() {
		return fmt.Errorf("conversation journal changed during replay: %s", journal.path)
	}
	journal.journalSize, journal.head.VerifiedBytes = info.Size(), journal.validOffset
	return nil
}

func (journal *Journal) applyLineLocked(line []byte, offset int64, length int, nextOffset int64, newlineTerminated bool) error {
	body, common, err := decodeTransaction(line)
	if err != nil {
		return fmt.Errorf("decode conversation journal cursor %d: %w", journal.head.Cursor+1, err)
	}
	nextCursor := journal.head.Cursor + 1
	payloads, legacy := []json.RawMessage{bytes.Clone(line)}, true
	if common {
		if body.Identity != journal.identity {
			return fmt.Errorf("conversation journal identity changed: have=%+v want=%+v", body.Identity, journal.identity)
		}
		if body.Cursor != nextCursor {
			return fmt.Errorf("conversation journal cursor gap: have=%d want=%d", body.Cursor, nextCursor)
		}
		if body.PreviousRecordSHA256 != journal.head.RecordSHA256 {
			return fmt.Errorf("conversation journal checksum chain mismatch at cursor %d", body.Cursor)
		}
		payloads, legacy = body.Records, false
	}
	loc := Location{Cursor: nextCursor, Offset: offset, Length: length}
	for i, payload := range payloads {
		rec := Record{Location: loc, Payload: bytes.Clone(payload), Legacy: legacy}
		rec.Location.RecordIndex = i
		if err := journal.reducer.Apply(rec); err != nil {
			return fmt.Errorf("reduce conversation journal line %d cursor %d record %d: %w", nextCursor, nextCursor, i, err)
		}
		journal.stats.DomainRecordsRead++
	}
	lineSHA := recordSHA256(line)
	if nextCursor == 1 {
		journal.initialRecordSHA256 = lineSHA
	}
	if loc.Cursor == 1 || (uint64(loc.Cursor)-1)%uint64(journal.options.SparseEvery) == 0 {
		journal.sparse = append(journal.sparse, loc)
	}
	journal.recent = append(journal.recent, loc)
	if overflow := len(journal.recent) - journal.options.RecentRecords; overflow > 0 {
		journal.recent = append([]Location(nil), journal.recent[overflow:]...)
	}
	journal.head.Cursor, journal.head.RecordSHA256 = nextCursor, lineSHA
	journal.head.TransactionCount++
	journal.validOffset, journal.head.VerifiedBytes = nextOffset, nextOffset
	journal.needsNewline, journal.tornTail, journal.indexDirty = !newlineTerminated, nil, true
	journal.stats.TransactionsRead++
	return nil
}

func (journal *Journal) acquireLock(ctx context.Context, writable bool) (func(), error) {
	if journal == nil {
		return nil, fmt.Errorf("conversation journal is nil")
	}
	if writable && journal.currentOnly {
		return nil, fmt.Errorf("current-state observation journal is read-only")
	}
	releaseLease, err := localfs.AcquireLease(bgCtx(ctx), journal.path+".domain.lock")
	if err != nil {
		return nil, fmt.Errorf("acquire conversation journal lease: %w", err)
	}
	journal.mu.Lock()
	release := func() { journal.mu.Unlock(); releaseLease() }
	if journal.closed {
		release()
		return nil, fmt.Errorf("conversation journal is closed")
	}
	return release, nil
}

func (journal *Journal) Append(ctx context.Context, guard Guard, payloads ...json.RawMessage) (Commit, error) {
	return journal.append(ctx, guard, "", payloads...)
}

func (journal *Journal) AppendWithBackup(ctx context.Context, guard Guard, upgrade string, payloads ...json.RawMessage) (Commit, error) {
	return journal.append(ctx, guard, upgrade, payloads...)
}

func (journal *Journal) append(ctx context.Context, guard Guard, upgrade string, payloads ...json.RawMessage) (Commit, error) {
	if len(payloads) == 0 {
		return Commit{}, fmt.Errorf("conversation journal append requires at least one record")
	}
	for i, payload := range payloads {
		if !json.Valid(payload) {
			return Commit{}, fmt.Errorf("conversation journal append record %d is invalid JSON", i+1)
		}
	}
	ctx = bgCtx(ctx)
	release, err := journal.acquireLock(ctx, true)
	if err != nil {
		return Commit{}, err
	}
	defer release()
	if journal.projectionInvalid {
		return Commit{}, fmt.Errorf("conversation projection is invalid; reopen the journal")
	}
	if err := journal.refreshAndRepairLocked(ctx); err != nil {
		return Commit{}, err
	}
	if guard.Cursor != journal.head.Cursor || (guard.RecordSHA256 != "" && guard.RecordSHA256 != journal.head.RecordSHA256) {
		return Commit{}, &ConflictError{Expected: guard, Actual: journal.head}
	}
	if upgrade != "" && !journal.backupUpgrades[upgrade] {
		if err := preserveFormatBackup(journal.path, upgrade); err != nil {
			return Commit{}, err
		}
		if journal.backupUpgrades == nil {
			journal.backupUpgrades = make(map[string]bool)
		}
		journal.backupUpgrades[upgrade] = true
	}
	nextCursor := journal.head.Cursor + 1
	line, err := encodeTransaction(journal.identity, nextCursor, journal.head.RecordSHA256, payloads)
	if err != nil {
		return Commit{}, err
	}
	loc, nextOffset, appendErr := appendAndSync(journal.path, journal.validOffset, journal.needsNewline, line)
	if appendErr != nil {
		journal.projectionInvalid = true
		return Commit{}, errors.Join(ErrCommitUnknown, fmt.Errorf("append conversation journal: %w", appendErr))
	}
	loc.Cursor = nextCursor
	if err := journal.applyLineLocked(line, loc.Offset, loc.Length, nextOffset, true); err != nil {
		journal.projectionInvalid = true
		return Commit{}, errors.Join(ErrCommitUnknown, fmt.Errorf("conversation transaction committed but projection failed: %w", err))
	}
	journal.journalSize = nextOffset
	if info, statErr := os.Stat(journal.path); statErr == nil && info.Size() == nextOffset {
		journal.lastStat = info
	} else {
		journal.lastStat = nil
	}
	journal.dirtyTransactions++
	if journal.dirtyTransactions >= journal.options.FlushEvery {
		if err := journal.persistIndexLocked(); err != nil {
			slog.ErrorContext(ctx, fmt.Sprintf("[conversation-journal] index checkpoint deferred path=%s cursor=%d error=%v", journal.indexPath, journal.head.Cursor, err))
		}
	}
	records := make([]Record, len(payloads))
	for i, payload := range payloads {
		records[i] = Record{Location: loc, Payload: bytes.Clone(payload)}
		records[i].Location.RecordIndex = i
	}
	return Commit{Head: journal.head, Records: records}, nil
}

func (journal *Journal) refreshAndRepairLocked(ctx context.Context) error {
	if err := journal.refreshLocked(ctx, true); err != nil {
		return err
	}
	if len(journal.tornTail) > 0 {
		return journal.refreshLocked(ctx, true)
	}
	return nil
}

func (journal *Journal) refreshLocked(ctx context.Context, repair bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Stat(journal.path)
	if err != nil {
		return err
	}
	if journal.lastStat != nil &&
		journal.initialRecordSHA256 != "" &&
		len(journal.tornTail) == 0 &&
		journal.validOffset == journal.journalSize &&
		info.Size() == journal.journalSize &&
		os.SameFile(journal.lastStat, info) &&
		info.ModTime().Equal(journal.lastStat.ModTime()) {
		return nil
	}
	initialSHA, err := firstRecordSHA256(journal.path)
	if err != nil {
		return err
	}
	if journal.initialRecordSHA256 != "" && initialSHA != journal.initialRecordSHA256 {
		return fmt.Errorf("conversation journal incarnation changed: %s", journal.path)
	}
	if info.Size() < journal.validOffset {
		return fmt.Errorf("conversation journal shrank: indexed=%d actual=%d", journal.validOffset, info.Size())
	}
	if len(journal.tornTail) > 0 && repair {
		if info.Size() != journal.journalSize {
			return fmt.Errorf("conversation journal changed after a torn tail was observed")
		}
		if err := preserveAndTruncateTail(journal.path, journal.validOffset, journal.tornTail); err != nil {
			return err
		}
		journal.journalSize, journal.tornTail, journal.needsNewline = journal.validOffset, nil, false
		if info, err = os.Stat(journal.path); err != nil {
			return err
		}
	}
	if info.Size() == journal.journalSize && journal.validOffset == journal.journalSize {
		journal.lastStat = info
		return nil
	}
	if err := journal.scanLocked(ctx, journal.validOffset); err != nil {
		return err
	}
	if postInfo, statErr := os.Stat(journal.path); statErr == nil && postInfo.Size() == journal.journalSize {
		journal.lastStat = postInfo
	} else {
		journal.lastStat = nil
	}
	return nil
}

func (journal *Journal) RepairTail(ctx context.Context) error {
	ctx = bgCtx(ctx)
	release, err := journal.acquireLock(ctx, true)
	if err != nil {
		return err
	}
	defer release()
	if err := journal.refreshAndRepairLocked(ctx); err != nil {
		return err
	}
	if journal.indexDirty {
		if err := journal.persistIndexLocked(); err != nil {
			slog.ErrorContext(ctx, fmt.Sprintf("[conversation-journal] repaired tail but index checkpoint failed path=%s error=%v", journal.indexPath, err))
		}
	}
	return nil
}

func (journal *Journal) Close() (resultErr error) {
	if journal == nil {
		return nil
	}
	release, err := localfs.AcquireLease(context.Background(), journal.path+".domain.lock")
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, release()) }()
	journal.mu.Lock()
	defer journal.mu.Unlock()
	if journal.closed {
		return nil
	}
	err = journal.refreshLocked(context.Background(), false)
	journal.closed = true
	if err != nil || !journal.indexDirty {
		return err
	}
	return journal.persistIndexLocked()
}

func writeFileSynced(file *os.File, data []byte) error {
	_, writeErr := file.Write(data)
	return errors.Join(writeErr, file.Sync(), file.Close())
}

func appendAndSync(path string, validOffset int64, needsNewline bool, line []byte) (Location, int64, error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0)
	if err != nil {
		return Location{}, 0, fmt.Errorf("open conversation journal for append: %w", err)
	}
	start := validOffset
	payload := make([]byte, 0, len(line)+2)
	if needsNewline {
		payload = append(payload, '\n')
		start++
	}
	payload = append(append(payload, line...), '\n')
	if err := writeFileSynced(file, payload); err != nil {
		return Location{}, 0, err
	}
	return Location{Offset: start, Length: len(line)}, validOffset + int64(len(payload)), nil
}

func preserveAndTruncateTail(path string, validOffset int64, tail []byte) error {
	if len(tail) == 0 {
		return nil
	}
	backup, err := os.OpenFile(fmt.Sprintf("%s.incomplete-%d-%d", path, time.Now().UTC().UnixNano(), os.Getpid()), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create conversation journal tail backup: %w", err)
	}
	if err := writeFileSynced(backup, tail); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	truncErr := file.Truncate(validOffset)
	if truncErr == nil {
		truncErr = file.Sync()
	}
	if err := errors.Join(truncErr, file.Close()); err != nil {
		return err
	}
	return localfs.SyncDirectory(filepath.Dir(path))
}

func preserveFormatBackup(path, upgrade string) error {
	if strings.ContainsAny(upgrade, `/\:`) || upgrade == "." || upgrade == ".." {
		return errors.New("invalid journal format upgrade name")
	}
	dst := path + ".pre-" + upgrade + ".bak"
	if info, err := os.Lstat(dst); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("journal format backup is not a regular file: %s", dst)
		}
		return localfs.SyncDirectory(filepath.Dir(path))
	} else if !os.IsNotExist(err) {
		return err
	}
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer src.Close()
	tmp, err := os.CreateTemp(filepath.Dir(path), ".journal-backup-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	_, copyErr := io.Copy(tmp, src)
	if err := errors.Join(copyErr, tmp.Sync(), tmp.Close()); err != nil {
		return fmt.Errorf("preserve original journal format: %w", err)
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return err
	}
	return localfs.SyncDirectory(filepath.Dir(path))
}
