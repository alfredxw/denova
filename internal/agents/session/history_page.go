package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	agentcontext "denova/internal/agents/context"
	externaljournal "denova/internal/agents/runtime/external/journal"

	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	historyPageMaxBytes = 8 << 20
	historyPageMaxRows  = 512
)

// HistoryPage is a bounded chronological slice of the UI transcript.
type HistoryPage struct {
	Entries    []HistoryEntry
	NextBefore int
	HasMore    bool
	Total      int
}

// ReadHistoryPage returns one bounded chronological page of UI-visible entries
// in O(limit) tail-indexed time without materializing older history.
func (s *Session) ReadHistoryPage(ctx context.Context, before, limit int) (HistoryPage, error) {
	if s == nil {
		return HistoryPage{}, fmt.Errorf("session is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		return HistoryPage{}, fmt.Errorf("history page limit must be positive")
	}
	db, err := s.getDB()
	if err != nil {
		return HistoryPage{}, err
	}
	tx, err := db.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return HistoryPage{}, err
	}
	defer tx.Rollback()

	header, found, err := loadSessionHeader(ctx, tx, s.ID)
	if err != nil {
		return HistoryPage{}, err
	}
	if !found {
		return HistoryPage{}, fmt.Errorf("%w: %s", ErrStoredSessionNotFound, s.ID)
	}

	var total int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM session_entries WHERE session_id = ? AND is_visible = 1`, s.ID,
	).Scan(&total); err != nil {
		return HistoryPage{}, err
	}

	end := total
	if before >= 0 {
		end = min(before, total)
	}
	requestedStart := max(0, end-limit)
	if requestedStart == end {
		return HistoryPage{
			Entries:    []HistoryEntry{},
			NextBefore: requestedStart,
			HasMore:    requestedStart > 0,
			Total:      total,
		}, nil
	}

	// Fetch up to max(limit, historyPageMaxRows) visible rows ending at end so
	// we can expand backward to the enclosing user/clear turn boundary while
	// keeping every page bounded.
	maxRows := max(limit, historyPageMaxRows)
	candidateStart := max(0, end-maxRows)
	offsetFromTail := total - end
	wantCount := end - candidateStart

	extProj, err := loadExternalProjection(ctx, tx, s.ID, header.ClearAfterSeq)
	if err != nil {
		return HistoryPage{}, err
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT seq, kind, role, payload_json, overlay_json, created_at
		FROM session_entries
		WHERE session_id = ? AND is_visible = 1
		ORDER BY seq DESC
		LIMIT ? OFFSET ?
	`, s.ID, wantCount, offsetFromTail)
	if err != nil {
		return HistoryPage{}, err
	}
	defer rows.Close()

	type rawVisibleRow struct {
		seq         int64
		kind        string
		role        string
		payloadJSON string
		overlayJSON string
		createdAt   time.Time
	}
	descRows := make([]rawVisibleRow, 0, wantCount)
	for rows.Next() {
		var r rawVisibleRow
		var createdNS int64
		if err := rows.Scan(&r.seq, &r.kind, &r.role, &r.payloadJSON, &r.overlayJSON, &createdNS); err != nil {
			return HistoryPage{}, err
		}
		r.createdAt = time.Unix(0, createdNS).UTC()
		descRows = append(descRows, r)
	}
	if err := rows.Err(); err != nil {
		return HistoryPage{}, err
	}

	// Expand backward from requestedStart until the nearest enclosing turn
	// boundary (user message or clear marker), capped by maxRows.
	reqIdx := end - 1 - requestedStart
	if reqIdx >= 0 && reqIdx < len(descRows) {
		for i := reqIdx; i < len(descRows); i++ {
			if descRows[i].kind == entryKindClear || (descRows[i].kind == entryKindMessage && descRows[i].role == "user") {
				descRows = descRows[:i+1]
				break
			}
		}
	}

	// Decode from newest backward and enforce the 8 MiB per-page byte budget,
	// always keeping at least the newest single item whole.
	decodedDesc := make([]HistoryEntry, 0, len(descRows))
	totalBytes := 0
	for i := range descRows {
		r := descRows[i]
		entry, ok, err := decodeVisibleHistoryRow(r.kind, r.payloadJSON, r.overlayJSON, r.createdAt, &extProj)
		if err != nil {
			return HistoryPage{}, err
		}
		if !ok {
			continue
		}
		rowBytes := entryPageByteLen(entry)
		if len(decodedDesc) > 0 && totalBytes+rowBytes > historyPageMaxBytes {
			break
		}
		totalBytes += rowBytes
		decodedDesc = append(decodedDesc, entry)
	}
	actualStart := end - len(decodedDesc)

	// Reverse back into chronological order.
	entries := make([]HistoryEntry, len(decodedDesc))
	for i := range decodedDesc {
		entries[i] = decodedDesc[len(decodedDesc)-1-i]
	}

	if err := hydrateNativeAskAnswersQuery(ctx, tx, s.ID, entries); err != nil {
		return HistoryPage{}, err
	}
	entries = normalizeCompletedToolDisplayEntries(entries)

	return HistoryPage{
		Entries:    entries,
		NextBefore: actualStart,
		HasMore:    actualStart > 0,
		Total:      total,
	}, nil
}

func decodeVisibleHistoryRow(
	kind string,
	payloadJSON string,
	overlayJSON string,
	createdAt time.Time,
	extProj *externaljournal.Projection,
) (HistoryEntry, bool, error) {
	switch kind {
	case entryKindClear:
		var marker clearEntryPayload
		if err := json.Unmarshal([]byte(payloadJSON), &marker); err != nil {
			return HistoryEntry{}, false, err
		}
		if marker.CreatedAt.IsZero() {
			marker.CreatedAt = createdAt
		}
		return HistoryEntry{Type: historyTypeClear, CreatedAt: marker.CreatedAt}, true, nil

	case entryKindMessage:
		var rec messageEntryPayload
		if err := json.Unmarshal([]byte(payloadJSON), &rec); err != nil {
			return HistoryEntry{}, false, err
		}
		msg := rec.Message
		content := msg.Content
		if rec.DisplayContent != "" {
			content = rec.DisplayContent
		}
		canonical := isBranchableCanonicalAssistant(msg, rec.MessageMetadata)
		if canonical && isIncompleteExternalOutput(extProj, rec.RunID, rec.MessageID) {
			canonical = false
		}
		ts := rec.CreatedAt
		if ts.IsZero() {
			ts = createdAt
		}
		return HistoryEntry{
			Type:              historyTypeMessage,
			ID:                rec.MessageID,
			Canonical:         canonical,
			DisplayPhase:      rec.DisplayPhase,
			Role:              string(msg.Role),
			Content:           content,
			ReasoningContent:  msg.ReasoningContent,
			Attachments:       append([]agentschema.Attachment(nil), msg.Attachments...),
			Message:           &msg,
			CreatedAt:         ts,
			RunID:             rec.RunID,
			AgentKind:         rec.AgentKind,
			AgentName:         rec.AgentName,
			RootAgentName:     rec.RootAgentName,
			RunPath:           append([]string(nil), rec.RunPath...),
			SubAgent:          rec.SubAgent,
			SubAgentSessionID: rec.SubAgentSessionID,
			SubAgentType:      rec.SubAgentType,
			UserReferences:    append([]agentcontext.UserReference(nil), rec.UserReferences...),
			AgentCommandID:    rec.AgentCommandID,
			AgentOperationID:  rec.AgentOperationID,
			AgentCycle:        rec.AgentCycle,
			ContextRevision:   rec.ContextRevision,
		}, true, nil

	case entryKindDisplay:
		var display DisplayEvent
		if err := json.Unmarshal([]byte(payloadJSON), &display); err != nil {
			return HistoryEntry{}, false, err
		}
		return displayEventToHistoryEntry(display, createdAt), true, nil

	case entryKindExternal:
		var record externaljournal.Record
		if err := json.Unmarshal([]byte(payloadJSON), &record); err != nil {
			return HistoryEntry{}, false, err
		}
		switch record.Kind {
		case externaljournal.ToolStarted:
			event, err := externalStartedDisplay(record)
			if err != nil {
				return HistoryEntry{}, false, err
			}
			if event.Ask != nil && extProj != nil {
				if op := extProj.Operations[record.OperationID]; op != nil {
					event.Ask.AgentCommandID = op.CommandID
				}
			}
			if overlayJSON != "" {
				var finishedRec externaljournal.Record
				if err := json.Unmarshal([]byte(overlayJSON), &finishedRec); err != nil {
					return HistoryEntry{}, false, err
				}
				var finished externaljournal.FinishedTool
				if err := json.Unmarshal(finishedRec.Data, &finished); err != nil {
					return HistoryEntry{}, false, err
				}
				status, err := applyExternalFinished(event.Ask, finished, finishedRec)
				if err != nil {
					return HistoryEntry{}, false, err
				}
				event.Status, event.Result = status, finished.Result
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

func displayEventToHistoryEntry(display DisplayEvent, fallbackCreated time.Time) HistoryEntry {
	ts := display.CreatedAt
	if ts.IsZero() {
		ts = fallbackCreated
	}
	return HistoryEntry{
		Type:                     historyTypeMessage,
		ID:                       display.ID,
		DisplaySegmentID:         display.ID,
		DisplayPhase:             display.DisplayPhase,
		Phase:                    display.Phase,
		RuntimeManaged:           display.RuntimeManaged,
		AgentCycle:               display.AgentCycle,
		Role:                     display.Role,
		Content:                  display.Content,
		Name:                     display.Name,
		Args:                     display.Args,
		Status:                   display.Status,
		Result:                   display.Result,
		ToolPresentation:         cloneSessionToolPresentation(display.ToolPresentation),
		Illustration:             cloneChapterIllustration(display.Illustration),
		Ask:                      cloneAskInteraction(display.Ask),
		CreatedAt:                ts,
		RunID:                    display.RunID,
		AgentKind:                display.AgentKind,
		AgentName:                display.AgentName,
		RootAgentName:            display.RootAgentName,
		RunPath:                  append([]string(nil), display.RunPath...),
		SubAgent:                 display.SubAgent,
		SubAgentSessionID:        display.SubAgentSessionID,
		SubAgentType:             display.SubAgentType,
		PromptTokens:             display.PromptTokens,
		CachedPromptTokens:       display.CachedPromptTokens,
		CacheWritePromptTokens:   display.CacheWritePromptTokens,
		UncachedPromptTokens:     display.UncachedPromptTokens,
		CacheHitRate:             display.CacheHitRate,
		CompletionTokens:         display.CompletionTokens,
		ReasoningTokens:          display.ReasoningTokens,
		TotalTokens:              display.TotalTokens,
		ModelCalls:               display.ModelCalls,
		GeneratedBytes:           display.GeneratedBytes,
		UsageCalls:               cloneTokenUsageCalls(display.UsageCalls),
		RunStartedAt:             display.RunStartedAt,
		RunFinishedAt:            display.RunFinishedAt,
		DurationMS:               display.DurationMS,
		RunStatus:                display.RunStatus,
		TokensBefore:             display.TokensBefore,
		TokensAfter:              display.TokensAfter,
		ProjectedTokensBefore:    display.ProjectedTokensBefore,
		ProjectedTokensAfter:     display.ProjectedTokensAfter,
		ReservedCompletionTokens: display.ReservedCompletionTokens,
		ReservedToolResultTokens: display.ReservedToolResultTokens,
		ContextWindowTokens:      display.ContextWindowTokens,
		Threshold:                display.Threshold,
		TargetRatio:              display.TargetRatio,
		CompactionRevision:       display.CompactionRevision,
		SourceMessageCount:       display.SourceMessageCount,
		MessageCountBefore:       display.MessageCountBefore,
		MessageCountAfter:        display.MessageCountAfter,
		CompactionReason:         display.CompactionReason,
	}
}

// hydrateNativeAskAnswersQuery reconciles pending Ask cards against canonical
// Native Agent interaction responses when live display delivery stopped early.
func hydrateNativeAskAnswersQuery(ctx context.Context, q sqlQuerier, sessionID string, entries []HistoryEntry) error {
	pending := make(map[string][]int)
	for index, entry := range entries {
		if entry.Ask != nil && entry.Ask.Status == AskPending {
			pending[entry.Ask.ID] = append(pending[entry.Ask.ID], index)
		}
	}
	if len(pending) == 0 {
		return nil
	}

	rows, err := q.QueryContext(ctx, `SELECT canonical_key FROM agent_sessions WHERE session_id = ? AND is_child = 0`, sessionID)
	if err != nil {
		return err
	}
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return err
		}
		keys = append(keys, key)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(keys) == 0 {
		return err
	}

	resolved := make(map[string]agentinteraction.InteractionResolution)
	finished := make(map[string]bool)
	for _, key := range keys {
		idx, err := loadOrRebuildRecoveryIndex(ctx, q, key)
		if err != nil {
			return err
		}
		for id, interaction := range idx.Interactions {
			if len(pending[id]) == 0 || interaction.Response == 0 {
				continue
			}
			var dataJSON string
			err := q.QueryRowContext(ctx, `
				SELECT data_json FROM agent_log_records WHERE canonical_key = ? AND revision = ?
			`, key, int64(interaction.Response)).Scan(&dataJSON)
			if err != nil {
				return err
			}
			var response struct {
				State      string                                 `json:"state"`
				Resolution agentinteraction.InteractionResolution `json:"resolution"`
			}
			if err := json.Unmarshal([]byte(dataJSON), &response); err != nil {
				return fmt.Errorf("decode Agent interaction answer: %w", err)
			}
			if response.State == "answered" {
				resolved[id] = response.Resolution
			}
		}
		for id, run := range idx.Runs {
			if run.Settlement != 0 {
				finished[id] = true
			}
		}
	}

	for id, indexes := range pending {
		for _, index := range indexes {
			entry := &entries[index]
			ask := entry.Ask
			resolution, answered := resolved[id]
			if !answered {
				if finished[ask.AgentOperationID] || finished[entry.RunID] {
					ask.Status, entry.Status = AskCancelled, AskCancelled
				}
				continue
			}
			ask.Status = AskAnswered
			if resolution.Cancelled {
				ask.Status = AskCancelled
			}
			entry.Status = ask.Status
			for _, answer := range resolution.Answers {
				value := AskAnswerResult{QuestionID: answer.QuestionID, CustomInput: answer.Text}
				for _, question := range ask.Questions {
					if question.ID != answer.QuestionID {
						continue
					}
					value.Question = question.Question
					for _, selected := range answer.Values {
						for _, option := range question.Options {
							if option.ID == selected {
								value.SelectedOptions = append(value.SelectedOptions, AskSelectedOption{ID: selected, Label: option.Label})
							}
						}
					}
				}
				ask.Answers = append(ask.Answers, value)
			}
		}
	}
	return nil
}

func isBranchableCanonicalAssistant(message agentschema.Message, metadata MessageMetadata) bool {
	return message.Role == agentschema.Assistant &&
		!metadata.SubAgent &&
		!metadata.ContextOnly &&
		len(message.ToolCalls) == 0 &&
		(message.Content != "" || message.ReasoningContent != "")
}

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

func entryPageByteLen(e HistoryEntry) int {
	n := len(e.Content) + len(e.Args) + len(e.Result)
	if e.Message != nil && e.Message.Content != e.Content {
		n += len(e.Message.Content)
	}
	return n
}
