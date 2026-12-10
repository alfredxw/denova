package conversationjournal

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"denova/internal/localfs"
)

// WriteNew creates a new canonical journal file in a single write+sync pass.
// Line 1 is the domain's raw immutable header record (cursor 1), and every
// following entry in transactions is encoded as a checksummed transaction
// chained from that header. Callers should open the resulting file to verify
// its domain projection and build the rebuildable sidecar index.
func WriteNew(path string, identity Identity, headerPayload json.RawMessage, transactions [][]json.RawMessage) error {
	if err := validateIdentity(identity); err != nil {
		return err
	}
	headerLine, err := compactSingleLineJSON(headerPayload)
	if err != nil {
		return fmt.Errorf("encode conversation journal header: %w", err)
	}
	var output bytes.Buffer
	output.Write(headerLine)
	output.WriteByte('\n')

	cursor := Cursor(1)
	previousSHA := recordSHA256(headerLine)
	for txIndex, payloads := range transactions {
		if len(payloads) == 0 {
			return fmt.Errorf("conversation journal transaction %d is empty", txIndex+1)
		}
		for recordIndex, payload := range payloads {
			if !json.Valid(payload) {
				return fmt.Errorf("conversation journal transaction %d record %d is invalid JSON", txIndex+1, recordIndex+1)
			}
		}
		cursor++
		encoded, err := encodeTransaction(identity, cursor, previousSHA, payloads)
		if err != nil {
			return err
		}
		output.Write(encoded)
		output.WriteByte('\n')
		previousSHA = recordSHA256(encoded)
	}

	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		_ = file.Close()
		if cleanup {
			_ = os.Remove(path)
		}
	}()

	data := output.Bytes()
	written, err := file.Write(data)
	if err != nil {
		return err
	}
	if written != len(data) {
		return io.ErrShortWrite
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := localfs.SyncDirectory(filepath.Dir(path)); err != nil {
		return fmt.Errorf("sync conversation journal directory: %w", err)
	}
	cleanup = false
	return nil
}

func compactSingleLineJSON(raw json.RawMessage) ([]byte, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("payload is empty")
	}
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, raw); err != nil {
		return nil, err
	}
	result := compacted.Bytes()
	if bytes.ContainsAny(result, "\r\n") {
		return nil, errors.New("payload contains line breaks")
	}
	return result, nil
}
