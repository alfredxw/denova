package resourceexchange

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"denova/config"
	"denova/internal/agents/skills"
	"denova/internal/book/lore"
	"denova/internal/platform"
	"denova/internal/revisionfile"
	"github.com/google/uuid"
	toml "github.com/pelletier/go-toml/v2"
)

type updateReview struct {
	choices          map[string]map[string]string
	items            []UpdateItem
	overrideByDetail bool
	confirm          *ConfirmReview
	duplicates       []ImportDuplicate
	overrides        []string
	skipped          []string
	changed          []string
	unreviewed       []string
}

func (r *updateReview) decide(resource, member, name, sourceBase, sourceNext, localBase, localNow, localNext string) (apply, acknowledge bool) {
	item := UpdateItem{ResourceID: resource, MemberID: member, Name: name}
	acknowledge = true
	switch {
	case localBase == "":
		item.State, apply = "create", true
	case localNow == localNext:
		item.State = "unchanged"
	case sourceBase != "" && sourceBase == sourceNext:
		item.State = "keep"
		if localNow == localBase {
			item.State = "unchanged"
		}
	case localNow == localBase:
		item.State, apply = "update", true
	default:
		item.Conflict, item.Resolution = true, r.choices[resource][member]
		switch item.Resolution {
		case "keep":
			item.State = "keep"
		case "remote":
			item.State, apply = "update", true
		default:
			item.State, acknowledge = "conflict", false
		}
	}
	item.Missing = !apply && localNow == "missing"
	r.items = append(r.items, item)
	return
}

func (r *updateReview) pending(resource string) bool {
	return slices.ContainsFunc(r.items, func(it UpdateItem) bool {
		return it.ResourceID == resource && (it.State == "conflict" || it.State == "blocked" || it.Missing)
	})
}

func (r *updateReview) validate() error {
	for res, members := range r.choices {
		for mem, choice := range members {
			if choice != "" && choice != "keep" && choice != "remote" {
				return fmt.Errorf("invalid update resolution for %s/%s", res, mem)
			}
		}
	}
	if r.confirm != nil {
		for name, choice := range r.confirm.Choices {
			if choice != "keep" && choice != "override" {
				return fmt.Errorf("invalid override choice for %s", name)
			}
			if _, ok := r.confirmDuplicate(name); !ok {
				return fmt.Errorf("override choice for %s not present in the reviewed duplicates", name)
			}
		}
	}
	return nil
}

func (r *updateReview) confirmDuplicate(name string) (ImportDuplicate, bool) {
	if r.confirm != nil {
		for _, dup := range r.confirm.Duplicates {
			if dup.Name == name {
				return dup, true
			}
		}
	}
	return ImportDuplicate{}, false
}

func reviewedSource(candidate PackagePreview) string {
	type entry struct {
		Resource
		Digest string
	}
	resources := make([]entry, 0, len(candidate.Resources))
	for _, r := range candidate.Resources {
		resources = append(resources, entry{r.Resource, r.Digest})
	}
	slices.SortFunc(resources, func(a, b entry) int { return strings.Compare(a.ID, b.ID) })
	raw, _ := json.Marshal(struct {
		Package   PackageInfo
		Resources []entry
		Defaults  *PackageGameDefaults
	}{candidate.Package, resources, candidate.GameDefaults})
	return revisionfile.Revision(raw)
}

func digestMap(v map[string]string) string {
	raw, _ := json.Marshal(v)
	return revisionfile.Revision(raw)
}

func (s *Service) savePlan(ctx context.Context, plan Plan) (Plan, error) {
	_, err := writeJSONFile(ctx, filepath.Join(s.root, "resource-exchange", "plans", plan.ID+".json"), revisionfile.MissingRevision, plan)
	return plan, err
}

func (s *Service) ReadPlan(ctx context.Context, id string) (Plan, error) {
	file, err := uuidSubPath(s.root, "plans", id, ".json")
	if err != nil {
		return Plan{}, err
	}
	snap, err := revisionfile.Read(ctx, file)
	if err != nil {
		return Plan{}, err
	}
	var plan Plan
	if err := json.Unmarshal(snap.Content, &plan); err != nil {
		return Plan{}, err
	}
	if plan.ID != id {
		return Plan{}, fmt.Errorf("invalid plan identity")
	}
	return plan, nil
}

func (s *Service) DiscardPlan(id string) error {
	file, err := uuidSubPath(s.root, "plans", id, ".json")
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (s *Service) Plan(ctx context.Context, request PlanRequest) (Plan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	preview, dir, err := s.loadPreview(request.PreviewID)
	if err != nil {
		return Plan{}, err
	}
	idx := slices.IndexFunc(preview.Candidates, func(it PackagePreview) bool { return it.ID == request.CandidateID })
	if idx < 0 {
		return Plan{}, fmt.Errorf("package candidate not found")
	}
	candidate := preview.Candidates[idx]
	selected, err := selectResources(candidate.Resources, request.Resources)
	if err != nil {
		return Plan{}, err
	}
	if request.SharedResources != "" && request.SharedResources != "reuse" && request.SharedResources != "copy" {
		return Plan{}, fmt.Errorf("invalid shared resource import choice")
	}
	mode := firstNonEmpty(request.UpdateMode, "manual")
	if !slices.Contains([]string{"manual", "notify", "auto_apply"}, mode) {
		return Plan{}, fmt.Errorf("invalid update mode")
	}
	review := &updateReview{choices: request.Resolutions, overrideByDetail: request.OverrideByDetail, confirm: request.ConfirmReview}
	if err := review.validate(); err != nil {
		return Plan{}, err
	}
	now := time.Now().UTC()
	installation := Installation{ID: uuid.NewString(), Package: candidate.Package, Source: preview.Source, ProjectID: request.ProjectID, Tracking: "tracked", UpdateMode: mode, CreatedAt: now, UpdatedAt: now, Bindings: []Binding{}}
	var old Installation
	recordRevision := revisionfile.MissingRevision
	if request.InstallationID != "" {
		var snap revisionfile.Snapshot
		if old, snap, err = s.loadInstallation(ctx, request.InstallationID); err != nil {
			return Plan{}, err
		}
		recordRevision = snap.Revision
		if old.Package.ID != candidate.Package.ID || old.Tracking != "tracked" {
			return Plan{}, fmt.Errorf("update package identity differs")
		}
		if preview.Source.Kind == "file" && old.Source.Kind != "file" {
			installation.Source, installation.Source.Commit = old.Source, ""
		} else if !sameRemoteSource(old.Source, preview.Source) {
			return Plan{}, ErrSourceChanged
		}
		installation.ID, installation.CreatedAt, installation.ProjectID, installation.CheckedAt, installation.RemoteState = old.ID, old.CreatedAt, old.ProjectID, now, "unchanged"
		if request.UpdateMode == "" {
			mode, installation.UpdateMode = old.UpdateMode, old.UpdateMode
		}
	}
	all, err := s.installations(ctx)
	if err != nil {
		return Plan{}, err
	}
	planID, expires := uuid.NewString(), now.Add(time.Hour)
	if request.automatic {
		planID, expires = uuid.NewSHA1(uuid.NameSpaceURL, []byte("resource-update:"+installation.ID+":"+preview.ID)).String(), preview.ExpiresAt
		if cached, err := s.ReadPlan(ctx, planID); err == nil && time.Now().Before(cached.ExpiresAt) {
			return cached, nil
		}
	}
	plan := Plan{ID: planID, PreviewID: preview.ID, CandidateID: candidate.ID, ExpiresAt: expires, Installation: installation, Items: []PlanItem{}}
	staged, importedAssets, expected := map[FileTarget][]byte{}, map[FileTarget]lore.Asset{}, map[FileTarget]string{}
	targets, refs, localOwners, selectedLocals := map[string][]FileTarget{}, map[string]string{}, map[LocalRef]string{}, map[LocalRef]bool{}
	for _, it := range all {
		if it.Tracking == "tracked" {
			for _, b := range it.Bindings {
				if b.Ownership == "owned" {
					localOwners[b.Local] = it.ID
				}
			}
		}
	}
	oldBindings := make(map[string]Binding, len(old.Bindings))
	for _, b := range old.Bindings {
		oldBindings[b.ResourceID] = b
	}

	// Pass 1: resolve identities and reference mappings independently of order.
	for _, res := range selected {
		local, ownership, action, refBaseline, err := s.resolvePlanIdentity(ctx, res, request, installation, old, oldBindings, all, localOwners, selectedLocals)
		if err != nil {
			return Plan{}, err
		}
		refs[res.Kind+":"+res.ID], refs[res.Kind+":"+res.Path] = local.ID, local.ID
		if !isDirKind(res.Kind) && res.Kind != "project.cover" && res.Kind != "project.creator" && res.Kind != "style.reference" {
			raw, err := os.ReadFile(filepath.Join(dir, "files", filepath.FromSlash(res.Path)))
			if err != nil {
				return Plan{}, err
			}
			var identity struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(raw, &identity); err != nil {
				return Plan{}, err
			}
			if identity.ID != "" {
				key := res.Kind + ":" + identity.ID
				if prev, ok := refs[key]; ok && prev != local.ID {
					return Plan{}, fmt.Errorf("ambiguous typed resource identity")
				}
				refs[key] = local.ID
			}
		}
		b := Binding{Requires: slices.Clone(res.Requires), ResourceID: res.ID, Local: local, Ownership: ownership, SourceDigest: res.Digest, Baseline: map[string]string{}, Members: maps.Clone(oldBindings[res.ID].Members)}
		if ownership == "reference" && res.Extension == nil {
			b.Baseline = refBaseline
		} else if collectionPath(res.Kind) != "" && oldBindings[res.ID].Baseline != nil {
			b.Baseline = maps.Clone(oldBindings[res.ID].Baseline)
		}
		if res.Extension != nil {
			b.AppliedRelease = res.Extension.Digest
		}
		plan.Installation.Bindings = append(plan.Installation.Bindings, b)
		plan.Items = append(plan.Items, PlanItem{ResourceID: res.ID, Name: res.Name, Local: local, Action: action, Extension: res.Extension, Grants: request.Grants[res.ID]})
	}

	// Pass 2: stage payloads and reconcile updates/conflicts.
	blockedNew := map[string]bool{}
	for i, res := range selected {
		b := &plan.Installation.Bindings[i]
		if b.Ownership == "reference" && res.Extension == nil {
			review.items = append(review.items, UpdateItem{ResourceID: res.ID, Name: res.Name, State: "unchanged"})
			continue
		}
		if oldBindings[res.ID].SourceDigest != res.Digest && slices.ContainsFunc(res.Requires, review.pending) {
			review.items = append(review.items, UpdateItem{ResourceID: res.ID, Name: res.Name, State: "blocked"})
			plan.Items[i].Action = "keep"
			if prev, ok := oldBindings[res.ID]; ok {
				*b = prev
			} else {
				blockedNew[res.ID] = true
			}
			continue
		}
		location := filepath.Join(dir, "files", filepath.FromSlash(res.Path))
		if res.Extension != nil {
			if prev, ok := oldBindings[res.ID]; ok && prev.Ownership == "owned" {
				if err := s.reviewExtension(prev, b, &plan.Items[i], review); err != nil {
					return Plan{}, err
				}
			} else {
				state := plan.Items[i].Action
				if state == "reference" {
					state = "unchanged"
				}
				review.items = append(review.items, UpdateItem{ResourceID: res.ID, Name: res.Name, State: state})
			}
			continue
		}
		if res.Kind == "skill" {
			files, err := readFiles(location)
			if err != nil {
				return Plan{}, err
			}
			delete(files, ".denova-source.json")
			if b.Local.ID != res.Name {
				renamed, err := skills.RenameDocument(string(files["SKILL.md"]), b.Local.ID)
				if err != nil {
					return Plan{}, err
				}
				files["SKILL.md"] = []byte(renamed)
			}
			if _, ok := files["SKILL.md"]; !ok {
				return Plan{}, fmt.Errorf("Skill resource must point at its SKILL.md directory")
			}
			prefix := path.Join("skills", b.Local.ID)
			for name, content := range files {
				t := FileTarget{ProjectID: b.Local.ProjectID, Path: path.Join(prefix, name)}
				staged[t], targets[res.ID] = content, append(targets[res.ID], t)
			}
			if oldB, ok := oldBindings[res.ID]; ok {
				for name := range oldB.Baseline {
					t := FileTarget{ProjectID: b.Local.ProjectID, Path: name}
					if _, exists := staged[t]; !exists {
						targets[res.ID], staged[t] = append(targets[res.ID], t), nil
					}
				}
			}
		} else {
			raw, err := os.ReadFile(location)
			if err != nil {
				return Plan{}, err
			}
			var t FileTarget
			if b.Local.Scope == "project" {
				var extra []FileTarget
				if t, err = s.stageProject(ctx, dir, &extra, res, b, raw, review, staged, expected, importedAssets); err != nil {
					return Plan{}, err
				}
				targets[res.ID] = append(targets[res.ID], extra...)
			} else {
				var content []byte
				if t.Path, content, err = stageDefinition(res, b.Local.ID, raw, refs); err != nil {
					return Plan{}, err
				}
				staged[t] = content
			}
			targets[res.ID] = append(targets[res.ID], t)
		}
		for _, t := range targets[res.ID] {
			snap, err := s.snapshot(ctx, t)
			if err != nil {
				return Plan{}, err
			}
			if _, ok := expected[t]; !ok {
				expected[t] = snap.Revision
			}
			if snap.Exists && old.ID == "" && (b.Local.Kind == "project.creator" || b.Local.Kind == "project.cover") {
				if !request.ReplaceModified {
					return Plan{}, ErrLocalModified
				}
				plan.Items[i].Action = "update"
			}
			if _, updating := oldBindings[res.ID]; !updating && snap.Exists && b.Local.Kind == "skill" {
				return Plan{}, ErrSkillExists
			}
			if content := staged[t]; content != nil && t.Path != collectionPath(b.Local.Kind) {
				b.Baseline[t.Path] = fileContentDigest(b.Local.Kind, content)
			}
		}
		if prev, ok := oldBindings[res.ID]; ok {
			if collectionPath(res.Kind) == "" {
				if err := s.reviewFiles(ctx, prev, b, &plan.Items[i], targets[res.ID], staged, expected, review, &plan); err != nil {
					return Plan{}, err
				}
			} else if review.pending(res.ID) {
				b.SourceDigest = prev.SourceDigest
			}
		} else if collectionPath(res.Kind) == "" {
			review.items = append(review.items, UpdateItem{ResourceID: res.ID, Name: res.Name, State: "create"})
		}
	}

	plan.Installation.Bindings = slices.DeleteFunc(plan.Installation.Bindings, func(b Binding) bool { return blockedNew[b.ResourceID] })
	plan.Updates, plan.ImportOverrides, plan.ImportSkipped, plan.ImportChanged, plan.ImportUnreviewed = review.items, review.overrides, review.skipped, review.changed, review.unreviewed
	if review.confirm == nil || len(review.changed) > 0 || len(review.unreviewed) > 0 {
		plan.ImportDuplicates = review.duplicates
	}
	plan.Installation.ReviewedSource = reviewedSource(candidate)
	if (request.automatic && len(selected) < len(candidate.Resources)) ||
		slices.ContainsFunc(review.items, func(it UpdateItem) bool { return it.State == "conflict" || it.State == "blocked" }) {
		plan.Installation.ReviewedSource, plan.Installation.RemoteState = old.ReviewedSource, "update_available"
	}
	if err := s.finalizePlanGameDefaults(ctx, request, candidate, selected, old, review, importedAssets, &plan, staged, expected); err != nil {
		return Plan{}, err
	}
	if slices.ContainsFunc(plan.Items, func(it PlanItem) bool { return it.Extension != nil }) {
		if plan.PlatformState, err = s.platform.InstallState(); err != nil {
			return Plan{}, err
		}
	}
	if err := validateUpdateMode(mode, plan.Installation); err != nil {
		return Plan{}, err
	}
	if old.ID != "" {
		conflicts := 0
		for _, it := range plan.Updates {
			if it.State == "conflict" || it.State == "blocked" {
				conflicts++
			}
		}
		slog.InfoContext(ctx, "resource_update_planned", "installation", old.ID, "units", len(plan.Updates), "pending", conflicts, "unavailable_defaults", plan.GameDefaultsUnavailable)
	}
	record, err := json.Marshal(plan.Installation)
	if err != nil {
		return Plan{}, err
	}
	recTarget := installationTarget(installation.ID)
	staged[recTarget], expected[recTarget] = record, recordRevision
	keys := make([]FileTarget, 0, len(staged))
	for k := range staged {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b FileTarget) int { return strings.Compare(a.ProjectID+"/"+a.Path, b.ProjectID+"/"+b.Path) })
	for _, k := range keys {
		plan.Changes = append(plan.Changes, fileChange{Target: k, Expected: expected[k], After: staged[k], Delete: staged[k] == nil})
	}
	return s.savePlan(ctx, plan)
}

func (s *Service) resolvePlanIdentity(ctx context.Context, res PreviewResource, req PlanRequest, inst, old Installation, oldBindings map[string]Binding, all []Installation, localOwners map[LocalRef]string, selectedLocals map[LocalRef]bool) (LocalRef, string, string, map[string]string, error) {
	local, ownership, action := LocalRef{Kind: res.Kind, Scope: "global", ID: uuid.NewString()}, "owned", "create"
	switch res.Kind {
	case "skill":
		if local.Scope = firstNonEmpty(req.SkillScope, "user"); local.Scope != "user" && local.Scope != "workspace" {
			return local, "", "", nil, fmt.Errorf("invalid Skill scope")
		}
		if local.ID = firstNonEmpty(req.Names[res.ID], res.Name); skills.ValidateName(local.ID) != nil {
			return local, "", "", nil, skills.ValidateName(local.ID)
		}
		if local.Scope == "workspace" {
			local.ProjectID = inst.ProjectID
		}
	case "style.reference":
		local.ID += ".md"
	case "lore.collection", "game.openings", "project.cover", "project.creator":
		if res.Kind == "project.cover" {
			local.ID = "cover"
		} else if res.Kind == "project.creator" {
			local.ID = "creator"
		}
		local.Scope, local.ProjectID = "project", inst.ProjectID
	case "extension.plugin", "extension.game":
		local.ID = res.Extension.Manifest.ID
	}
	if b, ok := oldBindings[res.ID]; ok {
		if b.Local.Kind != res.Kind {
			return local, "", "", nil, fmt.Errorf("resource kind changed")
		}
		local, ownership, action = b.Local, b.Ownership, "update"
	}
	if (local.Scope == "project" || local.Scope == "workspace") && local.ProjectID == "" {
		return local, "", "", nil, fmt.Errorf("select a Project for Project resources")
	}
	if local.ProjectID != "" {
		if _, _, err := s.registry.Resolve(local.ProjectID, true); err != nil {
			return local, "", "", nil, err
		}
	}
	var refBaseline map[string]string
	if old.ID == "" {
		var reused bool
		var err error
		if local, refBaseline, reused, err = s.sharedImport(ctx, local, res, inst, all, selectedLocals, req.SharedResources); err != nil {
			return local, "", "", nil, err
		}
		if reused {
			ownership, action = "reference", "reference"
			slog.InfoContext(ctx, "resource_import_reused", "installation", inst.ID, "resource", res.ID, "kind", local.Kind, "local_id", local.ID)
		}
	} else if ownership == "reference" && res.Extension == nil {
		action, refBaseline = "reference", maps.Clone(oldBindings[res.ID].Baseline)
	}
	if selectedLocals[local] && ownership != "reference" {
		return local, "", "", nil, fmt.Errorf("multiple resources resolve to the same local identity; rename duplicate Skills")
	}
	selectedLocals[local] = true
	if res.Extension == nil && ownership != "reference" && localOwners[local] != "" && localOwners[local] != inst.ID {
		return local, "", "", nil, ErrResourceOwned
	}
	if res.Extension != nil {
		items, err := s.platform.List(res.Extension.Kind)
		if err != nil {
			return local, "", "", nil, err
		}
		at, owner := slices.IndexFunc(items, func(it platform.Installed) bool { return it.ID == local.ID && !it.Removed }), localOwners[local]
		switch {
		case ownership == "reference":
			if at < 0 || items[at].CurrentRelease != res.Extension.Digest || !items[at].Enabled {
				return local, "", "", nil, ErrReferenceChanged
			}
			action = "reference"
		case at >= 0 && old.ID == "":
			if owner == "" {
				action = "update"
			} else if items[at].CurrentRelease != res.Extension.Digest || !items[at].Enabled {
				return local, "", "", nil, fmt.Errorf("extension identity already exists with different content or state: %s", local.ID)
			} else {
				ownership, action = "reference", "reference"
			}
		case owner != "" && owner != inst.ID:
			return local, "", "", nil, fmt.Errorf("extension is owned by another installation")
		}
	}
	return local, ownership, action, refBaseline, nil
}

func (s *Service) sharedImport(ctx context.Context, local LocalRef, res PreviewResource, inst Installation, all []Installation, selected map[LocalRef]bool, choice string) (LocalRef, map[string]string, bool, error) {
	if (local.Scope != "global" && local.Scope != "user") || res.Extension != nil {
		return local, nil, false, nil
	}
	if choice != "copy" && local.Kind != "skill" {
		for _, it := range all {
			if it.Package.ID != inst.Package.ID || !sameRemoteSource(it.Source, inst.Source) {
				continue
			}
			for _, b := range it.Bindings {
				if b.ResourceID != res.ID || b.Local.Kind != local.Kind || b.Local.Scope != local.Scope {
					continue
				}
				baseline := map[string]string{}
				for name := range b.Baseline {
					snap, err := s.snapshot(ctx, FileTarget{Path: name})
					if err != nil {
						return local, nil, false, err
					}
					if snap.Exists {
						baseline[name] = fileContentDigest(local.Kind, snap.Content)
					}
				}
				if len(baseline) > 0 {
					return b.Local, baseline, true, nil
				}
			}
		}
	}
	if local.Kind != "skill" {
		return local, nil, false, nil
	}
	dir, err := resolveTarget(s.root, s.registry, FileTarget{Path: "skills"})
	if err != nil {
		return local, nil, false, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return local, nil, false, err
	}
	occupied := map[string]string{}
	for _, e := range entries {
		occupied[strings.ToLower(e.Name())] = e.Name()
	}
	for ref := range selected {
		if choice == "copy" && ref.Kind == "skill" && ref.Scope == local.Scope {
			occupied[strings.ToLower(ref.ID)] = ref.ID
		}
	}
	if existing := occupied[strings.ToLower(local.ID)]; existing != "" && choice != "copy" {
		local.ID = existing
		loc, err := resolveTarget(s.root, s.registry, FileTarget{Path: path.Join("skills", existing)})
		if err != nil {
			return local, nil, false, err
		}
		files, err := readFiles(loc)
		if err != nil {
			return local, nil, false, err
		}
		if _, ok := files["SKILL.md"]; !ok {
			return local, nil, false, ErrSkillExists
		}
		baseline := map[string]string{}
		for name, raw := range files {
			if !strings.HasPrefix(name, ".denova-locks/") {
				baseline[path.Join("skills", existing, name)] = revisionfile.Revision(raw)
			}
		}
		return local, baseline, true, nil
	}
	base := []rune(local.ID)
	for n := 2; occupied[strings.ToLower(local.ID)] != ""; n++ {
		suffix := fmt.Sprintf("-%d", n)
		for skills.ValidateName(string(base)+suffix) != nil {
			base = base[:len(base)-1]
		}
		local.ID = string(base) + suffix
	}
	return local, nil, false, nil
}

func (s *Service) reviewFiles(ctx context.Context, old Binding, next *Binding, item *PlanItem, targets []FileTarget, staged map[FileTarget][]byte, expected map[FileTarget]string, review *updateReview, plan *Plan) error {
	current, incoming := map[string]string{}, map[string]string{}
	for _, t := range targets {
		snap, err := s.snapshot(ctx, t)
		if err != nil {
			return err
		}
		expected[t] = snap.Revision
		if snap.Exists {
			current[t.Path] = fileContentDigest(next.Local.Kind, snap.Content)
		}
		if staged[t] != nil {
			incoming[t.Path] = fileContentDigest(next.Local.Kind, staged[t])
		}
	}
	if next.Local.Kind == "skill" {
		prefix := path.Join("skills", next.Local.ID)
		dir, err := resolveTarget(s.root, s.registry, FileTarget{ProjectID: next.Local.ProjectID, Path: prefix})
		if err != nil {
			return err
		}
		files, err := readFiles(dir)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		for name, content := range files {
			if strings.HasPrefix(name, ".denova-locks/") {
				continue
			}
			full := path.Join(prefix, name)
			current[full] = revisionfile.Revision(content)
			if _, ok := incoming[full]; !ok {
				t := FileTarget{ProjectID: next.Local.ProjectID, Path: full}
				targets, staged[t], expected[t] = append(targets, t), nil, current[full]
			}
		}
	}
	curDigest := digestMap(current)
	if len(current) == 0 {
		curDigest = "missing"
	}
	apply, ack := review.decide(next.ResourceID, "", item.Name, old.SourceDigest, next.SourceDigest, digestMap(old.Baseline), curDigest, digestMap(incoming))
	if !apply {
		for _, t := range targets {
			delete(staged, t)
		}
		next.Baseline = maps.Clone(old.Baseline)
		if digestMap(current) == digestMap(incoming) {
			next.Baseline = current
		}
		item.Action, next.Requires = "keep", old.Requires
	} else {
		next.Baseline = incoming
		if next.Local.Kind == "skill" {
			plan.SkillGuards = append(plan.SkillGuards, Binding{Local: next.Local, Baseline: current})
		}
	}
	if !ack {
		next.SourceDigest = old.SourceDigest
	}
	return nil
}

func (s *Service) reviewExtension(old Binding, next *Binding, item *PlanItem, review *updateReview) error {
	installed, err := s.platform.List(item.Extension.Kind)
	if err != nil {
		return err
	}
	current := "missing"
	for _, ext := range installed {
		if ext.ID == next.Local.ID && !ext.Removed {
			current = ext.CurrentRelease
		}
	}
	base := firstNonEmpty(old.AppliedRelease, old.SourceDigest)
	apply, ack := review.decide(next.ResourceID, "", item.Name, old.SourceDigest, next.SourceDigest, base, current, item.Extension.Digest)
	next.AppliedRelease = base
	if !apply {
		item.Action = "keep"
	} else {
		next.AppliedRelease = item.Extension.Digest
	}
	if current == item.Extension.Digest {
		next.AppliedRelease = current
	}
	if !ack {
		next.SourceDigest = old.SourceDigest
	}
	return nil
}

func (s *Service) finalizePlanGameDefaults(ctx context.Context, request PlanRequest, candidate PackagePreview, selected []PreviewResource, old Installation, review *updateReview, importedAssets map[FileTarget]lore.Asset, plan *Plan, staged map[FileTarget][]byte, expected map[FileTarget]string) error {
	if len(request.GameDefaultsFields) > 0 {
		available, err := resolvePackageGameDefaults(candidate, plan.Installation.Bindings, importedAssets)
		if err != nil {
			return err
		}
		fields := request.GameDefaultsFields
		if available != nil && candidate.GameDefaults != nil && candidate.GameDefaults.DefaultBackground != nil {
			bg := candidate.GameDefaults.DefaultBackground
			selectedBg := slices.ContainsFunc(selected, func(r PreviewResource) bool { return r.ID == bg.ResourceID })
			if old.GameDefaults != nil && available.DefaultBackground == nil && selectedBg && !review.pending(bg.ResourceID) {
				available.DefaultBackground = old.GameDefaults.DefaultBackground
			}
			if available.DefaultBackground == nil && slices.Contains(fields, "default_background") && old.ID != "" && selectedBg {
				plan.GameDefaultsUnavailable = []string{"default_background"}
				fields = slices.DeleteFunc(slices.Clone(fields), func(f string) bool { return f == "default_background" })
			}
		}
		if _, err := available.Select(fields); err != nil {
			return err
		}
	}
	for _, b := range old.Bindings {
		if slices.ContainsFunc(plan.Installation.Bindings, func(n Binding) bool { return n.ResourceID == b.ResourceID }) {
			continue
		}
		b.UpstreamRemoved = !slices.ContainsFunc(candidate.Resources, func(r PreviewResource) bool { return r.ID == b.ResourceID })
		state := "keep"
		if b.UpstreamRemoved {
			state = "upstream_removed"
		}
		plan.Installation.Bindings = append(plan.Installation.Bindings, b)
		plan.Items = append(plan.Items, PlanItem{ResourceID: b.ResourceID, Name: b.Local.ID, Local: b.Local, Action: "keep"})
		plan.Updates = append(plan.Updates, UpdateItem{ResourceID: b.ResourceID, Name: b.Local.ID, State: state})
	}
	if !slices.ContainsFunc(plan.Installation.Bindings, func(b Binding) bool { return b.Local.ProjectID != "" }) {
		plan.Installation.ProjectID = ""
	}
	var err error
	if plan.Installation.GameDefaults, err = resolvePackageGameDefaults(candidate, plan.Installation.Bindings, importedAssets); err != nil {
		return err
	}
	if candidate.GameDefaults != nil && candidate.GameDefaults.DefaultBackground != nil && old.GameDefaults != nil && old.GameDefaults.DefaultBackground != nil && plan.Installation.GameDefaults.DefaultBackground == nil {
		bg := candidate.GameDefaults.DefaultBackground
		for _, b := range old.Bindings {
			if b.ResourceID == bg.ResourceID && b.Members[bg.ItemID].ID == old.GameDefaults.DefaultBackground.ItemID {
				plan.Installation.GameDefaults.DefaultBackground = old.GameDefaults.DefaultBackground
			}
		}
	}
	if len(request.GameDefaultsFields) == 0 {
		return nil
	}
	if request.automatic || request.ProjectID == "" {
		return fmt.Errorf("adopting defaults requires an explicit Project selection")
	}
	if plan.Installation.ProjectID != "" && plan.Installation.ProjectID != request.ProjectID {
		return fmt.Errorf("game defaults must belong to the installation Project")
	}
	if len(plan.GameDefaultsUnavailable) > 0 {
		return nil
	}
	sel, err := plan.Installation.GameDefaults.Select(request.GameDefaultsFields)
	if err != nil {
		return err
	}
	record, _, err := s.registry.Resolve(request.ProjectID, true)
	if err != nil {
		return err
	}
	target := FileTarget{Path: path.Join("stores", record.StoreDirName, "config.toml")}
	snap, err := s.snapshot(ctx, target)
	if err != nil {
		return err
	}
	var cur config.Settings
	if err := toml.Unmarshal(snap.Content, &cur); err != nil {
		return err
	}
	patch, err := json.Marshal(map[string]any{"game_creation_defaults": sel})
	if err != nil {
		return err
	}
	next, err := config.ApplySettingsMergePatch(cur, patch)
	if err != nil {
		return err
	}
	content, err := toml.Marshal(next)
	if err != nil {
		return err
	}
	staged[target], expected[target] = content, snap.Revision
	plan.GameDefaultsBefore, plan.GameDefaultsApplied, plan.Installation.ProjectID = cur.GameCreationDefaults, sel, request.ProjectID
	return nil
}

func validatePackageGameDefaults(dir string, candidate PackagePreview) error {
	d := candidate.GameDefaults
	if d == nil {
		return nil
	}
	check := func(id, kind string) error {
		if id != "" && !slices.ContainsFunc(candidate.Resources, func(r PreviewResource) bool { return r.ID == id && r.Kind == kind }) {
			return fmt.Errorf("game default %q must reference a %s resource", id, kind)
		}
		return nil
	}
	for _, ref := range [][2]string{
		{d.NarrativeStyleID, "preset.narrative"}, {d.ImagePresetID, "preset.image"},
		{d.PlanningTemplateID, "preset.game_planning"}, {d.ActorStateID, "preset.actor_state"}, {d.RuleSystemID, "preset.rules"},
	} {
		if err := check(ref[0], ref[1]); err != nil {
			return err
		}
	}
	for i, id := range d.EventPackageIDs {
		if id == "" || slices.Contains(d.EventPackageIDs[:i], id) {
			return fmt.Errorf("invalid default event package")
		}
		if err := check(id, "preset.events"); err != nil {
			return err
		}
	}
	if bg := d.DefaultBackground; bg != nil {
		if bg.ResourceID == "" || bg.ItemID == "" || bg.AssetPath == "" {
			return fmt.Errorf("default background requires a collection, item and asset")
		}
		if err := check(bg.ResourceID, "lore.collection"); err != nil {
			return err
		}
		res := candidate.Resources[slices.IndexFunc(candidate.Resources, func(r PreviewResource) bool { return r.ID == bg.ResourceID })]
		raw, err := os.ReadFile(filepath.Join(dir, "files", filepath.FromSlash(res.Path)))
		if err != nil {
			return err
		}
		col, items, err := readLoreCollection(raw)
		if err != nil {
			return err
		}
		at := slices.IndexFunc(items, func(it lore.Item) bool { return it.ID == bg.ItemID && it.Enabled })
		if at < 0 {
			return fmt.Errorf("default background item is missing or disabled")
		}
		mats, err := decodePortableMaterials(col.Items[at])
		if err != nil {
			return err
		}
		if mats == nil || !slices.ContainsFunc(mats.Entries, func(m portableMaterial) bool { return m.AssetPath == bg.AssetPath }) {
			return fmt.Errorf("default background is not associated with its Lore item")
		}
		if _, err := resourceAsset(dir, res, bg.AssetPath); err != nil {
			return err
		}
	}
	return nil
}

func resolvePackageGameDefaults(candidate PackagePreview, bindings []Binding, assets map[FileTarget]lore.Asset) (*config.GameCreationDefaults, error) {
	d := candidate.GameDefaults
	if d == nil {
		return nil, nil
	}
	resolve := func(id string) *string {
		for _, b := range bindings {
			if id != "" && b.ResourceID == id {
				v := b.Local.ID
				return &v
			}
		}
		return nil
	}
	result := &config.GameCreationDefaults{
		NarrativeStyleID: resolve(d.NarrativeStyleID), ImagePresetID: resolve(d.ImagePresetID),
		PlanningTemplateID: resolve(d.PlanningTemplateID), ActorStateID: resolve(d.ActorStateID), RuleSystemID: resolve(d.RuleSystemID),
	}
	if len(d.EventPackageIDs) > 0 {
		ids := make([]string, 0, len(d.EventPackageIDs))
		for _, id := range d.EventPackageIDs {
			local := resolve(id)
			if local == nil {
				ids = nil
				break
			}
			ids = append(ids, *local)
		}
		if ids != nil {
			result.EventPackageIDs = &ids
		}
	}
	if bg := d.DefaultBackground; bg != nil {
		for _, b := range bindings {
			if b.ResourceID != bg.ResourceID {
				continue
			}
			res := candidate.Resources[slices.IndexFunc(candidate.Resources, func(r PreviewResource) bool { return r.ID == bg.ResourceID })]
			asset := assets[FileTarget{ProjectID: b.Local.ProjectID, Path: path.Join(res.Root, bg.AssetPath)}]
			if asset.ID == "" {
				continue
			}
			if !strings.HasPrefix(asset.MIMEType, "image/") {
				return nil, fmt.Errorf("default background must be an image")
			}
			member := b.Members[bg.ItemID]
			if member.ID == "" {
				return nil, fmt.Errorf("default background item mapping is missing")
			}
			result.DefaultBackground = &config.GameDefaultBackground{Mode: "image", ItemID: member.ID, AssetID: asset.ID}
		}
	}
	return result, result.Validate()
}

func (s *Service) exportGameDefaults(ctx context.Context, defaults *config.GameCreationDefaults, exported map[LocalRef]string) (*PackageGameDefaults, error) {
	if defaults == nil {
		return nil, nil
	}
	ref := func(kind string, id *string) string {
		if id == nil || *id == "" {
			return ""
		}
		return exported[LocalRef{Kind: kind, Scope: "global", ID: *id}]
	}
	result := &PackageGameDefaults{
		NarrativeStyleID: ref("preset.narrative", defaults.NarrativeStyleID), ImagePresetID: ref("preset.image", defaults.ImagePresetID),
		PlanningTemplateID: ref("preset.game_planning", defaults.PlanningTemplateID), ActorStateID: ref("preset.actor_state", defaults.ActorStateID), RuleSystemID: ref("preset.rules", defaults.RuleSystemID),
	}
	if defaults.EventPackageIDs != nil {
		for _, id := range *defaults.EventPackageIDs {
			mapped := ref("preset.events", &id)
			if mapped == "" {
				result.EventPackageIDs = nil
				break
			}
			result.EventPackageIDs = append(result.EventPackageIDs, mapped)
		}
	}
	if bg := defaults.DefaultBackground; bg != nil && bg.Mode == "image" {
		for local, resID := range exported {
			if local.Kind != "lore.collection" {
				continue
			}
			sourceID := bg.ItemID
			if local.ID != "all" {
				ids, err := s.collectionSourceIDs(ctx, local)
				if err != nil {
					return nil, err
				}
				var ok bool
				if sourceID, ok = ids[bg.ItemID]; !ok {
					continue
				}
			}
			_, layout, err := s.registry.Resolve(local.ProjectID, true)
			if err != nil {
				return nil, err
			}
			items, err := lore.NewStore(layout.ContentRoot).ListAll()
			if err != nil {
				return nil, err
			}
			for _, it := range items {
				if it.ID != bg.ItemID || !it.Enabled {
					continue
				}
				for _, asset := range it.ResolvedMaterials {
					if asset.ID == bg.AssetID && asset.Path != "" {
						result.DefaultBackground = &PackageDefaultBackground{ResourceID: resID, ItemID: sourceID, AssetPath: exportedMaterialPath(local.ProjectID, asset.Path)}
					}
				}
				if result.DefaultBackground == nil {
					return nil, fmt.Errorf("default background is no longer available for export")
				}
			}
		}
	}
	return result, nil
}

func (s *Service) Apply(ctx context.Context, id string) (Installation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	plan, err := s.ReadPlan(ctx, id)
	if err != nil {
		return Installation{}, err
	}
	if len(plan.GameDefaultsUnavailable) > 0 {
		return Installation{}, fmt.Errorf("selected game defaults are unavailable: %s", strings.Join(plan.GameDefaultsUnavailable, ", "))
	}
	if done, err := isCommitted(s.root, id); err != nil || done {
		return plan.Installation, err
	}
	if time.Now().After(plan.ExpiresAt) {
		return Installation{}, fmt.Errorf("installation plan expired")
	}
	if plan.NeedsImportReview() {
		return Installation{}, ErrImportReviewRequired
	}
	var (
		preview Preview
		dir     string
		at      int
	)
	if plan.BackupID == "" {
		if preview, dir, err = s.loadPreview(plan.PreviewID); err != nil {
			return Installation{}, err
		}
		if at = slices.IndexFunc(preview.Candidates, func(it PackagePreview) bool { return it.ID == plan.CandidateID }); at < 0 {
			return Installation{}, fmt.Errorf("package candidate missing")
		}
	}
	var selections []platform.InstallSelection
	var leases []skills.MutationTarget
	for _, item := range plan.Items {
		if item.Action == "keep" || (item.Action == "reference" && item.Extension == nil) {
			continue
		}
		if item.Extension != nil && plan.BackupID == "" {
			idx := slices.IndexFunc(preview.Candidates[at].Resources, func(r PreviewResource) bool { return r.ID == item.ResourceID })
			if idx < 0 {
				return Installation{}, fmt.Errorf("extension resource missing")
			}
			files, err := readFiles(filepath.Join(dir, "files", filepath.FromSlash(preview.Candidates[at].Resources[idx].Path)))
			if err != nil {
				return Installation{}, err
			}
			cand, _, err := s.platform.PreviewFiles(item.Extension.Kind, files, false)
			if err != nil {
				return Installation{}, err
			}
			defer s.platform.DiscardCandidate(cand.ID)
			if cand.Digest != item.Extension.Digest {
				return Installation{}, fmt.Errorf("frozen extension content changed")
			}
			selections = append(selections, platform.InstallSelection{CandidateID: cand.ID, Grants: item.Grants, Reference: item.Action == "reference"})
		}
		if item.Local.Kind == "skill" {
			base := s.root
			if item.Local.ProjectID != "" {
				_, layout, err := s.registry.Resolve(item.Local.ProjectID, true)
				if err != nil {
					return Installation{}, err
				}
				base = layout.ContentRoot
			}
			leases = append(leases, skills.MutationTarget{Directory: skills.Directory{Path: filepath.Join(base, "skills"), Scope: skills.Scope(item.Local.Scope), Writable: true}, Name: item.Local.ID})
		}
	}
	commit := func(writes []platform.InstallWrite) error {
		changes := slices.Clone(plan.Changes)
		for _, w := range writes {
			changes = append(changes, fileChange{Target: FileTarget{Path: w.Path}, Expected: w.Expected, After: w.Content})
		}
		return commitFiles(ctx, s.root, s.registry, id, plan.Installation.ID, changes)
	}
	mutate := func() error {
		return skills.WithMutationLeases(ctx, leases, func() error {
			for _, guard := range plan.SkillGuards {
				if state, err := s.skillLocalState(ctx, guard); err != nil {
					return err
				} else if state != "unchanged" && !(state == "missing" && len(guard.Baseline) == 0) {
					return ErrLocalModified
				}
			}
			if plan.BackupID != "" && plan.PlatformState != "" {
				var refs []platform.PackageRef
				for _, it := range plan.Items {
					if it.Extension != nil {
						refs = append(refs, platform.PackageRef{Kind: it.Extension.Kind, ID: it.Extension.Manifest.ID})
					}
				}
				return s.platform.WithRestoreBarrier(plan.PlatformState, refs, func() error { return commit(nil) })
			}
			if len(selections) > 0 {
				return s.platform.WithInstallBatch(ctx, plan.PlatformState, selections, commit)
			}
			return commit(nil)
		})
	}
	if slices.ContainsFunc(plan.Items, func(it PlanItem) bool { return it.Local.Kind == "lore.collection" }) {
		_, layout, err := s.registry.Resolve(plan.Installation.ProjectID, true)
		if err != nil {
			return Installation{}, err
		}
		if err := lore.NewStore(layout.ContentRoot).WithMutationLock(mutate); err != nil {
			return Installation{}, err
		}
	} else if err := mutate(); err != nil {
		return Installation{}, err
	}
	return plan.Installation, nil
}

func (s *Service) Installations(ctx context.Context) ([]Installation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items, err := s.installations(ctx)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].LocalState = "unchanged"
		for _, b := range items[i].Bindings {
			if collectionPath(b.Local.Kind) != "" {
				if state, err := s.collectionLocalState(ctx, b); err != nil {
					items[i].LocalState = "unavailable"
				} else if state != "unchanged" {
					items[i].LocalState = state
				}
			}
			if b.Local.Kind == "skill" {
				if state, err := s.skillLocalState(ctx, b); err != nil {
					items[i].LocalState = "unavailable"
				} else if state != "unchanged" {
					items[i].LocalState = state
				}
				continue
			}
			for name, digest := range b.Baseline {
				snap, err := s.snapshot(ctx, FileTarget{ProjectID: b.Local.ProjectID, Path: name})
				if err != nil {
					items[i].LocalState = "unavailable"
					break
				}
				if !snap.Exists {
					items[i].LocalState = "missing"
				} else if fileContentDigest(b.Local.Kind, snap.Content) != digest {
					items[i].LocalState = "modified"
				}
			}
			if strings.HasPrefix(b.Local.Kind, "extension.") {
				installed, err := s.platform.List(extKind(b.Local.Kind))
				if err != nil {
					return nil, err
				}
				if found := slices.IndexFunc(installed, func(v platform.Installed) bool { return v.ID == b.Local.ID && !v.Removed }); found < 0 {
					items[i].LocalState = "missing"
				} else if installed[found].CurrentRelease != firstNonEmpty(b.AppliedRelease, b.SourceDigest) {
					items[i].LocalState = "modified"
				} else if b.Ownership == "reference" && !installed[found].Enabled {
					items[i].LocalState = "unavailable"
				}
			}
		}
	}
	return items, nil
}

func (s *Service) mutateInstallation(ctx context.Context, id string, edit func(*Installation) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, snap, err := s.loadInstallation(ctx, id)
	if err != nil {
		return err
	}
	if err := edit(&item); err != nil {
		return err
	}
	file, _ := resolveTarget(s.root, s.registry, installationTarget(id))
	_, err = writeJSONFile(ctx, file, snap.Revision, item)
	return err
}

func (s *Service) Detach(ctx context.Context, id string) error {
	return s.mutateInstallation(ctx, id, func(item *Installation) error {
		item.Tracking, item.UpdateMode, item.UpdatedAt = "detached", "manual", time.Now().UTC()
		return nil
	})
}

func (s *Service) SetUpdateMode(ctx context.Context, id, mode string) error {
	return s.mutateInstallation(ctx, id, func(item *Installation) error {
		if err := validateUpdateMode(mode, *item); err != nil {
			return err
		}
		item.UpdateMode, item.UpdatedAt = mode, time.Now().UTC()
		return nil
	})
}

func automaticKinds(bindings []Binding) bool {
	for _, b := range bindings {
		if k := b.Local.Kind; k != "skill" && k != "style.reference" && !strings.HasPrefix(k, "preset.") {
			return false
		}
	}
	return len(bindings) > 0
}

func validateUpdateMode(mode string, item Installation) error {
	if !slices.Contains([]string{"manual", "notify", "auto_apply"}, mode) {
		return fmt.Errorf("unknown update mode")
	}
	if mode != "manual" && (item.Source.Kind == "file" || item.Tracking != "tracked") {
		return fmt.Errorf("update policy requires a tracked remote source")
	}
	if mode == "auto_apply" && !automaticKinds(item.Bindings) {
		return fmt.Errorf("automatic update is unavailable for this composition")
	}
	return nil
}

func (s *Service) CheckUpdate(ctx context.Context, id string) (Preview, error) {
	item, _, err := s.loadInstallation(ctx, id)
	if err != nil {
		return Preview{}, err
	}
	if item.Source.Kind == "file" || item.Tracking != "tracked" {
		return Preview{}, fmt.Errorf("installation has no tracked remote source")
	}
	if err := s.mutateInstallation(ctx, id, func(cur *Installation) error {
		if cur.Tracking != "tracked" || cur.Source != item.Source || cur.UpdatedAt != item.UpdatedAt {
			return ErrSourceChanged
		}
		cur.CheckedAt, cur.RemoteState = time.Now().UTC(), "check_failed"
		return nil
	}); err != nil {
		return Preview{}, err
	}
	src := item.Source
	src.Commit = ""
	preview, err := s.Preview(ctx, src, nil)
	if err != nil {
		return Preview{}, err
	}
	state := "identity_changed"
	for _, cand := range preview.Candidates {
		if cand.Package.ID != item.Package.ID {
			continue
		}
		state = "unchanged"
		if item.ReviewedSource != "" {
			if item.ReviewedSource != reviewedSource(cand) {
				state = "update_available"
			}
			continue
		}
		for _, b := range item.Bindings {
			if !slices.ContainsFunc(cand.Resources, func(r PreviewResource) bool { return r.ID == b.ResourceID && r.Digest == b.SourceDigest }) {
				state = "update_available"
			}
		}
	}
	err = s.mutateInstallation(ctx, id, func(cur *Installation) error {
		if cur.Tracking != "tracked" || cur.Source != item.Source || cur.UpdatedAt != item.UpdatedAt {
			return ErrSourceChanged
		}
		cur.CheckedAt, cur.RemoteState, cur.PendingPreviewID = time.Now().UTC(), state, ""
		if state == "update_available" {
			cur.PendingPreviewID = preview.ID
		}
		for _, cand := range preview.Candidates {
			if cand.Package.ID == cur.Package.ID {
				for i := range cur.Bindings {
					cur.Bindings[i].UpstreamRemoved = !slices.ContainsFunc(cand.Resources, func(r PreviewResource) bool { return r.ID == cur.Bindings[i].ResourceID })
				}
			}
		}
		return nil
	})
	return preview, err
}

func (s *Service) UpdateDue(ctx context.Context, now time.Time, apply func(context.Context, string) (Installation, error)) {
	s.mu.Lock()
	items, err := s.installations(ctx)
	s.mu.Unlock()
	if err != nil {
		slog.ErrorContext(ctx, "resource_update_scan_failed", "error", err)
		return
	}
	for _, item := range items {
		if ctx.Err() != nil {
			return
		}
		if item.Tracking != "tracked" || item.UpdateMode == "manual" || item.Source.Kind == "file" {
			continue
		}
		var preview Preview
		if item.UpdateMode == "auto_apply" && item.PendingPreviewID != "" {
			preview, _, _ = s.loadPreview(item.PendingPreviewID)
		}
		if preview.ID == "" {
			if !item.CheckedAt.IsZero() && now.Sub(item.CheckedAt) < 24*time.Hour {
				continue
			}
			if preview, err = s.CheckUpdate(ctx, item.ID); err != nil {
				slog.WarnContext(ctx, "resource_update_check_failed", "installation", item.ID, "error", err)
				continue
			}
		}
		func() {
			defer s.DiscardPreview(preview.ID)
			cur, _, err := s.loadInstallation(ctx, item.ID)
			if err != nil || cur.RemoteState != "update_available" || cur.UpdateMode != "auto_apply" || !automaticKinds(cur.Bindings) {
				return
			}
			at := slices.IndexFunc(preview.Candidates, func(c PackagePreview) bool { return c.Package.ID == cur.Package.ID })
			if at < 0 {
				return
			}
			cand := preview.Candidates[at]
			var selected []string
			for _, b := range cur.Bindings {
				closure, err := selectResources(cand.Resources, []string{b.ResourceID})
				if err != nil {
					continue
				}
				allowed := slices.ContainsFunc(cand.Resources, func(r PreviewResource) bool { return r.ID == b.ResourceID && r.Kind == b.Local.Kind })
				for _, r := range closure {
					if !slices.ContainsFunc(cur.Bindings, func(ex Binding) bool { return ex.ResourceID == r.ID && ex.Local.Kind == r.Kind }) {
						allowed = false
					}
				}
				if allowed {
					selected = append(selected, b.ResourceID)
				}
			}
			if len(selected) == 0 {
				return
			}
			plan, err := s.Plan(ctx, PlanRequest{automatic: true, PreviewID: preview.ID, CandidateID: cand.ID, Resources: selected, InstallationID: cur.ID, UpdateMode: "auto_apply", ProjectID: cur.ProjectID})
			if err != nil {
				slog.InfoContext(ctx, "resource_auto_update_deferred", "installation", item.ID, "error", err)
				return
			}
			if _, err := apply(ctx, plan.ID); err != nil {
				slog.WarnContext(ctx, "resource_auto_update_failed", "installation", item.ID, "error", err)
			}
		}()
	}
}
