package interactive

import (
	interactivestate "denova/internal/interactive/state"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// ActorStateRuntimeContext compiles the effective story schema and replayed
// values into a complete Markdown write guide.
func ActorStateRuntimeContext(system StoryDirectorActorStateSystem, state map[string]any, choiceCount int) string {
	system = normalizeActorStateSystem(system)
	state = ActorStateRuntimeProjection(system, state)
	if choiceCount = normalizeStoryChoiceCount(choiceCount); validateStoryChoiceCount(choiceCount) != nil {
		choiceCount = DefaultStoryChoiceCount
	}
	blocks := []string{strings.Join([]string{
		"# Actor State Handbook", "",
		"> Source: `effective_actor_state_schema` + `Snapshot.State.actors` + `Snapshot.State.actor_archives`. Missing schema-defined initial Actors are projected at runtime only; event history is not rewritten.", "",
		"- Submit facts established by this turn's narrative and required story-continuity updates. Do not repeat other unchanged fields or clear them with empty values.",
		"- When referencing an existing Actor, copy the `actor_id` shown below in backticks exactly. Reuse `template_id` and `field_id` exactly as well.",
		"- When an Actor has no initial definition, choose a template that fits its confirmed role and state needs, then create it in state_changes. Use the established IDs story and world for those system Actors. For new characters, including the player character, use their story-language name as both actor_id and name.",
		"- Templates list every allowed Field ID. Field Definitions provide each field's type, constraints, default, description, and update instruction; a shared definition applies only to its listed Template IDs. Follow both Field description and Update instruction.",
		"- Current State maps exact Field IDs to complete JSON values. `_unset_` means no current value, not zero, false, an empty string, or a template default. Template defaults describe creation, not current state.",
		"- When the story Actor defines 当前事件, set it every turn. Initialize 当前详细地点 when unset and update it when prose changes location. On creation, put both values in initial_state. Opening initialization_guide.required_state_changes must also be filled; an empty state_changes array cannot bypass required updates.",
		"- `replace` writes the complete end-of-turn value. Use `delta` only for an existing number. Do not resubmit fields already consumed by a rule check.",
		"- Use `archive` only for a non-system Actor whose death or permanent departure is confirmed in the narrative. The full historical state is preserved, but the Actor cannot be written or used in checks next turn.",
		"- Use `restore` when an archived Actor actually returns. Both archive and restore require a fact-based `reason`; never infer them from health values or wording alone.",
	}, "\n"), actorStateRuntimeSchemaMarkdown(system)}

	rawActors, _ := state[actorStateRoot].(map[string]any)
	actorIDs := make([]string, 0, len(rawActors))
	for aid := range rawActors {
		actorIDs = append(actorIDs, aid)
	}
	sort.Strings(actorIDs)
	blocks = append(blocks, "## Current State")
	for _, aid := range actorIDs {
		if b := actorStateRuntimeActorMarkdown(system, state, rawActors, aid); b != "" {
			blocks = append(blocks, b)
		}
	}
	if len(actorIDs) == 0 {
		blocks = append(blocks, "> There are no active Actors. Restore an archived Actor only when it truly returns, or create a character from Templates Available to New Actors only when persistent tracking is necessary.")
	}
	if archives, ok := state[actorArchiveRoot].([]ActorArchiveSummary); ok && len(archives) > 0 {
		blocks = append(blocks, "## Archived Actors (Read-only Index)",
			"> This section includes only identity and archive provenance needed to decide whether to restore an Actor. Full archived state is excluded from the next-turn context.")
		for _, a := range archives {
			var sb strings.Builder
			fmt.Fprintf(&sb, "### %s\n\n- Actor ID: %s\n", strings.TrimSpace(firstNonEmptyString(a.Name, a.ActorID)), actorStateRuntimeCode(a.ActorID))
			if a.TemplateID != "" {
				fmt.Fprintf(&sb, "- Template ID: %s\n", actorStateRuntimeCode(a.TemplateID))
			}
			if a.Reason != "" {
				fmt.Fprintf(&sb, "- Archive reason: %s\n", strings.TrimSpace(a.Reason))
			}
			if a.SourceTurnID != "" {
				fmt.Fprintf(&sb, "- Source turn: %s\n", actorStateRuntimeCode(a.SourceTurnID))
			}
			blocks = append(blocks, strings.TrimSpace(sb.String()))
		}
	}
	blocks = append(blocks, actorStateRuntimeSubmissionTemplate(system, rawActors, actorIDs, choiceCount))
	return strings.Join(blocks, "\n\n")
}

func actorStateRuntimeActorMarkdown(system StoryDirectorActorStateSystem, state, rawActors map[string]any, actorID string) string {
	rec, _ := rawActors[actorID].(map[string]any)
	if rec == nil {
		return ""
	}
	tid := normalizeActorStateID(fmt.Sprint(rec["template_id"]))
	tmpl := actorStateTemplateByID(system, tid)
	if tmpl.ID == "" {
		return ""
	}
	name, _ := rec["name"].(string)
	role, _ := rec["role"].(string)
	var sb strings.Builder
	fmt.Fprintf(&sb, "### %s\n\n- Actor ID: %s\n- Template ID: %s\n", strings.TrimSpace(firstNonEmptyString(name, actorID)), actorStateRuntimeCode(actorID), actorStateRuntimeCode(tid))
	if strings.TrimSpace(role) != "" {
		fmt.Fprintf(&sb, "- Role: %s\n", strings.TrimSpace(role))
	}
	if desc := strings.TrimSpace(fmt.Sprint(rec["description"])); desc != "" && desc != "<nil>" {
		fmt.Fprintf(&sb, "- Actor description: %s\n", desc)
	}
	rawState, _ := rec["state"].(map[string]any)
	for _, f := range tmpl.Fields {
		fid := actorStateFieldID(f)
		val := rawState[fid]
		if val == nil && strings.TrimSpace(f.LegacyPath) != "" {
			val = getPathExact(rawState, f.LegacyPath)
		}
		fmt.Fprintf(&sb, "- %s: %s\n", actorStateRuntimeCode(fid), actorStateRuntimeValue(val))
	}
	if traits := actorTraitInstancesFromState(state, actorID); len(traits) > 0 {
		sb.WriteString("\n#### Assigned Traits (Read-only)\n")
		for _, t := range traits {
			fmt.Fprintf(&sb, "\n- %s (Trait ID: %s)", strings.TrimSpace(t.Name), actorStateRuntimeCode(t.TraitID))
			if s := strings.TrimSpace(t.Summary); s != "" {
				fmt.Fprintf(&sb, ": %s", s)
			}
		}
		sb.WriteByte('\n')
	}
	return strings.TrimSpace(sb.String())
}

func actorStateRuntimeSchemaMarkdown(system StoryDirectorActorStateSystem) string {
	type def struct {
		md        string
		templates []string
	}
	var defs []def
	defIdx := map[string]int{}
	var sb strings.Builder
	sb.WriteString("## Templates Available to New Actors\n")
	for _, tmpl := range system.Templates {
		fmt.Fprintf(&sb, "\n### %s (Template ID: %s)\n", strings.TrimSpace(tmpl.Name), actorStateRuntimeCode(tmpl.ID))
		if d := strings.TrimSpace(tmpl.Description); d != "" {
			fmt.Fprintf(&sb, "\n%s\n", d)
		}
		if len(tmpl.TraitRules) > 0 {
			sb.WriteString("\nTraits are assigned automatically by the backend according to template rules. Do not fabricate traits in create parameters.\n")
		}
		fids := make([]string, 0, len(tmpl.Fields))
		for _, f := range tmpl.Fields {
			fids = append(fids, actorStateRuntimeCode(actorStateFieldID(f)))
			md := actorStateRuntimeFieldMarkdown(f)
			i, ok := defIdx[md]
			if !ok {
				i = len(defs)
				defIdx[md] = i
				defs = append(defs, def{md: md})
			}
			defs[i].templates = append(defs[i].templates, actorStateRuntimeCode(tmpl.ID))
		}
		fmt.Fprintf(&sb, "\nField IDs: %s\n", strings.Join(fids, ", "))
	}
	var groups []string
	groupFields := map[string][]string{}
	for _, d := range defs {
		g := strings.Join(d.templates, ", ")
		if _, ok := groupFields[g]; !ok {
			groups = append(groups, g)
		}
		groupFields[g] = append(groupFields[g], d.md)
	}
	sb.WriteString("\n## Field Definitions\n")
	for _, g := range groups {
		fmt.Fprintf(&sb, "\n### Applies to Template IDs: %s\n\n%s\n", g, strings.Join(groupFields[g], "\n\n"))
	}
	return strings.TrimSpace(sb.String())
}

func actorStateRuntimeFieldMarkdown(f ActorStateField) string {
	var parts []string
	if f.Min != nil {
		parts = append(parts, fmt.Sprintf("minimum %v", *f.Min))
	}
	if f.Max != nil {
		parts = append(parts, fmt.Sprintf("maximum %v", *f.Max))
	}
	if len(f.Options) > 0 {
		parts = append(parts, "allowed values "+actorStateRuntimeValue(f.Options))
	}
	constraints := ""
	if len(parts) > 0 {
		constraints = " (" + strings.Join(parts, "; ") + ")"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "- %s: %s%s", actorStateRuntimeCode(actorStateFieldID(f)), f.Type, constraints)
	if f.Default != nil {
		fmt.Fprintf(&sb, "; default=%s", actorStateRuntimeValue(f.Default))
	}
	if f.MaxField != "" {
		fmt.Fprintf(&sb, "; capacity=the same Actor's %s field (initialize both; current must not exceed capacity)", actorStateRuntimeCode(f.MaxField))
	}
	if d := strings.TrimSpace(f.Description); d != "" {
		fmt.Fprintf(&sb, "\n  Field description: %s", d)
	}
	if u := strings.TrimSpace(f.UpdateInstruction); u != "" {
		fmt.Fprintf(&sb, "\n  Update instruction: %s", u)
	}
	return sb.String()
}

func actorStateRuntimeSubmissionTemplate(system StoryDirectorActorStateSystem, rawActors map[string]any, actorIDs []string, choiceCount int) string {
	aid, fid, exVal := "{{actor_id}}", "{{field_id}}", any("{{new_value_matching_field_type}}")
	for _, id := range actorIDs {
		rec, _ := rawActors[id].(map[string]any)
		if tmpl := actorStateTemplateByID(system, normalizeActorStateID(fmt.Sprint(rec["template_id"]))); len(tmpl.Fields) > 0 {
			aid, fid, exVal = id, actorStateFieldID(tmpl.Fields[0]), actorStateRuntimeExampleValue(tmpl.Fields[0])
			break
		}
	}
	choices := make([]string, normalizeStoryChoiceCount(choiceCount))
	for i := range choices {
		choices[i] = fmt.Sprintf("{{next_action_%d}}", i+1)
	}
	ex1, _ := json.Marshal(map[string]any{"state_changes": []map[string]any{{"op": interactivestate.Replace, "actor_id": aid, "field_id": fid, "value": exVal}}, "choices": choices})
	ex2, _ := json.Marshal(map[string]any{
		"op": interactivestate.Create, "actor_id": "{{new_actor_name}}", "template_id": "{{template_id}}", "name": "{{new_actor_name}}",
		"initial_state": map[string]any{"{{string_field_id}}": "{{text_value}}", "{{number_field_id}}": float64(0), "{{bool_field_id}}": false, "{{object_field_id}}": map[string]any{}, "{{list_field_id}}": []any{}},
	})
	ex3, _ := json.Marshal([]map[string]any{
		{"op": interactivestate.Archive, "actor_id": "{{existing_actor_id}}", "reason": "{{confirmed_exit_reason}}"},
		{"op": interactivestate.Restore, "actor_id": "{{archived_actor_id}}", "reason": "{{confirmed_return_reason}}"},
	})
	return fmt.Sprintf("## Submission Parameter Templates\n\nExample update for an existing Actor field. Include required story-continuity and opening initialization updates as well:\n\n```json\n%s\n```\n\nUse an empty state_changes array only when there are no changed or required fields. To create a new Actor, use:\n\n`initial_state` must use real Field IDs from the target template. The keys below are type placeholders and must not be copied literally. number, bool, object, and list fields require native JSON values, not quoted strings. Omit a field that has a default when no reliable new fact overrides it.\n\n```json\n%s\n```\n\nUse `archive` only after an Actor's death or permanent departure is confirmed. Use `restore` only when that Actor truly returns:\n\n```json\n%s\n```\n\nFor nested object fields, use the optional `subpath` string array. Do not construct path strings manually.", ex1, ex2, ex3)
}

func actorStateRuntimeExampleValue(f ActorStateField) any {
	if len(f.Options) > 0 {
		return f.Options[0]
	}
	switch f.Type {
	case "number":
		v := float64(1)
		if f.Min != nil {
			v = *f.Min
		}
		return clampActorStateNumber(v, f)
	case "bool":
		return true
	case "list":
		return []any{"{{new_item}}"}
	case "object":
		return map[string]any{"{{key}}": "{{new_value}}"}
	default:
		return "{{new_string_value}}"
	}
}

func actorStateRuntimeValue(v any) string {
	if v == nil {
		return "_unset_"
	}
	if data, err := json.Marshal(v); err == nil {
		return string(data)
	}
	return "_unreadable_"
}

func actorStateRuntimeCode(v string) string {
	v = strings.ReplaceAll(strings.ReplaceAll(v, "\r", " "), "\n", " ")
	fence := "`"
	for strings.Contains(v, fence) {
		fence += "`"
	}
	if len(fence) > 1 {
		v = " " + v + " "
	}
	return fence + v + fence
}
