package conversationjournal

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"denova/internal/localfs"
)

type indexFile struct {
	Version             int             `json:"version"`
	Identity            Identity        `json:"identity"`
	VerifiedBytes       int64           `json:"verified_bytes"`
	Cursor              Cursor          `json:"cursor"`
	TransactionCount    int64           `json:"transaction_count"`
	Tail                Location        `json:"tail"`
	TailRecordSHA256    string          `json:"tail_record_sha256,omitempty"`
	InitialRecordSHA256 string          `json:"initial_record_sha256,omitempty"`
	NeedsNewline        bool            `json:"needs_newline,omitempty"`
	Sparse              []Location      `json:"sparse,omitempty"`
	Recent              []Location      `json:"recent,omitempty"`
	Projection          json.RawMessage `json:"projection"`
}

type transactionBody struct {
	Journal              string            `json:"journal"`
	Version              int               `json:"version"`
	Identity             Identity          `json:"identity"`
	Cursor               Cursor            `json:"cursor"`
	PreviousRecordSHA256 string            `json:"previous_record_sha256,omitempty"`
	CommittedAt          time.Time         `json:"committed_at"`
	Records              []json.RawMessage `json:"records"`
}

type transaction struct {
	transactionBody
	Checksum string `json:"checksum"`
}

var (
	transactionKindBytes = []byte(transactionKind)
	journalFieldBytes    = []byte(`"journal"`)
	checksumSuffixPrefix = []byte(`,"checksum":"`)
	closingBraceByte     = []byte{'}'}
)

const checksumHexLen = sha256.Size * 2

func sidecarPath(journalPath string) string {
	if ext := filepath.Ext(journalPath); strings.EqualFold(ext, ".jsonl") {
		return strings.TrimSuffix(journalPath, ext) + ".idx.json"
	}
	return journalPath + ".idx.json"
}

func currentSidecarPath(path string) string { return sidecarPath(path) + ".current" }

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".conversation-index-*.tmp")
	if err != nil {
		return err
	}
	tmpPath, cleanup := tmp.Name(), true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := errors.Join(tmp.Chmod(mode), writeFileSynced(tmp, append(data, '\n'))); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return localfs.SyncDirectory(filepath.Dir(path))
}

func (journal *Journal) restoreIndexLocked() (bool, error) {
	data, err := os.ReadFile(journal.indexPath)
	if err != nil {
		return false, err
	}
	var body indexFile
	if err := json.Unmarshal(data, &body); err != nil {
		return false, err
	}
	if body.Version != indexVersion || body.Identity != journal.identity ||
		body.VerifiedBytes < 0 || body.VerifiedBytes > journal.journalSize || body.Cursor == 0 || !json.Valid(body.Projection) {
		return false, fmt.Errorf("conversation journal index header is invalid")
	}
	if initialSHA, err := firstRecordSHA256(journal.path); err != nil {
		return false, err
	} else if initialSHA == "" || initialSHA != body.InitialRecordSHA256 {
		return false, fmt.Errorf("conversation journal index incarnation is stale")
	}
	if tailSHA, err := locationSHA256(journal.path, body.Tail); err != nil {
		return false, err
	} else if tailSHA != body.TailRecordSHA256 {
		return false, fmt.Errorf("conversation journal index tail checksum is stale")
	}
	if err := journal.reducer.Restore(bytes.Clone(body.Projection)); err != nil {
		return false, fmt.Errorf("restore conversation projection checkpoint: %w", err)
	}
	journal.validOffset = body.VerifiedBytes
	journal.head = Head{
		Identity: journal.identity, Cursor: body.Cursor, RecordSHA256: body.TailRecordSHA256,
		VerifiedBytes: body.VerifiedBytes, TransactionCount: body.TransactionCount,
	}
	journal.initialRecordSHA256, journal.needsNewline = body.InitialRecordSHA256, body.NeedsNewline
	journal.sparse, journal.recent = slices.Clone(body.Sparse), slices.Clone(body.Recent)
	return true, nil
}

func (journal *Journal) persistIndexLocked() error {
	if journal.projectionInvalid {
		return fmt.Errorf("conversation projection is invalid; reopen before checkpoint")
	}
	projection, err := journal.reducer.Checkpoint()
	if err != nil {
		return fmt.Errorf("checkpoint conversation projection: %w", err)
	}
	if !json.Valid(projection) {
		return fmt.Errorf("conversation projection checkpoint is not valid JSON")
	}
	var tail Location
	if len(journal.recent) > 0 {
		tail = journal.recent[len(journal.recent)-1]
	} else if journal.head.Cursor > 0 {
		return fmt.Errorf("conversation journal index is missing its tail locator")
	}
	body := indexFile{
		Version: indexVersion, Identity: journal.identity, VerifiedBytes: journal.validOffset,
		Cursor: journal.head.Cursor, TransactionCount: journal.head.TransactionCount, Tail: tail,
		TailRecordSHA256: journal.head.RecordSHA256, InitialRecordSHA256: journal.initialRecordSHA256,
		NeedsNewline: journal.needsNewline, Sparse: slices.Clone(journal.sparse),
		Recent: slices.Clone(journal.recent), Projection: bytes.Clone(projection),
	}
	if journal.currentOnly {
		body.Sparse = journal.currentReadAnchors()
	}
	writeIndex := func(path string) error {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		return writeAtomic(path, data, 0o600)
	}
	if err := writeIndex(journal.indexPath); err != nil {
		return err
	}
	if !journal.currentOnly {
		if reducer, ok := journal.reducer.(interface {
			CurrentCheckpoint() (json.RawMessage, error)
		}); ok {
			current, err := reducer.CurrentCheckpoint()
			if err != nil {
				return err
			}
			body.Projection, body.Sparse = current, journal.currentReadAnchors()
			if err := writeIndex(currentSidecarPath(journal.path)); err != nil {
				return err
			}
		}
	}
	journal.dirtyTransactions, journal.indexDirty = 0, false
	return nil
}

func firstRecordSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	line, readErr := bufio.NewReader(file).ReadBytes('\n')
	if readErr != nil && !errors.Is(readErr, io.EOF) && len(line) == 0 {
		return "", readErr
	}
	line = trimRecord(line)
	if len(line) == 0 || !json.Valid(line) {
		return "", fmt.Errorf("conversation journal first record is invalid")
	}
	return recordSHA256(line), nil
}

func locationSHA256(path string, loc Location) (string, error) {
	if loc.Cursor == 0 || loc.Offset < 0 || loc.Length <= 0 {
		return "", fmt.Errorf("conversation journal tail location is invalid")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	data := make([]byte, loc.Length)
	if _, err := file.ReadAt(data, loc.Offset); err != nil {
		return "", err
	}
	return recordSHA256(data), nil
}

func (journal *Journal) nearestAnchorLocked(target Cursor) Location {
	var anchor Location
	for _, candidates := range [][]Location{journal.sparse, journal.recent} {
		if i := sort.Search(len(candidates), func(i int) bool { return candidates[i].Cursor > target }) - 1; i >= 0 && candidates[i].Cursor > anchor.Cursor {
			anchor = candidates[i]
		}
	}
	return anchor
}

func (journal *Journal) currentReadAnchors() []Location {
	reducer, ok := journal.reducer.(interface{ CurrentReadCursors() []Cursor })
	if !ok {
		return nil
	}
	seen := make(map[Cursor]Location)
	for _, cursor := range reducer.CurrentReadCursors() {
		if anchor := journal.nearestAnchorLocked(cursor); anchor.Cursor != 0 {
			seen[anchor.Cursor] = anchor
		}
	}
	result := slices.Collect(maps.Values(seen))
	slices.SortFunc(result, func(a, b Location) int { return int(a.Cursor) - int(b.Cursor) })
	return result
}

func encodeTransaction(identity Identity, cursor Cursor, previousSHA string, payloads []json.RawMessage) ([]byte, error) {
	records := make([]json.RawMessage, len(payloads))
	for i, p := range payloads {
		records[i] = bytes.Clone(p)
	}
	bodyJSON, err := json.Marshal(transactionBody{
		Journal: transactionKind, Version: transactionVersion, Identity: identity,
		Cursor: cursor, PreviousRecordSHA256: previousSHA, CommittedAt: time.Now().UTC(), Records: records,
	})
	if err != nil {
		return nil, fmt.Errorf("encode conversation transaction checksum body: %w", err)
	}
	digest := sha256.Sum256(bodyJSON)
	encoded := make([]byte, 0, len(bodyJSON)-1+len(checksumSuffixPrefix)+checksumHexLen+2)
	encoded = append(encoded, bodyJSON[:len(bodyJSON)-1]...)
	encoded = append(encoded, checksumSuffixPrefix...)
	var hexBuf [checksumHexLen]byte
	hex.Encode(hexBuf[:], digest[:])
	return append(append(encoded, hexBuf[:]...), '"', '}'), nil
}

// UnwrapTransactionLine inspects one JSONL line from a conversation journal.
// When isTx is false, the line is a flat legacy record. When isTx is true and
// err is nil, records holds the unwrapped payloads; checksumOK reports whether
// the line checksum matched so forward migrations can warn without losing
// recoverable valid-JSON history. Unrecognized non-empty "journal" envelopes
// return an explicit error.
func UnwrapTransactionLine(line []byte) (records []json.RawMessage, isTx bool, checksumOK bool, err error) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || !json.Valid(trimmed) {
		var invalid struct{}
		return nil, false, false, json.Unmarshal(trimmed, &invalid)
	}
	if trimmed[0] != '{' || !bytes.Contains(trimmed, journalFieldBytes) {
		return nil, false, true, nil
	}
	var disc struct {
		Journal string `json:"journal"`
	}
	if err := json.Unmarshal(trimmed, &disc); err != nil {
		// A non-string top-level "journal" field belongs to a non-envelope record.
		return nil, false, true, nil
	}
	if disc.Journal == "" {
		return nil, false, true, nil
	}
	if disc.Journal != TransactionKind {
		return nil, false, false, fmt.Errorf("unsupported conversation journal format %q", disc.Journal)
	}
	var decoded transaction
	if err := json.Unmarshal(trimmed, &decoded); err != nil {
		return nil, true, false, fmt.Errorf("decode conversation transaction: %w", err)
	}
	if decoded.Version != transactionVersion {
		return nil, true, false, fmt.Errorf("unsupported conversation transaction version %d", decoded.Version)
	}
	if len(decoded.Records) == 0 {
		return nil, true, false, fmt.Errorf("conversation transaction has no records")
	}
	return decoded.Records, true, verifyTransactionChecksum(trimmed, decoded), nil
}

func decodeTransaction(line []byte) (transactionBody, bool, error) {
	if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 && trimmed[0] == '{' && !bytes.Contains(trimmed, transactionKindBytes) {
		if !json.Valid(trimmed) {
			var invalid struct{}
			return transactionBody{}, false, json.Unmarshal(trimmed, &invalid)
		}
		return transactionBody{}, false, nil
	}
	var decoded transaction
	if err := json.Unmarshal(line, &decoded); err != nil {
		var disc struct {
			Journal string `json:"journal"`
		}
		if json.Unmarshal(line, &disc) == nil && disc.Journal != transactionKind {
			return transactionBody{}, false, nil
		}
		return transactionBody{}, false, err
	}
	if decoded.Journal != transactionKind {
		return transactionBody{}, false, nil
	}
	if decoded.Version != transactionVersion {
		return transactionBody{}, true, fmt.Errorf("unsupported conversation transaction version %d", decoded.Version)
	}
	if !verifyTransactionChecksum(line, decoded) {
		return transactionBody{}, true, fmt.Errorf("conversation transaction checksum mismatch")
	}
	if decoded.Cursor == 0 || len(decoded.Records) == 0 {
		return transactionBody{}, true, fmt.Errorf("conversation transaction cursor and records are required")
	}
	return decoded.transactionBody, true, nil
}

func verifyTransactionChecksum(line []byte, decoded transaction) bool {
	if len(decoded.Checksum) != checksumHexLen {
		return false
	}
	suffixLen := len(checksumSuffixPrefix) + checksumHexLen + 2
	if len(line) > suffixLen && line[len(line)-1] == '}' && line[len(line)-2] == '"' &&
		bytes.HasPrefix(line[len(line)-suffixLen:], checksumSuffixPrefix) &&
		string(line[len(line)-2-checksumHexLen:len(line)-2]) == decoded.Checksum {
		h := sha256.New()
		_, _ = h.Write(line[:len(line)-suffixLen])
		_, _ = h.Write(closingBraceByte)
		var sum [sha256.Size]byte
		var hexBuf [checksumHexLen]byte
		hex.Encode(hexBuf[:], h.Sum(sum[:0]))
		if string(hexBuf[:]) == decoded.Checksum {
			return true
		}
	}
	bodyJSON, err := json.Marshal(decoded.transactionBody)
	return err == nil && decoded.Checksum == recordSHA256(bodyJSON)
}

func trimRecord(line []byte) []byte {
	return bytes.TrimSuffix(bytes.TrimSuffix(line, []byte{'\n'}), []byte{'\r'})
}

func recordSHA256(line []byte) string {
	digest := sha256.Sum256(line)
	return hex.EncodeToString(digest[:])
}
