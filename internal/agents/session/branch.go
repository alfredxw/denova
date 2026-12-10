package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"denova/config"
	agentattachment "denova/internal/agents/attachment"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/conversationjournal"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/sessionjournal"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

var (
	// ErrSessionNotFound reports that a requested source session does not exist.
	ErrSessionNotFound = errors.New("session not found")
	// ErrBranchTargetNotFound reports that the requested target message does not
	// identify a completed canonical root assistant reply in the source session.
	ErrBranchTargetNotFound = errors.New("branch target message not found")

	errBranchScanComplete = errors.New("branch scan complete")
)

// BranchRequest creates a new independent conversation inheriting source
// history and model context up to and including TargetMessageID.
type BranchRequest struct {
	SourceSessionID string
	TargetMessageID string
	Title           string
}

// isBranchableCanonicalAssistant reports whether a persisted canonical message
// is a root assistant reply eligible to anchor a conversation branch.
func isBranchableCanonicalAssistant(message agentschema.Message, metadata MessageMetadata) bool {
	return message.Role == agentschema.Assistant &&
		!metadata.SubAgent &&
		!metadata.ContextOnly &&
		len(message.ToolCalls) == 0 &&
		(message.Content != "" || message.ReasoningContent != "")
}

// isIncompleteExternalOutput reports whether a canonical assistant message is
// the terminal partial text of a cancelled, failed, or interrupted external
// operation (as opposed to a completed reply or steered prior output).
func isIncompleteExternalOutput(projection *externaljournal.Projection, runID, messageID string) bool {
	if projection == nil || runID == "" || messageID == "" {
		return false
	}
	op := projection.Operations[runID]
	if op == nil {
		return false
	}
	return op.Status != externaljournal.Completed && messageID == op.ID+"-output"
}

// historyRowID matches agentui.historyMessageID so legacy messages without an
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

type branchRecordKind int

const (
	branchRecordMessage branchRecordKind = iota + 1
	branchRecordContextMessage
	branchRecordContextBatch
	branchRecordClear
	branchRecordDisplay
	branchRecordDisplayPatch
	branchRecordExternal
)

type branchItem struct {
	sourceCursor conversationjournal.Cursor
	kind         branchRecordKind
	dropped      bool

	message      *messageRecord
	contextBatch *contextBatchRecord
	clear        *clearRecord
	display      *displayRecord
	displayPatch *displayPatchRecord
	external     *externaljournal.Record
}

type activeBranchExternalOp struct {
	id             string
	configRevision uint64
	startedTools   map[string]int
}

type branchSnapshot struct {
	sourceID       string
	sourceFilePath string
	sourceTitle    string
	runtimeConfig  *conversationconfig.Config
	items          []branchItem
}

// Branch creates a new independent session from a completed root assistant
// reply in req.SourceSessionID. It copies only the journal prefix through that
// reply (plus trailing display metadata for the same turn), duplicates every
// referenced user attachment and tool artifact into the new session's isolated
// storage scope, and validates the resulting session fail-closed before
// returning it.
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

	s.mu.Lock()
	if !s.exists(sourceID) {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: %s", ErrSessionNotFound, sourceID)
	}
	source, err := s.loadLocked(sourceID)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}

	snapshot, err := captureBranchSnapshot(ctx, source, targetMessageID)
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

	newID, targetFilePath, err := s.reserveBranchSessionPath()
	if err != nil {
		return nil, err
	}

	stateRoot := filepath.Dir(filepath.Dir(snapshot.sourceFilePath))
	cleanup := true
	var branched *Session
	defer func() {
		if !cleanup {
			return
		}
		if branched != nil {
			_ = branched.Close()
		}
		_ = os.Remove(targetFilePath)
		_ = os.Remove(conversationjournal.SidecarPath(targetFilePath))
		_ = os.RemoveAll(sessionToolArtifactDirectory(targetFilePath))
		_ = agentattachment.RemoveScope(stateRoot, agentattachment.SessionScope(newID))
	}()

	copier := newBranchAssetCopier(snapshot.sourceID, snapshot.sourceFilePath, newID, targetFilePath)
	if err := rewriteBranchAssets(snapshot.items, copier); err != nil {
		return nil, fmt.Errorf("copy branch assets: %w", err)
	}
	if err := copier.syncTargetDirs(); err != nil {
		return nil, fmt.Errorf("sync branch asset directories: %w", err)
	}

	now := time.Now().UTC()
	incarnationID := newSessionJournalIncarnationID()
	headerPayload, transactions, err := buildBranchedJournal(newID, incarnationID, title, now, snapshot.runtimeConfig, snapshot.items)
	if err != nil {
		return nil, fmt.Errorf("build branch journal: %w", err)
	}
	if err := conversationjournal.WriteNew(
		targetFilePath,
		conversationjournal.Identity{ID: newID, Generation: incarnationID},
		headerPayload,
		transactions,
	); err != nil {
		return nil, fmt.Errorf("write branch journal: %w", err)
	}

	branched, err = loadSession(targetFilePath)
	if err != nil {
		return nil, fmt.Errorf("verify branch journal: %w", err)
	}
	if err := validateBranchedSession(ctx, branched); err != nil {
		return nil, fmt.Errorf("validate branched session: %w", err)
	}

	s.mu.Lock()
	s.cacheSessionLocked(newID, branched)
	s.mu.Unlock()

	cleanup = false
	return branched, nil
}

func (s *Store) reserveBranchSessionPath() (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := 0; i < 5; i++ {
		id := newSessionID()
		filePath := s.sessionPath(id)
		if _, err := os.Stat(filePath); err == nil {
			continue
		}
		return id, filePath, nil
	}
	return "", "", errors.New("failed to allocate branch session ID")
}

func captureBranchSnapshot(ctx context.Context, source *Session, targetMessageID string) (branchSnapshot, error) {
	source.mu.Lock()
	defer source.mu.Unlock()

	if err := source.refreshCanonicalTailLocked(); err != nil {
		return branchSnapshot{}, fmt.Errorf("refresh source session before branch: %w", err)
	}
	if source.journal == nil || source.projection == nil {
		return branchSnapshot{}, errors.New("source session journal is unavailable")
	}

	through := source.journal.Head().Cursor
	var runtimeConfig *conversationconfig.Config
	if snapshot, ok := source.runtimeConfigLocked(); ok {
		cfg := snapshot.Config.Clone()
		runtimeConfig = &cfg
	}

	var (
		items          []branchItem
		keptDisplayIDs = make(map[string]struct{})
		historyPos     int
		activeOp       *activeBranchExternalOp
		found          bool
		targetCursor   conversationjournal.Cursor
		targetMeta     MessageMetadata
		targetMsgID    string
		targetCreated  time.Time
	)

	err := source.journal.VisitRange(ctx, conversationjournal.Range{After: 0, Through: through}, func(record conversationjournal.Record) error {
		var typed struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(record.Payload, &typed); err != nil {
			return fmt.Errorf("decode source journal record at cursor %d: %w", record.Location.Cursor, err)
		}
		if record.Location.Cursor == 1 && typed.Type == "session" {
			return nil
		}

		// After the target reply is found, collect only trailing metadata that
		// belongs to the target reply's own turn and stop at the first record of
		// any subsequent turn, cycle, or message.
		if found {
			switch typed.Type {
			case sessionjournal.RecordType,
				historyTypeSessionPatch, historyTypeRuntimePatch,
				historyTypeInterrupt, historyTypeInterruptionPatch,
				platformRecordType:
				return nil
			case externaljournal.RecordType:
				if record.Location.Cursor != targetCursor || activeOp == nil {
					return errBranchScanComplete
				}
				var ext externaljournal.Record
				if err := json.Unmarshal(record.Payload, &ext); err != nil {
					return err
				}
				if ext.Kind != externaljournal.OperationClosed || ext.OperationID != activeOp.id {
					return errBranchScanComplete
				}
				items = append(items, branchItem{
					sourceCursor: record.Location.Cursor,
					kind:         branchRecordExternal,
					external:     &ext,
				})
				activeOp = nil
				return nil
			case historyTypeDisplay:
				if targetMeta.RunID == "" {
					return errBranchScanComplete
				}
				var display displayRecord
				if err := json.Unmarshal(record.Payload, &display); err != nil {
					return err
				}
				if !isTrailingTurnDisplay(display.DisplayEvent, targetMeta) {
					return errBranchScanComplete
				}
				if display.RecordID != "" {
					keptDisplayIDs[display.RecordID] = struct{}{}
				}
				items = append(items, branchItem{
					sourceCursor: record.Location.Cursor,
					kind:         branchRecordDisplay,
					display:      &display,
				})
				return nil
			case historyTypeDisplayPatch:
				var patch displayPatchRecord
				if err := json.Unmarshal(record.Payload, &patch); err != nil {
					return err
				}
				if _, ok := keptDisplayIDs[patch.TargetRecordID]; ok {
					items = append(items, branchItem{
						sourceCursor: record.Location.Cursor,
						kind:         branchRecordDisplayPatch,
						displayPatch: &patch,
					})
				}
				return nil
			default:
				if isRetiredSessionJournalRecordType(typed.Type) {
					return nil
				}
				return errBranchScanComplete
			}
		}

		switch typed.Type {
		case sessionjournal.RecordType,
			historyTypeSessionPatch, historyTypeRuntimePatch,
			historyTypeInterrupt, historyTypeInterruptionPatch,
			platformRecordType:
			return nil
		case "":
			var message agentschema.Message
			if err := json.Unmarshal(record.Payload, &message); err != nil {
				return err
			}
			pos := historyPos
			historyPos++
			rec := messageRecord{Type: historyTypeMessage, Message: message}
			items = append(items, branchItem{
				sourceCursor: record.Location.Cursor,
				kind:         branchRecordMessage,
				message:      &rec,
			})
			if isBranchableCanonicalAssistant(message, MessageMetadata{}) && historyRowID("", time.Time{}, pos) == targetMessageID {
				found = true
				targetCursor = record.Location.Cursor
				targetMsgID = targetMessageID
			}
			return nil
		case historyTypeMessage:
			var rec messageRecord
			if err := json.Unmarshal(record.Payload, &rec); err != nil {
				return err
			}
			pos := historyPos
			historyPos++
			items = append(items, branchItem{
				sourceCursor: record.Location.Cursor,
				kind:         branchRecordMessage,
				message:      &rec,
			})
			meta := sanitizeMessageMetadata(rec.MessageMetadata)
			if isBranchableCanonicalAssistant(rec.Message, meta) {
				candidateID := historyRowID(meta.MessageID, rec.CreatedAt, pos)
				if candidateID == targetMessageID {
					if isIncompleteExternalOutput(&source.projection.External, meta.RunID, meta.MessageID) {
						return ErrBranchTargetNotFound
					}
					found = true
					targetCursor = record.Location.Cursor
					targetMeta = meta
					targetMsgID = candidateID
					targetCreated = rec.CreatedAt
				}
			}
			return nil
		case historyTypeContextMessage:
			var rec messageRecord
			if err := json.Unmarshal(record.Payload, &rec); err != nil {
				return err
			}
			items = append(items, branchItem{
				sourceCursor: record.Location.Cursor,
				kind:         branchRecordContextMessage,
				message:      &rec,
			})
			return nil
		case historyTypeContextBatch:
			var batch contextBatchRecord
			if err := json.Unmarshal(record.Payload, &batch); err != nil {
				return err
			}
			items = append(items, branchItem{
				sourceCursor: record.Location.Cursor,
				kind:         branchRecordContextBatch,
				contextBatch: &batch,
			})
			return nil
		case historyTypeClear:
			var marker clearRecord
			if err := json.Unmarshal(record.Payload, &marker); err != nil {
				return err
			}
			historyPos++
			activeOp = nil
			items = append(items, branchItem{
				sourceCursor: record.Location.Cursor,
				kind:         branchRecordClear,
				clear:        &marker,
			})
			return nil
		case historyTypeDisplay:
			var display displayRecord
			if err := json.Unmarshal(record.Payload, &display); err != nil {
				return err
			}
			historyPos++
			if display.RecordID != "" {
				keptDisplayIDs[display.RecordID] = struct{}{}
			}
			items = append(items, branchItem{
				sourceCursor: record.Location.Cursor,
				kind:         branchRecordDisplay,
				display:      &display,
			})
			return nil
		case historyTypeDisplayPatch:
			var patch displayPatchRecord
			if err := json.Unmarshal(record.Payload, &patch); err != nil {
				return err
			}
			if _, ok := keptDisplayIDs[patch.TargetRecordID]; ok {
				items = append(items, branchItem{
					sourceCursor: record.Location.Cursor,
					kind:         branchRecordDisplayPatch,
					displayPatch: &patch,
				})
			}
			return nil
		case externaljournal.RecordType:
			var ext externaljournal.Record
			if err := json.Unmarshal(record.Payload, &ext); err != nil {
				return err
			}
			switch ext.Kind {
			case externaljournal.ContextCheckpoint:
				// Physical source cursors change in the branched journal; the
				// external runtime rebuilds a checkpoint on demand if needed.
				return nil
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
					return err
				}
				itemIndex := len(items)
				items = append(items, branchItem{
					sourceCursor: record.Location.Cursor,
					kind:         branchRecordExternal,
					external:     &ext,
				})
				if activeOp != nil && activeOp.id == ext.OperationID {
					activeOp.startedTools[started.ExecutionID] = itemIndex
				}
				return nil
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
			case externaljournal.GuidanceDelivered:
			}
			items = append(items, branchItem{
				sourceCursor: record.Location.Cursor,
				kind:         branchRecordExternal,
				external:     &ext,
			})
			return nil
		default:
			if isRetiredSessionJournalRecordType(typed.Type) {
				return nil
			}
			return fmt.Errorf("unknown session journal record type %q at cursor %d", typed.Type, record.Location.Cursor)
		}
	})
	if err != nil && !errors.Is(err, errBranchScanComplete) {
		return branchSnapshot{}, err
	}
	if !found {
		return branchSnapshot{}, fmt.Errorf("%w: %s", ErrBranchTargetNotFound, targetMessageID)
	}

	// If branching at a steered external PriorOutput, close the active external
	// operation cleanly so the branched session starts idle.
	if activeOp != nil {
		for _, startedIndex := range activeOp.startedTools {
			items[startedIndex].dropped = true
		}
		agentKind := targetMeta.AgentKind
		if agentKind == "" && runtimeConfig != nil {
			agentKind = runtimeConfig.AgentKind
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
		items = append(items, branchItem{
			sourceCursor: targetCursor,
			kind:         branchRecordExternal,
			external:     &closedRecord,
		})
	}

	if err := bakePendingNativeAsks(items, &source.projection.AgentSessions, source.journal, targetCursor); err != nil {
		return branchSnapshot{}, fmt.Errorf("bake historical ask answers: %w", err)
	}

	return branchSnapshot{
		sourceID:       source.ID,
		sourceFilePath: source.filePath,
		sourceTitle:    source.title,
		runtimeConfig:  runtimeConfig,
		items:          items,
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

// bakePendingNativeAsks materializes Native Ask resolutions from the source
// agent_session lane onto copied display records because agent_session records
// are intentionally omitted from branched journals.
func bakePendingNativeAsks(items []branchItem, agentProjection *sessionjournal.Projection, journal *conversationjournal.Journal, maxCursor conversationjournal.Cursor) error {
	displayByRecordID := make(map[string]int)
	effectiveAsk := make(map[int]*AskInteraction)
	effectiveStatus := make(map[int]string)

	for index := range items {
		item := &items[index]
		if item.dropped {
			continue
		}
		switch item.kind {
		case branchRecordDisplay:
			if item.display == nil {
				continue
			}
			if item.display.RecordID != "" {
				displayByRecordID[item.display.RecordID] = index
			}
			if item.display.Ask != nil {
				effectiveAsk[index] = cloneAskInteraction(item.display.Ask)
				effectiveStatus[index] = item.display.Status
			}
		case branchRecordDisplayPatch:
			if item.displayPatch == nil {
				continue
			}
			displayIndex, ok := displayByRecordID[item.displayPatch.TargetRecordID]
			if !ok {
				continue
			}
			if item.displayPatch.Status != nil {
				effectiveStatus[displayIndex] = *item.displayPatch.Status
			}
			if item.displayPatch.Ask != nil {
				effectiveAsk[displayIndex] = cloneAskInteraction(item.displayPatch.Ask)
			}
		}
	}

	var pendingDisplayIndexes []int
	var pendingEntries []HistoryEntry
	for index := range items {
		ask, ok := effectiveAsk[index]
		if !ok || ask == nil || ask.Status != AskPending {
			continue
		}
		pendingDisplayIndexes = append(pendingDisplayIndexes, index)
		pendingEntries = append(pendingEntries, HistoryEntry{
			ID:     items[index].display.ID,
			Role:   items[index].display.Role,
			Status: effectiveStatus[index],
			RunID:  items[index].display.RunID,
			Ask:    ask,
		})
	}
	if len(pendingEntries) == 0 {
		return nil
	}

	if err := applyJournalAskAnswersThrough(pendingEntries, agentProjection, journal, maxCursor); err != nil {
		return err
	}

	resolvedByRecordID := make(map[string]HistoryEntry, len(pendingDisplayIndexes))
	for i, displayIndex := range pendingDisplayIndexes {
		entry := pendingEntries[i]
		// An abandoned pre-branch Ask with no settlement must not render as an
		// actionable pending card inside a branched history.
		if entry.Ask != nil && entry.Ask.Status == AskPending {
			entry.Ask.Status = AskCancelled
			entry.Status = AskCancelled
		}
		display := items[displayIndex].display
		display.Status = entry.Status
		display.Ask = cloneAskInteraction(entry.Ask)
		if display.RecordID != "" {
			resolvedByRecordID[display.RecordID] = entry
		}
	}

	// Ensure no kept display_patch reverts a baked Ask back to pending.
	for index := range items {
		item := &items[index]
		if item.dropped || item.kind != branchRecordDisplayPatch || item.displayPatch == nil {
			continue
		}
		resolved, ok := resolvedByRecordID[item.displayPatch.TargetRecordID]
		if !ok {
			continue
		}
		if item.displayPatch.Status != nil && *item.displayPatch.Status == AskPending {
			status := resolved.Status
			item.displayPatch.Status = &status
		}
		if item.displayPatch.Ask != nil && item.displayPatch.Ask.Status == AskPending {
			item.displayPatch.Ask = cloneAskInteraction(resolved.Ask)
		}
	}
	return nil
}

func buildBranchedJournal(
	id, incarnationID, title string,
	now time.Time,
	runtimeConfig *conversationconfig.Config,
	items []branchItem,
) (json.RawMessage, [][]json.RawMessage, error) {
	header := sessionHeader{
		Type:          "session",
		Version:       journalFormatVersion,
		ID:            id,
		IncarnationID: incarnationID,
		Title:         title,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	var transactions [][]json.RawMessage
	if runtimeConfig != nil {
		cfg := runtimeConfig.Clone()
		if cfg.Engine().Kind == config.RuntimeNative {
			header.RuntimeConfig = &cfg
			header.RuntimeConfigRevision = 1
		} else {
			// Match createSessionWithRuntimeConfig: keep header vocabulary stable
			// and introduce external runtime snapshots via session_patch_v2.
			patchBody, err := json.Marshal(sessionPatchRecord{
				Type:                  historyTypeRuntimePatch,
				RuntimeConfig:         &cfg,
				RuntimeConfigRevision: 1,
				UpdatedAt:             now,
			})
			if err != nil {
				return nil, nil, err
			}
			transactions = append(transactions, []json.RawMessage{patchBody})
		}
	}
	headerPayload, err := json.Marshal(header)
	if err != nil {
		return nil, nil, err
	}

	var (
		contextRevision uint64
		currentCursor   conversationjournal.Cursor
		currentTx       []json.RawMessage
	)
	flushTx := func() {
		if len(currentTx) > 0 {
			transactions = append(transactions, currentTx)
			currentTx = nil
		}
	}

	for index := range items {
		item := &items[index]
		if item.dropped {
			continue
		}
		if item.sourceCursor != currentCursor {
			flushTx()
			currentCursor = item.sourceCursor
		}
		var (
			payload []byte
			err     error
		)
		switch item.kind {
		case branchRecordMessage, branchRecordContextMessage:
			rec := *item.message
			rec.MessageMetadata = sanitizeMessageMetadata(rec.MessageMetadata)
			rec.ResolveInterruptionID = ""
			contextRevision++
			rec.ContextRevision = contextRevision
			payload, err = json.Marshal(rec)
		case branchRecordContextBatch:
			batch := *item.contextBatch
			contextRevision += uint64(len(batch.Messages))
			batch.ContextRevision = contextRevision
			payload, err = json.Marshal(batch)
		case branchRecordClear:
			marker := *item.clear
			contextRevision++
			marker.ContextRevision = contextRevision
			payload, err = json.Marshal(marker)
		case branchRecordDisplay:
			payload, err = json.Marshal(item.display)
		case branchRecordDisplayPatch:
			payload, err = json.Marshal(item.displayPatch)
		case branchRecordExternal:
			payload, err = json.Marshal(item.external)
		default:
			return nil, nil, fmt.Errorf("unexpected branch record kind %d", item.kind)
		}
		if err != nil {
			return nil, nil, err
		}
		currentTx = append(currentTx, payload)
	}
	flushTx()

	return headerPayload, transactions, nil
}

func validateBranchedSession(ctx context.Context, sess *Session) error {
	if sess == nil || sess.projection == nil {
		return errors.New("branched session projection is unavailable")
	}
	if err := sess.projection.External.RequireIdle(); err != nil {
		return fmt.Errorf("branched session external state is not idle: %w", err)
	}
	canonicalMessages, err := sess.ReadCanonicalMessages(ctx)
	if err != nil {
		return fmt.Errorf("read branched canonical transcript: %w", err)
	}
	if err := agentcanonical.ValidateImportedTranscript(agentcanonical.CanonicalContextStateOrder(canonicalMessages)); err != nil {
		return fmt.Errorf("branched canonical transcript is invalid: %w", err)
	}
	return nil
}
