package interactive

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"denova/internal/agents/conversationjournal"
	"denova/internal/agents/sessionjournal"
	"denova/internal/localfs"
)

const (
	legacyStoryEventTypeProviderContinuation = "turn_provider_continuation"
	legacyStoryContinuationMigrationName     = "interactive-story-v0.8.0-continuation"
)

type legacyProviderContinuationEvent struct {
	V                    int            `json:"v"`
	Type                 string         `json:"type"`
	ID                   string         `json:"id"`
	ParentID             string         `json:"parent_id"`
	BranchID             string         `json:"branch_id"`
	Ts                   string         `json:"ts"`
	TurnID               string         `json:"turn_id"`
	ProviderContinuation map[string]any `json:"provider_continuation"`
}

type legacyContinuationMigrationPlan struct {
	appendFinalIndex map[string]int
	legacyTurnConts  int
	hasShrunkTurn    bool
}

// migrateReleasedStoryContinuationJournal upgrades v0.8.0 Story JSONL files
// that still store duplicate turn_provider_continuation side events or rely on
// a synthetic trailing assistant message after non-narrative tool batches.
// A verified backup is written before atomically replacing the file, preserving
// transaction envelopes and rebuilding SHA-256 checksums.
func (s *Store) migrateReleasedStoryContinuationJournal(storyID string) (bool, error) {
	path := s.storyPath(storyID)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if !bytes.Contains(data, []byte(legacyStoryEventTypeProviderContinuation)) {
		return false, nil
	}
	plan, err := inspectLegacyContinuationJournal(data)
	if err != nil {
		return false, err
	}
	if plan.legacyTurnConts == 0 && len(plan.appendFinalIndex) == 0 {
		return false, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	backupPath, err := s.backupStoryMigrationJournal(path, legacyStoryContinuationMigrationName)
	if err != nil {
		return false, fmt.Errorf("backup story journal before continuation migration: %w", err)
	}
	migratedTurns := 0
	droppedContinuations := 0
	clearedCapabilities := 0
	rewritten, err := conversationjournal.RewritePayloads(data, func(raw json.RawMessage) (json.RawMessage, error) {
		var envelope struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			return nil, err
		}
		switch envelope.Type {
		case StoryEventTypeTurn:
			targetIndex, ok := plan.appendFinalIndex[envelope.ID]
			if !ok {
				return raw, nil
			}
			object, err := decodeStoryMigrationObject(raw)
			if err != nil {
				return nil, err
			}
			var turn TurnEvent
			if err := json.Unmarshal(raw, &turn); err != nil {
				return nil, err
			}
			if len(turn.ModelContextMessages) != targetIndex {
				return nil, fmt.Errorf("story continuation migration turn %s message count mismatch (%d != %d)", turn.ID, len(turn.ModelContextMessages), targetIndex)
			}
			updated := append(turn.ModelContextMessages, ModelContextMessage{
				Role:    "assistant",
				Content: turn.Narrative,
			})
			object["model_context_messages"] = updated
			encoded, err := json.Marshal(object)
			if err != nil {
				return nil, err
			}
			migratedTurns++
			return encoded, nil
		case legacyStoryEventTypeProviderContinuation:
			var event legacyProviderContinuationEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				return nil, err
			}
			turnID := strings.TrimSpace(event.TurnID)
			targetIndex, keep := plan.appendFinalIndex[turnID]
			if !keep {
				droppedContinuations++
				return nil, nil
			}
			continuation, err := normalizeProviderContinuation(event.ProviderContinuation)
			if err != nil {
				return nil, err
			}
			if len(continuation) == 0 {
				droppedContinuations++
				return nil, nil
			}
			converted := modelContextProviderContinuationEvent{
				V:                    schemaVersion,
				Type:                 StoryEventTypeModelContextProviderContinuation,
				ID:                   deterministicModelContextProviderContinuationID(turnID, targetIndex),
				ParentID:             turnID,
				BranchID:             strings.TrimSpace(event.BranchID),
				Ts:                   strings.TrimSpace(event.Ts),
				OwnerID:              turnID,
				MessageIndex:         targetIndex,
				ProviderContinuation: continuation,
			}
			return json.Marshal(converted)
		case sessionjournal.RecordType:
			if !plan.hasShrunkTurn {
				return raw, nil
			}
			updated, cleared, err := clearStaleHistoryCapabilityRecord(raw)
			if err != nil {
				return nil, err
			}
			if cleared {
				clearedCapabilities++
			}
			return updated, nil
		default:
			return raw, nil
		}
	})
	if err != nil {
		return false, fmt.Errorf("rewrite story journal for continuation migration: %w", err)
	}
	sidecar := conversationjournal.SidecarPath(path)
	if err := os.Remove(sidecar); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("remove story projection sidecar before continuation migration: %w", err)
	}
	if err := os.Remove(sidecar + ".current"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("remove story current sidecar before continuation migration: %w", err)
	}
	if err := atomicWriteMigratedStoryFile(path, rewritten, info.Mode().Perm()); err != nil {
		return false, fmt.Errorf("replace story journal after continuation migration: %w", err)
	}
	slog.InfoContext(context.Background(), fmt.Sprintf(
		"[interactive-story] migrated v0.8.0 turn provider continuations story_id=%s migrated_turns=%d dropped_continuations=%d cleared_capabilities=%d backup=%s",
		storyID, migratedTurns, droppedContinuations, clearedCapabilities, backupPath,
	))
	return true, nil
}

func inspectLegacyContinuationJournal(data []byte) (legacyContinuationMigrationPlan, error) {
	type inspectedTurn struct {
		id           string
		narrative    string
		messageCount int
		hasNarrative bool
	}
	var turns []inspectedTurn
	turnConts := make(map[string]bool)
	plan := legacyContinuationMigrationPlan{appendFinalIndex: make(map[string]int)}
	err := visitStoryJournalPayloads(data, func(raw json.RawMessage) error {
		var envelope struct {
			Type   string `json:"type"`
			ID     string `json:"id"`
			TurnID string `json:"turn_id"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			return err
		}
		switch envelope.Type {
		case StoryEventTypeTurn:
			var turn TurnEvent
			if err := json.Unmarshal(raw, &turn); err != nil {
				return err
			}
			turns = append(turns, inspectedTurn{
				id:           turn.ID,
				narrative:    turn.Narrative,
				messageCount: len(turn.ModelContextMessages),
				hasNarrative: HasInteractiveNarrativeCandidate(turn.ModelContextMessages),
			})
		case legacyStoryEventTypeProviderContinuation:
			plan.legacyTurnConts++
			if id := strings.TrimSpace(envelope.TurnID); id != "" {
				turnConts[id] = true
			}
		}
		return nil
	})
	if err != nil {
		return legacyContinuationMigrationPlan{}, err
	}
	for _, turn := range turns {
		if !turnConts[turn.id] {
			continue
		}
		if !turn.hasNarrative && strings.TrimSpace(turn.narrative) != "" {
			plan.appendFinalIndex[turn.id] = turn.messageCount
			continue
		}
		if turn.messageCount > 0 && turn.hasNarrative {
			plan.hasShrunkTurn = true
		}
	}
	return plan, nil
}

func visitStoryJournalPayloads(data []byte, visit func(json.RawMessage) error) error {
	reader := bufio.NewReader(bytes.NewReader(data))
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if len(line) == 0 {
			break
		}
		trimmed := trimJSONLRecord(line)
		if len(trimmed) == 0 {
			if errors.Is(err, io.EOF) {
				break
			}
			continue
		}
		// Match conversationjournal.RewritePayloads: leave an incomplete final
		// line untouched for normal torn-tail recovery.
		if !json.Valid(trimmed) && errors.Is(err, io.EOF) && !bytes.HasSuffix(line, []byte{'\n'}) {
			break
		}
		var tx struct {
			Journal string            `json:"journal"`
			Records []json.RawMessage `json:"records"`
		}
		if unmarshalErr := json.Unmarshal(trimmed, &tx); unmarshalErr != nil {
			return unmarshalErr
		}
		if tx.Journal == "denova.conversation.append" {
			for _, record := range tx.Records {
				if visitErr := visit(record); visitErr != nil {
					return visitErr
				}
			}
		} else if visitErr := visit(trimmed); visitErr != nil {
			return visitErr
		}
		if errors.Is(err, io.EOF) {
			break
		}
	}
	return nil
}

func clearStaleHistoryCapabilityRecord(raw json.RawMessage) (json.RawMessage, bool, error) {
	var envelope sessionjournal.Envelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, false, err
	}
	if envelope.Kind != "session.capability_set" {
		return raw, false, nil
	}
	var payload struct {
		Capability string `json:"capability"`
	}
	if err := json.Unmarshal(envelope.Data, &payload); err != nil {
		return raw, false, nil
	}
	switch payload.Capability {
	case "agent.compaction", "agent.elision", "agent.cleanup":
	default:
		return raw, false, nil
	}
	data, err := json.Marshal(struct {
		Capability string `json:"capability"`
	}{Capability: payload.Capability})
	if err != nil {
		return nil, false, err
	}
	envelope.Kind = "session.capability_delete"
	envelope.Data = data
	encoded, err := json.Marshal(envelope)
	if err != nil {
		return nil, false, err
	}
	return encoded, true, nil
}

func atomicWriteMigratedStoryFile(path string, data []byte, mode os.FileMode) error {
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".migration-*")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if err := temp.Chmod(mode); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return err
	}
	return localfs.SyncDirectory(filepath.Dir(path))
}
