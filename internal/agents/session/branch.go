package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	agentattachment "denova/internal/agents/attachment"
	"denova/internal/agents/conversationconfig"
	externaljournal "denova/internal/agents/runtime/external/journal"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

var (
	// ErrSessionNotFound reports that a requested source session does not exist.
	ErrSessionNotFound = errors.New("session not found")
	// ErrBranchTargetNotFound reports that the requested target message does not
	// identify a completed canonical root assistant reply in the source session.
	ErrBranchTargetNotFound = errors.New("branch target message not found")
)

// BranchRequest creates a new independent conversation inheriting source
// history and model context up to and including TargetMessageID.
type BranchRequest struct {
	SourceSessionID string
	TargetMessageID string
	Title           string
}

type branchRecordKind int

const (
	branchRecordMessage branchRecordKind = iota + 1
	branchRecordContextMessage
	branchRecordContextBatch
	branchRecordClear
	branchRecordDisplay
	branchRecordExternal
)

type branchItem struct {
	seq     int64
	kind    branchRecordKind
	dropped bool

	message      *messageEntryPayload
	contextBatch *contextBatchPayload
	clear        *clearEntryPayload
	display      *DisplayEvent
	external     *externaljournal.Record
	createdAt    time.Time
}

type branchCapabilityStream struct {
	key          agentsession.Key
	capabilities map[string]json.RawMessage
}

type activeBranchExternalOp struct {
	id             string
	configRevision uint64
	startedTools   map[string]int
}

type branchSnapshot struct {
	sourceID                 string
	sourceArtifactBase       string
	sourceTitle              string
	targetEntryID            string
	runtimeConfig            *conversationconfig.Config
	items                    []branchItem
	capabilityStreams        []branchCapabilityStream
	canonicalCountAfterClear int
}

// historyRowID matches timeline.historyEntryID so legacy messages without an
// explicit persisted MessageID resolve identically across HTTP history and branch.
func historyRowID(id string, createdAt time.Time, position int) string {
	if id != "" {
		return id
	}
	if !createdAt.IsZero() {
		return fmt.Sprintf("history-%s-%d", createdAt.Format("20060102150405.000000000"), position)
	}
	return fmt.Sprintf("history-%d", position)
}

func matchesLegacyHistoryRowID(targetID string, position int) bool {
	if targetID == fmt.Sprintf("history-%d", position) {
		return true
	}
	if !strings.HasPrefix(targetID, "history-") {
		return false
	}
	suffix := "-" + strconv.Itoa(position)
	if !strings.HasSuffix(targetID, suffix) {
		return false
	}
	middle := targetID[len("history-") : len(targetID)-len(suffix)]
	if len(middle) == 0 {
		return false
	}
	for _, r := range middle {
		if (r < '0' || r > '9') && r != '.' {
			return false
		}
	}
	return true
}

func isBranchPreservedCapability(capability string) bool {
	switch capability {
	case agenthistory.ClearCapability,
		agenthistory.CompactionCapability,
		agenthistory.CompactionHealthCapability,
		agenthistory.ElisionCapability,
		"agent.goal",
		"agent.todo":
		return true
	default:
		return false
	}
}

func remapBranchAgentSessionKey(key agentsession.Key, sourceID, newID string) agentsession.Key {
	remapped := agentsession.Key{
		Namespace:  key.Namespace,
		ID:         key.ID,
		Attributes: maps.Clone(key.Attributes),
	}
	if remapped.Attributes != nil && remapped.Attributes["session"] == sourceID {
		remapped.Attributes["session"] = newID
	}
	if projectID := remapped.Attributes["project"]; projectID != "" && remapped.ID == projectID+":"+sourceID {
		remapped.ID = projectID + ":" + newID
	} else if remapped.ID == sourceID {
		remapped.ID = newID
	}
	return remapped
}

// Branch creates a new independent conversation inheriting source history and
// model context up to and including req.TargetMessageID. Assets are duplicated
// into the new session's isolated scope and all records commit in one SQLite TX.
func (s *Store) Branch(ctx context.Context, req BranchRequest) (*Session, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sourceID := strings.TrimSpace(req.SourceSessionID)
	targetMessageID := strings.TrimSpace(req.TargetMessageID)
	if err := validateSessionID(sourceID); err != nil {
		return nil, err
	}
	if targetMessageID == "" {
		return nil, ErrBranchTargetNotFound
	}
	db, err := s.ensureDB()
	if err != nil {
		return nil, err
	}

	snapshot, err := captureBranchSnapshot(ctx, db, s.dir, sourceID, targetMessageID)
	if err != nil {
		return nil, err
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = strings.TrimSpace(snapshot.sourceTitle)
	}
	if title == "" {
		title = defaultSessionTitle
	}

	newID := newSessionID()
	targetArtifactBase := filepath.Join(s.dir, newID+".jsonl")
	stateRoot := filepath.Dir(s.dir)
	cleanup := true
	defer func() {
		if !cleanup {
			return
		}
		_ = os.RemoveAll(sessionToolArtifactDirectory(targetArtifactBase))
		_ = agentattachment.RemoveScope(stateRoot, agentattachment.SessionScope(newID))
	}()

	copier := newBranchAssetCopier(snapshot.sourceID, snapshot.sourceArtifactBase, newID, targetArtifactBase)
	if err := rewriteBranchAssets(snapshot.items, copier); err != nil {
		return nil, fmt.Errorf("copy branch assets: %w", err)
	}
	if err := copier.syncTargetDirs(); err != nil {
		return nil, fmt.Errorf("sync branch asset directories: %w", err)
	}

	var createdRow sessionHeaderRow
	if err := db.withWriteTx(ctx, func(conn *sql.Conn) error {
		now := time.Now().UTC()
		incarnation := newSessionJournalIncarnationID()
		cfgJSON := ""
		var cfgRev int64
		if snapshot.runtimeConfig != nil {
			cloned := snapshot.runtimeConfig.Clone()
			raw, err := json.Marshal(cloned)
			if err != nil {
				return err
			}
			cfgJSON = string(raw)
			cfgRev = 1
		}
		if _, err := conn.ExecContext(ctx, `
			INSERT INTO sessions (
				id, incarnation, title, parent_session_id, branch_entry_id,
				runtime_config_json, runtime_config_revision, context_revision,
				clear_after_seq, pending_interrupt_json, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, 0, 0, '', ?, ?)
		`, newID, incarnation, title, snapshot.sourceID, snapshot.targetEntryID, cfgJSON, cfgRev, now.UnixNano(), now.UnixNano()); err != nil {
			return err
		}

		var (
			ctxRev        uint64
			clearAfterSeq int64
		)
		for _, item := range snapshot.items {
			if item.dropped {
				continue
			}
			switch item.kind {
			case branchRecordMessage, branchRecordContextMessage:
				rec := *item.message
				ctxRev++
				rec.ContextRevision = ctxRev
				// Strip source coordinator command/operation identity so new turns never collide.
				rec.AgentCommandID = ""
				rec.AgentOperationID = ""
				rec.AgentCycle = 0
				rec.ResolveInterruptionID = ""
				kind := entryKindMessage
				if item.kind == branchRecordContextMessage {
					kind = entryKindContextMessage
				}
				ts := rec.CreatedAt
				if ts.IsZero() {
					ts = item.createdAt
				}
				if err := insertMessageEntry(ctx, conn, newID, kind, &rec.Message, rec.MessageMetadata, "", ts); err != nil {
					return err
				}

			case branchRecordContextBatch:
				batch := *item.contextBatch
				ctxRev += uint64(len(batch.Messages))
				batch.ContextRevision = ctxRev
				batch.Type = entryKindContextBatch
				raw, err := json.Marshal(batch)
				if err != nil {
					return err
				}
				ts := batch.CreatedAt
				if ts.IsZero() {
					ts = item.createdAt
				}
				if _, err := conn.ExecContext(ctx, `
					INSERT INTO session_entries (
						session_id, entry_id, kind, role, run_id, command_id, operation_id, cycle,
						commit_hash, batch_seq, context_revision, is_visible, is_canonical,
						search_text, payload_json, overlay_json, created_at
					) VALUES (?, '', ?, '', '', ?, ?, ?, '', ?, ?, 0, 1, '', ?, '', ?)
				`, newID, entryKindContextBatch, batch.Identity.CommandID, batch.Identity.OperationID, batch.Identity.Cycle,
					batch.Sequence, int64(ctxRev), string(raw), ts.UnixNano()); err != nil {
					return err
				}

			case branchRecordClear:
				marker := *item.clear
				ctxRev++
				marker.Type = entryKindClear
				marker.ContextRevision = ctxRev
				raw, err := json.Marshal(marker)
				if err != nil {
					return err
				}
				ts := marker.CreatedAt
				if ts.IsZero() {
					ts = item.createdAt
				}
				res, err := conn.ExecContext(ctx, `
					INSERT INTO session_entries (
						session_id, entry_id, kind, role, run_id, command_id, operation_id, cycle,
						commit_hash, batch_seq, context_revision, is_visible, is_canonical,
						search_text, payload_json, overlay_json, created_at
					) VALUES (?, '', 'clear', '', '', '', '', 0, '', -1, ?, 1, 0, '', ?, '', ?)
				`, newID, int64(ctxRev), string(raw), ts.UnixNano())
				if err != nil {
					return err
				}
				clearAfterSeq, _ = res.LastInsertId()

			case branchRecordDisplay:
				display := *item.display
				if display.CreatedAt.IsZero() {
					display.CreatedAt = item.createdAt
				}
				if err := insertDisplayEntryTx(ctx, conn, newID, display); err != nil {
					return err
				}

			case branchRecordExternal:
				ext := *item.external
				if snapshot.runtimeConfig != nil {
					ext.ConfigRevision = 1
				}
				if err := insertExternalRecordTx(ctx, conn, newID, ext); err != nil {
					return err
				}
			}
		}

		if _, err := conn.ExecContext(ctx, `
			UPDATE sessions SET context_revision = ?, clear_after_seq = ?, updated_at = ? WHERE id = ?
		`, int64(ctxRev), clearAfterSeq, now.UnixNano(), newID); err != nil {
			return err
		}

		// Compute canonical message count using the single unified canonical decoder
		// (correctly counting Native messages, batches, AND external ToolFinished pairs).
		canonicalMessages := make([]*agentschema.Message, 0)
		if err := visitCanonicalMessagesQuery(ctx, conn, newID, clearAfterSeq, 0, func(msg *agentschema.Message) error {
			canonicalMessages = append(canonicalMessages, msg)
			return nil
		}); err != nil {
			return fmt.Errorf("read branched canonical transcript: %w", err)
		}
		orderedCanonical := agentcanonical.CanonicalContextStateOrder(canonicalMessages)
		if err := agentcanonical.ValidateImportedTranscript(orderedCanonical); err != nil {
			return fmt.Errorf("branched canonical transcript is invalid: %w", err)
		}

		// Validate external state is idle.
		extProj, err := loadExternalProjection(ctx, conn, newID, clearAfterSeq)
		if err != nil {
			return err
		}
		if err := extProj.RequireIdle(); err != nil {
			return fmt.Errorf("branched session external state is not idle: %w", err)
		}

		// Preserve valid capabilities (filtering out compaction/elision past the branch cut).
		for _, stream := range snapshot.capabilityStreams {
			filtered := filterBranchCapabilities(stream.capabilities, orderedCanonical)
			if len(filtered) == 0 {
				continue
			}
			remappedKey := remapBranchAgentSessionKey(stream.key, snapshot.sourceID, newID)
			remappedCanonical, err := agentsession.CanonicalKey(remappedKey)
			if err != nil {
				return err
			}
			records, err := buildCapabilityChangeRecords(nil, filtered)
			if err != nil {
				return err
			}
			if _, err := appendAgentRecordsTx(ctx, conn, remappedKey, remappedCanonical, newID, false, true, 0, records); err != nil {
				return err
			}
		}

		row, found, err := loadSessionHeader(ctx, conn, newID)
		if err != nil || !found {
			return fmt.Errorf("verify branched session: %w", err)
		}
		createdRow = row
		return nil
	}); err != nil {
		return nil, err
	}

	branched := s.wrapSession(createdRow)
	s.mu.Lock()
	s.cacheSessionLocked(newID, branched)
	s.mu.Unlock()
	cleanup = false
	return branched, nil
}

func filterBranchCapabilities(
	raw map[string]json.RawMessage,
	orderedCanonical []*agentschema.Message,
) map[string]json.RawMessage {
	filtered := maps.Clone(raw)
	if compact, present, err := agenthistory.CompactionStateFrom(filtered); err == nil && present {
		clearState, clearPresent, _ := agenthistory.ClearStateFrom(filtered)
		effective, active := agenthistory.ClearCompaction(compact, present, clearState, clearPresent)
		if active && effective.ReplacementTo > len(orderedCanonical) {
			delete(filtered, agenthistory.CompactionCapability)
		}
	}
	if elision, err := agenthistory.ElisionStateFrom(filtered); err == nil && len(elision.Replacements) > 0 {
		kept := make([]agenthistory.ElisionReplacement, 0, len(elision.Replacements))
		for _, r := range elision.Replacements {
			if r.MessageIndex >= 0 && r.MessageIndex < len(orderedCanonical) {
				kept = append(kept, r)
			}
		}
		if len(kept) == 0 {
			delete(filtered, agenthistory.ElisionCapability)
		} else {
			elision.Replacements = kept
			if _, projErr := elision.Project(orderedCanonical); projErr != nil {
				delete(filtered, agenthistory.ElisionCapability)
			} else if encoded, marshalErr := json.Marshal(elision); marshalErr == nil {
				filtered[agenthistory.ElisionCapability] = encoded
			}
		}
	}
	return filtered
}

func captureBranchSnapshot(
	ctx context.Context,
	db *sessionDB,
	sessionsDir string,
	sourceID string,
	targetMessageID string,
) (branchSnapshot, error) {
	tx, err := db.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return branchSnapshot{}, err
	}
	defer tx.Rollback()

	header, foundHeader, err := loadSessionHeader(ctx, tx, sourceID)
	if err != nil {
		return branchSnapshot{}, err
	}
	if !foundHeader {
		return branchSnapshot{}, fmt.Errorf("%w: %s", ErrSessionNotFound, sourceID)
	}
	extProj, err := loadExternalProjection(ctx, tx, sourceID, header.ClearAfterSeq)
	if err != nil {
		return branchSnapshot{}, err
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT seq, kind, payload_json, created_at
		FROM session_entries
		WHERE session_id = ?
		ORDER BY seq ASC
	`, sourceID)
	if err != nil {
		return branchSnapshot{}, err
	}
	defer rows.Close()

	var (
		items         []branchItem
		historyPos    int
		activeOp      *activeBranchExternalOp
		found         bool
		targetSeq     int64
		targetMeta    MessageMetadata
		targetMsgID   string
		targetCreated time.Time
		done          bool
	)

	for rows.Next() && !done {
		var (
			seq       int64
			kind      string
			payload   string
			createdNS int64
		)
		if err := rows.Scan(&seq, &kind, &payload, &createdNS); err != nil {
			return branchSnapshot{}, err
		}
		createdAt := time.Unix(0, createdNS).UTC()

		if found {
			switch kind {
			case entryKindExternal:
				if activeOp == nil {
					done = true
					continue
				}
				var ext externaljournal.Record
				if err := json.Unmarshal([]byte(payload), &ext); err != nil {
					return branchSnapshot{}, err
				}
				if ext.Kind != externaljournal.OperationClosed || ext.OperationID != activeOp.id {
					done = true
					continue
				}
				items = append(items, branchItem{seq: seq, kind: branchRecordExternal, external: &ext, createdAt: createdAt})
				activeOp = nil
			case entryKindDisplay:
				if targetMeta.RunID == "" {
					done = true
					continue
				}
				var display DisplayEvent
				if err := json.Unmarshal([]byte(payload), &display); err != nil {
					return branchSnapshot{}, err
				}
				if !isTrailingTurnDisplay(display, targetMeta) {
					done = true
					continue
				}
				items = append(items, branchItem{seq: seq, kind: branchRecordDisplay, display: &display, createdAt: createdAt})
			default:
				done = true
			}
			continue
		}

		switch kind {
		case entryKindMessage:
			var rec messageEntryPayload
			if err := json.Unmarshal([]byte(payload), &rec); err != nil {
				return branchSnapshot{}, err
			}
			pos := historyPos
			historyPos++
			items = append(items, branchItem{seq: seq, kind: branchRecordMessage, message: &rec, createdAt: createdAt})
			meta := sanitizeMessageMetadata(rec.MessageMetadata)
			if isBranchableCanonicalAssistant(rec.Message, meta) {
				candidateID := historyRowID(meta.MessageID, rec.CreatedAt, pos)
				matched := candidateID == targetMessageID ||
					(meta.MessageID == "" && rec.CreatedAt.IsZero() && matchesLegacyHistoryRowID(targetMessageID, pos))
				if matched {
					if isIncompleteExternalOutput(&extProj, meta.RunID, meta.MessageID) {
						return branchSnapshot{}, ErrBranchTargetNotFound
					}
					found = true
					targetSeq = seq
					targetMeta = meta
					targetMsgID = candidateID
					targetCreated = rec.CreatedAt
					if targetCreated.IsZero() {
						targetCreated = createdAt
					}
				}
			}

		case entryKindContextMessage:
			var rec messageEntryPayload
			if err := json.Unmarshal([]byte(payload), &rec); err != nil {
				return branchSnapshot{}, err
			}
			items = append(items, branchItem{seq: seq, kind: branchRecordContextMessage, message: &rec, createdAt: createdAt})

		case entryKindContextBatch:
			var batch contextBatchPayload
			if err := json.Unmarshal([]byte(payload), &batch); err != nil {
				return branchSnapshot{}, err
			}
			items = append(items, branchItem{seq: seq, kind: branchRecordContextBatch, contextBatch: &batch, createdAt: createdAt})

		case entryKindClear:
			var marker clearEntryPayload
			if err := json.Unmarshal([]byte(payload), &marker); err != nil {
				return branchSnapshot{}, err
			}
			historyPos++
			activeOp = nil
			items = append(items, branchItem{seq: seq, kind: branchRecordClear, clear: &marker, createdAt: createdAt})

		case entryKindDisplay:
			var display DisplayEvent
			if err := json.Unmarshal([]byte(payload), &display); err != nil {
				return branchSnapshot{}, err
			}
			historyPos++
			items = append(items, branchItem{seq: seq, kind: branchRecordDisplay, display: &display, createdAt: createdAt})

		case entryKindExternal:
			var ext externaljournal.Record
			if err := json.Unmarshal([]byte(payload), &ext); err != nil {
				return branchSnapshot{}, err
			}
			switch ext.Kind {
			case externaljournal.OperationAccepted:
				activeOp = &activeBranchExternalOp{
					id:             ext.OperationID,
					configRevision: ext.ConfigRevision,
					startedTools:   make(map[string]int),
				}
			case externaljournal.ToolStarted:
				historyPos++
				var started externaljournal.StartedTool
				if err := json.Unmarshal(ext.Data, &started); err != nil {
					return branchSnapshot{}, err
				}
				itemIndex := len(items)
				items = append(items, branchItem{seq: seq, kind: branchRecordExternal, external: &ext, createdAt: createdAt})
				if activeOp != nil && activeOp.id == ext.OperationID {
					activeOp.startedTools[started.ExecutionID] = itemIndex
				}
				continue
			case externaljournal.ToolFinished:
				var finished externaljournal.FinishedTool
				if err := json.Unmarshal(ext.Data, &finished); err != nil {
					return branchSnapshot{}, err
				}
				if activeOp != nil && activeOp.id == ext.OperationID {
					delete(activeOp.startedTools, finished.ExecutionID)
				}
			case externaljournal.OperationClosed:
				if usage, err := ExternalUsageDisplay(ext); err != nil {
					return branchSnapshot{}, err
				} else if usage != nil {
					historyPos++
				}
				if activeOp != nil && activeOp.id == ext.OperationID {
					activeOp = nil
				}
			}
			items = append(items, branchItem{seq: seq, kind: branchRecordExternal, external: &ext, createdAt: createdAt})
		}
	}
	if err := rows.Err(); err != nil {
		return branchSnapshot{}, err
	}
	if !found {
		return branchSnapshot{}, fmt.Errorf("%w: %s", ErrBranchTargetNotFound, targetMessageID)
	}

	// If branching at a steered external PriorOutput, synthesize OperationClosed
	// and drop uncompleted tools so the branched session starts idle.
	if activeOp != nil {
		for _, startedIndex := range activeOp.startedTools {
			items[startedIndex].dropped = true
		}
		agentKind := targetMeta.AgentKind
		if agentKind == "" && header.RuntimeConfig != nil {
			agentKind = header.RuntimeConfig.AgentKind
		}
		closedRecord, err := externaljournal.NewRecord(
			externaljournal.OperationClosed,
			activeOp.id,
			activeOp.configRevision,
			externaljournal.Closed{
				Status:    externaljournal.Completed,
				MessageID: targetMsgID,
				AgentKind: agentKind,
			},
		)
		if err != nil {
			return branchSnapshot{}, fmt.Errorf("synthesize external operation close: %w", err)
		}
		if !targetCreated.IsZero() {
			closedRecord.CreatedAt = targetCreated
		}
		items = append(items, branchItem{seq: targetSeq, kind: branchRecordExternal, external: &closedRecord, createdAt: targetCreated})
	}

	// Bake Native Ask answers onto copied display items (and mark unresolved asks cancelled).
	if err := bakeBranchNativeAsks(ctx, tx, sourceID, items); err != nil {
		return branchSnapshot{}, fmt.Errorf("bake historical ask answers: %w", err)
	}

	// Load point-in-time capabilities recorded strictly before targetSeq for all
	// embedded root Agent streams of sourceID.
	capStreams, err := loadBranchCapabilityStreams(ctx, tx, sourceID, targetSeq)
	if err != nil {
		return branchSnapshot{}, err
	}

	return branchSnapshot{
		sourceID:           sourceID,
		sourceArtifactBase: filepath.Join(sessionsDir, sourceID+".jsonl"),
		sourceTitle:        header.Title,
		targetEntryID:      targetMsgID,
		runtimeConfig:      cloneConfigPtr(header.RuntimeConfig),
		items:              items,
		capabilityStreams:  capStreams,
	}, nil
}

func isTrailingTurnDisplay(display DisplayEvent, target MessageMetadata) bool {
	if display.RunID != target.RunID {
		return false
	}
	if target.AgentCycle > 0 && display.AgentCycle > 0 && display.AgentCycle != target.AgentCycle {
		return false
	}
	switch display.Role {
	case "token_usage", "execution_summary", "proposed_plan":
		return true
	default:
		return false
	}
}

func bakeBranchNativeAsks(ctx context.Context, q sqlQuerier, sourceID string, items []branchItem) error {
	var pendingIndexes []int
	var pendingEntries []HistoryEntry
	for index := range items {
		item := &items[index]
		if item.dropped || item.kind != branchRecordDisplay || item.display == nil {
			continue
		}
		if item.display.Ask == nil || item.display.Ask.Status != AskPending {
			continue
		}
		pendingIndexes = append(pendingIndexes, index)
		pendingEntries = append(pendingEntries, HistoryEntry{
			ID:     item.display.ID,
			Role:   item.display.Role,
			Status: item.display.Status,
			RunID:  item.display.RunID,
			Ask:    cloneAskInteraction(item.display.Ask),
		})
	}
	if len(pendingEntries) == 0 {
		return nil
	}
	if err := hydrateNativeAskAnswersQuery(ctx, q, sourceID, pendingEntries); err != nil {
		return err
	}
	now := time.Now().UTC()
	for i, itemIndex := range pendingIndexes {
		entry := pendingEntries[i]
		display := items[itemIndex].display
		if entry.Ask.Status == AskPending {
			entry.Ask.Status = AskCancelled
			entry.Status = AskCancelled
			if entry.Ask.ResolvedAt == nil {
				resolvedAt := now
				entry.Ask.ResolvedAt = &resolvedAt
			}
		}
		display.Status = entry.Status
		display.Ask = entry.Ask
	}
	return nil
}

func loadBranchCapabilityStreams(ctx context.Context, q sqlQuerier, sourceID string, targetSeq int64) ([]branchCapabilityStream, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT canonical_key, key_json FROM agent_sessions WHERE session_id = ? AND is_child = 0 ORDER BY canonical_key ASC
	`, sourceID)
	if err != nil {
		return nil, err
	}
	type streamRow struct {
		canonicalKey string
		key          agentsession.Key
	}
	var streams []streamRow
	for rows.Next() {
		var ck, keyJSON string
		if err := rows.Scan(&ck, &keyJSON); err != nil {
			rows.Close()
			return nil, err
		}
		var key agentsession.Key
		if err := json.Unmarshal([]byte(keyJSON), &key); err != nil {
			continue
		}
		streams = append(streams, streamRow{canonicalKey: ck, key: key})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var out []branchCapabilityStream
	for _, st := range streams {
		allCaps, err := replayCapabilitiesBeforeSeq(ctx, q, st.canonicalKey, targetSeq)
		if err != nil {
			return nil, err
		}
		kept := make(map[string]json.RawMessage)
		names := make([]string, 0, len(allCaps))
		for name := range allCaps {
			if isBranchPreservedCapability(name) && json.Valid(allCaps[name]) {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			kept[name] = allCaps[name]
		}
		if len(kept) > 0 {
			out = append(out, branchCapabilityStream{key: st.key, capabilities: kept})
		}
	}
	return out, nil
}

func replayCapabilitiesBeforeSeq(ctx context.Context, q sqlQuerier, canonicalKey string, targetSeq int64) (map[string]json.RawMessage, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT kind, data_json
		FROM agent_log_records
		WHERE canonical_key = ? AND after_entry_seq < ?
		  AND kind IN ('session.capability_set', 'session.capability_delete')
		ORDER BY revision ASC
	`, canonicalKey, targetSeq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]json.RawMessage)
	for rows.Next() {
		var kind, dataJSON string
		if err := rows.Scan(&kind, &dataJSON); err != nil {
			return nil, err
		}
		switch kind {
		case "session.capability_set":
			var payload struct {
				Capability string          `json:"capability"`
				State      json.RawMessage `json:"state"`
			}
			if err := json.Unmarshal([]byte(dataJSON), &payload); err == nil && payload.Capability != "" && len(payload.State) > 0 {
				out[payload.Capability] = payload.State
			}
		case "session.capability_delete":
			var payload struct {
				Capability string `json:"capability"`
			}
			if err := json.Unmarshal([]byte(dataJSON), &payload); err == nil && payload.Capability != "" {
				delete(out, payload.Capability)
			}
		}
	}
	return out, rows.Err()
}
