package session

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/sessionjournal"
	"denova/internal/localfs"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	v3MigrationBackupSuffix = ".v0.8.0.bak"
	v3MigrationMaxLineBytes = 64 << 20
)

type v3MigrationTransaction struct {
	Journal              string            `json:"journal"`
	Version              int               `json:"version"`
	Identity             json.RawMessage   `json:"identity"`
	Cursor               uint64            `json:"cursor"`
	PreviousRecordSHA256 string            `json:"previous_record_sha256,omitempty"`
	CommittedAt          time.Time         `json:"committed_at"`
	Records              []json.RawMessage `json:"records"`
	Checksum             string            `json:"checksum"`
}

type v3MigrationUnit struct {
	oldCursor uint64
	records   []json.RawMessage
}

// ensureSessionJournalV3 lazily upgrades v0.8.0 (version < 3) session journals
// into v3 while preserving journal incarnation identity, checksummed
// conversationjournal transaction envelopes, embedded Agent HistoryHead
// coordinates, and external context checkpoint cursors. A verified backup is
// written before atomically replacing the journal, and stale sidecar indexes
// are removed so they rebuild cleanly.
func ensureSessionJournalV3(filePath string) error {
	headerVersion, needsInspect, err := peekSessionJournalVersion(filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !needsInspect || headerVersion >= journalFormatVersion {
		return nil
	}
	if sidecarConfirmsV3Checked(filePath) {
		return nil
	}

	release, err := localfs.AcquireLease(context.Background(), filePath+".domain.lock")
	if err != nil {
		return fmt.Errorf("acquire session migration lease %s: %w", filePath, err)
	}
	defer release()

	headerVersion, needsInspect, err = peekSessionJournalVersion(filePath)
	if err != nil || !needsInspect || headerVersion >= journalFormatVersion || sidecarConfirmsV3Checked(filePath) {
		return err
	}

	units, _, err := readSessionUnitsForV3Migration(filePath)
	if err != nil {
		// Defer format/corruption errors to the normal journal loader.
		return nil
	}
	if len(units) == 0 || !sessionUnitsNeedV3Rewrite(units) {
		return nil
	}

	if err := ensureV3MigrationBackup(filePath); err != nil {
		return err
	}
	id := strings.TrimSuffix(filepath.Base(filePath), ".jsonl")
	incarnationID, headerPayload, transactions, recordsBefore, recordsAfter, err := normalizeSessionUnitsToV3(filePath, id, units)
	if err != nil {
		return err
	}
	if err := writeNormalizedV3Session(filePath, conversationjournal.Identity{ID: id, Generation: incarnationID}, headerPayload, transactions); err != nil {
		return err
	}
	removeSessionSidecars(filePath)
	slog.Info("[agents/session] migrated legacy session journal to v3", "path", filePath, "records_before", recordsBefore, "records_after", recordsAfter)
	return nil
}

// sidecarConfirmsV3Checked returns true when the rebuildable sidecar index was
// already written by a v3-aware projection version. Because v3 migration always
// runs before indexing and deletes stale sidecars, a current-version sidecar
// proves a clean legacy file does not need repeated full-file migration scans
// while keeping its original bytes untouched for append-only integrity.
func sidecarConfirmsV3Checked(filePath string) bool {
	data, err := os.ReadFile(conversationjournal.SidecarPath(filePath))
	if err != nil {
		return false
	}
	var idx struct {
		Projection struct {
			Version int `json:"version"`
		} `json:"projection"`
	}
	if err := json.Unmarshal(data, &idx); err != nil {
		return false
	}
	return idx.Projection.Version == sessionProjectionVersion
}

func removeSessionSidecars(filePath string) {
	sidecar := conversationjournal.SidecarPath(filePath)
	_ = os.Remove(sidecar)
	_ = os.Remove(sidecar + ".current")
}

func peekSessionJournalVersion(filePath string) (int, bool, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return 0, false, err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4*1024), maxSessionJournalHeaderBytes)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var header struct {
			Type    string `json:"type"`
			Version int    `json:"version"`
		}
		if err := json.Unmarshal(line, &header); err != nil {
			// Let conversationjournal.Open handle corrupt/truncated files uniformly.
			return 0, false, nil
		}
		if header.Type == "session" {
			return header.Version, header.Version < journalFormatVersion, nil
		}
		if header.Type == "" {
			return 0, true, nil
		}
		return 0, false, nil
	}
	return 0, false, nil
}

func sessionUnitsNeedV3Rewrite(units []v3MigrationUnit) bool {
	hasAssistantDisplay := false
	hasAssistantMessage := false
	for _, unit := range units {
		for _, raw := range unit.records {
			var typed struct {
				Type     string `json:"type"`
				Role     string `json:"role"`
				Status   string `json:"status"`
				SubAgent bool   `json:"subagent"`
				Message  struct {
					Role agentschema.RoleType `json:"role"`
				} `json:"message"`
			}
			if err := json.Unmarshal(raw, &typed); err != nil {
				continue
			}
			switch typed.Type {
			case historyTypeDisplayPatch:
				var patch displayPatchRecord
				if err := json.Unmarshal(raw, &patch); err == nil {
					if patch.ContentAppend != "" || patch.ArgsAppend != "" || patch.DisplayPhase != nil ||
						patch.Result != nil || patch.ToolPresentation != nil || patch.Illustration != nil ||
						(patch.Status != nil && patch.Ask == nil) {
						return true
					}
				}
			case historyTypeDisplay:
				if typed.Status == "discarded" {
					return true
				}
				if typed.Role == "assistant" && !typed.SubAgent {
					hasAssistantDisplay = true
				}
			case historyTypeMessage:
				if typed.Message.Role == agentschema.Assistant {
					hasAssistantMessage = true
				}
			}
		}
	}
	return hasAssistantDisplay && hasAssistantMessage
}

func ensureV3MigrationBackup(filePath string) error {
	backup := filePath + v3MigrationBackupSuffix
	if _, err := os.Stat(backup); os.IsNotExist(err) {
		source, err := os.Open(filePath)
		if err != nil {
			return err
		}
		defer source.Close()
		temp, err := os.CreateTemp(filepath.Dir(filePath), ".session-v3-backup-*")
		if err != nil {
			return err
		}
		defer os.Remove(temp.Name())
		_, copyErr := io.Copy(temp, source)
		if err := errors.Join(copyErr, source.Close(), temp.Sync(), temp.Close()); err != nil {
			return err
		}
		if err := os.Rename(temp.Name(), backup); err != nil {
			return err
		}
		return syncParentDirectory(backup)
	} else if err != nil {
		return err
	}
	// If an earlier migration attempt crashed after creating the backup, verify
	// that the backup matches the source before touching the canonical journal.
	var digests [2][sha256.Size]byte
	for i, name := range []string{filePath, backup} {
		file, err := os.Open(name)
		if err != nil {
			return err
		}
		sum := sha256.New()
		_, copyErr := io.Copy(sum, file)
		if err := errors.Join(copyErr, file.Close()); err != nil {
			return err
		}
		copy(digests[i][:], sum.Sum(nil))
	}
	if digests[0] != digests[1] {
		return fmt.Errorf("session v3 migration backup %s differs from source %s", backup, filePath)
	}
	return nil
}

func readSessionUnitsForV3Migration(filePath string) ([]v3MigrationUnit, bool, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return nil, false, err
	}
	defer file.Close()

	var (
		units     []v3MigrationUnit
		cursor    uint64
		hasHeader bool
	)
	reader := bufio.NewReaderSize(file, 64*1024)
	for {
		line, readErr := reader.ReadBytes('\n')
		if readErr != nil && readErr != io.EOF {
			return nil, false, readErr
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var discriminator struct {
				Journal string `json:"journal"`
				Type    string `json:"type"`
			}
			if err := json.Unmarshal(trimmed, &discriminator); err != nil {
				if readErr == io.EOF {
					// Incomplete trailing line matches conversationjournal crash recovery.
					break
				}
				return nil, false, fmt.Errorf("decode session migration record: %w", err)
			}
			cursor++
			if discriminator.Journal == "denova.conversation.append" {
				var tx v3MigrationTransaction
				if err := json.Unmarshal(trimmed, &tx); err != nil {
					return nil, false, fmt.Errorf("decode session migration transaction: %w", err)
				}
				body, err := json.Marshal(struct {
					Journal              string            `json:"journal"`
					Version              int               `json:"version"`
					Identity             json.RawMessage   `json:"identity"`
					Cursor               uint64            `json:"cursor"`
					PreviousRecordSHA256 string            `json:"previous_record_sha256,omitempty"`
					CommittedAt          time.Time         `json:"committed_at"`
					Records              []json.RawMessage `json:"records"`
				}{
					Journal: tx.Journal, Version: tx.Version, Identity: tx.Identity,
					Cursor: tx.Cursor, PreviousRecordSHA256: tx.PreviousRecordSHA256,
					CommittedAt: tx.CommittedAt, Records: tx.Records,
				})
				if err != nil {
					return nil, false, err
				}
				digest := sha256.Sum256(body)
				if hex.EncodeToString(digest[:]) != tx.Checksum {
					return nil, false, fmt.Errorf("session migration transaction checksum mismatch at cursor %d", tx.Cursor)
				}
				recs := make([]json.RawMessage, len(tx.Records))
				for idx, payload := range tx.Records {
					recs[idx] = append(json.RawMessage(nil), payload...)
				}
				txCursor := tx.Cursor
				if txCursor == 0 {
					txCursor = cursor
				}
				units = append(units, v3MigrationUnit{oldCursor: txCursor, records: recs})
			} else {
				if cursor == 1 && discriminator.Type == "session" {
					hasHeader = true
				}
				units = append(units, v3MigrationUnit{
					oldCursor: cursor,
					records:   []json.RawMessage{append(json.RawMessage(nil), trimmed...)},
				})
			}
		}
		if readErr == io.EOF {
			break
		}
	}
	return units, hasHeader, nil
}

type v3MigrationEntry struct {
	unitIndex  int
	oldCursor  uint64
	raw        json.RawMessage
	recordType string
	display    *displayRecord
	message    *messageRecord
	dropped    bool
}

func normalizeSessionUnitsToV3(filePath, id string, units []v3MigrationUnit) (string, json.RawMessage, [][]json.RawMessage, int, int, error) {
	if len(units) == 0 || len(units[0].records) == 0 {
		return "", nil, nil, 0, 0, fmt.Errorf("empty session journal %s", filePath)
	}

	var firstTyped struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(units[0].records[0], &firstTyped); err != nil {
		return "", nil, nil, 0, 0, err
	}

	var (
		header        sessionHeader
		incarnationID string
		startUnit     int
	)
	if firstTyped.Type == "session" {
		if err := json.Unmarshal(units[0].records[0], &header); err != nil {
			return "", nil, nil, 0, 0, err
		}
		if strings.TrimSpace(header.ID) == "" {
			header.ID = id
		}
		// Preserve the exact prior incarnation identity so embedded Agent
		// checkpoints and external session bindings remain valid.
		incarnationID = sessionHeaderIncarnation(header)
		header.IncarnationID = incarnationID
		header.Version = journalFormatVersion
		startUnit = 1
	} else {
		incarnationID = legacyMessageJournalIncarnation(id)
		header = sessionHeader{
			Type:          "session",
			Version:       journalFormatVersion,
			ID:            id,
			IncarnationID: incarnationID,
			CreatedAt:     time.Now().UTC(),
		}
		startUnit = 0
	}
	headerPayload, err := json.Marshal(header)
	if err != nil {
		return "", nil, nil, 0, 0, err
	}

	recordsBefore := 0
	for _, unit := range units {
		recordsBefore += len(unit.records)
	}

	entries := make([]v3MigrationEntry, 0, recordsBefore)
	displayByID := make(map[string]int)
	recordSeq := 0

	// Pass 1: fold display_patch mutations directly into their target display records.
	for uIdx := startUnit; uIdx < len(units); uIdx++ {
		unit := units[uIdx]
		for _, raw := range unit.records {
			recordSeq++
			var typed struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(raw, &typed); err != nil {
				return "", nil, nil, 0, 0, err
			}
			switch typed.Type {
			case "":
				var msg agentschema.Message
				if err := json.Unmarshal(raw, &msg); err != nil {
					return "", nil, nil, 0, 0, err
				}
				rec := messageRecord{
					Type:    historyTypeMessage,
					Message: msg,
				}
				encoded, err := json.Marshal(rec)
				if err != nil {
					return "", nil, nil, 0, 0, err
				}
				entries = append(entries, v3MigrationEntry{
					unitIndex:  uIdx,
					oldCursor:  unit.oldCursor,
					raw:        encoded,
					recordType: historyTypeMessage,
					message:    &rec,
				})
			case historyTypeDisplay:
				var rec displayRecord
				if err := json.Unmarshal(raw, &rec); err != nil {
					return "", nil, nil, 0, 0, err
				}
				recID := strings.TrimSpace(rec.RecordID)
				if recID == "" {
					recID = legacyJournalRecordID("display", recordSeq)
					rec.RecordID = recID
				}
				idx := len(entries)
				entries = append(entries, v3MigrationEntry{
					unitIndex:  uIdx,
					oldCursor:  unit.oldCursor,
					recordType: historyTypeDisplay,
					display:    &rec,
				})
				displayByID[recID] = idx
			case historyTypeDisplayPatch:
				var patch displayPatchRecord
				if err := json.Unmarshal(raw, &patch); err != nil {
					return "", nil, nil, 0, 0, err
				}
				targetIdx, ok := displayByID[strings.TrimSpace(patch.TargetRecordID)]
				if !ok || entries[targetIdx].display == nil {
					continue
				}
				target := entries[targetIdx].display
				if patch.DisplayPhase != nil {
					target.DisplayPhase = *patch.DisplayPhase
				}
				if patch.Status != nil {
					target.Status = *patch.Status
				}
				if patch.Result != nil {
					target.Result = *patch.Result
				}
				if normalized := cloneSessionToolPresentation(patch.ToolPresentation); normalized != nil {
					target.ToolPresentation = normalized
				}
				if patch.ArgsAppend != "" {
					target.Args += patch.ArgsAppend
				}
				if patch.ContentAppend != "" {
					target.Content += patch.ContentAppend
				}
				if patch.Illustration != nil {
					target.Illustration = cloneChapterIllustration(patch.Illustration)
				}
				if patch.Ask != nil {
					target.Ask = cloneAskInteraction(patch.Ask)
				}
			case historyTypeMessage:
				var msg messageRecord
				if err := json.Unmarshal(raw, &msg); err != nil {
					return "", nil, nil, 0, 0, err
				}
				entries = append(entries, v3MigrationEntry{
					unitIndex:  uIdx,
					oldCursor:  unit.oldCursor,
					raw:        raw,
					recordType: historyTypeMessage,
					message:    &msg,
				})
			default:
				entries = append(entries, v3MigrationEntry{
					unitIndex:  uIdx,
					oldCursor:  unit.oldCursor,
					raw:        raw,
					recordType: typed.Type,
				})
			}
		}
	}

	// Pass 2: drop discarded display previews and fold duplicate root assistant
	// display copies into the canonical assistant message once.
	assistantDisplayByRun := make(map[string][]int)
	for i := range entries {
		entry := &entries[i]
		switch entry.recordType {
		case historyTypeClear:
			clear(assistantDisplayByRun)
		case historyTypeDisplay:
			if entry.display == nil || entry.display.Status == "discarded" {
				entry.dropped = true
				continue
			}
			if entry.display.Role == "assistant" && !entry.display.SubAgent {
				if runID := strings.TrimSpace(entry.display.RunID); runID != "" {
					assistantDisplayByRun[runID] = append(assistantDisplayByRun[runID], i)
				}
			}
		case historyTypeMessage:
			if entry.message == nil {
				continue
			}
			if entry.message.Message.Role == agentschema.User {
				clear(assistantDisplayByRun)
				continue
			}
			if entry.message.Message.Role != agentschema.Assistant || entry.message.SubAgent {
				continue
			}
			runID := strings.TrimSpace(entry.message.RunID)
			if runID == "" {
				continue
			}
			indices := assistantDisplayByRun[runID]
			if len(indices) == 0 {
				continue
			}
			delete(assistantDisplayByRun, runID)
			canonicalText := entry.message.Message.Content
			var combined strings.Builder
			matchedSingle := -1
			for _, idx := range indices {
				seg := entries[idx].display
				if seg == nil {
					continue
				}
				combined.WriteString(seg.Content)
				if seg.Content == canonicalText {
					matchedSingle = idx
				}
			}
			if matchedSingle >= 0 {
				if phase := entries[matchedSingle].display.DisplayPhase; phase != "" {
					entry.message.DisplayPhase = phase
				} else if entry.message.DisplayPhase == "" {
					entry.message.DisplayPhase = DisplayPhaseFinal
				}
				entries[matchedSingle].dropped = true
				if encoded, err := json.Marshal(entry.message); err == nil {
					entry.raw = encoded
				}
			} else if combined.String() == canonicalText {
				lastPhase := entries[indices[len(indices)-1]].display.DisplayPhase
				if lastPhase != "" {
					entry.message.DisplayPhase = lastPhase
				} else if entry.message.DisplayPhase == "" {
					entry.message.DisplayPhase = DisplayPhaseFinal
				}
				for _, idx := range indices {
					entries[idx].dropped = true
				}
				if encoded, err := json.Marshal(entry.message); err == nil {
					entry.raw = encoded
				}
			}
		}
	}

	// Pass 3: regroup surviving entries by their original physical transaction
	// while building old->new cursor mappings and remapping clear-cursor
	// HistoryHead identities and external checkpoint source cursors.
	type groupedTx struct {
		oldCursor uint64
		newCursor uint64
		entries   []*v3MigrationEntry
	}
	var groups []groupedTx
	groupByUnit := make(map[int]int)
	for i := range entries {
		entry := &entries[i]
		if entry.dropped {
			continue
		}
		gIdx, exists := groupByUnit[entry.unitIndex]
		if !exists {
			gIdx = len(groups)
			groupByUnit[entry.unitIndex] = gIdx
			groups = append(groups, groupedTx{
				oldCursor: entry.oldCursor,
				newCursor: uint64(gIdx + 2), // cursor 1 is the session header
			})
		}
		groups[gIdx].entries = append(groups[gIdx].entries, entry)
	}

	oldToNewCursor := make(map[uint64]uint64, len(groups)+1)
	if startUnit == 1 {
		oldToNewCursor[1] = 1
	}
	for _, group := range groups {
		oldToNewCursor[group.oldCursor] = group.newCursor
	}

	var (
		transactions   = make([][]json.RawMessage, 0, len(groups))
		recordsAfter   = 1 // header
		oldClearCursor uint64
		newClearCursor uint64
	)
	for _, group := range groups {
		txRecords := make([]json.RawMessage, 0, len(group.entries))
		for _, entry := range group.entries {
			if entry.recordType == historyTypeClear {
				oldClearCursor = group.oldCursor
				newClearCursor = group.newCursor
			}
			var payload json.RawMessage
			switch entry.recordType {
			case historyTypeDisplay:
				if entry.display == nil {
					continue
				}
				encoded, err := json.Marshal(entry.display)
				if err != nil {
					return "", nil, nil, 0, 0, err
				}
				payload = encoded
			case sessionjournal.RecordType:
				if oldClearCursor != newClearCursor {
					oldIdentity := fmt.Sprintf("%s/%s/%d", id, incarnationID, oldClearCursor)
					newIdentity := fmt.Sprintf("%s/%s/%d", id, incarnationID, newClearCursor)
					remapped, err := remapAgentSessionHistoryHead(entry.raw, oldIdentity, newIdentity)
					if err != nil {
						return "", nil, nil, 0, 0, err
					}
					payload = remapped
				} else {
					payload = entry.raw
				}
			case externaljournal.RecordType:
				remapped, err := remapExternalCheckpointCursors(entry.raw, oldToNewCursor)
				if err != nil {
					return "", nil, nil, 0, 0, err
				}
				payload = remapped
			default:
				payload = entry.raw
			}
			txRecords = append(txRecords, payload)
		}
		if len(txRecords) > 0 {
			transactions = append(transactions, txRecords)
			recordsAfter += len(txRecords)
		}
	}

	return incarnationID, headerPayload, transactions, recordsBefore, recordsAfter, nil
}

func remapAgentSessionHistoryHead(raw json.RawMessage, oldIdentity, newIdentity string) (json.RawMessage, error) {
	if oldIdentity == newIdentity || !bytes.Contains(raw, []byte(oldIdentity)) {
		return raw, nil
	}
	var env sessionjournal.Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return raw, nil
	}
	if env.Type != sessionjournal.RecordType {
		return raw, nil
	}
	switch env.Kind {
	case "session.message_checkpoint":
		var checkpoint map[string]json.RawMessage
		if err := json.Unmarshal(env.Data, &checkpoint); err != nil {
			return raw, nil
		}
		metaRaw, ok := checkpoint["metadata"]
		if !ok || len(metaRaw) == 0 {
			return raw, nil
		}
		updatedMeta, changed, err := remapTranscriptHistoryHeadJSON(metaRaw, oldIdentity, newIdentity)
		if err != nil || !changed {
			return raw, err
		}
		checkpoint["metadata"] = updatedMeta
		updatedData, err := json.Marshal(checkpoint)
		if err != nil {
			return nil, err
		}
		env.Data = updatedData
		return json.Marshal(env)
	case "session.transcript":
		var transcript map[string]json.RawMessage
		if err := json.Unmarshal(env.Data, &transcript); err != nil {
			return raw, nil
		}
		stateRaw, ok := transcript["engine_state"]
		if !ok || len(stateRaw) == 0 {
			return raw, nil
		}
		updatedState, changed, err := remapTranscriptHistoryHeadJSON(stateRaw, oldIdentity, newIdentity)
		if err != nil || !changed {
			return raw, err
		}
		transcript["engine_state"] = updatedState
		updatedData, err := json.Marshal(transcript)
		if err != nil {
			return nil, err
		}
		env.Data = updatedData
		return json.Marshal(env)
	default:
		return raw, nil
	}
}

func remapTranscriptHistoryHeadJSON(raw json.RawMessage, oldIdentity, newIdentity string) (json.RawMessage, bool, error) {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		return raw, false, nil
	}
	headRaw, ok := body["history_head"]
	if !ok || len(headRaw) == 0 {
		return raw, false, nil
	}
	var head map[string]json.RawMessage
	if err := json.Unmarshal(headRaw, &head); err != nil {
		return raw, false, nil
	}
	var identity string
	if err := json.Unmarshal(head["identity"], &identity); err != nil || identity != oldIdentity {
		return raw, false, nil
	}
	encodedID, err := json.Marshal(newIdentity)
	if err != nil {
		return nil, false, err
	}
	head["identity"] = encodedID
	encodedHead, err := json.Marshal(head)
	if err != nil {
		return nil, false, err
	}
	body["history_head"] = encodedHead
	encodedBody, err := json.Marshal(body)
	if err != nil {
		return nil, false, err
	}
	return encodedBody, true, nil
}

func remapExternalCheckpointCursors(raw json.RawMessage, oldToNew map[uint64]uint64) (json.RawMessage, error) {
	var rec externaljournal.Record
	if err := json.Unmarshal(raw, &rec); err != nil || rec.Type != externaljournal.RecordType || rec.Kind != externaljournal.ContextCheckpoint {
		return raw, nil
	}
	var cp externaljournal.Checkpoint
	if err := json.Unmarshal(rec.Data, &cp); err != nil {
		return raw, nil
	}
	newStart, okStart := oldToNew[cp.SourceStart]
	newEnd, okEnd := oldToNew[cp.SourceEnd]
	if !okStart || !okEnd || (newStart == cp.SourceStart && newEnd == cp.SourceEnd) {
		return raw, nil
	}
	cp.SourceStart = newStart
	cp.SourceEnd = newEnd
	updatedData, err := json.Marshal(cp)
	if err != nil {
		return nil, err
	}
	rec.Data = updatedData
	return json.Marshal(rec)
}

func writeNormalizedV3Session(
	filePath string,
	identity conversationjournal.Identity,
	headerPayload json.RawMessage,
	transactions [][]json.RawMessage,
) error {
	tempPath := filepath.Join(
		filepath.Dir(filePath),
		fmt.Sprintf(".session-v3-migrate-%d-%s.tmp", os.Getpid(), newSessionJournalIncarnationID()),
	)
	defer os.Remove(tempPath)
	if err := conversationjournal.WriteNew(tempPath, identity, headerPayload, transactions); err != nil {
		return err
	}
	if err := os.Rename(tempPath, filePath); err != nil {
		return err
	}
	return syncParentDirectory(filePath)
}
