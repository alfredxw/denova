package interactiveapp

import (
	"fmt"
	"strings"

	agents "denova/internal/agents"
	agentcontext "denova/internal/agents/context"
	"denova/internal/book/lore"
	"denova/internal/interactive/teller"
)

// interactiveContextSource is a transient description of one domain fragment.
// Only bounded metadata from these values is persisted in the run ledger.
type interactiveContextSource struct {
	Source    string
	Title     string
	Purpose   string
	Content   string
	Note      string
	Limit     int
	Truncated bool

	// MetadataOnly identifies useful story metadata that was not placed in the
	// final model-visible message list.
	MetadataOnly bool
	// ExactMessage prevents a compaction summary that merely paraphrases an old
	// turn from making the original message look retained.
	ExactMessage bool
}

func interactiveStoryContextSources(title, origin, protagonist string, teller teller.Definition, historyCheckpoint, branchPlan, residentLore, loreRevision, loreRuntime, ruleSummary, actorStateRuntime, stateSchemaInitialization string, turnHistory interactiveTurnHistory, userAction string) []interactiveContextSource {
	parts := []interactiveContextSource{
		{Source: "InteractiveStory", Title: "Story Title", Content: title, Note: "metadata_only", MetadataOnly: true},
		{Source: "InteractiveStory", Title: "Opening", Content: origin, Note: "metadata_only", MetadataOnly: true},
	}
	if strings.TrimSpace(protagonist) != "" {
		parts = append(parts, interactiveContextSource{
			Source: "StoryMeta.protagonist", Title: "Story Protagonist Profile",
			Purpose: "stable leading story identity", Content: protagonist,
			Note: "source=story-owned snapshot; actor_id=protagonist; immutable after first turn", Limit: StoryRuntimeContextMaxBytes,
		})
	}
	parts = append(parts, interactiveTellerSlotSources(teller, "turn_context")...)
	if strings.TrimSpace(historyCheckpoint) != "" {
		parts = append(parts, interactiveContextSource{
			Source: "HistoryCheckpoint", Title: "Current Branch History Checkpoint", Content: historyCheckpoint,
			Purpose: "rebuildable context projection", Note: "source=committed turns; bounded", Limit: StoryRuntimeContextMaxBytes,
		})
	}
	if strings.TrimSpace(branchPlan) != "" {
		parts = append(parts, interactiveContextSource{
			Source: "BranchPlan", Title: "Current Branch Plan", Content: branchPlan,
			Note: "source=branch_plan_updated event; bounded", Limit: StoryRuntimeContextMaxBytes,
		})
	}
	if strings.TrimSpace(residentLore) != "" {
		parts = append(parts, interactiveContextSource{
			Source:  "ResidentLore",
			Title:   "Lore Index and Always-loaded Settings",
			Purpose: "stable leading model context",
			Content: residentLore,
			Note:    fmt.Sprintf("complete=true; source=lore index guide and enabled items; context_max_bytes=%d; revision=%s", lore.IndexContextMaxBytes, strings.TrimSpace(loreRevision)),
			Limit:   interactiveResidentLoreMessageMaxBytes,
		})
	}
	if strings.TrimSpace(loreRuntime) != "" {
		parts = append(parts, interactiveContextSource{
			Source:  "LoreContext",
			Title:   "Current Branch Active Lore Working Set",
			Purpose: "turn-scoped active lore context",
			Content: loreRuntime,
			Note:    "complete=true; source=branch-plan references and current user action",
			Limit:   ResolvedLoreContextMaxBytes,
		})
	}
	if strings.TrimSpace(ruleSummary) != "" {
		parts = append(parts, interactiveContextSource{
			Source: "StoryRuleSystem", Title: "Story Rule Catalog", Content: ruleSummary,
			Note: "bounded", Limit: StoryRuntimeContextMaxBytes,
		})
	}
	if strings.TrimSpace(actorStateRuntime) != "" {
		parts = append(parts, interactiveContextSource{
			Source: "ActorState", Title: "Current Actor State Handbook", Purpose: "turn-scoped state write guide",
			Content: actorStateRuntime, Note: "source=effective Actor schema + Snapshot.State.actors; missing initial Actors projected in memory; bounded", Limit: StoryRuntimeContextMaxBytes,
		})
	}
	if strings.TrimSpace(stateSchemaInitialization) != "" {
		parts = append(parts, interactiveContextSource{
			Source: "StoryMeta.state_schema_policy", Title: "Opening State Schema Contract", Purpose: "opening-only schema initialization protocol",
			Content: stateSchemaInitialization, Note: "source=story policy + initialization status; bounded", Limit: StoryRuntimeContextMaxBytes,
		})
	}
	for i, turn := range turnHistory.Turns {
		parts = append(parts,
			interactiveContextSource{Source: "HistoricalTurn", Title: fmt.Sprintf("Turn %d User Action", i+1), Content: turn.User, ExactMessage: true},
			interactiveContextSource{Source: "HistoricalTurn", Title: fmt.Sprintf("Turn %d Narrative", i+1), Content: turn.Narrative, ExactMessage: true},
		)
	}
	parts = append(parts, interactiveContextSource{Source: "CurrentTurn", Title: "Current User Action", Content: userAction})
	return parts
}

// resolveInteractiveContextSources makes the semantic domain ledger a
// projection of the final assembled messages. A source that did not survive
// the hard assembly budget is retained as bounded metadata only; its original
// unbounded body is never reported as model-visible content.
func resolveInteractiveContextSources(parts []interactiveContextSource, messages []*agents.Message) []interactiveContextSource {
	resolved := cloneInteractiveContextSources(parts)
	for i := range resolved {
		part := &resolved[i]
		if part.MetadataOnly || strings.TrimSpace(part.Content) == "" {
			continue
		}
		if _, visible := interactiveContextSourceMessage(*part, messages); visible {
			continue
		}
		part.Content = ""
		part.Truncated = true
		part.Note = joinInteractiveContextNote(part.Note, "not_present_after_context_assembly")
	}
	return resolved
}

func cloneInteractiveContextSources(parts []interactiveContextSource) []interactiveContextSource {
	if len(parts) == 0 {
		return nil
	}
	result := make([]interactiveContextSource, len(parts))
	copy(result, parts)
	return result
}

func interactiveContextSourceMessage(part interactiveContextSource, messages []*agents.Message) (string, bool) {
	content := strings.TrimSpace(part.Content)
	if content == "" {
		return "", false
	}
	for _, msg := range messages {
		if msg == nil {
			continue
		}
		visible := strings.TrimSpace(msg.Content)
		if part.ExactMessage {
			if visible == content {
				return visible, true
			}
			continue
		}
		if strings.Contains(visible, content) {
			return visible, true
		}
	}
	return "", false
}

func joinInteractiveContextNote(existing, extra string) string {
	existing = strings.TrimSpace(existing)
	extra = strings.TrimSpace(extra)
	if existing == "" {
		return extra
	}
	if extra == "" || strings.Contains(existing, extra) {
		return existing
	}
	return existing + "; " + extra
}

func interactiveTellerSlotSources(teller teller.Definition, targets ...string) []interactiveContextSource {
	allowed := make(map[string]bool, len(targets))
	for _, target := range targets {
		allowed[target] = true
	}
	parts := []interactiveContextSource{}
	for _, slot := range teller.Slots {
		if !slot.Enabled || !allowed[slot.Target] || strings.TrimSpace(slot.Content) == "" {
			continue
		}
		parts = append(parts, interactiveContextSource{
			Source: "StorytellerRule", Title: fmt.Sprintf("%s (%s)", slot.Name, slot.Target),
			Content: slot.Content, Note: "teller=" + teller.ID,
		})
	}
	return parts
}

func interactiveTellerSlotSummary(teller teller.Definition, targets ...string) string {
	sources := interactiveTellerSlotSources(teller, targets...)
	if len(sources) == 0 {
		return "count=0"
	}
	names := make([]string, 0, len(sources))
	for _, source := range sources {
		names = append(names, source.Title)
	}
	return fmt.Sprintf("count=%d names=%q", len(names), names)
}

func interactiveContextSourceListSummary(parts []interactiveContextSource, fragments []agentcontext.Fragment) string {
	sources := make([]agentcontext.Source, 0, len(fragments)+len(parts))
	for _, fragment := range fragments {
		sources = append(sources, agentcontext.Source{
			Source: fragment.Source, Title: fragment.Title, Purpose: fragment.Purpose,
			Content: fragment.Content, Placement: fragment.Placement, Limit: fragment.Limit,
			Included: fragment.Included, Truncated: fragment.Truncated, Note: fragment.Note,
		})
	}
	for _, part := range parts {
		sources = append(sources, agentcontext.Source{
			Source: part.Source, Title: part.Title, Purpose: part.Purpose, Content: part.Content,
			Placement: agentcontext.PlacementAuditOnly, Limit: part.Limit, Included: !part.MetadataOnly,
			Truncated: part.Truncated, Note: part.Note,
		})
	}
	return agentcontext.SourceSummary(sources, agentcontext.DefaultPreviewChars)
}
