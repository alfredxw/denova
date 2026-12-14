package session

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	agentattachment "denova/internal/agents/attachment"
	"denova/internal/agents/conversationconfig"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/localfs"
	"denova/internal/portablepath"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

var (
	ErrSessionNotFound      = errors.New("session not found")
	ErrBranchTargetNotFound = errors.New("branch target message not found")
)

// BranchRequest creates a new independent conversation inheriting source
// history and model context up to and including TargetMessageID.
type BranchRequest struct {
	SourceSessionID string
	TargetMessageID string
	Title           string
}

type branchItem struct {
	seq          int64
	kind         string
	dropped      bool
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
	sourceID, sourceArtifactBase, sourceTitle, targetEntryID string
	runtimeConfig                                            *conversationconfig.Config
	items                                                    []branchItem
	capabilityStreams                                        []branchCapabilityStream
}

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
	suffix := "-" + strconv.Itoa(position)
	if !strings.HasPrefix(targetID, "history-") || !strings.HasSuffix(targetID, suffix) {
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
	case agenthistory.ClearCapability, agenthistory.CompactionCapability,
		agenthistory.CompactionHealthCapability, agenthistory.ElisionCapability,
		"agent.goal", "agent.todo":
		return true
	}
	return false
}

func remapBranchAgentSessionKey(key agentsession.Key, sourceID, newID string) agentsession.Key {
	remapped := agentsession.Key{Namespace: key.Namespace, ID: key.ID, Attributes: maps.Clone(key.Attributes)}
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
// model context up to and including req.TargetMessageID.
func (s *Store) Branch(ctx context.Context, req BranchRequest) (*Session, error) {
	ctx = defaultContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sourceID, targetMessageID := strings.TrimSpace(req.SourceSessionID), strings.TrimSpace(req.TargetMessageID)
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
	targetArtifactBase, stateRoot := filepath.Join(s.dir, newID+".jsonl"), filepath.Dir(s.dir)
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(sessionToolArtifactDirectory(targetArtifactBase))
			_ = agentattachment.RemoveScope(stateRoot, agentattachment.SessionScope(newID))
		}
	}()

	copier := newBranchAssetCopier(snapshot.sourceID, snapshot.sourceArtifactBase, newID, targetArtifactBase)
	if err := rewriteBranchAssets(snapshot.items, copier); err != nil {
		return nil, fmt.Errorf("copy branch assets: %w", err)
	}
	if copier.createdArtifactDir {
		if err := localfs.SyncDirectory(copier.targetArtifactDir); err != nil {
			return nil, fmt.Errorf("sync branch asset directories: %w", err)
		}
	}

	var createdRow sessionHeaderRow
	if err := db.withWriteTx(ctx, func(conn *sql.Conn) error {
		now, incarnation := time.Now().UTC(), newSessionJournalIncarnationID()
		cfgJSON, cfgRev, err := marshalSeedConfig(snapshot.runtimeConfig)
		if err != nil {
			return err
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

		var ctxRev uint64
		var clearAfterSeq int64
		for _, item := range snapshot.items {
			if item.dropped {
				continue
			}
			switch item.kind {
			case entryKindMessage, entryKindContextMessage:
				rec := *item.message
				ctxRev++
				rec.ContextRevision = ctxRev
				rec.AgentCommandID, rec.AgentOperationID, rec.AgentCycle, rec.ResolveInterruptionID = "", "", 0, ""
				if err := insertMessageEntry(ctx, conn, newID, item.kind, &rec.Message, rec.MessageMetadata, "", nonZeroTime(rec.CreatedAt, item.createdAt)); err != nil {
					return err
				}
			case entryKindContextBatch:
				batch := *item.contextBatch
				ctxRev += uint64(len(batch.Messages))
				batch.ContextRevision = ctxRev
				if err := insertContextBatchEntryTx(ctx, conn, newID, batch, nonZeroTime(batch.CreatedAt, item.createdAt)); err != nil {
					return err
				}
			case entryKindClear:
				marker := *item.clear
				ctxRev++
				marker.ContextRevision = ctxRev
				seq, err := insertClearEntryTx(ctx, conn, newID, marker, nonZeroTime(marker.CreatedAt, item.createdAt))
				if err != nil {
					return err
				}
				clearAfterSeq = seq
			case entryKindDisplay:
				display := *item.display
				display.CreatedAt = nonZeroTime(display.CreatedAt, item.createdAt)
				if err := insertDisplayEntryTx(ctx, conn, newID, display); err != nil {
					return err
				}
			case entryKindExternal:
				ext := *item.external
				if snapshot.runtimeConfig != nil {
					ext.ConfigRevision = 1
				}
				if err := insertExternalRecordTx(ctx, conn, newID, ext); err != nil {
					return err
				}
			}
		}

		if _, err := conn.ExecContext(ctx, `UPDATE sessions SET context_revision = ?, clear_after_seq = ?, updated_at = ? WHERE id = ?`,
			int64(ctxRev), clearAfterSeq, now.UnixNano(), newID); err != nil {
			return err
		}
		canonicalMessages := make([]*agentschema.Message, 0)
		if err := visitCanonicalMessagesQuery(ctx, conn, newID, clearAfterSeq, 0, func(m *agentschema.Message) error {
			canonicalMessages = append(canonicalMessages, m)
			return nil
		}); err != nil {
			return fmt.Errorf("read branched canonical transcript: %w", err)
		}
		orderedCanonical := agentcanonical.CanonicalContextStateOrder(canonicalMessages)
		if err := agentcanonical.ValidateImportedTranscript(orderedCanonical); err != nil {
			return fmt.Errorf("branched canonical transcript is invalid: %w", err)
		}
		extProj, err := loadExternalProjection(ctx, conn, newID, clearAfterSeq)
		if err != nil {
			return err
		}
		if err := extProj.RequireIdle(); err != nil {
			return fmt.Errorf("branched session external state is not idle: %w", err)
		}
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
			if _, err := appendAgentRecordsWithSeqTx(ctx, conn, remappedKey, remappedCanonical, newID, false, true, 0, records, nil); err != nil {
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

func nonZeroTime(ts, fallback time.Time) time.Time {
	if ts.IsZero() {
		return fallback
	}
	return ts
}

func filterBranchCapabilities(raw map[string]json.RawMessage, orderedCanonical []*agentschema.Message) map[string]json.RawMessage {
	filtered := maps.Clone(raw)
	if compact, present, err := agenthistory.CompactionStateFrom(filtered); err == nil && present {
		clearState, clearPresent, _ := agenthistory.ClearStateFrom(filtered)
		if effective, active := agenthistory.ClearCompaction(compact, present, clearState, clearPresent); active && effective.ReplacementTo > len(orderedCanonical) {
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
			if _, err := elision.Project(orderedCanonical); err != nil {
				delete(filtered, agenthistory.ElisionCapability)
			} else if encoded, err := json.Marshal(elision); err == nil {
				filtered[agenthistory.ElisionCapability] = encoded
			}
		}
	}
	return filtered
}

func captureBranchSnapshot(ctx context.Context, db *sessionDB, sessionsDir, sourceID, targetMessageID string) (branchSnapshot, error) {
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

	var (
		items         []branchItem
		historyPos    int
		activeOp      *activeBranchExternalOp
		found         bool
		targetSeq     int64
		targetMeta    MessageMetadata
		targetMsgID   string
		targetCreated time.Time
	)
	if err := eachRow(ctx, tx, `SELECT seq, kind, payload_json, created_at FROM session_entries WHERE session_id = ? ORDER BY seq ASC`, []any{sourceID}, func(rows *sql.Rows) error {
		var seq, createdNS int64
		var kind, payload string
		if err := rows.Scan(&seq, &kind, &payload, &createdNS); err != nil {
			return err
		}
		createdAt := time.Unix(0, createdNS).UTC()
		if found {
			switch kind {
			case entryKindExternal:
				if activeOp == nil {
					return errStopScan
				}
				var ext externaljournal.Record
				if err := json.Unmarshal([]byte(payload), &ext); err != nil {
					return err
				}
				if ext.Kind != externaljournal.OperationClosed || ext.OperationID != activeOp.id {
					return errStopScan
				}
				items = append(items, branchItem{seq: seq, kind: kind, external: &ext, createdAt: createdAt})
				activeOp = nil
			case entryKindDisplay:
				if targetMeta.RunID == "" {
					return errStopScan
				}
				var display DisplayEvent
				if err := json.Unmarshal([]byte(payload), &display); err != nil {
					return err
				}
				if display.RunID != targetMeta.RunID ||
					(targetMeta.AgentCycle > 0 && display.AgentCycle > 0 && display.AgentCycle != targetMeta.AgentCycle) ||
					(display.Role != "token_usage" && display.Role != "execution_summary" && display.Role != "proposed_plan") {
					return errStopScan
				}
				items = append(items, branchItem{seq: seq, kind: kind, display: &display, createdAt: createdAt})
			default:
				return errStopScan
			}
			return nil
		}

		switch kind {
		case entryKindMessage, entryKindContextMessage:
			var rec messageEntryPayload
			if err := json.Unmarshal([]byte(payload), &rec); err != nil {
				return err
			}
			items = append(items, branchItem{seq: seq, kind: kind, message: &rec, createdAt: createdAt})
			if kind == entryKindMessage {
				pos := historyPos
				historyPos++
				meta := sanitizeMessageMetadata(rec.MessageMetadata)
				if isBranchableCanonicalAssistant(rec.Message, meta) {
					candidateID := historyRowID(meta.MessageID, rec.CreatedAt, pos)
					if candidateID == targetMessageID || (meta.MessageID == "" && rec.CreatedAt.IsZero() && matchesLegacyHistoryRowID(targetMessageID, pos)) {
						if isIncompleteExternalOutput(&extProj, meta.RunID, meta.MessageID) {
							return ErrBranchTargetNotFound
						}
						found, targetSeq, targetMeta, targetMsgID = true, seq, meta, candidateID
						targetCreated = nonZeroTime(rec.CreatedAt, createdAt)
					}
				}
			}
		case entryKindContextBatch:
			var batch contextBatchPayload
			if err := json.Unmarshal([]byte(payload), &batch); err != nil {
				return err
			}
			items = append(items, branchItem{seq: seq, kind: kind, contextBatch: &batch, createdAt: createdAt})
		case entryKindClear:
			var marker clearEntryPayload
			if err := json.Unmarshal([]byte(payload), &marker); err != nil {
				return err
			}
			historyPos++
			activeOp = nil
			items = append(items, branchItem{seq: seq, kind: kind, clear: &marker, createdAt: createdAt})
		case entryKindDisplay:
			var display DisplayEvent
			if err := json.Unmarshal([]byte(payload), &display); err != nil {
				return err
			}
			historyPos++
			items = append(items, branchItem{seq: seq, kind: kind, display: &display, createdAt: createdAt})
		case entryKindExternal:
			var ext externaljournal.Record
			if err := json.Unmarshal([]byte(payload), &ext); err != nil {
				return err
			}
			switch ext.Kind {
			case externaljournal.OperationAccepted:
				activeOp = &activeBranchExternalOp{id: ext.OperationID, configRevision: ext.ConfigRevision, startedTools: make(map[string]int)}
			case externaljournal.ToolStarted:
				historyPos++
				var started externaljournal.StartedTool
				if err := json.Unmarshal(ext.Data, &started); err != nil {
					return err
				}
				if activeOp != nil && activeOp.id == ext.OperationID {
					activeOp.startedTools[started.ExecutionID] = len(items)
				}
			case externaljournal.ToolFinished:
				var finished externaljournal.FinishedTool
				if err := json.Unmarshal(ext.Data, &finished); err != nil {
					return err
				}
				if activeOp != nil && activeOp.id == ext.OperationID {
					delete(activeOp.startedTools, finished.ExecutionID)
				}
			case externaljournal.OperationClosed:
				if usage, err := ExternalUsageDisplay(ext); err != nil {
					return err
				} else if usage != nil {
					historyPos++
				}
				if activeOp != nil && activeOp.id == ext.OperationID {
					activeOp = nil
				}
			}
			items = append(items, branchItem{seq: seq, kind: kind, external: &ext, createdAt: createdAt})
		}
		return nil
	}); err != nil {
		return branchSnapshot{}, err
	}
	if !found {
		return branchSnapshot{}, fmt.Errorf("%w: %s", ErrBranchTargetNotFound, targetMessageID)
	}
	if activeOp != nil {
		for _, startedIdx := range activeOp.startedTools {
			items[startedIdx].dropped = true
		}
		agentKind := targetMeta.AgentKind
		if agentKind == "" && header.RuntimeConfig != nil {
			agentKind = header.RuntimeConfig.AgentKind
		}
		closedRecord, err := externaljournal.NewRecord(externaljournal.OperationClosed, activeOp.id, activeOp.configRevision,
			externaljournal.Closed{Status: externaljournal.Completed, MessageID: targetMsgID, AgentKind: agentKind})
		if err != nil {
			return branchSnapshot{}, fmt.Errorf("synthesize external operation close: %w", err)
		}
		closedRecord.CreatedAt = nonZeroTime(targetCreated, closedRecord.CreatedAt)
		items = append(items, branchItem{seq: targetSeq, kind: entryKindExternal, external: &closedRecord, createdAt: targetCreated})
	}
	if err := bakeBranchNativeAsks(ctx, tx, sourceID, items); err != nil {
		return branchSnapshot{}, fmt.Errorf("bake historical ask answers: %w", err)
	}
	capStreams, err := loadBranchCapabilityStreams(ctx, tx, sourceID, targetSeq)
	if err != nil {
		return branchSnapshot{}, err
	}
	return branchSnapshot{
		sourceID: sourceID, sourceArtifactBase: filepath.Join(sessionsDir, sourceID+".jsonl"),
		sourceTitle: header.Title, targetEntryID: targetMsgID,
		runtimeConfig: cloneConfigPtr(header.RuntimeConfig), items: items, capabilityStreams: capStreams,
	}, nil
}

func bakeBranchNativeAsks(ctx context.Context, q sqlQuerier, sourceID string, items []branchItem) error {
	var pendingIndexes []int
	var pendingEntries []HistoryEntry
	for i := range items {
		item := &items[i]
		if item.dropped || item.kind != entryKindDisplay || item.display == nil || item.display.Ask == nil || item.display.Ask.Status != AskPending {
			continue
		}
		pendingIndexes = append(pendingIndexes, i)
		pendingEntries = append(pendingEntries, HistoryEntry{
			ID: item.display.ID, Role: item.display.Role, Status: item.display.Status,
			RunID: item.display.RunID, Ask: cloneAskInteraction(item.display.Ask),
		})
	}
	if len(pendingEntries) == 0 {
		return nil
	}
	if err := hydrateNativeAskAnswersQuery(ctx, q, sourceID, pendingEntries); err != nil {
		return err
	}
	now := time.Now().UTC()
	for i, itemIdx := range pendingIndexes {
		entry, display := pendingEntries[i], items[itemIdx].display
		if entry.Ask.Status == AskPending {
			entry.Ask.Status, entry.Status = AskCancelled, AskCancelled
			if entry.Ask.ResolvedAt == nil {
				resolvedAt := now
				entry.Ask.ResolvedAt = &resolvedAt
			}
		}
		display.Status, display.Ask = entry.Status, entry.Ask
	}
	return nil
}

func loadBranchCapabilityStreams(ctx context.Context, q sqlQuerier, sourceID string, targetSeq int64) ([]branchCapabilityStream, error) {
	type streamRow struct {
		canonicalKey string
		key          agentsession.Key
	}
	var streams []streamRow
	if err := eachRow(ctx, q, `SELECT canonical_key, key_json FROM agent_sessions WHERE session_id = ? AND is_child = 0 ORDER BY canonical_key ASC`, []any{sourceID}, func(rows *sql.Rows) error {
		var ck, keyJSON string
		if err := rows.Scan(&ck, &keyJSON); err != nil {
			return err
		}
		var key agentsession.Key
		if json.Unmarshal([]byte(keyJSON), &key) == nil {
			streams = append(streams, streamRow{canonicalKey: ck, key: key})
		}
		return nil
	}); err != nil {
		return nil, err
	}
	var out []branchCapabilityStream
	for _, st := range streams {
		kept := make(map[string]json.RawMessage)
		if err := eachRow(ctx, q, `
			SELECT kind, data_json FROM agent_log_records
			WHERE canonical_key = ? AND after_entry_seq < ? AND kind IN ('session.capability_set', 'session.capability_delete')
			ORDER BY revision ASC
		`, []any{st.canonicalKey, targetSeq}, func(rows *sql.Rows) error {
			var kind, dataJSON string
			if err := rows.Scan(&kind, &dataJSON); err != nil {
				return err
			}
			var p capabilityPayload
			if json.Unmarshal([]byte(dataJSON), &p) != nil || !isBranchPreservedCapability(p.Capability) {
				return nil
			}
			if kind == "session.capability_set" && json.Valid(p.State) {
				kept[p.Capability] = p.State
			} else if kind == "session.capability_delete" {
				delete(kept, p.Capability)
			}
			return nil
		}); err != nil {
			return nil, err
		}
		if len(kept) > 0 {
			out = append(out, branchCapabilityStream{key: st.key, capabilities: kept})
		}
	}
	return out, nil
}

type branchAssetCopier struct {
	stateRoot, sessionsDir                                             string
	sourceScope, targetScope                                           agentattachment.Scope
	sourceAttachmentPrefix, sourceArtifactPrefix, targetArtifactPrefix string
	targetArtifactDir                                                  string
	copiedAttachments, copiedArtifacts                                 map[string]string
	createdArtifactDir                                                 bool
}

func newBranchAssetCopier(sourceID, sourceFilePath, targetID, targetFilePath string) *branchAssetCopier {
	sessionsDir := filepath.Dir(sourceFilePath)
	sourceScope, targetScope := agentattachment.SessionScope(sourceID), agentattachment.SessionScope(targetID)
	return &branchAssetCopier{
		stateRoot: filepath.Dir(sessionsDir), sessionsDir: sessionsDir,
		sourceScope: sourceScope, targetScope: targetScope,
		sourceAttachmentPrefix: agentattachment.ScopePrefix(sourceScope),
		sourceArtifactPrefix:   filepath.Base(sourceFilePath) + sessionToolArtifactDirectorySuffix + "/",
		targetArtifactPrefix:   filepath.Base(targetFilePath) + sessionToolArtifactDirectorySuffix + "/",
		targetArtifactDir:      sessionToolArtifactDirectory(targetFilePath),
		copiedAttachments:      make(map[string]string), copiedArtifacts: make(map[string]string),
	}
}

func (c *branchAssetCopier) copyAttachmentPath(relPath string) (string, error) {
	relPath = strings.TrimSpace(relPath)
	if mapped, ok := c.copiedAttachments[relPath]; ok {
		return mapped, nil
	}
	nextPath, err := agentattachment.CopyToScope(c.stateRoot, c.sourceScope, c.targetScope, relPath)
	if err == nil {
		c.copiedAttachments[relPath] = nextPath
	}
	return nextPath, err
}

func (c *branchAssetCopier) copyArtifactPath(relPath string) (string, error) {
	relPath = strings.TrimSpace(relPath)
	if mapped, ok := c.copiedArtifacts[relPath]; ok {
		return mapped, nil
	}
	if err := portablepath.Validate(relPath); err != nil {
		return "", fmt.Errorf("invalid tool artifact path %q: %w", relPath, err)
	}
	if !strings.HasPrefix(relPath, c.sourceArtifactPrefix) {
		return "", fmt.Errorf("tool artifact path %q is outside source session", relPath)
	}
	filename := strings.TrimPrefix(relPath, c.sourceArtifactPrefix)
	if filename == "" || strings.Contains(filename, "/") || filename == "." || filename == ".." {
		return "", fmt.Errorf("invalid tool artifact filename in %q", relPath)
	}
	sourceAbs := filepath.Join(c.sessionsDir, filepath.FromSlash(relPath))
	info, err := os.Lstat(sourceAbs)
	if err != nil {
		return "", fmt.Errorf("inspect source tool artifact %q: %w", relPath, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("source tool artifact %q is not a regular file", relPath)
	}
	data, err := os.ReadFile(sourceAbs)
	if err != nil {
		return "", fmt.Errorf("read source tool artifact %q: %w", relPath, err)
	}
	if err := os.MkdirAll(c.targetArtifactDir, 0o700); err != nil {
		return "", fmt.Errorf("create target tool artifact directory: %w", err)
	}
	c.createdArtifactDir = true
	targetRel := c.targetArtifactPrefix + filename
	if err := writePrivateFile(filepath.Join(c.targetArtifactDir, filename), data); err != nil {
		return "", fmt.Errorf("write target tool artifact %q: %w", targetRel, err)
	}
	c.copiedArtifacts[relPath] = targetRel
	return targetRel, nil
}

func (c *branchAssetCopier) rewriteAttachmentsAndArtifacts(attachments *[]agentschema.Attachment, artifacts []agentschema.ToolArtifactRef) (map[string]string, error) {
	rewritten := make(map[string]string)
	if attachments != nil && len(*attachments) > 0 {
		out := make([]agentschema.Attachment, len(*attachments))
		for i, file := range *attachments {
			file.RuntimePath = ""
			stored := strings.TrimSpace(file.Path)
			switch {
			case strings.HasPrefix(stored, c.sourceAttachmentPrefix):
				nextPath, err := c.copyAttachmentPath(stored)
				if err != nil {
					return nil, err
				}
				file.Path = nextPath
			case strings.HasPrefix(stored, c.sourceArtifactPrefix):
				nextPath, err := c.copyArtifactPath(stored)
				if err != nil {
					return nil, err
				}
				rewritten[stored], file.Path = nextPath, nextPath
			}
			out[i] = file
		}
		*attachments = out
	}
	for i := range artifacts {
		if stored := strings.TrimSpace(artifacts[i].ReadablePath); strings.HasPrefix(stored, c.sourceArtifactPrefix) {
			nextPath, err := c.copyArtifactPath(stored)
			if err != nil {
				return nil, err
			}
			rewritten[stored], artifacts[i].ReadablePath = nextPath, nextPath
		}
	}
	return rewritten, nil
}

func (c *branchAssetCopier) rewriteMessage(msg *agentschema.Message) error {
	if msg == nil {
		return nil
	}
	var artifacts []agentschema.ToolArtifactRef
	if msg.ToolResult != nil {
		artifacts = msg.ToolResult.Artifacts
	}
	rewritten, err := c.rewriteAttachmentsAndArtifacts(&msg.Attachments, artifacts)
	if err != nil {
		return err
	}
	if msg.ToolResult != nil && msg.ToolResult.ContextHints != nil {
		if p := strings.TrimSpace(msg.ToolResult.ContextHints.Recovery.ArtifactPath); strings.HasPrefix(p, c.sourceArtifactPrefix) {
			nextPath, err := c.copyArtifactPath(p)
			if err != nil {
				return err
			}
			rewritten[p] = nextPath
		}
	}
	if len(rewritten) > 0 {
		msg.Content = replacePathMap(msg.Content, rewritten)
		if msg.ToolResult != nil {
			if hints := msg.ToolResult.ContextHints; hints != nil {
				hints.Recovery.ArtifactPath = replacePathMap(hints.Recovery.ArtifactPath, rewritten)
			}
			if receipt := msg.ToolResult.ProtectedReceipt; receipt != nil {
				receipt.Outcome = replacePathMap(receipt.Outcome, rewritten)
			}
		}
	}
	return nil
}

func (c *branchAssetCopier) rewriteExternalRecord(ext *externaljournal.Record) error {
	if ext == nil || ext.Kind != externaljournal.ToolFinished {
		return nil
	}
	var finished externaljournal.FinishedTool
	if err := json.Unmarshal(ext.Data, &finished); err != nil || finished.Receipt == nil {
		return err
	}
	rewritten, err := c.rewriteAttachmentsAndArtifacts(&finished.Receipt.Attachments, finished.Receipt.Artifacts)
	if err != nil || (len(rewritten) == 0 && len(finished.Receipt.Attachments) == 0) {
		return err
	}
	if len(rewritten) > 0 {
		finished.Result = replacePathMap(finished.Result, rewritten)
		for oldPath, newPath := range rewritten {
			finished.Receipt.Details = bytes.ReplaceAll(finished.Receipt.Details, []byte(oldPath), []byte(newPath))
		}
	}
	body, err := json.Marshal(finished)
	if err == nil {
		ext.Data = body
	}
	return err
}

func rewriteBranchAssets(items []branchItem, copier *branchAssetCopier) error {
	for i := range items {
		item := &items[i]
		if item.dropped {
			continue
		}
		switch item.kind {
		case entryKindMessage, entryKindContextMessage:
			if err := copier.rewriteMessage(&item.message.Message); err != nil {
				return err
			}
		case entryKindContextBatch:
			for j := range item.contextBatch.Messages {
				if err := copier.rewriteMessage(&item.contextBatch.Messages[j]); err != nil {
					return err
				}
			}
		case entryKindExternal:
			if err := copier.rewriteExternalRecord(item.external); err != nil {
				return err
			}
		}
	}
	if len(copier.copiedArtifacts) > 0 {
		for i := range items {
			if item := &items[i]; !item.dropped && item.kind == entryKindDisplay && item.display != nil {
				item.display.Content = replacePathMap(item.display.Content, copier.copiedArtifacts)
				item.display.Result = replacePathMap(item.display.Result, copier.copiedArtifacts)
			}
		}
	}
	return nil
}

func writePrivateFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".artifact-branch-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	_, writeErr := tmp.Write(data)
	if err := errors.Join(tmp.Chmod(0o600), writeErr, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

func replacePathMap(value string, replacements map[string]string) string {
	for oldPath, newPath := range replacements {
		value = strings.ReplaceAll(value, oldPath, newPath)
	}
	return value
}
