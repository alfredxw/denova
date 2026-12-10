package session

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	agentcontext "denova/internal/agents/context"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

// Append 追加消息并持久化到磁盘。
func (s *Session) Append(msg *agentschema.Message) error {
	return s.AppendWithMetadata(msg, MessageMetadata{})
}

func (s *Session) AppendWithMetadata(msg *agentschema.Message, metadata MessageMetadata) error {
	return s.withCanonicalMutation(context.Background(), "append message", func() error {
		return s.appendMessageLocked(msg, metadata, historyTypeMessage)
	})
}

func (s *Session) appendMessageLocked(msg *agentschema.Message, metadata MessageMetadata, kind string) error {
	return s.appendMessagesLocked([]*agentschema.Message{msg}, []MessageMetadata{metadata}, kind)
}

// appendMessagesLocked publishes one or more logical messages as one physical
// journal transaction. The batch is the atomicity seam used by paired tool
// call/result receipts; ordinary single-message appends share the same path.
func (s *Session) appendMessagesLocked(messages []*agentschema.Message, metadata []MessageMetadata, kind string) error {
	if len(messages) == 0 || len(messages) != len(metadata) {
		return fmt.Errorf("会话消息批次无效")
	}
	now := time.Now().UTC()
	records := make([]any, len(messages))
	normalizedMetadata := make([]MessageMetadata, len(messages))
	for index, msg := range messages {
		if msg == nil {
			return fmt.Errorf("会话消息 %d 为空", index)
		}
		if msg.Role == "" && strings.TrimSpace(msg.Content) == "" && len(msg.ToolCalls) == 0 {
			return fmt.Errorf("会话消息 %d 缺少 role、content 和 tool_calls", index)
		}
		entryMetadata := sanitizeMessageMetadata(metadata[index])
		entryMetadata.ContextRevision = s.contextRevision + uint64(index) + 1
		normalizedMetadata[index] = entryMetadata
		records[index] = messageRecord{
			Type: kind, CreatedAt: now, Message: *msg, MessageMetadata: entryMetadata,
		}
	}
	if _, err := s.appendJournalRecordsLocked(records...); err != nil {
		return err
	}
	for index, msg := range messages {
		s.messages = append(s.messages, msg)
		s.messageCount++
		s.records = append(s.records, historyRecord{
			kind: kind, message: msg, messageMetadata: normalizedMetadata[index], createdAt: now,
		})
		if s.title == defaultSessionTitle && msg.Role == agentschema.User && strings.TrimSpace(msg.Content) != "" {
			titleContent := normalizedMetadata[index].DisplayContent
			if titleContent == "" {
				titleContent = msg.Content
			}
			s.title = deriveTitle(titleContent)
		}
	}
	s.contextRevision = normalizedMetadata[len(normalizedMetadata)-1].ContextRevision
	advanceUpdatedAt(s, now)
	return nil
}

func sanitizeMessageMetadata(metadata MessageMetadata) MessageMetadata {
	metadata.RunID = strings.TrimSpace(metadata.RunID)
	metadata.MessageID = strings.TrimSpace(metadata.MessageID)
	metadata.AgentCommandID = strings.TrimSpace(metadata.AgentCommandID)
	metadata.AgentOperationID = strings.TrimSpace(metadata.AgentOperationID)
	metadata.ResolveInterruptionID = strings.TrimSpace(metadata.ResolveInterruptionID)
	metadata.AgentKind = strings.TrimSpace(metadata.AgentKind)
	metadata.AgentName = strings.TrimSpace(metadata.AgentName)
	metadata.RootAgentName = strings.TrimSpace(metadata.RootAgentName)
	metadata.SubAgentSessionID = strings.TrimSpace(metadata.SubAgentSessionID)
	metadata.SubAgentType = strings.TrimSpace(metadata.SubAgentType)
	metadata.DisplayContent = truncateUTF8ByBytes(strings.TrimSpace(metadata.DisplayContent), maxDisplayContentBytes)
	metadata.DisplayPhase = strings.TrimSpace(metadata.DisplayPhase)
	if len(metadata.RunPath) > 0 {
		out := make([]string, 0, len(metadata.RunPath))
		for _, step := range metadata.RunPath {
			step = strings.TrimSpace(step)
			if step != "" {
				out = append(out, step)
			}
		}
		metadata.RunPath = out
	}
	metadata.UserReferences = sanitizeUserMessageReferences(metadata.UserReferences)
	return metadata
}

const (
	maxDisplayContentBytes        = 256 * 1024
	maxUserMessageReferences      = 256
	maxUserReferenceLabelBytes    = 1024
	maxUserReferenceDetailBytes   = 2048
	maxUserReferenceMetadataBytes = 128 * 1024
)

func truncateUTF8ByBytes(value string, maxBytes int) string {
	if maxBytes <= 0 || value == "" {
		return ""
	}
	if len(value) <= maxBytes {
		return value
	}
	lastBoundary := 0
	for index := range value {
		if index > maxBytes {
			break
		}
		lastBoundary = index
	}
	if lastBoundary <= 0 {
		return ""
	}
	return value[:lastBoundary]
}

func sanitizeUserMessageReferences(values []agentcontext.UserReference) []agentcontext.UserReference {
	result := make([]agentcontext.UserReference, 0, min(len(values), maxUserMessageReferences))
	totalBytes := 0
	for _, value := range values {
		if len(result) >= maxUserMessageReferences {
			break
		}
		value.Kind = strings.TrimSpace(value.Kind)
		value.ID = truncateUTF8ByBytes(strings.TrimSpace(value.ID), maxUserReferenceLabelBytes)
		value.Label = truncateUTF8ByBytes(strings.TrimSpace(value.Label), maxUserReferenceLabelBytes)
		value.Detail = truncateUTF8ByBytes(strings.TrimSpace(value.Detail), maxUserReferenceDetailBytes)
		if value.Kind == "" || value.Label == "" {
			continue
		}
		if value.StartLine < 0 {
			value.StartLine = 0
		}
		if value.EndLine < value.StartLine {
			value.EndLine = value.StartLine
		}
		size := len(value.Kind) + len(value.ID) + len(value.Label) + len(value.Detail) + 32
		if totalBytes+size > maxUserReferenceMetadataBytes {
			break
		}
		totalBytes += size
		result = append(result, value)
	}
	return result
}

// AppendContextMessage appends a model-visible message that is hidden from UI history.
func (s *Session) AppendContextMessage(msg *agentschema.Message) error {
	if msg == nil || (msg.Role == "" && strings.TrimSpace(msg.Content) == "" && len(msg.ToolCalls) == 0) {
		return nil
	}
	return s.withCanonicalMutation(context.Background(), "append context message", func() error {
		return s.appendMessageLocked(msg, MessageMetadata{}, historyTypeContextMessage)
	})
}

// AppendContextMessages atomically appends a model-visible, UI-hidden message
// batch. It is primarily used for protocol pairs that must never be durable in
// a half-written state.
func (s *Session) AppendContextMessages(messages ...*agentschema.Message) error {
	if len(messages) == 0 {
		return nil
	}
	metadata := make([]MessageMetadata, len(messages))
	return s.withCanonicalMutation(context.Background(), "append context message batch", func() error {
		return s.appendMessagesLocked(messages, metadata, historyTypeContextMessage)
	})
}

// GetMessages 返回所有消息的快照。
func (s *Session) GetMessages() []*agentschema.Message {
	s.mu.Lock()
	defer s.mu.Unlock()

	result := make([]*agentschema.Message, len(s.messages))
	copy(result, s.messages)
	return result
}

// MessageWindow returns the bounded resident raw transcript together with its
// absolute starting index and total durable message count.
func (s *Session) MessageWindow() ([]*agentschema.Message, int, int) {
	if s == nil {
		return nil, 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]*agentschema.Message, len(s.messages))
	copy(result, s.messages)
	return result, s.messageBaseIndex, s.messageCount
}

// GetEffectiveMessages 返回最后一个清理标记之后的 Agent 有效上下文。
func (s *Session) GetEffectiveMessages() []*agentschema.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.effectiveTranscriptMessagesLocked()
}

// MessageCountSinceClear returns the number of effective raw transcript
// messages after the latest clear marker.
func (s *Session) MessageCountSinceClear() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.messageCount - s.clearAfterIndex
}

// MessageCountTotal returns the raw persisted message count.
func (s *Session) MessageCountTotal() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.messageCount
}

// History returns the bounded resident UI window, including clear markers.
// Use ReadHistoryPage for UI pagination or ExportHistoryJSONL for a full scan.
func (s *Session) History() []HistoryEntry {
	s.mu.Lock()
	defer s.mu.Unlock()

	result := make([]HistoryEntry, 0, len(s.records))
	for _, record := range s.records {
		switch record.kind {
		case historyTypeClear:
			result = append(result, HistoryEntry{Type: historyTypeClear, CreatedAt: record.createdAt})
		case historyTypeMessage:
			if record.message == nil {
				continue
			}
			content := record.message.Content
			if record.messageMetadata.DisplayContent != "" {
				content = record.messageMetadata.DisplayContent
			}
			canonical := isBranchableCanonicalAssistant(*record.message, record.messageMetadata)
			if canonical && s.projection != nil && isIncompleteExternalOutput(&s.projection.External, record.messageMetadata.RunID, record.messageMetadata.MessageID) {
				canonical = false
			}
			result = append(result, HistoryEntry{
				Type:              historyTypeMessage,
				ID:                record.messageMetadata.MessageID,
				Canonical:         canonical,
				DisplayPhase:      record.messageMetadata.DisplayPhase,
				Role:              string(record.message.Role),
				Content:           content,
				ReasoningContent:  record.message.ReasoningContent,
				Attachments:       append([]agentschema.Attachment(nil), record.message.Attachments...),
				Message:           record.message,
				CreatedAt:         record.createdAt,
				RunID:             record.messageMetadata.RunID,
				AgentKind:         record.messageMetadata.AgentKind,
				AgentName:         record.messageMetadata.AgentName,
				RootAgentName:     record.messageMetadata.RootAgentName,
				RunPath:           append([]string(nil), record.messageMetadata.RunPath...),
				SubAgent:          record.messageMetadata.SubAgent,
				SubAgentSessionID: record.messageMetadata.SubAgentSessionID,
				SubAgentType:      record.messageMetadata.SubAgentType,
				UserReferences:    append([]agentcontext.UserReference(nil), record.messageMetadata.UserReferences...),
				AgentCommandID:    record.messageMetadata.AgentCommandID,
				AgentOperationID:  record.messageMetadata.AgentOperationID,
				AgentCycle:        record.messageMetadata.AgentCycle,
				ContextRevision:   record.messageMetadata.ContextRevision,
			})
		case historyTypeDisplay:
			if record.display == nil {
				continue
			}
			result = append(result, HistoryEntry{
				Type:                       historyTypeMessage,
				ID:                         record.display.ID,
				DisplaySegmentID:           record.display.ID,
				DisplayPhase:               record.display.DisplayPhase,
				Phase:                      record.display.Phase,
				RuntimeManaged:             record.display.RuntimeManaged,
				AgentCycle:                 record.display.AgentCycle,
				Role:                       record.display.Role,
				Content:                    record.display.Content,
				Name:                       record.display.Name,
				Args:                       record.display.Args,
				Status:                     record.display.Status,
				Result:                     record.display.Result,
				ToolPresentation:           cloneSessionToolPresentation(record.display.ToolPresentation),
				Illustration:               cloneChapterIllustration(record.display.Illustration),
				Ask:                        cloneAskInteraction(record.display.Ask),
				CreatedAt:                  record.display.CreatedAt,
				RunID:                      record.display.RunID,
				AgentKind:                  record.display.AgentKind,
				AgentName:                  record.display.AgentName,
				RootAgentName:              record.display.RootAgentName,
				RunPath:                    append([]string(nil), record.display.RunPath...),
				SubAgent:                   record.display.SubAgent,
				SubAgentSessionID:          record.display.SubAgentSessionID,
				SubAgentType:               record.display.SubAgentType,
				PromptTokens:               record.display.PromptTokens,
				CachedPromptTokens:         record.display.CachedPromptTokens,
				CacheWritePromptTokens:     record.display.CacheWritePromptTokens,
				UncachedPromptTokens:       record.display.UncachedPromptTokens,
				CacheHitRate:               record.display.CacheHitRate,
				CompletionTokens:           record.display.CompletionTokens,
				ReasoningTokens:            record.display.ReasoningTokens,
				TotalTokens:                record.display.TotalTokens,
				ModelCalls:                 record.display.ModelCalls,
				GeneratedBytes:             record.display.GeneratedBytes,
				UsageCalls:                 cloneTokenUsageCalls(record.display.UsageCalls),
				RunStartedAt:               record.display.RunStartedAt,
				RunFinishedAt:              record.display.RunFinishedAt,
				DurationMS:                 record.display.DurationMS,
				RunStatus:                  record.display.RunStatus,
				TokensBefore:               record.display.TokensBefore,
				TokensAfter:                record.display.TokensAfter,
				ProjectedTokensBefore:      record.display.ProjectedTokensBefore,
				ProjectedTokensAfter:       record.display.ProjectedTokensAfter,
				ReservedCompletionTokens:   record.display.ReservedCompletionTokens,
				ReservedToolResultTokens:   record.display.ReservedToolResultTokens,
				ContextWindowTokens:        record.display.ContextWindowTokens,
				Threshold:                  record.display.Threshold,
				TargetRatio:                record.display.TargetRatio,
				CompactionRevision:         record.display.CompactionRevision,
				SourceMessageCount:         record.display.SourceMessageCount,
				MessageCountBefore:         record.display.MessageCountBefore,
				MessageCountAfter:          record.display.MessageCountAfter,
				CompactionReason:           record.display.CompactionReason,
			})
		}
	}
	if s.projection != nil {
		if err := applyJournalAskAnswers(result, &s.projection.AgentSessions, s.journal); err != nil {
			slog.Error("Project Agent interaction answers failed", "session_id", s.ID, "error", err)
		}
		if err := s.applyExternalHistoryOutcomesLocked(context.Background(), result); err != nil {
			slog.Error("Project external interaction answers failed", "session_id", s.ID, "error", err)
		}
	}
	return normalizeCompletedToolDisplayEntries(result)
}

func cloneSessionToolPresentation(presentation *agenttool.ToolPresentation) *agenttool.ToolPresentation {
	if presentation == nil {
		return nil
	}
	cloned := *presentation
	return &cloned
}

func cloneAskInteraction(interaction *AskInteraction) *AskInteraction {
	if interaction == nil {
		return nil
	}
	cloned := *interaction
	cloned.Questions = append([]AskQuestion(nil), interaction.Questions...)
	for index := range cloned.Questions {
		cloned.Questions[index].Options = append([]AskOption(nil), interaction.Questions[index].Options...)
	}
	if interaction.Approval != nil {
		approval := *interaction.Approval
		cloned.Approval = &approval
	}
	cloned.Answers = append([]AskAnswerResult(nil), interaction.Answers...)
	for index := range cloned.Answers {
		cloned.Answers[index].SelectedOptions = append([]AskSelectedOption(nil), interaction.Answers[index].SelectedOptions...)
	}
	if interaction.ResolvedAt != nil {
		resolvedAt := *interaction.ResolvedAt
		cloned.ResolvedAt = &resolvedAt
	}
	return &cloned
}

func normalizeCompletedToolDisplayEntries(entries []HistoryEntry) []HistoryEntry {
	pendingByRun := make(map[string][]int)
	for index := range entries {
		entry := entries[index]
		if entry.Role == "tool_call" && entry.Status == "running" && strings.TrimSpace(entry.RunID) != "" {
			pendingByRun[entry.RunID] = append(pendingByRun[entry.RunID], index)
			continue
		}
		if entry.Role != "token_usage" || strings.TrimSpace(entry.RunID) == "" {
			continue
		}
		for _, pendingIndex := range pendingByRun[entry.RunID] {
			if entries[pendingIndex].Status == "running" {
				entries[pendingIndex].Status = "success"
			}
		}
		delete(pendingByRun, entry.RunID)
	}
	return entries
}

func cloneTokenUsageCalls(calls []TokenUsageCall) []TokenUsageCall {
	if len(calls) == 0 {
		return nil
	}
	result := make([]TokenUsageCall, len(calls))
	copy(result, calls)
	for i := range result {
		result[i].RequestedTools = append([]string(nil), result[i].RequestedTools...)
		result[i].AfterTools = append([]string(nil), result[i].AfterTools...)
	}
	return result
}

func cloneChapterIllustration(value *ChapterIllustration) *ChapterIllustration {
	if value == nil {
		return nil
	}
	clone := *value
	return &clone
}

// Rename 更新会话标题并持久化。
func (s *Session) Rename(title string) error {
	title = strings.TrimSpace(title)
	if title == "" {
		return fmt.Errorf("会话标题不能为空")
	}
	return s.withCanonicalMutation(context.Background(), "rename session", func() error {
		now := time.Now().UTC()
		if err := s.appendJournalRecordLocked(sessionPatchRecord{
			Type:      historyTypeSessionPatch,
			Title:     &title,
			UpdatedAt: now,
		}); err != nil {
			return err
		}
		s.title = title
		advanceUpdatedAt(s, now)
		return nil
	})
}

// Title 返回持久化会话标题。
func (s *Session) Title() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.titleLocked()
}

// MessageCount 返回消息数量。
func (s *Session) MessageCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.visibleMessageCountLocked()
}

func (s *Session) visibleMessageCountLocked() int {
	if s.projection != nil {
		return s.projection.VisibleMessageCount
	}
	count := 0
	for _, record := range s.records {
		if record.kind == historyTypeMessage {
			count++
		}
	}
	return count
}

func (s *Session) titleLocked() string {
	if strings.TrimSpace(s.title) != "" {
		return s.title
	}
	return defaultSessionTitle
}

func deriveTitle(content string) string {
	title := strings.TrimSpace(content)
	if len([]rune(title)) > 60 {
		title = string([]rune(title)[:60]) + "..."
	}
	if title == "" {
		return defaultSessionTitle
	}
	return title
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
