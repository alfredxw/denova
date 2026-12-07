package conversationjournal

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"slices"
	"sort"
	"sync"

	"denova/internal/localfs"
)

const rangeReaderBufferSize = 256 * 1024

var rangeReaderPool = sync.Pool{
	New: func() any { return bufio.NewReaderSize(nil, rangeReaderBufferSize) },
}

// ReadRange reads a stable physical range without touching the domain
// projection. Domain adapters use their own logical locators to choose cursors.
func (journal *Journal) ReadRange(ctx context.Context, selected Range) ([]Record, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	release, err := journal.lockForRead(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	through := selected.Through
	if through == 0 || through > journal.head.Cursor {
		through = journal.head.Cursor
	}
	if selected.After >= through {
		return []Record{}, nil
	}
	limit := selected.Limit
	if limit <= 0 {
		limit = int(through - selected.After)
	}
	result, bytesRead, err := journal.readFromAnchorLocked(ctx, selected.After+1, func(cursor Cursor) bool {
		return cursor > selected.After && cursor <= through
	}, through, limit, nil)
	journal.stats.LastRangeBytesRead = bytesRead
	journal.stats.RangeBytesRead += bytesRead
	return result, err
}

// VisitRange holds a stable read lease and visits one record at a time. Payload
// bytes belong to the scan; copy them if retained. The visitor must not reenter
// this journal. Unlike ReadRange, memory does not grow with the selected range.
func (journal *Journal) VisitRange(ctx context.Context, selected Range, visit func(Record) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	release, err := journal.lockForRead(ctx)
	if err != nil {
		return err
	}
	defer release()
	through := selected.Through
	if through == 0 || through > journal.head.Cursor {
		through = journal.head.Cursor
	}
	if selected.After >= through {
		return nil
	}
	limit := selected.Limit
	if limit <= 0 {
		limit = int(through - selected.After)
	}
	_, bytesRead, err := journal.readFromAnchorLocked(ctx, selected.After+1, func(cursor Cursor) bool {
		return cursor > selected.After && cursor <= through
	}, through, limit, visit)
	journal.stats.LastRangeBytesRead = bytesRead
	journal.stats.RangeBytesRead += bytesRead
	return err
}

// ReadTransactions reads the given transactions in cursor order with one
// forward scan. Opening a long session restores up to 200 older message
// transactions; reading each separately rescanned from its sparse anchor.
func (journal *Journal) ReadTransactions(ctx context.Context, cursors []Cursor) ([]Record, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	release, err := journal.lockForRead(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	wanted := map[Cursor]bool{}
	last := Cursor(0)
	first := Cursor(0)
	for _, cursor := range cursors {
		if cursor == 0 || cursor > journal.head.Cursor {
			return nil, fmt.Errorf("conversation journal transaction %d is outside the journal", cursor)
		}
		wanted[cursor] = true
		last = max(last, cursor)
		if first == 0 || cursor < first {
			first = cursor
		}
	}
	if len(wanted) == 0 {
		return []Record{}, nil
	}
	result, bytesRead, err := journal.readFromAnchorLocked(ctx, first, func(cursor Cursor) bool { return wanted[cursor] }, last, len(wanted), nil)
	journal.stats.LastRangeBytesRead = bytesRead
	journal.stats.RangeBytesRead += bytesRead
	if err != nil {
		return nil, err
	}
	found := map[Cursor]bool{}
	for _, record := range result {
		found[record.Location.Cursor] = true
	}
	if len(found) != len(wanted) {
		missing := make([]Cursor, 0, len(wanted))
		for cursor := range wanted {
			if !found[cursor] {
				missing = append(missing, cursor)
			}
		}
		slices.Sort(missing)
		return nil, fmt.Errorf("conversation journal transactions missing: %v", missing)
	}
	return result, nil
}

// lockForRead takes the domain lease and the handle lock and refreshes the
// head. The returned release must run once the read is complete.
func (journal *Journal) lockForRead(ctx context.Context) (func(), error) {
	if journal == nil {
		return nil, fmt.Errorf("conversation journal is nil")
	}
	releaseLease, err := localfs.AcquireLease(ctx, journal.path+".domain.lock")
	if err != nil {
		return nil, err
	}
	journal.mu.Lock()
	release := func() {
		journal.mu.Unlock()
		releaseLease()
	}
	if journal.closed {
		release()
		return nil, fmt.Errorf("conversation journal is closed")
	}
	if err := journal.refreshLocked(ctx, false); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// readFromAnchorLocked starts at the nearest indexed anchor at or before target and
// returns up to limit selected transactions, stopping after through.
func (journal *Journal) readFromAnchorLocked(ctx context.Context, target Cursor, selected func(Cursor) bool, through Cursor, limit int, visit func(Record) error) ([]Record, int64, error) {
	anchor := Location{}
	if index := sort.Search(len(journal.sparse), func(i int) bool { return journal.sparse[i].Cursor > target }) - 1; index >= 0 {
		anchor = journal.sparse[index]
	}
	if index := sort.Search(len(journal.recent), func(i int) bool { return journal.recent[i].Cursor > target }) - 1; index >= 0 {
		if candidate := journal.recent[index]; candidate.Cursor > anchor.Cursor {
			anchor = candidate
		}
	}
	return journal.readSelectedLocked(ctx, anchor, selected, through, limit, visit)
}

func (journal *Journal) readSelectedLocked(
	ctx context.Context,
	start Location,
	selected func(Cursor) bool,
	through Cursor,
	limit int,
	visit func(Record) error,
) ([]Record, int64, error) {
	file, err := os.Open(journal.path)
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	if _, err := file.Seek(start.Offset, io.SeekStart); err != nil {
		return nil, 0, err
	}
	reader := rangeReaderPool.Get().(*bufio.Reader)
	reader.Reset(file)
	defer func() {
		reader.Reset(nil)
		rangeReaderPool.Put(reader)
	}()
	readOffset := start.Offset
	firstCursor := max(Cursor(1), start.Cursor)
	previousCursor := firstCursor - 1
	previousSHA := ""
	transactions := 0
	var bytesRead int64
	var lineBuf []byte
	var hasher hash.Hash
	result := make([]Record, 0)
	for {
		if err := ctx.Err(); err != nil {
			return nil, bytesRead, err
		}
		lineStart := readOffset
		cursor := previousCursor + 1
		// Committed transactions that are not selected are skipped without
		// copying their bytes onto the heap. A skipped transaction right before
		// a selected one is streamed into SHA-256 so chain verification stays intact.
		if !selected(cursor) {
			needHash := cursor < through && selected(cursor+1)
			if needHash && hasher == nil {
				hasher = sha256.New()
			}
			rawLen, blank, digest, eof, skipErr := skipOrHashLine(reader, hasher, needHash)
			if skipErr != nil {
				return nil, bytesRead, skipErr
			}
			if rawLen == 0 && eof {
				break
			}
			readOffset += rawLen
			bytesRead += rawLen
			if blank {
				if previousCursor > 0 {
					continue
				}
				return nil, bytesRead, fmt.Errorf("conversation journal contains an empty range record")
			}
			if needHash {
				previousSHA = digest
			}
			previousCursor = cursor
			if cursor >= through || eof {
				break
			}
			continue
		}
		var hasNewline, eof bool
		var readErr error
		lineBuf, hasNewline, eof, readErr = readLineInto(reader, lineBuf[:0])
		if readErr != nil {
			return nil, bytesRead, readErr
		}
		if len(lineBuf) == 0 && eof {
			break
		}
		readOffset += int64(len(lineBuf))
		bytesRead += int64(len(lineBuf))
		trimmed := trimRecord(lineBuf)
		if len(bytes.TrimSpace(trimmed)) == 0 {
			if previousCursor > 0 {
				continue
			}
			return nil, bytesRead, fmt.Errorf("conversation journal contains an empty range record")
		}
		body, common, err := decodeTransaction(trimmed)
		if err != nil {
			if eof && !hasNewline && !json.Valid(trimmed) {
				break
			}
			return nil, bytesRead, err
		}
		payloads := []json.RawMessage{trimmed}
		legacy := true
		if common {
			if body.Identity != journal.identity || body.Cursor != cursor {
				return nil, bytesRead, fmt.Errorf("conversation journal range identity or cursor is invalid at cursor %d", cursor)
			}
			// The journal was verified before this scan. Check the chain where
			// its predecessor is available without storing hashes in locators.
			if (cursor == 1 || cursor > firstCursor) && body.PreviousRecordSHA256 != previousSHA {
				return nil, bytesRead, fmt.Errorf("conversation journal range chain is invalid at cursor %d", cursor)
			}
			payloads = body.Records
			legacy = false
		}
		location := Location{Cursor: cursor, Offset: lineStart, Length: len(trimmed)}
		for index, payload := range payloads {
			record := Record{Location: location, Payload: payload, Legacy: legacy}
			record.Location.RecordIndex = index
			if visit != nil {
				if err := visit(record); err != nil {
					return nil, bytesRead, err
				}
			} else {
				record.Payload = append(json.RawMessage(nil), payload...)
				result = append(result, record)
			}
		}
		transactions++
		previousCursor = cursor
		if cursor < through && selected(cursor+1) {
			previousSHA = recordSHA256(trimmed)
		} else {
			previousSHA = ""
		}
		if transactions >= limit || cursor >= through || eof {
			break
		}
	}
	return result, bytesRead, nil
}

var carriageReturnByte = []byte{'\r'}

func skipOrHashLine(reader *bufio.Reader, hasher hash.Hash, needHash bool) (rawLen int64, blank bool, digest string, eof bool, err error) {
	blank = true
	pendingCR := false
	if needHash {
		hasher.Reset()
	}
	for {
		chunk, readErr := reader.ReadSlice('\n')
		rawLen += int64(len(chunk))
		if blank && len(bytes.TrimSpace(chunk)) > 0 {
			blank = false
		}
		if needHash && len(chunk) > 0 {
			data := chunk
			endedWithNewline := readErr == nil && data[len(data)-1] == '\n'
			if endedWithNewline {
				data = data[:len(data)-1]
			}
			if pendingCR {
				// Emit deferred CR unless this chunk ended immediately with '\n'
				// or was empty at EOF (trimRecord strips one trailing CR).
				if len(data) > 0 {
					_, _ = hasher.Write(carriageReturnByte)
				}
				pendingCR = false
			}
			if len(data) > 0 && data[len(data)-1] == '\r' {
				_, _ = hasher.Write(data[:len(data)-1])
				if readErr == bufio.ErrBufferFull {
					pendingCR = true
				}
			} else if len(data) > 0 {
				_, _ = hasher.Write(data)
			}
		}
		if readErr == bufio.ErrBufferFull {
			continue
		}
		if errors.Is(readErr, io.EOF) {
			eof = true
			break
		}
		if readErr != nil {
			return rawLen, blank, "", false, readErr
		}
		break
	}
	if needHash && !blank && rawLen > 0 {
		var sum [sha256.Size]byte
		digest = hex.EncodeToString(hasher.Sum(sum[:0]))
	}
	return rawLen, blank, digest, eof, nil
}

func readLineInto(reader *bufio.Reader, dst []byte) (line []byte, hasNewline bool, eof bool, err error) {
	for {
		chunk, readErr := reader.ReadSlice('\n')
		dst = append(dst, chunk...)
		if readErr == bufio.ErrBufferFull {
			continue
		}
		if errors.Is(readErr, io.EOF) {
			return dst, len(dst) > 0 && dst[len(dst)-1] == '\n', true, nil
		}
		if readErr != nil {
			return dst, false, false, readErr
		}
		return dst, true, false, nil
	}
}
