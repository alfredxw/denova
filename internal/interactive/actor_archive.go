package interactive

import (
	"context"
	interactivestate "denova/internal/interactive/state"
	"fmt"
	"log/slog"
	"sort"
	"strings"
)

const (
	actorArchiveRoot           = "actor_archives"
	maxActorArchiveReasonBytes = 1024
)

// ActorArchiveRecord is the replayed participation overlay for an Actor.
type ActorArchiveRecord struct {
	Reason       string `json:"reason"`
	SourceTurnID string `json:"source_turn_id,omitempty"`
}

// ActorArchiveSummary is the compact read-only archive entry exposed to model contexts.
type ActorArchiveSummary struct {
	ActorID      string `json:"actor_id"`
	Name         string `json:"name,omitempty"`
	TemplateID   string `json:"template_id,omitempty"`
	Reason       string `json:"reason,omitempty"`
	SourceTurnID string `json:"source_turn_id,omitempty"`
}

type actorLifecycleIntent struct {
	Index   int
	ActorID string
	Op      string
	Reason  string
}

func actorArchiveRecordFromState(state map[string]any, actorID string) (ActorArchiveRecord, bool) {
	archives, _ := state[actorArchiveRoot].(map[string]any)
	raw, exists := archives[normalizeStatePanelActorID(actorID)]
	if !exists {
		return ActorArchiveRecord{}, false
	}
	switch typed := raw.(type) {
	case ActorArchiveRecord:
		typed.Reason, typed.SourceTurnID = strings.TrimSpace(typed.Reason), strings.TrimSpace(typed.SourceTurnID)
		return typed, true
	case map[string]any:
		r, _ := typed["reason"].(string)
		s, _ := typed["source_turn_id"].(string)
		return ActorArchiveRecord{Reason: strings.TrimSpace(r), SourceTurnID: strings.TrimSpace(s)}, true
	default:
		return ActorArchiveRecord{}, true
	}
}

func actorIsArchived(state map[string]any, actorID string) bool {
	_, archived := actorArchiveRecordFromState(state, actorID)
	return archived
}

func actorArchiveStatePath(actorID string) string {
	return actorArchiveRoot + "." + normalizeStatePanelActorID(actorID)
}

func actorRecordExists(state map[string]any, actorID string) bool {
	actors, _ := state[actorStateRoot].(map[string]any)
	_, exists := actors[normalizeStatePanelActorID(actorID)]
	return exists
}

func actorArchiveProtected(actorID string) bool {
	switch normalizeStatePanelActorID(actorID) {
	case "story", "protagonist", "world":
		return true
	default:
		return false
	}
}

func compileActorArchivePresenceCleanup(system StoryDirectorActorStateSystem, state map[string]any, intent actorLifecycleIntent, sourceTurnID string) ([]interactivestate.Op, []ActorStateOp) {
	var ops []interactivestate.Op
	var actorOps []ActorStateOp
	if next, changed := filterArchivedActorFromList(getPathExact(state, "scene.present_actors"), intent.ActorID); changed {
		ops = append(ops, interactivestate.Op{Op: "set", Path: "scene.present_actors", Value: next, Reason: intent.Reason, SourceTurnID: sourceTurnID, SourceKind: interactivestate.SourceTurnResult})
	}
	if tid, found := actorTemplateIDFromStateOrSystem(state, system, "story"); found {
		for _, field := range actorStateTemplateByID(system, tid).Fields {
			if strings.TrimSpace(field.LegacyPath) == "scene.present_actors" || strings.TrimSpace(field.Path) == "scene.present_actors" {
				fid := actorStateFieldID(field)
				if next, changed := filterArchivedActorFromList(actorStateFieldValue(state, "story", fid), intent.ActorID); changed {
					actorOps = append(actorOps, ActorStateOp{Op: "set", ActorID: "story", FieldID: fid, Value: next, Reason: intent.Reason, SourceTurnID: sourceTurnID, SourceKind: interactivestate.SourceTurnResult})
				}
				break
			}
		}
	}
	return ops, actorOps
}

func filterArchivedActorFromList(value any, actorID string) ([]any, bool) {
	items, ok := value.([]any)
	if !ok {
		return nil, false
	}
	next := make([]any, 0, len(items))
	changed := false
	for _, item := range items {
		if text, ok := item.(string); ok && normalizeStatePanelActorID(text) == actorID {
			changed = true
			continue
		}
		next = append(next, item)
	}
	return next, changed
}

// ActorStateRuntimeProjection returns active Actors in full and archived Actors
// in a compact read-only index.
func ActorStateRuntimeProjection(system StoryDirectorActorStateSystem, state map[string]any) map[string]any {
	system = normalizeActorStateSystem(system)
	projected := cloneActorStateRoot(state)
	if err := applyMissingInitialActors(projected, system, "runtime Actor projection"); err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-state] project initial Actors into runtime projection failed err=%v", err))
	}
	rawActors, _ := projected[actorStateRoot].(map[string]any)
	activeActors := map[string]any{}
	for actorID, record := range rawActors {
		if !actorIsArchived(projected, actorID) {
			activeActors[actorID] = record
		}
	}
	rawArchives, _ := projected[actorArchiveRoot].(map[string]any)
	archiveIDs := make([]string, 0, len(rawArchives))
	for actorID := range rawArchives {
		archiveIDs = append(archiveIDs, actorID)
	}
	sort.Strings(archiveIDs)
	archived := make([]ActorArchiveSummary, 0, len(archiveIDs))
	for _, actorID := range archiveIDs {
		record, _ := rawActors[actorID].(map[string]any)
		archive, _ := actorArchiveRecordFromState(projected, actorID)
		name, _ := record["name"].(string)
		tid, _ := record["template_id"].(string)
		archived = append(archived, ActorArchiveSummary{
			ActorID: actorID, Name: strings.TrimSpace(name), TemplateID: normalizeActorStateID(tid),
			Reason: archive.Reason, SourceTurnID: archive.SourceTurnID,
		})
	}
	return map[string]any{actorStateRoot: activeActors, actorArchiveRoot: archived}
}

func sortedActorLifecycleIntents(intents map[string]actorLifecycleIntent, op string) []actorLifecycleIntent {
	var result []actorLifecycleIntent
	for _, intent := range intents {
		if intent.Op == op {
			result = append(result, intent)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Index < result[j].Index })
	return result
}
