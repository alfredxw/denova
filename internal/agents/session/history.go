package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	agentcontext "denova/internal/agents/context"
	externaljournal "denova/internal/agents/runtime/external/journal"

	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	historyPageMaxBytes    = 8 << 20
	historyPageMaxRows     = 512
	sessionExportBatchSize = 256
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
	ctx = defaultContext(ctx)
	if limit <= 0 {
		return HistoryPage{}, fmt.Errorf("history page limit must be positive")
	}
	var page HistoryPage
	err := s.withReadTx(ctx, func(_ *sessionDB, tx *sql.Tx, header sessionHeaderRow) error {
		var total int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM session_entries WHERE session_id = ? AND is_visible = 1`, s.ID).Scan(&total); err != nil {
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
		candidateStart := max(0, end-max(limit, historyPageMaxRows))
		extProj, err := loadExternalProjection(ctx, tx, s.ID, header.ClearAfterSeq)
		if err != nil {
			return err
		}
		type rawVisibleRow struct {
			seq                                  int64
			kind, role, payloadJSON, overlayJSON string
			createdAt                            time.Time
		}
		descRows := make([]rawVisibleRow, 0, end-candidateStart)
		if err := eachRow(ctx, tx, `
			SELECT seq, kind, role, payload_json, overlay_json, created_at FROM session_entries
			WHERE session_id = ? AND is_visible = 1 ORDER BY seq DESC LIMIT ? OFFSET ?
		`, []any{s.ID, end - candidateStart, total - end}, func(rows *sql.Rows) error {
			var r rawVisibleRow
			var createdNS int64
			if err := rows.Scan(&r.seq, &r.kind, &r.role, &r.payloadJSON, &r.overlayJSON, &createdNS); err != nil {
				return err
			}
			r.createdAt = time.Unix(0, createdNS).UTC()
			descRows = append(descRows, r)
			return nil
		}); err != nil {
			return err
		}
		if reqIdx := end - 1 - requestedStart; reqIdx >= 0 && reqIdx < len(descRows) {
			for i := reqIdx; i < len(descRows); i++ {
				if descRows[i].kind == entryKindClear || (descRows[i].kind == entryKindMessage && descRows[i].role == "user") {
					descRows = descRows[:i+1]
					break
				}
			}
		}
		decodedDesc, totalBytes := make([]HistoryEntry, 0, len(descRows)), 0
		for _, r := range descRows {
			entry, ok, err := decodeVisibleHistoryRow(r.kind, r.payloadJSON, r.overlayJSON, r.createdAt, &extProj)
			if err != nil {
				return err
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
		entries := make([]HistoryEntry, len(decodedDesc))
		for i := range decodedDesc {
			entries[i] = decodedDesc[len(decodedDesc)-1-i]
		}
		if err := hydrateNativeAskAnswersQuery(ctx, tx, s.ID, entries); err != nil {
			return err
		}
		page = HistoryPage{Entries: normalizeCompletedToolDisplayEntries(entries), NextBefore: actualStart, HasMore: actualStart > 0, Total: total}
		return nil
	})
	return page, err
}

func decodeVisibleHistoryRow(kind, payloadJSON, overlayJSON string, createdAt time.Time, extProj *externaljournal.Projection) (HistoryEntry, bool, error) {
	switch kind {
	case entryKindClear:
		var marker clearEntryPayload
		if err := json.Unmarshal([]byte(payloadJSON), &marker); err != nil {
			return HistoryEntry{}, false, err
		}
		return HistoryEntry{Type: historyTypeClear, CreatedAt: nonZeroTime(marker.CreatedAt, createdAt)}, true, nil

	case entryKindMessage:
		var rec messageEntryPayload
		if err := json.Unmarshal([]byte(payloadJSON), &rec); err != nil {
			return HistoryEntry{}, false, err
		}
		msg, content := rec.Message, rec.Message.Content
		if rec.DisplayContent != "" {
			content = rec.DisplayContent
		}
		canonical := isBranchableCanonicalAssistant(msg, rec.MessageMetadata) && !isIncompleteExternalOutput(extProj, rec.RunID, rec.MessageID)
		return HistoryEntry{
			Type: historyTypeMessage, ID: rec.MessageID, Canonical: canonical, DisplayPhase: rec.DisplayPhase,
			Role: string(msg.Role), Content: content, ReasoningContent: msg.ReasoningContent,
			Attachments: append([]agentschema.Attachment(nil), msg.Attachments...), Message: &msg, CreatedAt: nonZeroTime(rec.CreatedAt, createdAt),
			RunID: rec.RunID, AgentKind: rec.AgentKind, AgentName: rec.AgentName, RootAgentName: rec.RootAgentName,
			RunPath: append([]string(nil), rec.RunPath...), SubAgent: rec.SubAgent, SubAgentSessionID: rec.SubAgentSessionID,
			SubAgentType: rec.SubAgentType, UserReferences: append([]agentcontext.UserReference(nil), rec.UserReferences...),
			AgentCommandID: rec.AgentCommandID, AgentOperationID: rec.AgentOperationID, AgentCycle: rec.AgentCycle, ContextRevision: rec.ContextRevision,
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
				var finished externaljournal.FinishedTool
				if err := json.Unmarshal([]byte(overlayJSON), &finishedRec); err != nil {
					return HistoryEntry{}, false, err
				}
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

func displayEventToHistoryEntry(d DisplayEvent, fallbackCreated time.Time) HistoryEntry {
	return HistoryEntry{
		Type: historyTypeMessage, ID: d.ID, DisplaySegmentID: d.ID, DisplayPhase: d.DisplayPhase,
		Phase: d.Phase, RuntimeManaged: d.RuntimeManaged, AgentCycle: d.AgentCycle,
		Role: d.Role, Content: d.Content, Name: d.Name, Args: d.Args, Status: d.Status, Result: d.Result,
		ToolPresentation: clonePtrVal(d.ToolPresentation), Illustration: clonePtrVal(d.Illustration), Ask: cloneAskInteraction(d.Ask), CreatedAt: nonZeroTime(d.CreatedAt, fallbackCreated),
		RunID: d.RunID, AgentKind: d.AgentKind, AgentName: d.AgentName, RootAgentName: d.RootAgentName,
		RunPath: append([]string(nil), d.RunPath...), SubAgent: d.SubAgent, SubAgentSessionID: d.SubAgentSessionID, SubAgentType: d.SubAgentType,
		PromptTokens: d.PromptTokens, CachedPromptTokens: d.CachedPromptTokens, CacheWritePromptTokens: d.CacheWritePromptTokens,
		UncachedPromptTokens: d.UncachedPromptTokens, CacheHitRate: d.CacheHitRate, CompletionTokens: d.CompletionTokens,
		ReasoningTokens: d.ReasoningTokens, TotalTokens: d.TotalTokens, ModelCalls: d.ModelCalls, GeneratedBytes: d.GeneratedBytes,
		UsageCalls: cloneTokenUsageCalls(d.UsageCalls), RunStartedAt: d.RunStartedAt, RunFinishedAt: d.RunFinishedAt,
		DurationMS: d.DurationMS, RunStatus: d.RunStatus, TokensBefore: d.TokensBefore, TokensAfter: d.TokensAfter,
		ProjectedTokensBefore: d.ProjectedTokensBefore, ProjectedTokensAfter: d.ProjectedTokensAfter,
		ReservedCompletionTokens: d.ReservedCompletionTokens, ReservedToolResultTokens: d.ReservedToolResultTokens,
		ContextWindowTokens: d.ContextWindowTokens, Threshold: d.Threshold, TargetRatio: d.TargetRatio,
		CompactionRevision: d.CompactionRevision, SourceMessageCount: d.SourceMessageCount,
		MessageCountBefore: d.MessageCountBefore, MessageCountAfter: d.MessageCountAfter, CompactionReason: d.CompactionReason,
	}
}

func hydrateNativeAskAnswersQuery(ctx context.Context, q sqlQuerier, sessionID string, entries []HistoryEntry) error {
	pending := make(map[string][]int)
	for i, entry := range entries {
		if entry.Ask != nil && entry.Ask.Status == AskPending {
			pending[entry.Ask.ID] = append(pending[entry.Ask.ID], i)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	var keys []string
	if err := eachRow(ctx, q, `SELECT canonical_key FROM agent_sessions WHERE session_id = ? AND is_child = 0`, []any{sessionID}, func(rows *sql.Rows) error {
		var key string
		if err := rows.Scan(&key); err != nil {
			return err
		}
		keys = append(keys, key)
		return nil
	}); err != nil || len(keys) == 0 {
		return err
	}
	resolved, finished := make(map[string]agentinteraction.InteractionResolution), make(map[string]bool)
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
			if err := q.QueryRowContext(ctx, `SELECT data_json FROM agent_log_records WHERE canonical_key = ? AND revision = ?`,
				key, int64(interaction.Response)).Scan(&dataJSON); err != nil {
				return err
			}
			var resp struct {
				State      string                                 `json:"state"`
				Resolution agentinteraction.InteractionResolution `json:"resolution"`
			}
			if err := json.Unmarshal([]byte(dataJSON), &resp); err != nil {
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
				for _, q := range ask.Questions {
					if q.ID != answer.QuestionID {
						continue
					}
					value.Question = q.Question
					for _, selected := range answer.Values {
						for _, opt := range q.Options {
							if opt.ID == selected {
								value.SelectedOptions = append(value.SelectedOptions, AskSelectedOption{ID: selected, Label: opt.Label})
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

func isBranchableCanonicalAssistant(msg agentschema.Message, meta MessageMetadata) bool {
	return msg.Role == agentschema.Assistant && !meta.SubAgent && !meta.ContextOnly &&
		len(msg.ToolCalls) == 0 && (msg.Content != "" || msg.ReasoningContent != "")
}

func isIncompleteExternalOutput(proj *externaljournal.Projection, runID, messageID string) bool {
	if proj == nil || runID == "" || messageID == "" {
		return false
	}
	op := proj.Operations[runID]
	return op != nil && op.Status != externaljournal.Completed && messageID == op.ID+"-output"
}

func entryPageByteLen(e HistoryEntry) int {
	n := len(e.Content) + len(e.Args) + len(e.Result)
	if e.Message != nil && e.Message.Content != e.Content {
		n += len(e.Message.Content)
	}
	return n
}

// IsTranscriptMessage identifies creator-visible messages consistently for full-text search and export.
func IsTranscriptMessage(entry HistoryEntry) bool {
	return entry.Type == "message" && !entry.SubAgent && entry.Status != "discarded" &&
		(entry.Content != "" || len(entry.Attachments) > 0) && (entry.Role == "user" || entry.Role == "assistant")
}

// SearchHistoryContent searches all durable visible user/assistant messages from newest to oldest.
func (s *Store) SearchHistoryContent(ctx context.Context, id, query string) (string, error) {
	if err := validateSessionID(id); err != nil {
		return "", err
	}
	ctx = defaultContext(ctx)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if query = strings.ToLower(query); query == "" {
		return "", nil
	}
	db, err := s.ensureDB()
	if err != nil {
		return "", err
	}
	var exists int
	if err := db.reader.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE id = ?`, id).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", os.ErrNotExist
		}
		return "", err
	}
	if !hasNonASCIICasedRune(query) {
		var matched string
		err := db.reader.QueryRowContext(ctx, `
			SELECT search_text FROM session_entries
			WHERE session_id = ? AND is_visible = 1 AND search_text != '' AND instr(lower(search_text), ?) > 0
			ORDER BY seq DESC LIMIT 1
		`, id, query).Scan(&matched)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		return transcriptExcerpt(matched, query), nil
	}
	var found string
	err = eachRow(ctx, db.reader, `
		SELECT search_text FROM session_entries WHERE session_id = ? AND is_visible = 1 AND search_text != '' ORDER BY seq DESC
	`, []any{id}, func(rows *sql.Rows) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var text string
		if err := rows.Scan(&text); err != nil {
			return err
		}
		if found = transcriptExcerpt(text, query); found != "" {
			return errStopScan
		}
		return nil
	})
	return found, err
}

func hasNonASCIICasedRune(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII && (unicode.IsLower(r) || unicode.IsUpper(r) || unicode.IsTitle(r)) {
			return true
		}
	}
	return false
}

func transcriptExcerpt(text, query string) string {
	lower := strings.ToLower(text)
	match := strings.Index(lower, query)
	if match < 0 {
		return ""
	}
	runes := []rune(text)
	pos := utf8.RuneCountInString(lower[:match])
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

// ExportHistoryJSONL streams every durable session entry in chronological order as NDJSON.
func (s *Session) ExportHistoryJSONL(ctx context.Context, destination io.Writer) error {
	if destination == nil {
		return fmt.Errorf("session export destination is nil")
	}
	ctx = defaultContext(ctx)
	db, header, err := s.withReadHeader(ctx)
	if err != nil {
		return err
	}
	headerLine, err := json.Marshal(struct {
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
		Type: "session", Version: 4, ID: header.ID, Title: header.Title,
		ParentSessionID: header.ParentSessionID, BranchEntryID: header.BranchEntryID,
		CreatedAt: header.CreatedAt.Format(time.RFC3339Nano), UpdatedAt: header.UpdatedAt.Format(time.RFC3339Nano),
		RuntimeConfigRevision: header.RuntimeConfigRevision,
	})
	if err != nil {
		return err
	}
	if err := writeExportLine(destination, headerLine); err != nil {
		return err
	}
	for afterSeq := int64(0); ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		count := 0
		err := eachRow(ctx, db.reader, `
			SELECT seq, payload_json FROM session_entries WHERE session_id = ? AND seq > ? ORDER BY seq ASC LIMIT ?
		`, []any{s.ID, afterSeq, sessionExportBatchSize}, func(rows *sql.Rows) error {
			var seq int64
			var payload string
			if err := rows.Scan(&seq, &payload); err != nil {
				return err
			}
			if err := writeExportLine(destination, []byte(payload)); err != nil {
				return err
			}
			afterSeq, count = seq, count+1
			return nil
		})
		if err != nil {
			return err
		}
		if count < sessionExportBatchSize {
			return nil
		}
	}
}

func writeExportLine(dst io.Writer, data []byte) error {
	_, err := dst.Write(append(append([]byte(nil), data...), '\n'))
	return err
}
