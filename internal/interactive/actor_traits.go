package interactive

import (
	interactivestate "denova/internal/interactive/state"
	"encoding/json"
	"fmt"
	mathrand "math/rand"
	"sort"
	"strings"
	"time"
)

const (
	StateOpSourceActorTrait = "actor_trait"
	maxActorTraitsPerActor  = maxInteractiveListItems
)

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
	pools := map[string]ActorTraitPool{}
	for _, p := range system.TraitPools {
		pools[p.ID] = p
	}
	for _, tmpl := range system.Templates {
		total := 0
		for _, r := range tmpl.TraitRules {
			p, ok := pools[r.PoolID]
			if !ok || len(p.Traits) == 0 || r.DrawCount > len(p.Traits) {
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
	rules := map[string]ActorTraitRule{}
	for _, r := range tmpl.TraitRules {
		rules[r.PoolID] = r
	}
	for pid := range selByPool {
		if _, ok := rules[pid]; !ok {
			return ActorTraitRollResult{}, fmt.Errorf("actor template %s cannot use trait pool: %s", tmpl.ID, pid)
		}
	}
	pools := map[string]ActorTraitPool{}
	for _, p := range system.TraitPools {
		pools[p.ID] = p
	}
	rng, traits := mathrand.New(mathrand.NewSource(seed)), make([]ActorTraitInstance, 0)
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
	return ActorTraitRollResult{ActorStateID: normalizeDirectorModuleID(req.ActorStateID), ActorID: req.ActorID, TemplateID: tmpl.ID, Seed: seed, Traits: traits}, nil
}

func pickActorTraits(pool ActorTraitPool, count int, selected []string, rng *mathrand.Rand) ([]ActorTraitDefinition, error) {
	byID := map[string]ActorTraitDefinition{}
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
		cands = append(cands[:idx], cands[idx+1:]...)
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
		fid := actorStateFieldID(f)
		if v := normState[fid]; v != nil {
			actorOps = append(actorOps, ActorStateOp{Op: "set", ActorID: actorID, FieldID: fid, Value: v, Reason: reason, SourceTurnID: sourceTurnID})
		}
	}
	return normalizeActorStateOps(actorOps), normState, nil
}

func actorTraitInstancesFromState(state map[string]any, actorID string) []ActorTraitInstance {
	v := getPath(state, actorStateActorPath(actorID, "traits"))
	if v == nil {
		return []ActorTraitInstance{}
	}
	data, err := json.Marshal(v)
	var traits []ActorTraitInstance
	if err != nil || json.Unmarshal(data, &traits) != nil {
		return []ActorTraitInstance{}
	}
	return traits[:min(len(traits), maxActorTraitsPerActor)]
}

func cloneActorStateRoot(state map[string]any) map[string]any {
	if len(state) == 0 {
		return map[string]any{}
	}
	data, err := json.Marshal(state)
	out := map[string]any{}
	if err != nil || json.Unmarshal(data, &out) != nil {
		return map[string]any{}
	}
	return out
}
