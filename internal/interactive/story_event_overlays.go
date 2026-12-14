package interactive

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ErrHistoricalTurnRequiresBranch is returned when a mutation targets an older logical turn.
var ErrHistoricalTurnRequiresBranch = errors.New("only the latest turn can be edited; create a branch from history first")

// projectStoryEventOverlays applies append-only side revisions to immutable
// base turns in memory without mutating canonical raw maps.
func projectStoryEventOverlays(lines []StoryEventRecord) ([]StoryEventRecord, error) {
	projected := make([]StoryEventRecord, len(lines))
	turnIndex := make(map[string]int)
	for i, record := range lines {
		clonedRaw := make(map[string]any, len(record.Raw))
		for k, v := range record.Raw {
			clonedRaw[k] = v
		}
		projected[i] = StoryEventRecord{Envelope: record.Envelope, Raw: clonedRaw}
		if record.Envelope.Type == StoryEventTypeTurn {
			turnIndex[record.Envelope.ID] = i
		}
	}
	decodedTurns := map[int]*TurnEvent{}
	mutateTurn := func(targetID, kind string, apply func(*TurnEvent)) error {
		targetID = strings.TrimSpace(targetID)
		idx, ok := turnIndex[targetID]
		if !ok {
			return fmt.Errorf("%s revision target turn does not exist: %s", kind, targetID)
		}
		turn, loaded := decodedTurns[idx]
		if !loaded {
			var t TurnEvent
			if err := mapToStruct(projected[idx].Raw, &t); err != nil {
				return err
			}
			turn = &t
			decodedTurns[idx] = turn
		}
		apply(turn)
		return nil
	}
	for _, record := range lines {
		switch record.Envelope.Type {
		case StoryEventTypeTurnPresentationRevised:
			var rev TurnPresentationRevisedEvent
			if err := mapToStruct(record.Raw, &rev); err != nil {
				return nil, err
			}
			if err := mutateTurn(rev.TurnID, "presentation", func(t *TurnEvent) {
				if t.TurnResult == nil {
					t.TurnResult = &TurnResult{}
				}
				t.TurnResult.Presentation = rev.Presentation.Clone()
			}); err != nil {
				return nil, err
			}
		case StoryEventTypeTurnBackgroundRevised:
			var rev TurnBackgroundRevisedEvent
			if err := mapToStruct(record.Raw, &rev); err != nil {
				return nil, err
			}
			if err := mutateTurn(rev.TurnID, "background", func(t *TurnEvent) {
				if t.TurnResult == nil {
					t.TurnResult = &TurnResult{}
				}
				if t.TurnResult.Presentation == nil {
					t.TurnResult.Presentation = &TurnPresentation{}
				}
				t.TurnResult.Presentation.Background = rev.Background
			}); err != nil {
				return nil, err
			}
		case StoryEventTypeTurnNarrativeRevised:
			var rev TurnNarrativeRevisedEvent
			if err := mapToStruct(record.Raw, &rev); err != nil {
				return nil, err
			}
			if err := mutateTurn(rev.TurnID, "narrative", func(t *TurnEvent) {
				t.Narrative = rev.Narrative
				t.NarrativeRevision = rev.ID
				if t.TerminalOutcome != nil && t.TerminalOutcome.Terminal && t.TerminalOutcome.CausedByTurnID == t.ID {
					outcome := *t.TerminalOutcome
					outcome.FinalNarrativeSummary = trimBytes(rev.Narrative, maxInteractiveTextBytes)
					t.TerminalOutcome = &outcome
				}
			}); err != nil {
				return nil, err
			}
		case StoryEventTypeTurnDisplayAppended:
			var rev TurnDisplayAppendedEvent
			if err := mapToStruct(record.Raw, &rev); err != nil {
				return nil, err
			}
			if err := mutateTurn(rev.TurnID, "display", func(t *TurnEvent) {
				t.DisplayEvents = appendDisplayEvent(t.DisplayEvents, rev.Display)
			}); err != nil {
				return nil, err
			}
		case StoryEventTypeTurnStateRevised:
			var rev TurnStateRevisedEvent
			if err := mapToStruct(record.Raw, &rev); err != nil {
				return nil, err
			}
			if err := mutateTurn(rev.TurnID, "state", func(t *TurnEvent) {
				if rev.ClearStateDelta {
					t.StateDelta = nil
				} else if rev.StateDelta != nil {
					v := *rev.StateDelta
					t.StateDelta = &v
				}
				t.StateStatus, t.StateError = rev.StateStatus, rev.StateError
				if rev.ClearRuleResolution {
					t.RuleResolution = nil
				} else if rev.RuleResolution != nil {
					t.RuleResolution = normalizeRuleResolutionPointer(rev.RuleResolution)
				}
				if rev.ClearTerminalOutcome {
					t.TerminalOutcome = nil
				} else if rev.TerminalOutcome != nil {
					t.TerminalOutcome = normalizeTerminalOutcomePointer(rev.TerminalOutcome)
				}
			}); err != nil {
				return nil, err
			}
		}
	}
	for idx, turn := range decodedTurns {
		projected[idx].Raw = storyTurnRaw(*turn)
	}
	return projected, nil
}

func storyTurnRaw(turn TurnEvent) map[string]any {
	data, err := json.Marshal(turn)
	if err != nil {
		return map[string]any{}
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return map[string]any{}
	}
	return raw
}

func latestLogicalTurnID(meta StoryMeta, lines []StoryEventRecord, branchID string) string {
	branch, ok := meta.Branches[branchID]
	if !ok {
		return ""
	}
	if projected, err := projectStoryEventOverlays(lines); err == nil {
		lines = projected
	}
	return nearestTurnAncestor(branch.Head, eventsByID(lines))
}

func requireLatestLogicalTurn(meta StoryMeta, lines []StoryEventRecord, branchID, turnID string) error {
	latest := latestLogicalTurnID(meta, lines, branchID)
	if latest == "" || strings.TrimSpace(turnID) != latest {
		return ErrHistoricalTurnRequiresBranch
	}
	return nil
}
