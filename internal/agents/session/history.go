package session

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	externaljournal "denova/internal/agents/runtime/external/journal"

	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	historyPageMaxBytes = 8 << 20
	historyPageMaxRows  = 512
)

type (
	HistoryPage struct {
		Entries    []HistoryEntry
		NextBefore int
		HasMore    bool
		Total      int
	}
	askSlot struct {
		runID  string
		status *string
		ask    *AskInteraction
	}
	externalOpMeta struct {
		commandID   string
		status      externaljournal.Status
		acceptedSeq int64
	}
)

func (s *Session) ReadHistoryPage(ctx context.Context, before, limit int) (HistoryPage, error) {
	ctx = cmp.Or(ctx, context.Background())
	if limit <= 0 {
		return HistoryPage{}, fmt.Errorf("history page limit must be positive")
	}
	var page HistoryPage
	return page, s.withReadTx(ctx, func(db *sessionDB, tx *sql.Tx, header sessionHeaderRow) error {
		total, _, err := queryScalar[int](ctx, tx, `SELECT COUNT(*) FROM session_entries WHERE session_id = ? AND is_visible = 1`, s.ID)
		if err != nil {
			return err
		}
		end := total
		if before >= 0 {
			end = min(before, total)
		}
		requestedStart := max(0, end-limit)
		if requestedStart == end {
			page = HistoryPage{Entries: []HistoryEntry{}, NextBefore: requestedStart, HasMore: requestedStart > 0, Total: total}
			return nil
		}
		type metaRow struct {
			seq        int64
			kind, role string
		}
		candidateStart := max(0, end-max(limit, historyPageMaxRows))
		metaRows := make([]metaRow, 0, end-candidateStart)
		if err := eachRow(ctx, tx, `SELECT seq, kind, role FROM session_entries WHERE session_id = ? AND is_visible = 1 ORDER BY seq DESC LIMIT ? OFFSET ?`,
			[]any{s.ID, end - candidateStart, total - end}, func(rows *sql.Rows) error {
				var m metaRow
				if err := rows.Scan(&m.seq, &m.kind, &m.role); err != nil {
					return err
				}
				metaRows = append(metaRows, m)
				return nil
			}); err != nil {
			return err
		}
		for i := end - 1 - requestedStart; i >= 0 && i < len(metaRows); i++ {
			if metaRows[i].kind == entryKindClear || (metaRows[i].kind == entryKindMessage && metaRows[i].role == "user") {
				metaRows = metaRows[:i+1]
				break
			}
		}
		type rawVisibleRow struct {
			seq                                  int64
			kind, role, payloadJSON, overlayJSON string
			createdAt                            time.Time
		}
		descRows := make([]rawVisibleRow, 0, len(metaRows))
		var startedSeqs []int64
		var opIDs []string
		seenOpID := make(map[string]struct{})
		addOpID := func(id string) {
			if id == "" {
				return
			}
			if _, ok := seenOpID[id]; !ok {
				seenOpID[id] = struct{}{}
				opIDs = append(opIDs, id)
			}
		}
		if len(metaRows) > 0 {
			endSeq, startSeq := metaRows[0].seq, metaRows[len(metaRows)-1].seq
			if err := eachRow(ctx, tx, `SELECT seq, kind, role, run_id, operation_id, payload_json, overlay_json, created_at FROM session_entries WHERE session_id = ? AND is_visible = 1 AND seq >= ? AND seq <= ? ORDER BY seq DESC`,
				[]any{s.ID, startSeq, endSeq}, func(rows *sql.Rows) error {
					var r rawVisibleRow
					var runID, operationID string
					var createdNS int64
					if err := rows.Scan(&r.seq, &r.kind, &r.role, &runID, &operationID, &r.payloadJSON, &r.overlayJSON, &createdNS); err != nil {
						return err
					}
					r.createdAt = time.Unix(0, createdNS).UTC()
					if r.kind == entryKindMessage {
						addOpID(runID)
					} else if r.kind == entryKindExternal {
						addOpID(operationID)
						if r.role == string(externaljournal.ToolStarted) {
							startedSeqs = append(startedSeqs, r.seq)
						}
					}
					descRows = append(descRows, r)
					return nil
				}); err != nil {
				return err
			}
		}
		var extOps map[string]externalOpMeta
		if len(opIDs) > 0 {
			extOps, err = loadExternalOpMetaByIDsQuery(ctx, tx, s.ID, opIDs)
			if err != nil {
				return err
			}
		}
		var finishedPayloads map[int64]string
		if len(startedSeqs) > 0 {
			finishedPayloads, err = loadExternalFinishedPayloadsQuery(ctx, tx, s.ID, startedSeqs)
			if err != nil {
				return err
			}
		}
		entries, totalBytes := make([]HistoryEntry, 0, len(descRows)), 0
		for _, r := range descRows {
			finishedPayload := finishedPayloads[r.seq]
			if finishedPayload == "" {
				finishedPayload = r.overlayJSON
			}
			entry, ok, err := decodeVisibleHistoryRow(r.kind, r.payloadJSON, finishedPayload, r.createdAt, extOps, header.ClearAfterSeq)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			rowBytes := len(entry.Content) + len(entry.Args) + len(entry.Result)
			if entry.Message != nil && entry.Message.Content != entry.Content {
				rowBytes += len(entry.Message.Content)
			}
			if len(entries) > 0 && totalBytes+rowBytes > historyPageMaxBytes {
				break
			}
			totalBytes, entries = totalBytes+rowBytes, append(entries, entry)
		}
		actualStart := end - len(entries)
		slices.Reverse(entries)
		var askSlots []askSlot
		pendingByRun := make(map[string][]int)
		for i := range entries {
			e := &entries[i]
			if e.Ask != nil && e.Ask.Status == AskPending {
				askSlots = append(askSlots, askSlot{e.RunID, &e.Status, e.Ask})
			}
			if strings.TrimSpace(e.RunID) == "" {
				continue
			}
			if e.Role == "tool_call" && e.Status == "running" {
				pendingByRun[e.RunID] = append(pendingByRun[e.RunID], i)
			} else if e.Role == "token_usage" {
				for _, idx := range pendingByRun[e.RunID] {
					entries[idx].Status = "success"
				}
				delete(pendingByRun, e.RunID)
			}
		}
		if err := hydrateNativeAskSlotsQuery(ctx, db, tx, s.ID, askSlots); err != nil {
			return err
		}
		page = HistoryPage{Entries: entries, NextBefore: actualStart, HasMore: actualStart > 0, Total: total}
		return nil
	})
}

func loadExternalOpMetaQuery(ctx context.Context, q sqlQuerier, sessionID string) (map[string]externalOpMeta, error) {
	var ops map[string]externalOpMeta
	return ops, eachRow(ctx, q, `SELECT operation_id, command_id, status, accepted_seq FROM external_operations WHERE session_id = ?`,
		[]any{sessionID}, func(rows *sql.Rows) error {
			var opID, cmdID, status string
			var acceptedSeq int64
			if err := rows.Scan(&opID, &cmdID, &status, &acceptedSeq); err != nil {
				return err
			}
			if ops == nil {
				ops = make(map[string]externalOpMeta)
			}
			ops[opID] = externalOpMeta{commandID: cmdID, status: externaljournal.Status(status), acceptedSeq: acceptedSeq}
			return nil
		})
}

func loadExternalOpMetaByIDsQuery(ctx context.Context, q sqlQuerier, sessionID string, opIDs []string) (map[string]externalOpMeta, error) {
	if len(opIDs) == 0 {
		return nil, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(opIDs)), ",")
	args := make([]any, 0, len(opIDs)+1)
	args = append(args, sessionID)
	for _, id := range opIDs {
		args = append(args, id)
	}
	var ops map[string]externalOpMeta
	return ops, eachRow(ctx, q, `SELECT operation_id, command_id, status, accepted_seq FROM external_operations WHERE session_id = ? AND operation_id IN (`+placeholders+`)`,
		args, func(rows *sql.Rows) error {
			var opID, cmdID, status string
			var acceptedSeq int64
			if err := rows.Scan(&opID, &cmdID, &status, &acceptedSeq); err != nil {
				return err
			}
			if ops == nil {
				ops = make(map[string]externalOpMeta, len(opIDs))
			}
			ops[opID] = externalOpMeta{commandID: cmdID, status: externaljournal.Status(status), acceptedSeq: acceptedSeq}
			return nil
		})
}

func loadExternalFinishedPayloadsQuery(ctx context.Context, q sqlQuerier, sessionID string, startedSeqs []int64) (map[int64]string, error) {
	if len(startedSeqs) == 0 {
		return nil, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(startedSeqs)), ",")
	args := make([]any, 0, len(startedSeqs)+1)
	args = append(args, sessionID)
	for _, seq := range startedSeqs {
		args = append(args, seq)
	}
	var payloads map[int64]string
	return payloads, eachRow(ctx, q,
		`SELECT t.started_seq, e.payload_json FROM external_operation_tools t JOIN session_entries e ON e.seq = t.finished_seq WHERE t.session_id = ? AND t.finished_seq > 0 AND t.started_seq IN (`+placeholders+`)`,
		args, func(rows *sql.Rows) error {
			var startedSeq int64
			var payload string
			if err := rows.Scan(&startedSeq, &payload); err != nil {
				return err
			}
			if payloads == nil {
				payloads = make(map[int64]string, len(startedSeqs))
			}
			payloads[startedSeq] = payload
			return nil
		})
}

func decodeVisibleHistoryRow(kind, payloadJSON, finishedPayload string, createdAt time.Time, extOps map[string]externalOpMeta, clearAfterSeq int64) (HistoryEntry, bool, error) {
	switch kind {
	case entryKindClear:
		marker, err := decodeJSONString[clearEntryPayload](payloadJSON)
		return HistoryEntry{Type: entryKindClear, CreatedAt: nonZeroTime(marker.CreatedAt, createdAt)}, err == nil, err
	case entryKindMessage:
		rec, err := decodeJSONString[messageEntryPayload](payloadJSON)
		if err != nil {
			return HistoryEntry{}, false, err
		}
		msg := rec.Message
		return HistoryEntry{
			Type: entryKindMessage, ID: rec.MessageID,
			Canonical:    isBranchableCanonicalAssistant(msg, rec.MessageMetadata) && !isIncompleteExternalOutput(extOps, clearAfterSeq, rec.RunID, rec.MessageID),
			DisplayPhase: rec.DisplayPhase, Role: string(msg.Role), Content: cmp.Or(rec.DisplayContent, msg.Content), ReasoningContent: msg.ReasoningContent,
			Attachments: slices.Clone(msg.Attachments), Message: &msg, CreatedAt: nonZeroTime(rec.CreatedAt, createdAt),
			RunID: rec.RunID, AgentKind: rec.AgentKind, AgentName: rec.AgentName, RootAgentName: rec.RootAgentName,
			RunPath: slices.Clone(rec.RunPath), SubAgent: rec.SubAgent, SubAgentSessionID: rec.SubAgentSessionID,
			SubAgentType: rec.SubAgentType, UserReferences: slices.Clone(rec.UserReferences),
			AgentCommandID: rec.AgentCommandID, AgentOperationID: rec.AgentOperationID, AgentCycle: rec.AgentCycle, ContextRevision: rec.ContextRevision,
		}, true, nil
	case entryKindDisplay:
		entry, err := decodeJSONString[HistoryEntry](payloadJSON)
		entry.Type, entry.DisplaySegmentID, entry.CreatedAt = entryKindMessage, entry.ID, nonZeroTime(entry.CreatedAt, createdAt)
		return entry, err == nil, err
	case entryKindExternal:
		record, err := decodeJSONString[externaljournal.Record](payloadJSON)
		if err != nil {
			return HistoryEntry{}, false, err
		}
		switch record.Kind {
		case externaljournal.ToolStarted:
			event, err := externalStartedDisplay(record)
			if err != nil {
				return HistoryEntry{}, false, err
			}
			if event.Ask != nil {
				if op, ok := extOps[record.OperationID]; ok {
					event.Ask.AgentCommandID = op.commandID
				}
			}
			if finishedPayload != "" {
				finishedRec, err := decodeJSONString[externaljournal.Record](finishedPayload)
				if err != nil {
					return HistoryEntry{}, false, err
				}
				finished, err := decodeJSON[externaljournal.FinishedTool](finishedRec.Data)
				if err != nil {
					return HistoryEntry{}, false, err
				}
				if event.Status, err = applyExternalFinished(event.Ask, finished, finishedRec); err != nil {
					return HistoryEntry{}, false, err
				}
				event.Result = finished.Result
			}
			return displayEventToHistoryEntry(event, createdAt), true, nil
		case externaljournal.OperationClosed:
			event, err := ExternalUsageDisplay(record)
			if err != nil || event == nil {
				return HistoryEntry{}, false, err
			}
			return displayEventToHistoryEntry(*event, createdAt), true, nil
		}
	}
	return HistoryEntry{}, false, nil
}

func displayEventToHistoryEntry(d DisplayEvent, fallbackCreated time.Time) HistoryEntry {
	return HistoryEntry{
		Type:                   entryKindMessage,
		ID:                     d.ID,
		DisplaySegmentID:       d.ID,
		DisplayPhase:           d.DisplayPhase,
		Phase:                  d.Phase,
		RuntimeManaged:         d.RuntimeManaged,
		Role:                   d.Role,
		Content:                d.Content,
		Name:                   d.Name,
		Args:                   d.Args,
		Status:                 d.Status,
		Result:                 d.Result,
		ToolPresentation:       d.ToolPresentation,
		Illustration:           d.Illustration,
		Ask:                    d.Ask,
		CreatedAt:              nonZeroTime(d.CreatedAt, fallbackCreated),
		RunID:                  d.RunID,
		AgentKind:              d.AgentKind,
		AgentName:              d.AgentName,
		RootAgentName:          d.RootAgentName,
		RunPath:                slices.Clone(d.RunPath),
		SubAgent:               d.SubAgent,
		SubAgentSessionID:      d.SubAgentSessionID,
		SubAgentType:           d.SubAgentType,
		PromptTokens:           d.PromptTokens,
		CachedPromptTokens:     d.CachedPromptTokens,
		CacheWritePromptTokens: d.CacheWritePromptTokens,
		UncachedPromptTokens:   d.UncachedPromptTokens,
		CacheHitRate:           d.CacheHitRate,
		CompletionTokens:       d.CompletionTokens,
		ReasoningTokens:        d.ReasoningTokens,
		TotalTokens:            d.TotalTokens,
		ModelCalls:             d.ModelCalls,
		GeneratedBytes:         d.GeneratedBytes,
		UsageCalls:             slices.Clone(d.UsageCalls),
		RunStartedAt:           d.RunStartedAt,
		RunFinishedAt:          d.RunFinishedAt,
		DurationMS:             d.DurationMS,
		RunStatus:              d.RunStatus,
		compactionFields:       d.compactionFields,
		AgentCycle:             d.AgentCycle,
	}
}
func hydrateNativeAskSlotsQuery(ctx context.Context, db *sessionDB, q sqlQuerier, sessionID string, slots []askSlot) error {
	if len(slots) == 0 {
		return nil
	}
	pending := make(map[string][]askSlot)
	for _, s := range slots {
		pending[s.ask.ID] = append(pending[s.ask.ID], s)
	}
	keys, err := queryStrings(ctx, q, `SELECT canonical_key FROM agent_sessions WHERE session_id = ? AND is_child = 0`, sessionID)
	if err != nil || len(keys) == 0 {
		return err
	}
	resolved, finished := make(map[string]agentinteraction.InteractionResolution), make(map[string]bool)
	for _, key := range keys {
		idx, err := loadOrRebuildRecoveryIndexCached(ctx, db, q, key)
		if err != nil {
			return err
		}
		for id, interaction := range idx.Interactions {
			if len(pending[id]) == 0 || interaction.Response == 0 {
				continue
			}
			dataJSON, found, err := queryScalar[string](ctx, q, `SELECT data_json FROM agent_log_records WHERE canonical_key = ? AND revision = ?`, key, int64(interaction.Response))
			if err != nil || !found {
				return err
			}
			resp, err := decodeJSONString[struct {
				State      string                                 `json:"state"`
				Resolution agentinteraction.InteractionResolution `json:"resolution"`
			}](dataJSON)
			if err != nil {
				return fmt.Errorf("decode Agent interaction answer: %w", err)
			}
			if resp.State == "answered" {
				resolved[id] = resp.Resolution
			}
		}
		for id, run := range idx.Runs {
			if run.Settlement != 0 {
				finished[id] = true
			}
		}
	}
	for id, group := range pending {
		res, answered := resolved[id]
		for _, s := range group {
			if !answered {
				if finished[s.ask.AgentOperationID] || finished[s.runID] {
					s.ask.Status, *s.status = AskCancelled, AskCancelled
				}
				continue
			}
			s.ask.Status = AskAnswered
			if res.Cancelled {
				s.ask.Status = AskCancelled
			}
			*s.status = s.ask.Status
			for _, ans := range res.Answers {
				val := AskAnswerResult{QuestionID: ans.QuestionID, CustomInput: ans.Text}
				if qi := slices.IndexFunc(s.ask.Questions, func(q AskQuestion) bool { return q.ID == ans.QuestionID }); qi >= 0 {
					q := s.ask.Questions[qi]
					val.Question = q.Question
					for _, opt := range q.Options {
						if slices.Contains(ans.Values, opt.ID) {
							val.SelectedOptions = append(val.SelectedOptions, AskSelectedOption{ID: opt.ID, Label: opt.Label})
						}
					}
				}
				s.ask.Answers = append(s.ask.Answers, val)
			}
		}
	}
	return nil
}

func isBranchableCanonicalAssistant(msg agentschema.Message, meta MessageMetadata) bool {
	return msg.Role == agentschema.Assistant && !meta.SubAgent && !meta.ContextOnly && len(msg.ToolCalls) == 0 && (msg.Content != "" || msg.ReasoningContent != "")
}
func isIncompleteExternalOutput(extOps map[string]externalOpMeta, clearAfterSeq int64, runID, messageID string) bool {
	if runID == "" || messageID == "" {
		return false
	}
	op, ok := extOps[runID]
	return ok && op.acceptedSeq > clearAfterSeq && op.status != externaljournal.Completed && messageID == runID+"-output"
}
func IsTranscriptMessage(entry HistoryEntry) bool {
	return entry.Type == "message" && !entry.SubAgent && entry.Status != "discarded" && (entry.Content != "" || len(entry.Attachments) > 0) && (entry.Role == "user" || entry.Role == "assistant")
}

func (s *Store) SearchHistoryContent(ctx context.Context, id, query string) (string, error) {
	if err := validateSessionID(id); err != nil {
		return "", err
	}
	if ctx = cmp.Or(ctx, context.Background()); ctx.Err() != nil {
		return "", ctx.Err()
	}
	if query = strings.ToLower(query); query == "" {
		return "", nil
	}
	db, err := s.ensureDB()
	if err != nil {
		return "", err
	}
	if _, exists, err := queryScalar[int](ctx, db.reader, `SELECT 1 FROM sessions WHERE id = ?`, id); err != nil || !exists {
		return "", cmp.Or(err, os.ErrNotExist)
	}
	sqlText, args := `SELECT search_text FROM session_entries WHERE session_id = ? AND is_visible = 1 AND search_text != '' ORDER BY seq DESC`, []any{id}
	if !strings.ContainsFunc(query, func(r rune) bool {
		return r > unicode.MaxASCII && (unicode.IsLower(r) || unicode.IsUpper(r) || unicode.IsTitle(r))
	}) {
		sqlText, args = `SELECT search_text FROM session_entries WHERE session_id = ? AND is_visible = 1 AND search_text != '' AND instr(lower(search_text), ?) > 0 ORDER BY seq DESC LIMIT 1`, []any{id, query}
	}
	var found string
	return found, eachRow(ctx, db.reader, sqlText, args, func(rows *sql.Rows) error {
		var text string
		if err := cmp.Or(ctx.Err(), rows.Scan(&text)); err != nil {
			return err
		}
		if found = transcriptExcerpt(text, query); found != "" {
			return errStopScan
		}
		return nil
	})
}

func transcriptExcerpt(text, query string) string {
	lower := strings.ToLower(text)
	match := strings.Index(lower, query)
	if match < 0 {
		return ""
	}
	runes, pos := []rune(text), utf8.RuneCountInString(lower[:match])
	start, end := max(0, pos-8), min(len(runes), pos+utf8.RuneCountInString(query)+80)
	excerpt := string(runes[start:end])
	if start > 0 {
		excerpt = "…" + excerpt
	}
	if end < len(runes) {
		excerpt += "…"
	}
	return excerpt
}

func (s *Session) ExportHistoryJSONL(ctx context.Context, destination io.Writer) error {
	if destination == nil {
		return fmt.Errorf("session export destination is nil")
	}
	ctx = cmp.Or(ctx, context.Background())
	db, h, err := s.withReadHeader(ctx)
	if err != nil {
		return err
	}
	headerLine, err := encodeJSONString(struct {
		Type                  string `json:"type"`
		Version               int    `json:"version"`
		ID                    string `json:"id"`
		Title                 string `json:"title,omitempty"`
		ParentSessionID       string `json:"parent_session_id,omitempty"`
		BranchEntryID         string `json:"branch_entry_id,omitempty"`
		CreatedAt             string `json:"created_at"`
		UpdatedAt             string `json:"updated_at"`
		RuntimeConfigRevision uint64 `json:"runtime_config_revision,omitempty"`
	}{
		"session", 4, h.ID, h.Title, h.ParentSessionID, h.BranchEntryID,
		h.CreatedAt.Format(time.RFC3339Nano), h.UpdatedAt.Format(time.RFC3339Nano), h.RuntimeConfigRevision,
	})
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(destination, headerLine); err != nil {
		return err
	}
	return eachRow(ctx, db.reader, `SELECT payload_json FROM session_entries WHERE session_id = ? ORDER BY seq ASC`, []any{s.ID}, func(rows *sql.Rows) error {
		var payload string
		if err := cmp.Or(ctx.Err(), rows.Scan(&payload)); err != nil {
			return err
		}
		_, err := fmt.Fprintln(destination, payload)
		return err
	})
}
