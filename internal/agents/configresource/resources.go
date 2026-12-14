package configresource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"path/filepath"
	"strings"

	"denova/config"
	novaskills "denova/internal/agents/skills"
	"denova/internal/automation"
	"denova/internal/book/lore"
	imagepreset "denova/internal/image/preset"
	"denova/internal/interactive"
	"denova/internal/interactive/teller"
	"denova/internal/localfs"
	"denova/internal/style"
)

func buildRegistry(cfg *config.Config) *registry {
	novaDir, workspace := strings.TrimSpace(cfg.DataDir()), strings.TrimSpace(cfg.Workspace)
	nsLib, gpLib := teller.NewLibrary(novaDir), interactive.NewGamePlanningTemplateLibrary(novaDir)
	epLib, rsLib := interactive.NewEventPackageLibrary(novaDir), interactive.NewRuleSystemLibrary(novaDir)
	ssLib, ipLib := interactive.NewActorStateLibrary(novaDir), imagepreset.NewLibrary(novaDir)

	handlers := []resourceHandler{
		newStyleReferenceHandler(novaDir),
		newJSONHandler(novaDir, "narrative_style", "Narrative style with writing/game availability, prompt slots, style references, and context policy.", "references/narrative-style.md",
			nsLib.List, nsLib.Get, nsLib.Create, nsLib.Update, nsLib.Delete, func(v teller.Definition) (string, string) { return v.ID, v.Revision }),
		newJSONHandler(novaDir, "game_planning", "Reusable ordered planning outline. Story-owned narrative, event, rule, state, and image selections are configured separately.", "references/game-planning.md",
			gpLib.List, gpLib.Get, gpLib.Create, gpLib.Update, gpLib.Delete, func(v interactive.GamePlanningTemplate) (string, string) { return v.ID, v.Revision }),
		newJSONHandler(novaDir, "event_package", "Game-mode package of reusable event cards.", "references/event-package.md",
			epLib.List, epLib.Get, epLib.Create, epLib.Update, epLib.Delete, func(v interactive.EventPackageModule) (string, string) { return v.ID, v.Revision }),
		newJSONHandler(novaDir, "rule_system", "Game-mode d20 check policy, guidance, and state bindings.", "references/rule-system.md",
			rsLib.List, rsLib.Get, rsLib.Create, rsLib.Update, rsLib.Delete, func(v interactive.RuleSystemModule) (string, string) { return v.ID, v.Revision }),
		newJSONHandler(novaDir, "state_system", "Game-mode Actor state schemas, initial actors, and trait pools.", "references/state-system.md",
			ssLib.List, ssLib.Get, ssLib.Create, ssLib.Update, ssLib.Delete, func(v interactive.ActorStateModule) (string, string) { return v.ID, v.Revision }),
		newJSONHandler(novaDir, "image_preset", "Shared image generation presets for writing and game modes.", "references/image-preset.md",
			ipLib.List, ipLib.Get, ipLib.Create, ipLib.Update, ipLib.Delete, func(v imagepreset.Preset) (string, string) { return v.ID, v.Revision }),
		newAutomationHandler(novaDir, cfg.ProjectID, workspace, cfg.ProjectStoreDir),
		newSkillHandler(cfg),
		newAgentProfileHandler(cfg),
	}
	if workspace != "" {
		handlers = append(handlers, newLoreIndexHandler(workspace), newLoreIndexMembershipHandler(workspace))
	}
	return newRegistry(handlers...)
}

func decodeValue(value map[string]any, dst any) error {
	if len(value) == 0 {
		return errors.New("config resource value is required")
	}
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode config resource value: %w", err)
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid config resource value: %w", err)
	}
	return nil
}

func checkRevision(resource, id, expected, actual string) error {
	expected, actual = strings.TrimSpace(expected), strings.TrimSpace(actual)
	if expected == "" {
		return fmt.Errorf("%s %q requires a revision from config_read", resource, id)
	}
	if expected != actual {
		return fmt.Errorf("%s %q revision conflict: expected %s, current %s", resource, id, expected, actual)
	}
	return nil
}

func withLease[T any](ctx context.Context, novaDir, resource string, fn func() (T, error)) (res T, err error) {
	if novaDir = strings.TrimSpace(novaDir); novaDir == "" {
		return res, errors.New("config resource storage directory is required")
	}
	release, err := localfs.AcquireLease(ctx, filepath.Join(novaDir, ".locks", "config-resources", resource+".lock"))
	if err != nil {
		return res, fmt.Errorf("acquire config resource lease: %w", err)
	}
	defer func() { err = errors.Join(err, release()) }()
	return fn()
}

func newJSONHandler[T any](
	novaDir, name, desc, ref string,
	listFn func() ([]T, error), getFn func(string) (T, error),
	createFn func(T) (T, error), updateFn func(string, T, string) (T, error), deleteFn func(string) error,
	idRev func(T) (string, string),
) resourceHandler {
	return resourceHandler{
		desc: descriptor{Name: name, Description: desc, Scopes: []string{"user"}, Operations: crudOps, RevisionField: "revision", Reference: ref},
		list: func(ctx context.Context, _ readRequest) (catalog, error) {
			return withLease(ctx, novaDir, name, func() (catalog, error) { items, err := listFn(); return newCatalog(items), err })
		},
		get: func(ctx context.Context, req readRequest) (any, error) {
			return withLease(ctx, novaDir, name, func() (any, error) { return getFn(req.IDs[0]) })
		},
		apply: func(ctx context.Context, m mutation) (mutationReceipt, error) {
			return withLease(ctx, novaDir, name, func() (mutationReceipt, error) {
				var val, item T
				var err error
				switch m.Operation {
				case opCreate, opUpdate:
					if err = decodeValue(m.Value, &val); err != nil {
						return mutationReceipt{}, err
					}
					if m.Operation == opCreate {
						item, err = createFn(val)
					} else {
						item, err = updateFn(m.ID, val, m.Revision)
					}
					id, rev := idRev(item)
					return mutationReceipt{name, m.Operation, strings.TrimSpace(id), strings.TrimSpace(rev)}, err
				case opDelete:
					if item, err = getFn(m.ID); err != nil {
						return mutationReceipt{}, err
					}
					_, rev := idRev(item)
					if err = checkRevision(name, m.ID, m.Revision, rev); err != nil {
						return mutationReceipt{}, err
					}
					return mutationReceipt{Resource: name, Operation: m.Operation, ID: m.ID}, deleteFn(m.ID)
				default:
					return mutationReceipt{}, fmt.Errorf("unsupported %s operation %q", name, m.Operation)
				}
			})
		},
	}
}

func newStyleReferenceHandler(novaDir string) resourceHandler {
	lib := style.NewLibrary(novaDir)
	return resourceHandler{
		desc: descriptor{Name: "style_reference", Description: "Shared Markdown style references for writing and game modes.", Scopes: []string{"user"}, Operations: crudOps, RevisionField: "revision", Reference: "references/style-reference.md"},
		list: func(ctx context.Context, _ readRequest) (catalog, error) {
			return withLease(ctx, novaDir, "style_reference", func() (catalog, error) { items, err := lib.List(); return newCatalog(items), err })
		},
		get: func(ctx context.Context, req readRequest) (any, error) {
			return withLease(ctx, novaDir, "style_reference", func() (any, error) { return lib.Read(req.IDs[0]) })
		},
		apply: func(ctx context.Context, m mutation) (mutationReceipt, error) {
			return withLease(ctx, novaDir, "style_reference", func() (mutationReceipt, error) {
				switch m.Operation {
				case opCreate:
					var val style.WriteRequest
					if err := decodeValue(m.Value, &val); err != nil {
						return mutationReceipt{}, err
					}
					created, err := lib.Create(val)
					if err != nil {
						return mutationReceipt{}, err
					}
					doc, err := lib.Read(created.DisplayPath)
					return mutationReceipt{m.Resource, m.Operation, created.DisplayPath, doc.Revision}, err
				case opUpdate:
					var val struct {
						Content string `json:"content"`
					}
					if err := decodeValue(m.Value, &val); err != nil {
						return mutationReceipt{}, err
					}
					doc, err := lib.Update(style.UpdateRequest{Path: m.ID, Content: val.Content, BaseRevision: m.Revision})
					return mutationReceipt{m.Resource, m.Operation, doc.Reference.DisplayPath, doc.Revision}, err
				case opDelete:
					doc, err := lib.Read(m.ID)
					if err != nil {
						return mutationReceipt{}, err
					}
					if err := checkRevision(m.Resource, m.ID, m.Revision, doc.Revision); err != nil {
						return mutationReceipt{}, err
					}
					return mutationReceipt{Resource: m.Resource, Operation: m.Operation, ID: m.ID}, lib.Delete(m.ID)
				default:
					return mutationReceipt{}, fmt.Errorf("unsupported style reference operation %q", m.Operation)
				}
			})
		},
	}
}

var autoAllowedFields = allowKeys("target", "enabled", "name", "template", "prompt", "model_profile_id", "session_strategy", "schedule", "triggers")

func decodeAutoPatch(value map[string]any, dst *automation.Task) error {
	if len(value) == 0 {
		return errors.New("config resource value is required")
	}
	for k := range value {
		if _, ok := autoAllowedFields[k]; !ok {
			return fmt.Errorf("invalid config resource value: unknown field %q", k)
		}
	}
	return decodeValue(value, dst)
}

func projectAutoTask(t automation.Task) map[string]any {
	m := map[string]any{
		"id": t.ID, "revision": automation.TaskDefinitionRevision(t), "scope": t.Scope,
		"target": map[string]string{"kind": t.Target.Kind}, "enabled": t.Enabled,
		"name": t.Name, "template": t.Template, "prompt": t.Prompt,
		"session_strategy": t.SessionStrategy, "schedule": t.Schedule,
		"triggers": append([]automation.TriggerDefinition(nil), t.Triggers...),
	}
	if t.CatalogID != "" {
		m["catalog_id"] = t.CatalogID
	}
	if t.ModelProfileID != "" {
		m["model_profile_id"] = t.ModelProfileID
	}
	return m
}

func newAutomationHandler(novaDir, projectID, workspace, projectStoreDir string) resourceHandler {
	store := automation.NewProjectStore(novaDir, projectID, workspace, projectStoreDir)
	target := func(scope string) (string, automation.ExecutionTarget, error) {
		if scope != automation.ScopeWorkspace {
			return "", automation.ExecutionTarget{}, fmt.Errorf("automation scope must be %q", automation.ScopeWorkspace)
		}
		if workspace == "" {
			return "", automation.ExecutionTarget{}, errors.New("workspace is required for Project-owned automation")
		}
		return scope, automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, Workspace: workspace}, nil
	}
	return resourceHandler{
		desc: descriptor{Name: "automation", Description: "Automation definitions owned by the Config Manager's current Project, without runtime history fields.", Scopes: []string{automation.ScopeWorkspace}, Operations: crudOps, RevisionField: "revision", Reference: "references/automation.md"},
		list: func(_ context.Context, req readRequest) (catalog, error) {
			scope, _, err := target(req.Scope)
			if err != nil {
				return catalog{}, err
			}
			tasks, err := store.ListInScope(scope)
			out := make([]map[string]any, len(tasks))
			for i, t := range tasks {
				out[i] = projectAutoTask(t)
			}
			return newCatalog(out), err
		},
		get: func(_ context.Context, req readRequest) (any, error) {
			scope, _, err := target(req.Scope)
			if err != nil {
				return nil, err
			}
			task, err := store.GetInScope(scope, req.IDs[0])
			if err != nil && strings.Contains(strings.ToLower(err.Error()), "not found") {
				return nil, fmt.Errorf("%w: %v", errMissing, err)
			}
			return projectAutoTask(task), err
		},
		apply: func(_ context.Context, m mutation) (mutationReceipt, error) {
			scope, tgt, err := target(m.Scope)
			if err != nil {
				return mutationReceipt{}, err
			}
			switch m.Operation {
			case opCreate:
				var task automation.Task
				if err := decodeAutoPatch(m.Value, &task); err != nil {
					return mutationReceipt{}, err
				}
				if kind := strings.TrimSpace(task.Target.Kind); kind == "" {
					return mutationReceipt{}, errors.New("automation create requires value.target.kind")
				} else if kind != tgt.Kind {
					return mutationReceipt{}, fmt.Errorf("automation target kind %q does not match %s scope", kind, scope)
				}
				def := task.Definition()
				def.Scope, def.Target = scope, tgt
				created, err := store.Create(def)
				return mutationReceipt{m.Resource, m.Operation, created.CatalogID, automation.TaskDefinitionRevision(created)}, err
			case opUpdate:
				if _, hasTarget := m.Value["target"]; hasTarget {
					return mutationReceipt{}, errors.New("automation target is immutable; select it with scope")
				}
				cur, err := store.GetInScope(scope, m.ID)
				if err != nil {
					return mutationReceipt{}, err
				}
				if err := decodeAutoPatch(m.Value, &cur); err != nil {
					return mutationReceipt{}, err
				}
				upd, err := store.UpdateIfDefinitionRevision(m.ID, cur, m.Revision)
				return mutationReceipt{m.Resource, m.Operation, upd.CatalogID, automation.TaskDefinitionRevision(upd)}, err
			case opDelete:
				return mutationReceipt{m.Resource, m.Operation, m.ID, m.Revision}, store.DeleteIfDefinitionRevision(m.ID, m.Revision)
			default:
				return mutationReceipt{}, fmt.Errorf("unsupported automation operation %q", m.Operation)
			}
		},
	}
}

func newSkillHandler(cfg *config.Config) resourceHandler {
	dirs := novaskills.NewDirectories(cfg.SkillsDir, cfg.DataDir(), cfg.Workspace)
	editScope := func(raw string) (novaskills.Scope, error) {
		if s := novaskills.Scope(raw); s == novaskills.ScopeUser || s == novaskills.ScopeWorkspace {
			return s, nil
		}
		return "", errors.New("skill scope must be user or workspace")
	}
	parseID := func(raw string) (string, string, error) {
		name, ref, found := strings.Cut(strings.TrimSpace(raw), "/")
		if err := novaskills.ValidateName(name); err != nil {
			return "", "", err
		}
		if found && (strings.Contains(ref, "\\") || path.Clean(ref) != ref || ref == "references" || !strings.HasPrefix(ref, "references/")) {
			return "", "", errors.New("skill reference id must be <skill>/references/<file>")
		}
		return name, ref, nil
	}
	return resourceHandler{
		desc: descriptor{Name: "skill", Description: "Denova Skills stored in user or workspace scope.", Scopes: []string{string(novaskills.ScopeUser), string(novaskills.ScopeWorkspace)}, Operations: crudOps, RevisionField: "revision", Reference: "references/skill.md"},
		list: func(ctx context.Context, req readRequest) (catalog, error) {
			snap, err := novaskills.SnapshotFor(ctx, dirs)
			if err != nil {
				return catalog{}, err
			}
			if scope := novaskills.Scope(req.Scope); scope != "" {
				kept := snap.Skills[:0]
				for _, item := range snap.Skills {
					if item.Scope == scope {
						kept = append(kept, item)
					}
				}
				snap.Skills = kept
			}
			cat := newCatalog(snap.Skills)
			cat.Metadata = map[string]any{"scopes": snap.Scopes}
			return cat, nil
		},
		get: func(ctx context.Context, req readRequest) (any, error) {
			scope, err := editScope(req.Scope)
			if err != nil {
				return nil, err
			}
			name, ref, err := parseID(req.IDs[0])
			if err != nil {
				return nil, err
			}
			if ref != "" {
				return novaskills.ReadSkillFile(ctx, dirs, scope, name, ref)
			}
			return novaskills.ReadDocument(ctx, dirs, scope, name)
		},
		apply: func(ctx context.Context, m mutation) (mutationReceipt, error) {
			scope, err := editScope(m.Scope)
			if err != nil {
				return mutationReceipt{}, err
			}
			var val struct {
				Name, Description, Category, Content string
				Agents, Capabilities                 []string
			}
			if m.Operation == opCreate || m.Operation == opUpdate {
				if err := decodeValue(m.Value, &val); err != nil {
					return mutationReceipt{}, err
				}
			}
			rawID := m.ID
			if m.Operation == opCreate && rawID == "" {
				rawID = val.Name
			}
			name, ref, err := parseID(rawID)
			if err != nil {
				return mutationReceipt{}, err
			}
			if ref != "" {
				var rev string
				switch m.Operation {
				case opCreate:
					f, e := novaskills.CreateSkillFile(ctx, dirs, scope, name, ref, val.Content)
					rev, err = f.Revision, e
				case opUpdate:
					f, e := novaskills.SaveSkillFileIfRevision(ctx, dirs, scope, name, ref, val.Content, m.Revision)
					rev, err = f.Revision, e
				case opDelete:
					f, e := novaskills.DeleteSkillFileIfRevision(ctx, dirs, scope, name, ref, m.Revision)
					rev, err = f.Revision, e
				default:
					return mutationReceipt{}, fmt.Errorf("unsupported skill operation %q", m.Operation)
				}
				return mutationReceipt{m.Resource, m.Operation, name + "/" + ref, rev}, err
			}
			var doc novaskills.Document
			switch {
			case m.Operation == opCreate && strings.TrimSpace(val.Content) == "":
				doc, err = novaskills.CreateDocumentWithMetadata(ctx, dirs, scope, name, novaskills.CreateMetadata{Description: val.Description, Agents: val.Agents, Category: val.Category, Capabilities: val.Capabilities})
			case m.Operation == opCreate:
				doc, err = novaskills.CreateDocumentWithContent(ctx, dirs, scope, name, val.Content)
			case m.Operation == opUpdate:
				doc, err = novaskills.SaveDocumentIfRevision(ctx, dirs, scope, name, val.Content, m.Revision)
			case m.Operation == opDelete:
				doc, err = novaskills.DeleteDocumentIfRevision(ctx, dirs, scope, name, m.Revision)
				doc.Name = name
			default:
				return mutationReceipt{}, fmt.Errorf("unsupported skill operation %q", m.Operation)
			}
			return mutationReceipt{m.Resource, m.Operation, doc.Name, doc.Revision}, err
		},
	}
}

type loreIndexDocument struct {
	ID string `json:"id"`
	lore.IndexGuideSnapshot
}

type loreIndexMembershipDocument struct {
	ID               string                 `json:"id"`
	Name             string                 `json:"name"`
	Enabled          bool                   `json:"enabled"`
	Type             string                 `json:"type"`
	LoadMode         string                 `json:"load_mode"`
	IndexMemberships []lore.IndexMembership `json:"index_memberships"`
	Revision         string                 `json:"revision"`
}

func loreMembershipDoc(item lore.Item) loreIndexMembershipDocument {
	ms := item.IndexMemberships
	if ms == nil {
		ms = []lore.IndexMembership{}
	}
	return loreIndexMembershipDocument{item.ID, item.Name, item.Enabled, item.Type, item.LoadMode, ms, item.UpdatedAt}
}

func newLoreIndexHandler(workspace string) resourceHandler {
	store := lore.NewStore(workspace)
	return resourceHandler{
		desc: descriptor{
			Name: "lore_index", Description: "Workspace Lore Index: reading guide, custom and automatic group order, per-group item order and display levels. The singleton ID is index; update replaces the complete guide. Removing groups preserves items and backs up their previous associations.",
			Scopes: []string{"workspace"}, Operations: []string{opList, opGet, opUpdate}, RevisionField: "revision", Reference: "references/lore-index.md",
		},
		list: func(_ context.Context, _ readRequest) (catalog, error) {
			snap, err := store.IndexGuide()
			return newCatalog([]map[string]string{{"id": "index", "revision": snap.Revision}}), err
		},
		get: func(_ context.Context, req readRequest) (any, error) {
			if req.IDs[0] != "index" {
				return nil, fmt.Errorf("%w: unknown lore_index ID %q; use index", errMissing, req.IDs[0])
			}
			snap, err := store.IndexGuide()
			return loreIndexDocument{"index", snap}, err
		},
		apply: func(_ context.Context, m mutation) (mutationReceipt, error) {
			if m.ID != "index" {
				return mutationReceipt{}, fmt.Errorf("unknown lore_index ID %q; use index", m.ID)
			}
			var guide lore.IndexGuide
			if err := decodeValue(m.Value, &guide); err != nil {
				return mutationReceipt{}, err
			}
			if guide.Groups == nil {
				return mutationReceipt{}, errors.New("lore_index requires the complete guide with groups; use [] to remove all custom groups")
			}
			snap, err := store.UpdateIndexGuide(lore.IndexGuideUpdate{Guide: guide, BaseRevision: m.Revision})
			if errors.Is(err, lore.ErrRevisionConflict) {
				err = errors.New("lore_index revision conflict; read the current guide again")
			}
			return mutationReceipt{m.Resource, m.Operation, "index", snap.Revision}, err
		},
	}
}

func newLoreIndexMembershipHandler(workspace string) resourceHandler {
	store := lore.NewStore(workspace)
	return resourceHandler{
		desc: descriptor{
			Name: "lore_index_membership", Description: "Custom index-group associations and detail overrides for each existing lore item, including disabled items. List query matches ID or name. Update replaces only index_memberships; [] restores automatic grouping. Apply one item at a time and retry only failures.",
			Scopes: []string{"workspace"}, Operations: []string{opList, opGet, opUpdate}, RevisionField: "revision", Reference: "references/lore-index.md",
		},
		list: func(_ context.Context, req readRequest) (catalog, error) {
			items, err := store.ListAll()
			out, q := []loreIndexMembershipDocument{}, strings.ToLower(req.Query)
			for _, it := range items {
				if q == "" || strings.Contains(strings.ToLower(it.ID), q) || strings.Contains(strings.ToLower(it.Name), q) {
					out = append(out, loreMembershipDoc(it))
				}
			}
			return newCatalog(out), err
		},
		get: func(_ context.Context, req readRequest) (any, error) {
			item, err := store.Get(req.IDs[0])
			return loreMembershipDoc(item), err
		},
		apply: func(ctx context.Context, m mutation) (mutationReceipt, error) {
			var val struct {
				IndexMemberships []lore.IndexMembership `json:"index_memberships"`
			}
			if err := decodeValue(m.Value, &val); err != nil {
				return mutationReceipt{}, err
			}
			if val.IndexMemberships == nil {
				return mutationReceipt{}, errors.New("index_memberships must be an array; use [] to remove all custom-group associations")
			}
			if _, err := store.Get(m.ID); err != nil {
				return mutationReceipt{}, err
			}
			res, err := store.ApplyOperations("Update lore index memberships", []lore.Operation{{
				Op: "update", ID: m.ID, Item: lore.ItemInput{IndexMemberships: val.IndexMemberships, BaseRevision: m.Revision},
			}})
			if errors.Is(err, lore.ErrRevisionConflict) {
				return mutationReceipt{}, errors.New("lore_index_membership revision conflict; read the current item again")
			}
			if err != nil {
				return mutationReceipt{}, err
			}
			it := res.Updated[0]
			slog.InfoContext(ctx, "[lore] index memberships updated", "item_id", it.ID, "groups", len(it.IndexMemberships))
			return mutationReceipt{m.Resource, m.Operation, it.ID, it.UpdatedAt}, nil
		},
	}
}
