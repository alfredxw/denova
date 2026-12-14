package interactive

import (
	interactivestate "denova/internal/interactive/state"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const (
	DefaultActorStateModuleID = "default"
	DefaultActorID            = "protagonist"
	ActorStateSchemaVersion   = 3
	actorStateRoot            = "actors"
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
func actorStateFieldNameKey(v string) string { return cases.Fold().String(normalizeActorStateFieldName(v)) }

func validateActorStateFieldName(v string) error {
	id := normalizeActorStateFieldName(v)
	if id == "" {
		return fmt.Errorf("state field name cannot be empty")
	}
	if strings.Contains(id, "/") {
		return fmt.Errorf("state field name cannot contain '/': %s", id)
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
		ops, actorOps, _, err := buildNewActorStateOps(tmpl, aid, p.ActorName, p.Role, p.Description, p.State, trimBytes(p.Reason, maxInteractiveTextBytes), turnID)
		if err != nil {
			return ActorStatePatchResult{}, err
		}
		if rolled, err := rollActorTraits(system, ActorTraitRollRequest{ActorID: aid, TemplateID: tid}, "actor_create", turnID); err != nil {
			return ActorStatePatchResult{}, err
		} else if len(rolled.Traits) > 0 {
			ops = append(ops, interactivestate.Op{Op: "set", Path: actorStateActorPath(aid, "traits"), Value: rolled.Traits, SourceTurnID: turnID, SourceKind: StateOpSourceActorTrait})
			if res.AssignedTraits == nil {
				res.AssignedTraits = map[string][]ActorTraitInstance{}
			}
			res.AssignedTraits[aid] = rolled.Traits
		}
		if !seen[aid] {
			seen[aid] = true
			res.AppliedActors = append(res.AppliedActors, aid)
			res.CreatedActors = append(res.CreatedActors, aid)
		}
		applyOpsToState(state, ops, actorOps)
		res.Ops = append(res.Ops, ops...)
		res.ActorOps = append(res.ActorOps, actorOps...)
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
		f.ID = f.Name
		if !isValidSchemaFieldType(strings.TrimSpace(f.Type)) {
			f.Type = "string"
		} else {
			f.Type = strings.TrimSpace(f.Type)
		}
		f.MaxField, f.Description, f.UpdateInstruction = normalizeActorStateFieldName(f.MaxField), strings.TrimSpace(f.Description), strings.TrimSpace(f.UpdateInstruction)
		f.Options, f.Group, f.Order = normalizeStringList(f.Options), strings.TrimSpace(f.Group), 0
		if !slices.Contains([]string{"stat", "inline", "block", "list"}, strings.TrimSpace(f.Display)) {
			f.Display = ""
		} else {
			f.Display = strings.TrimSpace(f.Display)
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
	byRef := actorStateFieldsByReference(tmpl)
	out := make(map[string]any, len(values))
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
	if actor == nil {
		return nil
	}
	vals, _ := actor["state"].(map[string]any)
	return vals[normalizeActorStateFieldName(fieldID)]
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
		tid := ""
		if r := actor["template_id"]; r != nil {
			tid = normalizeActorStateID(fmt.Sprint(r))
		}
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
		for legacyPath, fid := range aliases {
			fid = normalizeActorStateFieldName(fid)
			if _, exists := fields[fid]; exists {
				continue
			}
			if val := getPathExact(fields, legacyPath); val != nil {
				for _, m := range snapshot.FieldMigrations[tid] {
					if normalizeActorStateFieldName(m.From) == normalizeActorStateFieldName(legacyPath) && normalizeActorStateFieldName(m.To) == fid {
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
		tid := ""
		if r := actor["template_id"]; r != nil {
			tid = normalizeActorStateID(fmt.Sprint(r))
		}
		if tid == "" {
			tid = firstNonEmptyString("legacy_"+normalizeActorStateID(aid), "legacy_actor")
			if tid == "legacy_" {
				tid = "legacy_actor"
			}
			snapshot.LegacyActorTemplates[aid] = tid
		}
		idx := actorStateTemplateIndex(snapshot.System.Templates, tid)
		if idx < 0 {
			name := strings.TrimSpace(fmt.Sprint(actor["name"]))
			if name == "" || name == "<nil>" {
				name = aid
			}
			snapshot.System.Templates = append(snapshot.System.Templates, ActorStateTemplate{ID: tid, Name: name, Description: "Legacy story-only state fields"})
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
				continue
			}
			tmpl.Fields = append(tmpl.Fields, ActorStateField{Name: lp, Type: legacyActorStateFieldType(v), Order: (len(tmpl.Fields) + 1) * 10})
			aliases[lp] = lp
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
			if normFields := normalizeActorStateFields([]ActorStateField{migs[i].Field}); len(normFields) == 1 {
				migs[i].Field = normFields[0]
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
	path = strings.TrimSpace(path)
	if next, ok := legacyActorStatePath(path); ok {
		return next
	}
	return path
}

func legacyActorStatePath(path string) (string, bool) {
	path = strings.TrimSpace(path)
	if path == "" || strings.HasPrefix(path, actorStateRoot+".") {
		return "", false
	}
	root, _, _ := strings.Cut(path, ".")
	if slices.Contains([]string{"resources", "relations", "attributes", "conditions"}, root) {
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
		n, ok := actorStateNumber(value)
		if !ok {
			return nil, fmt.Errorf("actor state field %s must be a number", fid)
		}
		return clampActorStateNumber(n, field), nil
	case "bool":
		if b, ok := value.(bool); ok {
			return b, nil
		}
		return nil, fmt.Errorf("actor state field %s must be a bool", fid)
	case "enum":
		s := strings.TrimSpace(fmt.Sprint(value))
		if slices.Contains(field.Options, s) {
			return s, nil
		}
		return nil, fmt.Errorf("actor state field %s is not in enum options: %s", fid, s)
	case "object":
		if m, ok := value.(map[string]any); ok {
			return m, nil
		}
		return nil, fmt.Errorf("actor state field %s must be an object", fid)
	case "list":
		if l, ok := value.([]any); ok {
			return l, nil
		}
		return nil, fmt.Errorf("actor state field %s must be a list", fid)
	default:
		return strings.TrimSpace(fmt.Sprint(value)), nil
	}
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
