package session

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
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

	branchPreservedCapabilities = []string{
		agenthistory.ClearCapability, agenthistory.CompactionCapability,
		agenthistory.CompactionHealthCapability, agenthistory.ElisionCapability,
		"agent.goal", "agent.todo",
	}
)

type (
	BranchRequest struct {
		SourceSessionID, TargetMessageID, Title string
	}
	branchItem struct {
		seq       int64
		kind      string
		payload   any
		createdAt time.Time
	}
	branchCapabilityStream struct {
		key          agentsession.Key
		capabilities map[string]json.RawMessage
	}
	branchSnapshot struct {
		sourceID, sourceTitle, targetEntryID string
		runtimeConfig                        *conversationconfig.Config
		items                                []branchItem
		capabilityStreams                    []branchCapabilityStream
	}
	branchAssetCopier struct {
		stateRoot, sessionsDir, targetArtifactDir                          string
		sourceScope, targetScope                                           agentattachment.Scope
		sourceAttachmentPrefix, sourceArtifactPrefix, targetArtifactPrefix string
		copiedAttachments, copiedArtifacts                                 map[string]string
		createdArtifactDir                                                 bool
	}
)

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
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

func (s *Store) Branch(ctx context.Context, req BranchRequest) (*Session, error) {
	if ctx = cmp.Or(ctx, context.Background()); ctx.Err() != nil {
		return nil, ctx.Err()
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
	snapshot, err := captureBranchSnapshot(ctx, db, sourceID, targetMessageID)
	if err != nil {
		return nil, err
	}
	branchID := newID("s-")
	targetArtifactDir, stateRoot := sessionToolArtifactDirectory(filepath.Join(s.dir, branchID+".jsonl")), filepath.Dir(s.dir)
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(targetArtifactDir)
			_ = agentattachment.RemoveScope(stateRoot, agentattachment.SessionScope(branchID))
		}
	}()
	srcScope, dstScope := agentattachment.SessionScope(snapshot.sourceID), agentattachment.SessionScope(branchID)
	copier := &branchAssetCopier{
		stateRoot: stateRoot, sessionsDir: s.dir, targetArtifactDir: targetArtifactDir,
		sourceScope: srcScope, targetScope: dstScope, sourceAttachmentPrefix: agentattachment.ScopePrefix(srcScope),
		sourceArtifactPrefix: snapshot.sourceID + ".jsonl" + sessionToolArtifactDirectorySuffix + "/",
		targetArtifactPrefix: branchID + ".jsonl" + sessionToolArtifactDirectorySuffix + "/",
		copiedAttachments:    map[string]string{}, copiedArtifacts: map[string]string{},
	}
	if err := copier.rewriteItems(snapshot.items); err != nil {
		return nil, fmt.Errorf("copy branch assets: %w", err)
	}
	if copier.createdArtifactDir {
		if err := localfs.SyncDirectory(copier.targetArtifactDir); err != nil {
			return nil, fmt.Errorf("sync branch asset directories: %w", err)
		}
	}
	now := time.Now().UTC()
	header := sessionHeaderRow{
		ID: branchID, Incarnation: newID("journal-"), Title: firstNonEmpty(req.Title, snapshot.sourceTitle, defaultSessionTitle),
		ParentSessionID: snapshot.sourceID, BranchEntryID: snapshot.targetEntryID,
		RuntimeConfig: snapshot.runtimeConfig, CreatedAt: now, UpdatedAt: now,
	}
	if err := db.withWriteTx(ctx, func(conn *sql.Conn) error {
		if err := upsertSessionHeaderTx(ctx, conn, header); err != nil {
			return err
		}
		for _, item := range snapshot.items {
			switch v := item.payload.(type) {
			case *messageEntryPayload:
				rec := *v
				header.ContextRevision++
				rec.ContextRevision, rec.AgentCommandID, rec.AgentOperationID, rec.AgentCycle, rec.ResolveInterruptionID = header.ContextRevision, "", "", 0, ""
				var seq int64
				seq, err = insertMessageEntry(ctx, conn, branchID, item.kind, &rec.Message, rec.MessageMetadata, "", nonZeroTime(rec.CreatedAt, item.createdAt))
				if err == nil && seq > header.LastContextSeq {
					header.LastContextSeq = seq
				}
			case *contextBatchPayload:
				batch := *v
				header.ContextRevision += uint64(len(batch.Messages))
				batch.ContextRevision = header.ContextRevision
				var seq int64
				seq, err = insertContextBatchEntryTx(ctx, conn, branchID, batch, nonZeroTime(batch.CreatedAt, item.createdAt))
				if err == nil && seq > header.LastContextSeq {
					header.LastContextSeq = seq
				}
			case *clearEntryPayload:
				marker := *v
				header.ContextRevision++
				marker.ContextRevision = header.ContextRevision
				header.ClearAfterSeq, err = insertClearEntryTx(ctx, conn, branchID, marker, nonZeroTime(marker.CreatedAt, item.createdAt))
				if err == nil && header.ClearAfterSeq > header.LastContextSeq {
					header.LastContextSeq = header.ClearAfterSeq
				}
			case *DisplayEvent:
				display := *v
				display.CreatedAt = nonZeroTime(display.CreatedAt, item.createdAt)
				_, err = insertDisplayEntryTx(ctx, conn, branchID, display, "")
			case *externaljournal.Record:
				ext := *v
				if snapshot.runtimeConfig != nil {
					ext.ConfigRevision = 1
				}
				var lastCtxSeq, ckptSeq int64
				lastCtxSeq, ckptSeq, err = insertExternalRecordTx(ctx, conn, branchID, ext, "")
				if err == nil {
					if lastCtxSeq > header.LastContextSeq {
						header.LastContextSeq = lastCtxSeq
					}
					if ckptSeq > header.ExternalCheckpointSeq {
						header.ExternalCheckpointSeq = ckptSeq
					}
				}
			}
			if err != nil {
				return err
			}
		}
		if err := upsertSessionHeaderTx(ctx, conn, header); err != nil {
			return err
		}
		canonicalMessages, err := readSessionMessages(ctx, conn, branchID, header.ClearAfterSeq, true)
		if err != nil {
			return fmt.Errorf("read branched canonical transcript: %w", err)
		}
		orderedCanonical := agentcanonical.CanonicalContextStateOrder(canonicalMessages)
		if err := agentcanonical.ValidateImportedTranscript(orderedCanonical); err != nil {
			return fmt.Errorf("branched canonical transcript is invalid: %w", err)
		}
		if err := requireExternalIdleQuery(ctx, conn, branchID, header.ClearAfterSeq); err != nil {
			return fmt.Errorf("branched session external state is not idle: %w", err)
		}
		for _, stream := range snapshot.capabilityStreams {
			filtered := filterBranchCapabilities(stream.capabilities, orderedCanonical)
			if len(filtered) == 0 {
				continue
			}
			r := agentsession.Key{Namespace: stream.key.Namespace, ID: stream.key.ID, Attributes: maps.Clone(stream.key.Attributes)}
			if r.Attributes["session"] == snapshot.sourceID {
				r.Attributes["session"] = branchID
			}
			if proj := r.Attributes["project"]; proj != "" && r.ID == proj+":"+snapshot.sourceID {
				r.ID = proj + ":" + branchID
			} else if r.ID == snapshot.sourceID {
				r.ID = branchID
			}
			remappedKey, remappedCanonical, err := normalizeAgentKey(r)
			if err != nil {
				return err
			}
			records, err := buildCapabilityChangeRecords(nil, filtered)
			if err == nil {
				_, err = appendAgentRecordsWithSeqTx(ctx, db, conn, remappedKey, remappedCanonical, branchID, false, 0, records, nil)
			}
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	s.mu.Lock()
	branched := s.cacheSessionLocked(header)
	s.mu.Unlock()
	cleanup = false
	return branched, nil
}

func filterBranchCapabilities(raw map[string]json.RawMessage, ordered []*agentschema.Message) map[string]json.RawMessage {
	filtered := maps.Clone(raw)
	if compact, present, err := agenthistory.CompactionStateFrom(filtered); err == nil && present {
		clearState, clearPresent, _ := agenthistory.ClearStateFrom(filtered)
		if effective, active := agenthistory.ClearCompaction(compact, present, clearState, clearPresent); active && effective.ReplacementTo > len(ordered) {
			delete(filtered, agenthistory.CompactionCapability)
		}
	}
	if elision, err := agenthistory.ElisionStateFrom(filtered); err == nil && len(elision.Replacements) > 0 {
		elision.Replacements = slices.DeleteFunc(elision.Replacements, func(r agenthistory.ElisionReplacement) bool {
			return r.MessageIndex < 0 || r.MessageIndex >= len(ordered)
		})
		if len(elision.Replacements) == 0 {
			delete(filtered, agenthistory.ElisionCapability)
		} else if _, err := elision.Project(ordered); err != nil {
			delete(filtered, agenthistory.ElisionCapability)
		} else if encoded, err := json.Marshal(elision); err == nil {
			filtered[agenthistory.ElisionCapability] = encoded
		}
	}
	return filtered
}

func decodePtr[T any](s string) (any, error) { v, err := decodeJSONString[T](s); return &v, err }
func decodeBranchPayload(kind, payload string) (any, error) {
	switch kind {
	case entryKindMessage, entryKindContextMessage:
		return decodePtr[messageEntryPayload](payload)
	case entryKindContextBatch:
		return decodePtr[contextBatchPayload](payload)
	case entryKindClear:
		return decodePtr[clearEntryPayload](payload)
	case entryKindDisplay:
		return decodePtr[DisplayEvent](payload)
	case entryKindExternal:
		return decodePtr[externaljournal.Record](payload)
	}
	return nil, nil
}

func captureBranchSnapshot(ctx context.Context, db *sessionDB, sourceID, targetMessageID string) (branchSnapshot, error) {
	var snap branchSnapshot
	return snap, db.withReadTx(ctx, func(tx *sql.Tx) error {
		header, foundHeader, err := loadSessionHeader(ctx, tx, sourceID)
		if err != nil || !foundHeader {
			return cmp.Or(err, fmt.Errorf("%w: %s", ErrSessionNotFound, sourceID))
		}
		extOps, err := loadExternalOpMetaQuery(ctx, tx, sourceID)
		if err != nil {
			return err
		}
		var (
			items                   []branchItem
			historyPos              int
			activeOpID, targetMsgID string
			activeOpRev             uint64
			startedTools            map[string]int
			found                   bool
			targetSeq               int64
			targetMeta              MessageMetadata
			targetCreated           time.Time
		)
		if err := eachRow(ctx, tx, `SELECT seq, entry_id, kind, is_visible, payload_json, created_at FROM session_entries WHERE session_id = ? ORDER BY seq ASC`, []any{sourceID}, func(rows *sql.Rows) error {
			var seq, createdNS int64
			var isVisible int
			var entryID, kind, raw string
			if err := rows.Scan(&seq, &entryID, &kind, &isVisible, &raw, &createdNS); err != nil {
				return err
			}
			createdAt := time.Unix(0, createdNS).UTC()
			payload, err := decodeBranchPayload(kind, raw)
			if err != nil {
				return err
			}
			if found {
				switch v := payload.(type) {
				case *externaljournal.Record:
					if activeOpID == "" || v.Kind != externaljournal.OperationClosed || v.OperationID != activeOpID {
						return errStopScan
					}
					activeOpID = ""
				case *DisplayEvent:
					if targetMeta.RunID == "" || v.RunID != targetMeta.RunID || (targetMeta.AgentCycle > 0 && v.AgentCycle > 0 && v.AgentCycle != targetMeta.AgentCycle) || (v.Role != "token_usage" && v.Role != "execution_summary" && v.Role != "proposed_plan") {
						return errStopScan
					}
				default:
					return errStopScan
				}
				items = append(items, branchItem{seq, kind, payload, createdAt})
				return nil
			}
			items = append(items, branchItem{seq, kind, payload, createdAt})
			pos := historyPos
			if isVisible != 0 {
				historyPos++
			}
			switch v := payload.(type) {
			case *messageEntryPayload:
				if kind != entryKindMessage {
					return nil
				}
				meta := sanitizeMessageMetadata(v.MessageMetadata)
				if !isBranchableCanonicalAssistant(v.Message, meta) {
					return nil
				}
				candidateID := historyRowID(meta.MessageID, v.CreatedAt, pos)
				mid, hasPfx := strings.CutPrefix(targetMessageID, "history-")
				ts, hasSfx := strings.CutSuffix(mid, "-"+strconv.Itoa(pos))
				legacyMatch := meta.MessageID == "" && v.CreatedAt.IsZero() && (targetMessageID == fmt.Sprintf("history-%d", pos) || (hasPfx && hasSfx && ts != "" && strings.Trim(ts, "0123456789.") == ""))
				if candidateID == targetMessageID || legacyMatch {
					if isIncompleteExternalOutput(extOps, header.ClearAfterSeq, meta.RunID, meta.MessageID) {
						return ErrBranchTargetNotFound
					}
					found, targetSeq, targetMeta, targetMsgID, targetCreated = true, seq, meta, candidateID, nonZeroTime(v.CreatedAt, createdAt)
				}
			case *clearEntryPayload:
				activeOpID = ""
			case *externaljournal.Record:
				if v.Kind == externaljournal.OperationAccepted {
					activeOpID, activeOpRev, startedTools = v.OperationID, v.ConfigRevision, map[string]int{}
				} else if activeOpID == v.OperationID {
					switch v.Kind {
					case externaljournal.ToolStarted:
						if entryID != "" {
							startedTools[entryID] = len(items) - 1
						}
					case externaljournal.ToolFinished:
						delete(startedTools, entryID)
					case externaljournal.OperationClosed:
						activeOpID = ""
					}
				}
			}
			return nil
		}); err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: %s", ErrBranchTargetNotFound, targetMessageID)
		}
		if activeOpID != "" {
			for _, idx := range startedTools {
				items[idx].payload = nil
			}
			items = slices.DeleteFunc(items, func(it branchItem) bool { return it.payload == nil })
			agentKind := targetMeta.AgentKind
			if agentKind == "" && header.RuntimeConfig != nil {
				agentKind = header.RuntimeConfig.AgentKind
			}
			closedRecord, err := externaljournal.NewRecord(externaljournal.OperationClosed, activeOpID, activeOpRev,
				externaljournal.Closed{Status: externaljournal.Completed, MessageID: targetMsgID, AgentKind: agentKind})
			if err != nil {
				return fmt.Errorf("synthesize external operation close: %w", err)
			}
			closedRecord.CreatedAt = nonZeroTime(targetCreated, closedRecord.CreatedAt)
			items = append(items, branchItem{seq: targetSeq, kind: entryKindExternal, payload: &closedRecord, createdAt: targetCreated})
		}
		if err := bakeBranchNativeAsks(ctx, db, tx, sourceID, items); err != nil {
			return fmt.Errorf("bake historical ask answers: %w", err)
		}
		capStreams, err := loadBranchCapabilityStreams(ctx, tx, sourceID, targetSeq)
		snap = branchSnapshot{sourceID, header.Title, targetMsgID, cloneConfigPtr(header.RuntimeConfig), items, capStreams}
		return err
	})
}

func bakeBranchNativeAsks(ctx context.Context, db *sessionDB, q sqlQuerier, sourceID string, items []branchItem) error {
	var slots []askSlot
	for i := range items {
		if d, ok := items[i].payload.(*DisplayEvent); ok && d.Ask != nil && d.Ask.Status == AskPending {
			slots = append(slots, askSlot{runID: d.RunID, status: &d.Status, ask: d.Ask})
		}
	}
	if err := hydrateNativeAskSlotsQuery(ctx, db, q, sourceID, slots); err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, s := range slots {
		if s.ask.Status == AskPending {
			s.ask.Status, *s.status = AskCancelled, AskCancelled
			s.ask.ResolvedAt = cmp.Or(s.ask.ResolvedAt, &now)
		}
	}
	return nil
}

func loadBranchCapabilityStreams(ctx context.Context, q sqlQuerier, sourceID string, targetSeq int64) (out []branchCapabilityStream, err error) {
	var curCK string
	err = eachRow(ctx, q, `SELECT s.canonical_key, s.key_json, r.kind, r.data_json FROM agent_sessions s JOIN agent_log_records r ON r.canonical_key = s.canonical_key WHERE s.session_id = ? AND s.is_child = 0 AND r.after_entry_seq < ? AND r.kind IN ('session.capability_set', 'session.capability_delete') ORDER BY s.canonical_key ASC, r.revision ASC`,
		[]any{sourceID, targetSeq}, func(rows *sql.Rows) error {
			var ck, keyJSON, kind, dataJSON string
			if err := rows.Scan(&ck, &keyJSON, &kind, &dataJSON); err != nil {
				return err
			}
			p, err := decodeJSONString[capabilityPayload](dataJSON)
			if err != nil || !slices.Contains(branchPreservedCapabilities, p.Capability) {
				return nil
			}
			if ck != curCK {
				key, err := decodeJSONString[agentsession.Key](keyJSON)
				if err != nil {
					return nil
				}
				curCK, out = ck, append(out, branchCapabilityStream{key: key, capabilities: map[string]json.RawMessage{}})
			}
			caps := out[len(out)-1].capabilities
			if kind == "session.capability_set" && json.Valid(p.State) {
				caps[p.Capability] = p.State
			} else if kind == "session.capability_delete" {
				delete(caps, p.Capability)
			}
			return nil
		})
	return slices.DeleteFunc(out, func(st branchCapabilityStream) bool { return len(st.capabilities) == 0 }), err
}

func (c *branchAssetCopier) rewriteArtifactRef(path *string, rewritten map[string]string) error {
	relPath := strings.TrimSpace(*path)
	if !strings.HasPrefix(relPath, c.sourceArtifactPrefix) {
		return nil
	}
	targetRel, ok := c.copiedArtifacts[relPath]
	if !ok {
		filename, _ := strings.CutPrefix(relPath, c.sourceArtifactPrefix)
		if err := portablepath.Validate(relPath); err != nil || filename == "" || strings.Contains(filename, "/") {
			return fmt.Errorf("invalid tool artifact path %q", relPath)
		}
		sourceAbs := filepath.Join(c.sessionsDir, filepath.FromSlash(relPath))
		if info, err := os.Lstat(sourceAbs); err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("invalid source tool artifact %q: %w", relPath, err)
		}
		data, err := os.ReadFile(sourceAbs)
		if err != nil {
			return fmt.Errorf("read source tool artifact %q: %w", relPath, err)
		}
		if err := os.MkdirAll(c.targetArtifactDir, 0o700); err != nil {
			return fmt.Errorf("create target tool artifact directory: %w", err)
		}
		c.createdArtifactDir, targetRel = true, c.targetArtifactPrefix+filename
		if tmp, err := os.CreateTemp(c.targetArtifactDir, ".artifact-branch-*"); err != nil {
			return fmt.Errorf("write target tool artifact %q: %w", targetRel, err)
		} else {
			_, wErr := tmp.Write(data)
			if err = errors.Join(tmp.Chmod(0o600), wErr, tmp.Sync(), tmp.Close()); err == nil {
				err = os.Rename(tmp.Name(), filepath.Join(c.targetArtifactDir, filename))
			}
			if err != nil {
				_ = os.Remove(tmp.Name())
				return fmt.Errorf("write target tool artifact %q: %w", targetRel, err)
			}
		}
		c.copiedArtifacts[relPath] = targetRel
	}
	rewritten[relPath], *path = targetRel, targetRel
	return nil
}

func (c *branchAssetCopier) rewriteAttachmentsAndArtifacts(attachments []agentschema.Attachment, artifacts []agentschema.ToolArtifactRef) (map[string]string, error) {
	rewritten := map[string]string{}
	for i := range attachments {
		att := &attachments[i]
		att.RuntimePath = ""
		if stored := strings.TrimSpace(att.Path); strings.HasPrefix(stored, c.sourceAttachmentPrefix) {
			nextPath, ok := c.copiedAttachments[stored]
			if !ok {
				var err error
				if nextPath, err = agentattachment.CopyToScope(c.stateRoot, c.sourceScope, c.targetScope, stored); err != nil {
					return nil, err
				}
				c.copiedAttachments[stored] = nextPath
			}
			att.Path = nextPath
		} else if err := c.rewriteArtifactRef(&att.Path, rewritten); err != nil {
			return nil, err
		}
	}
	for i := range artifacts {
		if err := c.rewriteArtifactRef(&artifacts[i].ReadablePath, rewritten); err != nil {
			return nil, err
		}
	}
	return rewritten, nil
}

func (c *branchAssetCopier) rewriteMessage(msg *agentschema.Message) error {
	var artifacts []agentschema.ToolArtifactRef
	if msg.ToolResult != nil {
		artifacts = msg.ToolResult.Artifacts
	}
	rewritten, err := c.rewriteAttachmentsAndArtifacts(msg.Attachments, artifacts)
	if err != nil {
		return err
	}
	if msg.ToolResult != nil && msg.ToolResult.ContextHints != nil {
		if err := c.rewriteArtifactRef(&msg.ToolResult.ContextHints.Recovery.ArtifactPath, rewritten); err != nil {
			return err
		}
	}
	msg.Content = replacePathMap(msg.Content, rewritten)
	if msg.ToolResult != nil && msg.ToolResult.ProtectedReceipt != nil {
		msg.ToolResult.ProtectedReceipt.Outcome = replacePathMap(msg.ToolResult.ProtectedReceipt.Outcome, rewritten)
	}
	return nil
}

func (c *branchAssetCopier) rewriteItems(items []branchItem) error {
	for i := range items {
		switch v := items[i].payload.(type) {
		case *messageEntryPayload:
			if err := c.rewriteMessage(&v.Message); err != nil {
				return err
			}
		case *contextBatchPayload:
			for j := range v.Messages {
				if err := c.rewriteMessage(&v.Messages[j]); err != nil {
					return err
				}
			}
		case *externaljournal.Record:
			if v.Kind != externaljournal.ToolFinished {
				continue
			}
			finished, err := decodeJSON[externaljournal.FinishedTool](v.Data)
			if err != nil {
				return err
			}
			if finished.Receipt == nil {
				continue
			}
			rewritten, err := c.rewriteAttachmentsAndArtifacts(finished.Receipt.Attachments, finished.Receipt.Artifacts)
			if err != nil {
				return err
			}
			if len(rewritten) > 0 || len(finished.Receipt.Attachments) > 0 {
				finished.Result = replacePathMap(finished.Result, rewritten)
				finished.Receipt.Details = []byte(replacePathMap(string(finished.Receipt.Details), rewritten))
				if v.Data, err = json.Marshal(finished); err != nil {
					return err
				}
			}
		}
	}
	if len(c.copiedArtifacts) > 0 {
		for i := range items {
			if d, ok := items[i].payload.(*DisplayEvent); ok {
				d.Content, d.Result = replacePathMap(d.Content, c.copiedArtifacts), replacePathMap(d.Result, c.copiedArtifacts)
			}
		}
	}
	return nil
}

func replacePathMap(value string, replacements map[string]string) string {
	for oldPath, newPath := range replacements {
		value = strings.ReplaceAll(value, oldPath, newPath)
	}
	return value
}
