package conversationjournal

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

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
	transactionKindBytes   = []byte(transactionKind)
	checksumSuffixPrefix   = []byte(`,"checksum":"`)
	closingBraceByte       = []byte{'}'}
)

const checksumHexLen = sha256.Size * 2

func encodeTransaction(identity Identity, cursor Cursor, previousSHA string, payloads []json.RawMessage) ([]byte, error) {
	body := transactionBody{
		Journal: transactionKind, Version: transactionVersion, Identity: identity,
		Cursor: cursor, PreviousRecordSHA256: previousSHA, CommittedAt: time.Now().UTC(),
		Records: clonePayloads(payloads),
	}
	bodyJSON, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode conversation transaction checksum body: %w", err)
	}
	digest := sha256.Sum256(bodyJSON)
	// bodyJSON is the JSON encoding of transactionBody; splicing the final
	// checksum field avoids marshaling large record payloads a second time.
	encoded := make([]byte, 0, len(bodyJSON)-1+len(checksumSuffixPrefix)+checksumHexLen+2)
	encoded = append(encoded, bodyJSON[:len(bodyJSON)-1]...)
	encoded = append(encoded, checksumSuffixPrefix...)
	var hexBuf [checksumHexLen]byte
	hex.Encode(hexBuf[:], digest[:])
	encoded = append(encoded, hexBuf[:]...)
	encoded = append(encoded, '"', '}')
	return encoded, nil
}

func decodeTransaction(line []byte) (transactionBody, bool, error) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) > 0 && trimmed[0] == '{' && !bytes.Contains(trimmed, transactionKindBytes) {
		if !json.Valid(trimmed) {
			var invalid struct{}
			return transactionBody{}, false, json.Unmarshal(trimmed, &invalid)
		}
		return transactionBody{}, false, nil
	}
	var decoded transaction
	if err := json.Unmarshal(line, &decoded); err != nil {
		// A legacy JSON object may mention transactionKind inside free-form text
		// while carrying an incompatible field type (e.g. string "version").
		var discriminator struct {
			Journal string `json:"journal"`
		}
		if discErr := json.Unmarshal(line, &discriminator); discErr == nil && discriminator.Journal != transactionKind {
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
	// Fast path for canonical lines written by encodeTransaction: hash the raw
	// body prefix + "}" directly instead of re-marshaling decoded.Records.
	suffixLen := len(checksumSuffixPrefix) + checksumHexLen + 2
	if len(line) > suffixLen &&
		line[len(line)-1] == '}' &&
		line[len(line)-2] == '"' &&
		bytes.HasPrefix(line[len(line)-suffixLen:], checksumSuffixPrefix) &&
		string(line[len(line)-2-checksumHexLen:len(line)-2]) == decoded.Checksum {
		hash := sha256.New()
		_, _ = hash.Write(line[:len(line)-suffixLen])
		_, _ = hash.Write(closingBraceByte)
		var sum [sha256.Size]byte
		var hexBuf [checksumHexLen]byte
		hex.Encode(hexBuf[:], hash.Sum(sum[:0]))
		if string(hexBuf[:]) == decoded.Checksum {
			return true
		}
	}
	bodyJSON, err := json.Marshal(decoded.transactionBody)
	if err != nil {
		return false
	}
	digest := sha256.Sum256(bodyJSON)
	return decoded.Checksum == hex.EncodeToString(digest[:])
}

func trimRecord(line []byte) []byte {
	line = bytes.TrimSuffix(line, []byte{'\n'})
	line = bytes.TrimSuffix(line, []byte{'\r'})
	return line
}

func recordSHA256(line []byte) string {
	digest := sha256.Sum256(line)
	return hex.EncodeToString(digest[:])
}

func clonePayloads(payloads []json.RawMessage) []json.RawMessage {
	result := make([]json.RawMessage, len(payloads))
	for index, payload := range payloads {
		result[index] = append(json.RawMessage(nil), payload...)
	}
	return result
}
