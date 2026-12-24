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
	"sync"
)

var (
	rangeReaderPool    = sync.Pool{New: func() any { return bufio.NewReaderSize(nil, 256*1024) }}
	carriageReturnByte = []byte{'\r'}
)

func (journal *Journal) ReadRange(ctx context.Context, selected Range) ([]Record, error) {
	return journal.readOrVisitRange(ctx, selected, nil)
}

func (journal *Journal) VisitRange(ctx context.Context, selected Range, visit func(Record) error) error {
	_, err := journal.readOrVisitRange(ctx, selected, visit)
	return err
}

func (journal *Journal) readOrVisitRange(ctx context.Context, selected Range, visit func(Record) error) ([]Record, error) {
	ctx = bgCtx(ctx)
	release, err := journal.acquireLock(ctx, false)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := journal.refreshLocked(ctx, false); err != nil {
		return nil, err
	}
	through := selected.Through
	if through == 0 || through > journal.head.Cursor {
		through = journal.head.Cursor
	}
	if selected.After >= through {
		return []Record{}, nil
	}
	limit := posOr(selected.Limit, int(through-selected.After))
	result, bytesRead, err := journal.scanRangeLocked(ctx, journal.nearestAnchorLocked(selected.After+1), selected.After, through, limit, visit)
	journal.stats.LastRangeBytesRead = bytesRead
	journal.stats.RangeBytesRead += bytesRead
	return result, err
}

func (journal *Journal) scanRangeLocked(ctx context.Context, start Location, after, through Cursor, limit int, visit func(Record) error) ([]Record, int64, error) {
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
	defer func() { reader.Reset(nil); rangeReaderPool.Put(reader) }()

	readOffset, firstCursor := start.Offset, max(Cursor(1), start.Cursor)
	previousCursor, previousSHA, transactions := firstCursor-1, "", 0
	var bytesRead int64
	var lineBuf []byte
	var hasher hash.Hash
	result := make([]Record, 0)

	for {
		if err := ctx.Err(); err != nil {
			return nil, bytesRead, err
		}
		lineStart, cursor := readOffset, previousCursor+1
		if cursor <= after {
			needHash := cursor == after && cursor < through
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
		payloads, legacy := []json.RawMessage{trimmed}, true
		if common {
			if body.Identity != journal.identity || body.Cursor != cursor {
				return nil, bytesRead, fmt.Errorf("conversation journal range identity or cursor is invalid at cursor %d", cursor)
			}
			if (cursor == 1 || cursor > firstCursor) && body.PreviousRecordSHA256 != previousSHA {
				return nil, bytesRead, fmt.Errorf("conversation journal range chain is invalid at cursor %d", cursor)
			}
			payloads, legacy = body.Records, false
		}
		loc := Location{Cursor: cursor, Offset: lineStart, Length: len(trimmed)}
		for i, payload := range payloads {
			rec := Record{Location: loc, Payload: payload, Legacy: legacy}
			rec.Location.RecordIndex = i
			if visit != nil {
				if err := visit(rec); err != nil {
					return nil, bytesRead, err
				}
			} else {
				rec.Payload = bytes.Clone(payload)
				result = append(result, rec)
			}
		}
		transactions++
		previousCursor = cursor
		previousSHA = ""
		if cursor < through {
			previousSHA = recordSHA256(trimmed)
		}
		if transactions >= limit || cursor >= through || eof {
			break
		}
	}
	return result, bytesRead, nil
}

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
			if readErr == nil && data[len(data)-1] == '\n' {
				data = data[:len(data)-1]
			}
			if pendingCR {
				if len(data) > 0 {
					_, _ = hasher.Write(carriageReturnByte)
				}
				pendingCR = false
			}
			if len(data) > 0 && data[len(data)-1] == '\r' {
				_, _ = hasher.Write(data[:len(data)-1])
				pendingCR = readErr == bufio.ErrBufferFull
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

func readLineInto(reader *bufio.Reader, dst []byte) (line []byte, hasNewline, eof bool, err error) {
	for {
		chunk, readErr := reader.ReadSlice('\n')
		dst = append(dst, chunk...)
		if readErr == bufio.ErrBufferFull {
			continue
		}
		if errors.Is(readErr, io.EOF) {
			return dst, len(dst) > 0 && dst[len(dst)-1] == '\n', true, nil
		}
		return dst, readErr == nil, false, readErr
	}
}
