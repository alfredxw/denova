package interactive

import (
	interactivestate "denova/internal/interactive/state"
	"encoding/json"
	"fmt"
	mathrand "math/rand"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const (
	DefaultActorStateModuleID = "default"
	DefaultActorID            = "protagonist"
	ActorStateSchemaVersion   = 3
	StateOpSourceActorTrait   = "actor_trait"
	actorStateRoot            = "actors"
	maxActorTraitsPerActor    = maxInteractiveListItems
)

type StoryDirectorActorStateSystem struct {
	Templates     []ActorStateTemplate     `json:"templates,omitempty"`
	InitialActors []ActorStateInitialActor `json:"initial_actors,omitempty"`
	TraitPools    []ActorTraitPool         `json:"trait_pools,omitempty"`
}

type ActorStateTemplate struct {
	ID            string            `json:"id" jsonschema_description:"Stable ASCII Template ID."`
	Name          string            `json:"name" jsonschema_description:"User-visible template name."`
	Description   string            `json:"description,omitempty" jsonschema_description:"Brief description of the template's responsibility."`
	Fields        []ActorStateField `json:"fields,omitempty" jsonschema_description:"Template fields. Add only fields with genuine persistent tracking value."`
	TraitRules    []ActorTraitRule  `json:"trait_rules,omitempty"`
	DisplayGroups []string          `json:"display_groups,omitempty"`
}

type ActorTraitRule struct {
	PoolID    string `json:"pool_id"`
	DrawCount int    `json:"draw_count"`
}

type ActorTraitPool struct {
	ID          string                 `json:"id"`
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	Traits      []ActorTraitDefinition `json:"traits,omitempty"`
}

type ActorTraitDefinition struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Summary string  `json:"summary,omitempty"`
	Weight  float64 `json:"weight,omitempty"`
}

type ActorTraitInstance struct {
	PoolID       string `json:"pool_id"`
	PoolName     string `json:"pool_name,omitempty"`
	TraitID      string `json:"trait_id"`
	Name         string `json:"name"`
	Summary      string `json:"summary,omitempty"`
	SourceKind   string `json:"source_kind,omitempty"`
	SourceID     string `json:"source_id,omitempty"`
	SourceTurnID string `json:"source_turn_id,omitempty"`
}

type ActorTraitSelection struct {
	PoolID   string   `json:"pool_id"`
	TraitIDs []string `json:"trait_ids,omitempty"`
}

type ActorTraitRollRequest struct {
	ActorStateID string                `json:"actor_state_id,omitempty"`
	ActorID      string                `json:"actor_id"`
	TemplateID   string                `json:"template_id"`
	Selections   []ActorTraitSelection `json:"selections,omitempty"`
	Seed         int64                 `json:"seed,omitempty"`
}

type ActorTraitRollResult struct {
	ActorStateID string               `json:"actor_state_id,omitempty"`
	ActorID      string               `json:"actor_id"`
	TemplateID   string               `json:"template_id"`
	Seed         int64                `json:"seed"`
	Traits       []ActorTraitInstance `json:"traits"`
}

type InitialActorTraitRoll struct {
	ActorID    string                `json:"actor_id"`
	Selections []ActorTraitSelection `json:"selections,omitempty"`
	Seed       int64                 `json:"seed,omitempty"`
}

type ActorStateField struct {
	ID                string   `json:"-"`
	Path              string   `json:"-"`
	LegacyPath        string   `json:"-"`
	Name              string   `json:"name" jsonschema_description:"Stable Field ID and user-visible name, unique within its template."`
	Type              string   `json:"type" jsonschema:"enum=number,enum=string,enum=bool,enum=enum,enum=object,enum=list" jsonschema_description:"Field value type; use exactly one of the six listed types."`
	Default           any      `json:"default,omitempty"`
	Min               *float64 `json:"min,omitempty"`
	Max               *float64 `json:"max,omitempty"`
	MaxField          string   `json:"max_field,omitempty" jsonschema_description:"For a numeric resource, the exact Field ID of its numeric capacity in the same template. Mutually exclusive with max; initialize both values together."`
	Options           []string `json:"options,omitempty" jsonschema_description:"Finite allowed values when type=enum."`
	Description       string   `json:"description,omitempty" jsonschema_description:"Information represented by the field and its semantics."`
	UpdateInstruction string   `json:"update_instruction,omitempty" jsonschema_description:"When to update the field and whether to write a complete value or a delta."`
	Order             int      `json:"order,omitempty"`
	Group             string   `json:"group,omitempty"`
	Display           string   `json:"display,omitempty" jsonschema:"enum=stat,enum=inline,enum=block,enum=list" jsonschema_description:"Optional display hint; inferred from value shape when omitted."`
}

type ActorStateSchemaSnapshot struct {
	Version              int                                   `json:"version"`
	Revision             int                                   `json:"revision"`
	System               StoryDirectorActorStateSystem         `json:"system"`
	TRPGSystem           StoryDirectorTRPGSystem               `json:"trpg_system,omitempty"`
	Adaptation           *ActorStateSchemaAdaptationRecord     `json:"adaptation,omitempty"`
	LegacyFieldPaths     map[string]map[string]string          `json:"legacy_field_paths,omitempty"`
	LegacyActorTemplates map[string]string                     `json:"legacy_actor_templates,omitempty"`
	FieldMigrations      map[string][]ActorStateFieldMigration `json:"field_migrations,omitempty"`
}

type ActorStateFieldMigration struct {
	From  string          `json:"from"`
	To    string          `json:"to"`
	Field ActorStateField `json:"field"`
}

type ActorStateOp struct {
	Op           string `json:"op"`
	ActorID      string `json:"actor_id"`
	FieldID      string `json:"field_id"`
	Value        any    `json:"value,omitempty"`
	Reason       string `json:"reason,omitempty"`
	SourceTurnID string `json:"source_turn_id,omitempty"`
	SourceKind   string `json:"source_kind,omitempty"`
	SourceID     string `json:"source_id,omitempty"`
}

type ActorStateInitialActor struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	TemplateID  string         `json:"template_id"`
	Role        string         `json:"role,omitempty"`
	Description string         `json:"description,omitempty"`
	State       map[string]any `json:"state,omitempty"`
}

type ActorStatePatch struct {
	ActorID      string         `json:"actor_id"`
	ActorName    string         `json:"actor_name,omitempty"`
	TemplateID   string         `json:"template_id,omitempty"`
	Role         string         `json:"role,omitempty"`
	Description  string         `json:"description,omitempty"`
	State        map[string]any `json:"state,omitempty"`
	Reason       string         `json:"reason,omitempty"`
	SourceTurnID string         `json:"source_turn_id,omitempty"`
}

type ActorStatePatchResult struct {
	AppliedActors  []string                        `json:"applied_actors"`
	CreatedActors  []string                        `json:"created_actors,omitempty"`
	AssignedTraits map[string][]ActorTraitInstance `json:"assigned_traits,omitempty"`
	Ops            []interactivestate.Op           `json:"ops"`
	ActorOps       []ActorStateOp                  `json:"actor_ops,omitempty"`
}

func normalizeActorStateFieldName(v string) string { return strings.TrimSpace(norm.NFKC.String(v)) }
func actorStateFieldID(f ActorStateField) string {
	return normalizeActorStateFieldName(firstNonEmptyString(f.Name, f.ID, f.Path))
}
func actorStateFieldNameKey(v string) string {
	return cases.Fold().String(normalizeActorStateFieldName(v))
}

func validateActorStateFieldName(v string) error {
	id := normalizeActorStateFieldName(v)
	if id == "" || strings.Contains(id, "/") {
		return fmt.Errorf("state field name cannot be empty or contain '/': %s", id)
	}
	return nil
}

// ValidateActorStatePatches validates initial actor definitions against a State System.
func ValidateActorStatePatches(system StoryDirectorActorStateSystem, patches []ActorStatePatch, sourceTurnID string) (ActorStatePatchResult, error) {
	if len(patches) == 0 {
		return ActorStatePatchResult{}, fmt.Errorf("actor state patches cannot be empty")
	}
	system = normalizeActorStateSystem(system)
	res := ActorStatePatchResult{AppliedActors: []string{}, CreatedActors: []string{}, Ops: []interactivestate.Op{}}
	state, seen := map[string]any{}, map[string]bool{}
	for _, p := range patches {
		aid, tid := normalizeStatePanelActorID(p.ActorID), normalizeActorStateID(p.TemplateID)
		if aid == "" || tid == "" {
			return ActorStatePatchResult{}, fmt.Errorf("actor patch requires actor_id and template_id")
		}
		tmpl := actorStateTemplateByID(system, tid)
		if tmpl.ID == "" {
			return ActorStatePatchResult{}, fmt.Errorf("actor template does not exist: %s", tid)
		}
		turnID := trimBytes(firstNonEmptyString(p.SourceTurnID, sourceTurnID), 128)
		ops, actorOps, _, traits, err := buildNewActorWithTraitsOps(system, tmpl, aid, p.ActorName, p.Role, p.Description, p.State, trimBytes(p.Reason, maxInteractiveTextBytes), turnID, StateOpSourceActorTrait)
		if err != nil {
			return ActorStatePatchResult{}, err
		}
		if len(traits) > 0 {
			if res.AssignedTraits == nil {
				res.AssignedTraits = map[string][]ActorTraitInstance{}
			}
			res.AssignedTraits[aid] = traits
		}
		if !seen[aid] {
			seen[aid] = true
			res.AppliedActors, res.CreatedActors = append(res.AppliedActors, aid), append(res.CreatedActors, aid)
		}
		applyOpsToState(state, ops, actorOps)
		res.Ops, res.ActorOps = append(res.Ops, ops...), append(res.ActorOps, actorOps...)
	}
	if err := validateActorResources(system, state); err != nil {
		return ActorStatePatchResult{}, err
	}
	res.Ops, res.ActorOps = normalizeStateOps(res.Ops), normalizeActorStateOps(res.ActorOps)
	return res, nil
}

func normalizeActorStateSystem(s StoryDirectorActorStateSystem) StoryDirectorActorStateSystem {
	s.TraitPools = normalizeActorTraitPools(s.TraitPools)
	s.Templates = normalizeActorStateTemplates(s.Templates)
	s.InitialActors = normalizeActorStateInitialActors(s.InitialActors, s.Templates)
	return s
}

func normalizeActorStateTemplates(templates []ActorStateTemplate) []ActorStateTemplate {
	out, seen := make([]ActorStateTemplate, 0, len(templates)), map[string]bool{}
	for _, t := range templates {
		if t.ID = normalizeActorStateID(t.ID); t.ID == "" || seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		t.Name, t.Description = strings.TrimSpace(firstNonEmptyString(t.Name, t.ID)), strings.TrimSpace(t.Description)
		t.Fields, t.TraitRules, t.DisplayGroups = normalizeActorStateFields(t.Fields), normalizeActorTraitRules(t.TraitRules), nil
		out = append(out, t)
	}
	return out
}

func normalizeActorStateFields(fields []ActorStateField) []ActorStateField {
	out := make([]ActorStateField, 0, len(fields))
	for _, f := range fields {
		f.LegacyPath = strings.TrimSpace(firstNonEmptyString(f.LegacyPath, f.Path))
		f.Path = f.LegacyPath
		if f.Name = normalizeActorStateFieldName(firstNonEmptyString(f.Name, f.ID, f.LegacyPath)); f.Name == "" {
			continue
		}
		f.ID, f.Type = f.Name, strings.TrimSpace(f.Type)
		if !isValidSchemaFieldType(f.Type) {
			f.Type = "string"
		}
		f.MaxField, f.Description, f.UpdateInstruction = normalizeActorStateFieldName(f.MaxField), strings.TrimSpace(f.Description), strings.TrimSpace(f.UpdateInstruction)
		f.Options, f.Group, f.Order, f.Display = normalizeStringList(f.Options), strings.TrimSpace(f.Group), 0, strings.TrimSpace(f.Display)
		if !slices.Contains([]string{"stat", "inline", "block", "list"}, f.Display) {
			f.Display = ""
		}
		out = append(out, f)
	}
	return out
}

func normalizeActorStateInitialActors(actors []ActorStateInitialActor, templates []ActorStateTemplate) []ActorStateInitialActor {
	byID := make(map[string]ActorStateTemplate, len(templates))
	for _, t := range templates {
		byID[t.ID] = t
	}
	out, seen := make([]ActorStateInitialActor, 0, len(actors)), map[string]bool{}
	for _, a := range actors {
		a.ID, a.TemplateID = normalizeStatePanelActorID(a.ID), normalizeActorStateID(a.TemplateID)
		tmpl, ok := byID[a.TemplateID]
		if a.ID == "" || seen[a.ID] || !ok {
			continue
		}
		seen[a.ID] = true
		a.Name, a.Role, a.Description = strings.TrimSpace(firstNonEmptyString(a.Name, a.ID)), strings.TrimSpace(firstNonEmptyString(a.Role, a.TemplateID)), strings.TrimSpace(a.Description)
		a.State = normalizeActorStateMapForTemplate(a.State, tmpl)
		out = append(out, a)
	}
	return out
}

func normalizeActorStateMapForTemplate(values map[string]any, tmpl ActorStateTemplate) map[string]any {
	if len(values) == 0 {
		return nil
	}
	byRef, out := actorStateFieldsByReference(tmpl), make(map[string]any, len(values))
	for ref, v := range values {
		if f, ok := byRef[actorStateFieldNameKey(ref)]; ok {
			out[actorStateFieldID(f)] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func actorStateFieldsByReference(tmpl ActorStateTemplate) map[string]ActorStateField {
	res := make(map[string]ActorStateField, len(tmpl.Fields)*3)
	for _, f := range normalizeActorStateFields(tmpl.Fields) {
		for _, ref := range []string{actorStateFieldID(f), f.Name, f.LegacyPath, f.Path} {
			if k := actorStateFieldNameKey(ref); k != "" {
				res[k] = f
			}
		}
	}
	return res
}

func actorStateFieldByID(tmpl ActorStateTemplate, fid string) (ActorStateField, bool) {
	f, ok := actorStateFieldsByReference(tmpl)[actorStateFieldNameKey(fid)]
	return f, ok
}

func actorStateFieldValue(state map[string]any, actorID, fieldID string) any {
	actor, _ := getPath(state, actorStateRoot+"."+normalizeStatePanelActorID(actorID)).(map[string]any)
	vals, _ := actor["state"].(map[string]any)
	return vals[normalizeActorStateFieldName(fieldID)]
}

func rawActorTemplateID(actor map[string]any) string {
	if r := actor["template_id"]; r != nil {
		return normalizeActorStateID(fmt.Sprint(r))
	}
	return ""
}

func applyLegacyActorStateAliases(state map[string]any, snapshot *ActorStateSchemaSnapshot) {
	if snapshot == nil || len(snapshot.LegacyFieldPaths) == 0 {
		return
	}
	actors, _ := state[actorStateRoot].(map[string]any)
	for aid, raw := range actors {
		actor, _ := raw.(map[string]any)
		if actor == nil {
			continue
		}
		tid := rawActorTemplateID(actor)
		if tid == "" {
			if tid = normalizeActorStateID(snapshot.LegacyActorTemplates[aid]); tid != "" {
				actor["template_id"] = tid
			}
		}
		aliases := snapshot.LegacyFieldPaths[tid]
		if len(aliases) == 0 {
			continue
		}
		fields, _ := actor["state"].(map[string]any)
		if fields == nil {
			fields = map[string]any{}
			actor["state"] = fields
		}
		for lp, fid := range aliases {
			fid = normalizeActorStateFieldName(fid)
			if _, exists := fields[fid]; exists {
				continue
			}
			if val := getPathExact(fields, lp); val != nil {
				for _, m := range snapshot.FieldMigrations[tid] {
					if normalizeActorStateFieldName(m.From) == normalizeActorStateFieldName(lp) && normalizeActorStateFieldName(m.To) == fid {
						if conv, ok := coerceActorStateFieldValue(val, m.Field); ok {
							val = conv
						} else {
							val = m.Field.Default
						}
						break
					}
				}
				fields[fid] = val
			}
		}
		actors[aid] = actor
	}
}

func enrichLegacyActorStateSchema(snapshot *ActorStateSchemaSnapshot, state map[string]any) {
	actors, _ := state[actorStateRoot].(map[string]any)
	if snapshot == nil || len(actors) == 0 {
		return
	}
	if snapshot.LegacyFieldPaths == nil {
		snapshot.LegacyFieldPaths = map[string]map[string]string{}
	}
	if snapshot.LegacyActorTemplates == nil {
		snapshot.LegacyActorTemplates = map[string]string{}
	}
	for aid, raw := range actors {
		actor, _ := raw.(map[string]any)
		fields, _ := actor["state"].(map[string]any)
		if actor == nil || len(fields) == 0 {
			continue
		}
		tid := rawActorTemplateID(actor)
		if tid == "" {
			if normAID := normalizeActorStateID(aid); normAID != "" {
				tid = "legacy_" + normAID
			} else {
				tid = "legacy_actor"
			}
			snapshot.LegacyActorTemplates[aid] = tid
		}
		idx := actorStateTemplateIndex(snapshot.System.Templates, tid)
		if idx < 0 {
			name, _ := actor["name"].(string)
			snapshot.System.Templates = append(snapshot.System.Templates, ActorStateTemplate{ID: tid, Name: firstNonEmptyString(name, aid), Description: "Legacy story-only state fields"})
			idx = len(snapshot.System.Templates) - 1
		}
		tmpl := &snapshot.System.Templates[idx]
		aliases := snapshot.LegacyFieldPaths[tid]
		if aliases == nil {
			aliases = map[string]string{}
			snapshot.LegacyFieldPaths[tid] = aliases
		}
		leaves := map[string]any{}
		collectLegacyActorStateLeaves("", fields, leaves)
		for lp, v := range leaves {
			if strings.TrimSpace(lp) == "" || aliases[lp] != "" {
				continue
			}
			if f, ok := actorStateFieldByID(*tmpl, lp); ok {
				aliases[lp] = actorStateFieldID(f)
			} else {
				tmpl.Fields = append(tmpl.Fields, ActorStateField{Name: lp, Type: legacyActorStateFieldType(v), Order: (len(tmpl.Fields) + 1) * 10})
				aliases[lp] = lp
			}
		}
	}
	if len(snapshot.LegacyFieldPaths) == 0 {
		snapshot.LegacyFieldPaths = nil
	}
	if len(snapshot.LegacyActorTemplates) == 0 {
		snapshot.LegacyActorTemplates = nil
	}
	snapshot.System = normalizeActorStateSystem(snapshot.System)
}

func collectLegacyActorStateLeaves(prefix string, values, out map[string]any) {
	for k, v := range values {
		p := strings.TrimSpace(k)
		if prefix != "" {
			p = prefix + "." + p
		}
		if nested, ok := v.(map[string]any); ok && len(nested) > 0 {
			collectLegacyActorStateLeaves(p, nested, out)
		} else {
			out[p] = v
		}
	}
}

func legacyActorStateFieldType(v any) string {
	switch v.(type) {
	case bool:
		return "bool"
	case float32, float64, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return "number"
	case []any, []string:
		return "list"
	case map[string]any:
		return "object"
	default:
		return "string"
	}
}

func FreezeActorStateSchemaWithRules(system StoryDirectorActorStateSystem, trpg StoryDirectorTRPGSystem, includeLegacy bool) *ActorStateSchemaSnapshot {
	system = normalizeActorStateSystem(system)
	legacy := map[string]map[string]string{}
	for ti := range system.Templates {
		tmpl := &system.Templates[ti]
		for fi := range tmpl.Fields {
			f := &tmpl.Fields[fi]
			if includeLegacy && strings.TrimSpace(f.LegacyPath) != "" {
				if legacy[tmpl.ID] == nil {
					legacy[tmpl.ID] = map[string]string{}
				}
				legacy[tmpl.ID][strings.TrimSpace(f.LegacyPath)] = actorStateFieldID(*f)
			}
			f.ID, f.Path, f.LegacyPath = "", "", ""
		}
	}
	if len(legacy) == 0 {
		legacy = nil
	}
	return &ActorStateSchemaSnapshot{Version: ActorStateSchemaVersion, Revision: 1, System: system, TRPGSystem: normalizeFrozenTRPGSystem(trpg), LegacyFieldPaths: legacy}
}

func actorStateSystemFromSnapshot(s *ActorStateSchemaSnapshot, fallback StoryDirectorActorStateSystem) StoryDirectorActorStateSystem {
	if s != nil && s.Version > 0 && len(s.System.Templates) > 0 {
		return normalizeActorStateSystem(s.System)
	}
	return normalizeActorStateSystem(fallback)
}

func normalizeActorStateSchemaSnapshot(s *ActorStateSchemaSnapshot) *ActorStateSchemaSnapshot {
	if s == nil {
		return nil
	}
	n := *s
	if n.Version <= 0 {
		n.Version = ActorStateSchemaVersion
	}
	if n.Revision <= 0 {
		n.Revision = 1
	}
	n.System, n.TRPGSystem = normalizeActorStateSystem(n.System), normalizeFrozenTRPGSystem(n.TRPGSystem)
	for ti := range n.System.Templates {
		for fi := range n.System.Templates[ti].Fields {
			f := &n.System.Templates[ti].Fields[fi]
			f.ID, f.Path, f.LegacyPath = "", "", ""
		}
	}
	for tid, migs := range n.FieldMigrations {
		for i := range migs {
			migs[i].From, migs[i].To = normalizeActorStateFieldName(migs[i].From), normalizeActorStateFieldName(migs[i].To)
			if nf := normalizeActorStateFields([]ActorStateField{migs[i].Field}); len(nf) == 1 {
				migs[i].Field = nf[0]
			}
		}
		n.FieldMigrations[tid] = migs
	}
	return &n
}

func normalizeFrozenTRPGSystem(s StoryDirectorTRPGSystem) StoryDirectorTRPGSystem {
	s.RuleTemplates = normalizeRuleChecks(s.RuleTemplates)
	return s
}

func validateActorStateSystem(system StoryDirectorActorStateSystem) error {
	for _, tmpl := range normalizeActorStateSystem(system).Templates {
		seen := map[string]string{}
		for _, f := range tmpl.Fields {
			fid := actorStateFieldID(f)
			if err := validateActorStateFieldName(fid); err != nil {
				return fmt.Errorf("actor template %s: %w", tmpl.ID, err)
			}
			k := actorStateFieldNameKey(fid)
			if prev, dup := seen[k]; dup {
				return fmt.Errorf("actor template %s duplicate field name: %s / %s", tmpl.ID, prev, fid)
			}
			seen[k] = fid
		}
		if err := validateActorResourceFields(tmpl); err != nil {
			return err
		}
	}
	return nil
}

func actorStateEmpty(s StoryDirectorActorStateSystem) bool {
	return len(s.Templates) == 0 && len(s.InitialActors) == 0 && len(s.TraitPools) == 0
}
func actorStateActorPath(actorID, field string) string {
	return actorStateRoot + "." + normalizeStatePanelActorID(actorID) + "." + strings.TrimSpace(field)
}
func actorStateFieldPath(actorID, fieldPath string) string {
	return actorStateActorPath(actorID, "state."+strings.TrimSpace(fieldPath))
}

func normalizeActorStateID(id string) string {
	var sb strings.Builder
	for _, r := range strings.TrimSpace(id) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func normalizeStatePanelActorID(id string) string {
	var sb strings.Builder
	for _, r := range strings.TrimSpace(norm.NFKC.String(id)) {
		if !unicode.IsControl(r) && r != '.' {
			sb.WriteRune(r)
		}
	}
	return strings.TrimSpace(sb.String())
}

func canonicalStatePath(path string) string {
	if next, ok := legacyActorStatePath(path); ok {
		return next
	}
	return strings.TrimSpace(path)
}

func legacyActorStatePath(path string) (string, bool) {
	path = strings.TrimSpace(path)
	if path == "" || strings.HasPrefix(path, actorStateRoot+".") {
		return "", false
	}
	if root, _, _ := strings.Cut(path, "."); slices.Contains([]string{"resources", "relations", "attributes", "conditions"}, root) {
		return actorStateFieldPath(DefaultActorID, path), true
	}
	return "", false
}

func actorStateTemplateByID(system StoryDirectorActorStateSystem, id string) ActorStateTemplate {
	id = normalizeActorStateID(id)
	for _, t := range normalizeActorStateSystem(system).Templates {
		if t.ID == id {
			return t
		}
	}
	return ActorStateTemplate{}
}

func normalizeActorStateValue(field ActorStateField, value any) (any, error) {
	fid := actorStateFieldID(field)
	switch field.Type {
	case "number":
		if n, ok := actorStateNumber(value); ok {
			return clampActorStateNumber(n, field), nil
		}
	case "bool":
		if b, ok := value.(bool); ok {
			return b, nil
		}
	case "enum":
		if s := strings.TrimSpace(fmt.Sprint(value)); slices.Contains(field.Options, s) {
			return s, nil
		}
		return nil, fmt.Errorf("actor state field %s is not in enum options: %v", fid, value)
	case "object":
		if m, ok := value.(map[string]any); ok {
			return m, nil
		}
	case "list":
		if l, ok := value.([]any); ok {
			return l, nil
		}
	default:
		return strings.TrimSpace(fmt.Sprint(value)), nil
	}
	return nil, fmt.Errorf("actor state field %s must be a %s", fid, field.Type)
}

func actorStateNumber(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func traitPoolIndex(pools []ActorTraitPool) map[string]ActorTraitPool {
	out := make(map[string]ActorTraitPool, len(pools))
	for _, p := range pools {
		out[p.ID] = p
	}
	return out
}

func normalizeActorTraitPools(pools []ActorTraitPool) []ActorTraitPool {
	out, seen := make([]ActorTraitPool, 0, len(pools)), map[string]bool{}
	for _, p := range pools {
		if p.ID = normalizeActorStateID(p.ID); p.ID == "" || seen[p.ID] {
			continue
		}
		seen[p.ID] = true
		p.Name, p.Description = strings.TrimSpace(firstNonEmptyString(p.Name, p.ID)), strings.TrimSpace(p.Description)
		defs, seenDef := make([]ActorTraitDefinition, 0, len(p.Traits)), map[string]bool{}
		for _, t := range p.Traits {
			if t.ID = normalizeActorStateID(t.ID); t.ID == "" || seenDef[t.ID] {
				continue
			}
			seenDef[t.ID] = true
			t.Name, t.Summary = strings.TrimSpace(firstNonEmptyString(t.Name, t.ID)), strings.TrimSpace(t.Summary)
			if t.Weight <= 0 {
				t.Weight = 1
			}
			defs = append(defs, t)
		}
		p.Traits = defs
		out = append(out, p)
	}
	return out
}

func normalizeActorTraitRules(rules []ActorTraitRule) []ActorTraitRule {
	out, seen := make([]ActorTraitRule, 0, len(rules)), map[string]bool{}
	for _, r := range rules {
		if r.PoolID = normalizeActorStateID(r.PoolID); r.PoolID == "" || seen[r.PoolID] {
			continue
		}
		seen[r.PoolID] = true
		if r.DrawCount <= 0 {
			r.DrawCount = 1
		}
		out = append(out, r)
	}
	return out
}

func validateActorTraitSystem(system StoryDirectorActorStateSystem) error {
	system = normalizeActorStateSystem(system)
	pools := traitPoolIndex(system.TraitPools)
	for _, tmpl := range system.Templates {
		total := 0
		for _, r := range tmpl.TraitRules {
			if p, ok := pools[r.PoolID]; !ok || len(p.Traits) == 0 || r.DrawCount > len(p.Traits) {
				return fmt.Errorf("actor template %s invalid trait rule for pool %s", tmpl.ID, r.PoolID)
			}
			total += r.DrawCount
		}
		if total > maxActorTraitsPerActor {
			return fmt.Errorf("actor template %s exceeds max traits %d", tmpl.ID, maxActorTraitsPerActor)
		}
	}
	return nil
}

func RollActorTraits(system StoryDirectorActorStateSystem, req ActorTraitRollRequest) (ActorTraitRollResult, error) {
	return rollActorTraits(system, req, "trait_roll", "")
}

func rollActorTraits(system StoryDirectorActorStateSystem, req ActorTraitRollRequest, sourceKind, sourceTurnID string) (ActorTraitRollResult, error) {
	system = normalizeActorStateSystem(system)
	if err := validateActorTraitSystem(system); err != nil {
		return ActorTraitRollResult{}, err
	}
	req.ActorID, req.TemplateID = normalizeStatePanelActorID(req.ActorID), normalizeActorStateID(req.TemplateID)
	if req.ActorID == "" {
		return ActorTraitRollResult{}, fmt.Errorf("trait roll requires actor_id")
	}
	tmpl := actorStateTemplateByID(system, req.TemplateID)
	if tmpl.ID == "" {
		return ActorTraitRollResult{}, fmt.Errorf("actor template does not exist: %s", req.TemplateID)
	}
	seed := req.Seed
	if seed == 0 {
		seed = time.Now().UnixNano()
	}
	selByPool := map[string][]string{}
	for _, s := range req.Selections {
		pid := normalizeActorStateID(s.PoolID)
		if pid == "" || selByPool[pid] != nil {
			return ActorTraitRollResult{}, fmt.Errorf("invalid or duplicate trait pool selection: %s", s.PoolID)
		}
		ids, seen := make([]string, 0, len(s.TraitIDs)), map[string]bool{}
		for _, id := range s.TraitIDs {
			if id = normalizeActorStateID(id); id != "" && !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		selByPool[pid] = ids
	}
	for pid := range selByPool {
		if !slices.ContainsFunc(tmpl.TraitRules, func(r ActorTraitRule) bool { return r.PoolID == pid }) {
			return ActorTraitRollResult{}, fmt.Errorf("actor template %s cannot use trait pool: %s", tmpl.ID, pid)
		}
	}
	pools, rng, traits := traitPoolIndex(system.TraitPools), mathrand.New(mathrand.NewSource(seed)), []ActorTraitInstance{}
	for _, r := range tmpl.TraitRules {
		pool, selected := pools[r.PoolID], selByPool[r.PoolID]
		if len(selected) > r.DrawCount {
			return ActorTraitRollResult{}, fmt.Errorf("trait pool %s allows at most %d selections", r.PoolID, r.DrawCount)
		}
		picked, err := pickActorTraits(pool, r.DrawCount, selected, rng)
		if err != nil {
			return ActorTraitRollResult{}, err
		}
		sourceID := fmt.Sprintf("trait-roll:%s:%s:%d", req.ActorID, pool.ID, seed)
		for _, t := range picked {
			traits = append(traits, ActorTraitInstance{PoolID: pool.ID, PoolName: pool.Name, TraitID: t.ID, Name: t.Name, Summary: t.Summary, SourceKind: sourceKind, SourceID: sourceID, SourceTurnID: sourceTurnID})
		}
	}
	return ActorTraitRollResult{ActorStateID: NormalizeStoryDirectorID(req.ActorStateID), ActorID: req.ActorID, TemplateID: tmpl.ID, Seed: seed, Traits: traits}, nil
}

func pickActorTraits(pool ActorTraitPool, count int, selected []string, rng *mathrand.Rand) ([]ActorTraitDefinition, error) {
	byID := make(map[string]ActorTraitDefinition, len(pool.Traits))
	for _, t := range pool.Traits {
		byID[t.ID] = t
	}
	picked, used := make([]ActorTraitDefinition, 0, count), map[string]bool{}
	for _, id := range selected {
		t, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("trait %s not found in pool %s", id, pool.ID)
		}
		if !used[id] {
			used[id] = true
			picked = append(picked, t)
		}
	}
	cands := make([]ActorTraitDefinition, 0, len(pool.Traits))
	for _, t := range pool.Traits {
		if !used[t.ID] {
			cands = append(cands, t)
		}
	}
	for len(picked) < count && len(cands) > 0 {
		idx := weightedActorTraitIndex(cands, rng)
		picked = append(picked, cands[idx])
		cands = slices.Delete(cands, idx, idx+1)
	}
	if len(picked) != count {
		return nil, fmt.Errorf("trait pool %s cannot draw %d distinct traits", pool.ID, count)
	}
	return picked, nil
}

func weightedActorTraitIndex(traits []ActorTraitDefinition, rng *mathrand.Rand) int {
	total := 0.0
	for _, t := range traits {
		total += t.Weight
	}
	if total <= 0 {
		return rng.Intn(len(traits))
	}
	target := rng.Float64() * total
	for i, t := range traits {
		if target -= t.Weight; target <= 0 {
			return i
		}
	}
	return len(traits) - 1
}

func BuildActorStateInitialChanges(system StoryDirectorActorStateSystem, rolls []InitialActorTraitRoll) ([]interactivestate.Op, []ActorStateOp, error) {
	system = normalizeActorStateSystem(system)
	if actorStateEmpty(system) {
		return nil, nil, nil
	}
	if err := validateActorTraitSystem(system); err != nil {
		return nil, nil, err
	}
	rollByActor := map[string]InitialActorTraitRoll{}
	for _, r := range rolls {
		r.ActorID = normalizeStatePanelActorID(r.ActorID)
		if r.ActorID == "" || rollByActor[r.ActorID].ActorID != "" {
			return nil, nil, fmt.Errorf("invalid or duplicate initial trait roll for actor %q", r.ActorID)
		}
		rollByActor[r.ActorID] = r
	}
	known, ops, actorOps := map[string]bool{}, []interactivestate.Op{}, []ActorStateOp{}
	for _, a := range system.InitialActors {
		known[a.ID] = true
		tmpl := actorStateTemplateByID(system, a.TemplateID)
		if tmpl.ID == "" {
			continue
		}
		baseOps, baseActorOps, _, err := buildNewActorStateOps(tmpl, a.ID, a.Name, a.Role, a.Description, a.State, "", "")
		if err != nil {
			return nil, nil, err
		}
		ops, actorOps = append(ops, baseOps...), append(actorOps, baseActorOps...)
		r := rollByActor[a.ID]
		res, err := rollActorTraits(system, ActorTraitRollRequest{ActorID: a.ID, TemplateID: a.TemplateID, Selections: r.Selections, Seed: r.Seed}, "initial_trait_roll", "story_create")
		if err != nil {
			return nil, nil, err
		}
		if len(res.Traits) > 0 {
			ops = append(ops, interactivestate.Op{Op: "set", Path: actorStateActorPath(a.ID, "traits"), Value: res.Traits, SourceKind: StateOpSourceActorTrait, SourceID: fmt.Sprintf("initial-traits:%s:%d", a.ID, res.Seed)})
		}
	}
	for aid := range rollByActor {
		if !known[aid] {
			return nil, nil, fmt.Errorf("initial trait roll target is not an initial actor: %s", aid)
		}
	}
	return normalizeStateOps(ops), normalizeActorStateOps(actorOps), nil
}

func buildNewActorWithTraitsOps(system StoryDirectorActorStateSystem, tmpl ActorStateTemplate, actorID, name, role, desc string, state map[string]any, reason, sourceTurnID, traitSourceKind string) ([]interactivestate.Op, []ActorStateOp, map[string]any, []ActorTraitInstance, error) {
	ops, actorOps, normState, err := buildNewActorStateOps(tmpl, actorID, name, role, desc, state, reason, sourceTurnID)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	rolled, err := rollActorTraits(system, ActorTraitRollRequest{ActorID: actorID, TemplateID: tmpl.ID}, "actor_create", sourceTurnID)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if len(rolled.Traits) > 0 {
		ops = append(ops, interactivestate.Op{Op: "set", Path: actorStateActorPath(actorID, "traits"), Value: rolled.Traits, SourceTurnID: sourceTurnID, SourceKind: traitSourceKind})
	}
	return ops, actorOps, normState, rolled.Traits, nil
}

func buildNewActorStateOps(tmpl ActorStateTemplate, actorID, name, role, desc string, state map[string]any, reason, sourceTurnID string) ([]interactivestate.Op, []ActorStateOp, map[string]any, error) {
	ops := []interactivestate.Op{
		{Op: "set", Path: actorStateActorPath(actorID, "id"), Value: actorID, Reason: reason, SourceTurnID: sourceTurnID},
		{Op: "set", Path: actorStateActorPath(actorID, "name"), Value: trimBytes(firstNonEmptyString(name, actorID), 128), Reason: reason, SourceTurnID: sourceTurnID},
		{Op: "set", Path: actorStateActorPath(actorID, "template_id"), Value: tmpl.ID, Reason: reason, SourceTurnID: sourceTurnID},
		{Op: "set", Path: actorStateActorPath(actorID, "role"), Value: trimBytes(firstNonEmptyString(role, tmpl.ID), 128), Reason: reason, SourceTurnID: sourceTurnID},
	}
	if strings.TrimSpace(desc) != "" {
		ops = append(ops, interactivestate.Op{Op: "set", Path: actorStateActorPath(actorID, "description"), Value: trimBytes(desc, maxInteractiveTextBytes), Reason: reason, SourceTurnID: sourceTurnID})
	}
	actorOps, normState, err := buildActorStateValueOps(tmpl, actorID, state, reason, sourceTurnID)
	if err != nil {
		return nil, nil, nil, err
	}
	return normalizeStateOps(ops), actorOps, normState, nil
}

func buildActorStateValueOps(tmpl ActorStateTemplate, actorID string, state map[string]any, reason, sourceTurnID string) ([]ActorStateOp, map[string]any, error) {
	byRef, normState := actorStateFieldsByReference(tmpl), map[string]any{}
	for _, f := range tmpl.Fields {
		if f.Default != nil {
			normState[actorStateFieldID(f)] = f.Default
		}
	}
	keys := make([]string, 0, len(state))
	for k := range state {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, rk := range keys {
		if state[rk] == nil {
			continue
		}
		f, ok := byRef[actorStateFieldNameKey(strings.TrimSpace(rk))]
		if !ok {
			return nil, nil, fmt.Errorf("actor state field not in template: actor=%s template=%s field=%s", actorID, tmpl.ID, rk)
		}
		v, err := normalizeActorStateValue(f, state[rk])
		if err != nil {
			return nil, nil, err
		}
		normState[actorStateFieldID(f)] = v
	}
	actorOps := make([]ActorStateOp, 0, len(normState))
	for _, f := range tmpl.Fields {
		if fid := actorStateFieldID(f); normState[fid] != nil {
			actorOps = append(actorOps, ActorStateOp{Op: "set", ActorID: actorID, FieldID: fid, Value: normState[fid], Reason: reason, SourceTurnID: sourceTurnID})
		}
	}
	return normalizeActorStateOps(actorOps), normState, nil
}

func actorTraitInstancesFromState(state map[string]any, actorID string) []ActorTraitInstance {
	v := getPath(state, actorStateActorPath(actorID, "traits"))
	if v == nil {
		return []ActorTraitInstance{}
	}
	var traits []ActorTraitInstance
	if data, err := json.Marshal(v); err != nil || json.Unmarshal(data, &traits) != nil {
		return []ActorTraitInstance{}
	}
	return traits[:min(len(traits), maxActorTraitsPerActor)]
}

func cloneActorStateRoot(state map[string]any) map[string]any {
	if len(state) == 0 {
		return map[string]any{}
	}
	if out, err := jsonClone(state); err == nil && out != nil {
		return out
	}
	return map[string]any{}
}
