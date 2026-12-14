package configresource

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path"
	"reflect"
	"slices"
	"strings"

	"denova/config"
	novaskills "denova/internal/agents/skills"
	"denova/internal/automation"
	"denova/internal/book/lore"
	imagepreset "denova/internal/image/preset"
	"denova/internal/interactive"
	"denova/internal/interactive/teller"
	"denova/internal/style"
)

type jsonLibrary[T any] interface {
	List() ([]T, error)
	Get(string) (T, error)
	Create(T) (T, error)
	Update(string, T, string) (T, error)
	Delete(string) error
}

func buildRegistry(cfg *config.Config) *registry {
	novaDir, workspace := strings.TrimSpace(cfg.DataDir()), strings.TrimSpace(cfg.Workspace)
	handlers := []resourceHandler{
		newStyleReferenceHandler(novaDir),
		newJSONHandler(novaDir, "narrative_style", "Narrative style with writing/game availability, prompt slots, style references, and context policy.", "references/narrative-style.md", teller.NewLibrary(novaDir)),
		newJSONHandler(novaDir, "game_planning", "Reusable ordered planning outline. Story-owned narrative, event, rule, state, and image selections are configured separately.", "references/game-planning.md", interactive.NewGamePlanningTemplateLibrary(novaDir)),
		newJSONHandler(novaDir, "event_package", "Game-mode package of reusable event cards.", "references/event-package.md", interactive.NewEventPackageLibrary(novaDir)),
		newJSONHandler(novaDir, "rule_system", "Game-mode d20 check policy, guidance, and state bindings.", "references/rule-system.md", interactive.NewRuleSystemLibrary(novaDir)),
		newJSONHandler(novaDir, "state_system", "Game-mode Actor state schemas, initial actors, and trait pools.", "references/state-system.md", interactive.NewActorStateLibrary(novaDir)),
		newJSONHandler(novaDir, "image_preset", "Shared image generation presets for writing and game modes.", "references/image-preset.md", imagepreset.NewLibrary(novaDir)),
		newAutomationHandler(novaDir, cfg.ProjectID, workspace, cfg.ProjectStoreDir),
		newSkillHandler(cfg),
		newAgentProfileHandler(cfg),
	}
	if workspace != "" {
		handlers = append(handlers, newLoreHandlers(workspace)...)
	}
	m := make(map[string]resourceHandler, len(handlers))
	for _, h := range handlers {
		m[h.desc.Name] = h
	}
	return &registry{handlers: m, names: slices.Sorted(maps.Keys(m))}
}

func decodeValue(value map[string]any, dst any) error {
	if len(value) == 0 {
		return errors.New("config resource value is required")
	}
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode config resource value: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err = dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid config resource value: %w", err)
	}
	return nil
}
func decode[T any](value map[string]any) (out T, err error) { return out, decodeValue(value, &out) }

func deleteWithRev(resource, id, expected string, currentRev func() (string, error), del func() error) (string, string, error) {
	actual, err := currentRev()
	if err != nil {
		return "", "", err
	}
	if expected, actual = strings.TrimSpace(expected), strings.TrimSpace(actual); expected == "" {
		return "", "", fmt.Errorf("%s %q requires a revision from config_read", resource, id)
	} else if expected != actual {
		return "", "", fmt.Errorf("%s %q revision conflict: expected %s, current %s", resource, id, expected, actual)
	}
	return id, "", del()
}

func newJSONHandler[T any](novaDir, name, desc, ref string, lib jsonLibrary[T]) resourceHandler {
	idRev := func(v T) (string, string) {
		rv := reflect.ValueOf(v)
		return strings.TrimSpace(rv.FieldByName("ID").String()), strings.TrimSpace(rv.FieldByName("Revision").String())
	}
	return resourceHandler{
		desc:     descriptor{Name: name, Description: desc, Scopes: []string{"user"}, Operations: crudOps, RevisionField: "revision", Reference: ref},
		leaseDir: cmp.Or(novaDir, " "),
		list: func(_ context.Context, _ configReadInput) ([]any, any, error) {
			items, err := lib.List()
			return mapAny(items, nil), nil, err
		},
		get: func(_ context.Context, req configReadInput) (any, error) { return lib.Get(req.IDs[0]) },
		apply: func(_ context.Context, m configApplyInput) (string, string, error) {
			if m.Operation == opDelete {
				return deleteWithRev(name, m.ID, m.Revision, func() (string, error) {
					item, err := lib.Get(m.ID)
					_, rev := idRev(item)
					return rev, err
				}, func() error { return lib.Delete(m.ID) })
			}
			val, err := decode[T](m.Value)
			if err != nil {
				return "", "", err
			}
			var item T
			if m.Operation == opCreate {
				item, err = lib.Create(val)
			} else {
				item, err = lib.Update(m.ID, val, m.Revision)
			}
			id, rev := idRev(item)
			return id, rev, err
		},
	}
}

func newStyleReferenceHandler(novaDir string) resourceHandler {
	lib := style.NewLibrary(novaDir)
	return resourceHandler{
		desc:     descriptor{Name: "style_reference", Description: "Shared Markdown style references for writing and game modes.", Scopes: []string{"user"}, Operations: crudOps, RevisionField: "revision", Reference: "references/style-reference.md"},
		leaseDir: cmp.Or(novaDir, " "),
		list: func(_ context.Context, _ configReadInput) ([]any, any, error) {
			items, err := lib.List()
			return mapAny(items, nil), nil, err
		},
		get: func(_ context.Context, req configReadInput) (any, error) { return lib.Read(req.IDs[0]) },
		apply: func(_ context.Context, m configApplyInput) (string, string, error) {
			switch m.Operation {
			case opCreate:
				val, err := decode[style.WriteRequest](m.Value)
				if err != nil {
					return "", "", err
				}
				created, err := lib.Create(val)
				if err != nil {
					return "", "", err
				}
				doc, err := lib.Read(created.DisplayPath)
				return created.DisplayPath, doc.Revision, err
			case opUpdate:
				val, err := decode[struct{ Content string }](m.Value)
				if err != nil {
					return "", "", err
				}
				doc, err := lib.Update(style.UpdateRequest{Path: m.ID, Content: val.Content, BaseRevision: m.Revision})
				return doc.Reference.DisplayPath, doc.Revision, err
			default:
				return deleteWithRev(m.Resource, m.ID, m.Revision, func() (string, error) {
					doc, err := lib.Read(m.ID)
					return doc.Revision, err
				}, func() error { return lib.Delete(m.ID) })
			}
		},
	}
}

func projectAutoTask(t automation.Task) any {
	m := map[string]any{
		"id": t.ID, "revision": automation.TaskDefinitionRevision(t), "scope": t.Scope, "target": map[string]string{"kind": t.Target.Kind},
		"enabled": t.Enabled, "name": t.Name, "template": t.Template, "prompt": t.Prompt,
		"session_strategy": t.SessionStrategy, "schedule": t.Schedule, "triggers": slices.Clone(t.Triggers),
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
	allowed := []string{"target", "enabled", "name", "template", "prompt", "model_profile_id", "session_strategy", "schedule", "triggers"}
	errNoWS := errors.New("workspace is required for Project-owned automation")
	decodePatch := func(value map[string]any, dst *automation.Task) error {
		for k := range value {
			if !slices.Contains(allowed, k) {
				return fmt.Errorf("invalid config resource value: unknown field %q", k)
			}
		}
		return decodeValue(value, dst)
	}
	return resourceHandler{
		desc:             descriptor{Name: "automation", Description: "Automation definitions owned by the Config Manager's current Project, without runtime history fields.", Scopes: []string{automation.ScopeWorkspace}, Operations: crudOps, RevisionField: "revision", Reference: "references/automation.md"},
		requiredScopeOps: crudOps,
		list: func(_ context.Context, req configReadInput) ([]any, any, error) {
			if workspace == "" {
				return nil, nil, errNoWS
			}
			tasks, err := store.ListInScope(req.Scope)
			return mapAny(tasks, projectAutoTask), nil, err
		},
		get: func(_ context.Context, req configReadInput) (any, error) {
			if workspace == "" {
				return nil, errNoWS
			}
			task, err := store.GetInScope(req.Scope, req.IDs[0])
			if err != nil && strings.Contains(strings.ToLower(err.Error()), "not found") {
				return nil, fmt.Errorf("%w: %v", errMissing, err)
			}
			return projectAutoTask(task), err
		},
		apply: func(_ context.Context, m configApplyInput) (string, string, error) {
			if workspace == "" {
				return "", "", errNoWS
			}
			switch m.Operation {
			case opCreate:
				var task automation.Task
				if err := decodePatch(m.Value, &task); err != nil {
					return "", "", err
				}
				if kind := strings.TrimSpace(task.Target.Kind); kind == "" {
					return "", "", errors.New("automation create requires value.target.kind")
				} else if kind != automation.TargetKindWorkspace {
					return "", "", fmt.Errorf("automation target kind %q does not match %s scope", kind, m.Scope)
				}
				def := task.Definition()
				def.Scope, def.Target = m.Scope, automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, Workspace: workspace}
				created, err := store.Create(def)
				return created.CatalogID, automation.TaskDefinitionRevision(created), err
			case opUpdate:
				if _, ok := m.Value["target"]; ok {
					return "", "", errors.New("automation target is immutable; select it with scope")
				}
				cur, err := store.GetInScope(m.Scope, m.ID)
				if err == nil {
					err = decodePatch(m.Value, &cur)
				}
				if err != nil {
					return "", "", err
				}
				upd, err := store.UpdateIfDefinitionRevision(m.ID, cur, m.Revision)
				return upd.CatalogID, automation.TaskDefinitionRevision(upd), err
			default:
				return m.ID, m.Revision, store.DeleteIfDefinitionRevision(m.ID, m.Revision)
			}
		},
	}
}

func newSkillHandler(cfg *config.Config) resourceHandler {
	dirs := novaskills.NewDirectories(cfg.SkillsDir, cfg.DataDir(), cfg.Workspace)
	parseID := func(rawID string) (string, string, error) {
		name, ref, found := strings.Cut(strings.TrimSpace(rawID), "/")
		if err := novaskills.ValidateName(name); err != nil {
			return "", "", err
		}
		if found && (strings.Contains(ref, "\\") || path.Clean(ref) != ref || ref == "references" || !strings.HasPrefix(ref, "references/")) {
			return "", "", errors.New("skill reference id must be <skill>/references/<file>")
		}
		return name, ref, nil
	}
	return resourceHandler{
		desc:             descriptor{Name: "skill", Description: "Denova Skills stored in user or workspace scope.", Scopes: []string{string(novaskills.ScopeUser), string(novaskills.ScopeWorkspace)}, Operations: crudOps, RevisionField: "revision", Reference: "references/skill.md"},
		requiredScopeOps: []string{opGet, opCreate, opUpdate, opDelete},
		list: func(ctx context.Context, req configReadInput) ([]any, any, error) {
			snap, err := novaskills.SnapshotFor(ctx, dirs)
			if err != nil {
				return nil, nil, err
			}
			if scope := novaskills.Scope(req.Scope); scope != "" {
				snap.Skills = slices.DeleteFunc(snap.Skills, func(it novaskills.SkillSummary) bool { return it.Scope != scope })
			}
			return mapAny(snap.Skills, nil), map[string]any{"scopes": snap.Scopes}, nil
		},
		get: func(ctx context.Context, req configReadInput) (any, error) {
			name, ref, err := parseID(req.IDs[0])
			if err != nil {
				return nil, err
			}
			if ref != "" {
				return novaskills.ReadSkillFile(ctx, dirs, novaskills.Scope(req.Scope), name, ref)
			}
			return novaskills.ReadDocument(ctx, dirs, novaskills.Scope(req.Scope), name)
		},
		apply: func(ctx context.Context, m configApplyInput) (string, string, error) {
			var val struct {
				Name, Description, Category, Content string
				Agents, Capabilities                 []string
			}
			if m.Operation != opDelete {
				if err := decodeValue(m.Value, &val); err != nil {
					return "", "", err
				}
			}
			rawID := m.ID
			if m.Operation == opCreate {
				rawID = cmp.Or(rawID, val.Name)
			}
			scope := novaskills.Scope(m.Scope)
			name, ref, err := parseID(rawID)
			if err != nil {
				return "", "", err
			}
			if ref != "" {
				if m.Operation == opDelete {
					f, err := novaskills.DeleteSkillFileIfRevision(ctx, dirs, scope, name, ref, m.Revision)
					return name + "/" + ref, f.Revision, err
				}
				var f novaskills.FileDocument
				if m.Operation == opCreate {
					f, err = novaskills.CreateSkillFile(ctx, dirs, scope, name, ref, val.Content)
				} else {
					f, err = novaskills.SaveSkillFileIfRevision(ctx, dirs, scope, name, ref, val.Content, m.Revision)
				}
				return name + "/" + ref, f.Revision, err
			}
			var doc novaskills.Document
			switch {
			case m.Operation == opCreate && strings.TrimSpace(val.Content) == "":
				doc, err = novaskills.CreateDocumentWithMetadata(ctx, dirs, scope, name, novaskills.CreateMetadata{Description: val.Description, Agents: val.Agents, Category: val.Category, Capabilities: val.Capabilities})
			case m.Operation == opCreate:
				doc, err = novaskills.CreateDocumentWithContent(ctx, dirs, scope, name, val.Content)
			case m.Operation == opUpdate:
				doc, err = novaskills.SaveDocumentIfRevision(ctx, dirs, scope, name, val.Content, m.Revision)
			default:
				doc, err = novaskills.DeleteDocumentIfRevision(ctx, dirs, scope, name, m.Revision)
				doc.Name = name
			}
			return doc.Name, doc.Revision, err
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

func loreMembershipDoc(it lore.Item) loreIndexMembershipDocument {
	if it.IndexMemberships == nil {
		it.IndexMemberships = []lore.IndexMembership{}
	}
	return loreIndexMembershipDocument{it.ID, it.Name, it.Enabled, it.Type, it.LoadMode, it.IndexMemberships, it.UpdatedAt}
}

func newLoreHandlers(workspace string) []resourceHandler {
	store := lore.NewStore(workspace)
	mkDesc := func(name, desc string) descriptor {
		return descriptor{Name: name, Description: desc, Scopes: []string{"workspace"}, Operations: []string{opList, opGet, opUpdate}, RevisionField: "revision", Reference: "references/lore-index.md"}
	}
	conflictErr := func(res, what string, err error) error {
		if errors.Is(err, lore.ErrRevisionConflict) {
			return fmt.Errorf("%s revision conflict; read the current %s again", res, what)
		}
		return err
	}
	return []resourceHandler{
		{
			desc: mkDesc("lore_index", "Workspace Lore Index: reading guide, custom and automatic group order, per-group item order and display levels. The singleton ID is index; update replaces the complete guide. Removing groups preserves items and backs up their previous associations."),
			list: func(_ context.Context, _ configReadInput) ([]any, any, error) {
				snap, err := store.IndexGuide()
				return []any{map[string]string{"id": "index", "revision": snap.Revision}}, nil, err
			},
			get: func(_ context.Context, req configReadInput) (any, error) {
				if req.IDs[0] != "index" {
					return nil, fmt.Errorf("%w: unknown lore_index ID %q; use index", errMissing, req.IDs[0])
				}
				snap, err := store.IndexGuide()
				return loreIndexDocument{"index", snap}, err
			},
			apply: func(_ context.Context, m configApplyInput) (string, string, error) {
				if m.ID != "index" {
					return "", "", fmt.Errorf("unknown lore_index ID %q; use index", m.ID)
				}
				guide, err := decode[lore.IndexGuide](m.Value)
				if err != nil {
					return "", "", err
				}
				if guide.Groups == nil {
					return "", "", errors.New("lore_index requires the complete guide with groups; use [] to remove all custom groups")
				}
				snap, err := store.UpdateIndexGuide(lore.IndexGuideUpdate{Guide: guide, BaseRevision: m.Revision})
				return "index", snap.Revision, conflictErr("lore_index", "guide", err)
			},
		},
		{
			desc: mkDesc("lore_index_membership", "Custom index-group associations and detail overrides for each existing lore item, including disabled items. List query matches ID or name. Update replaces only index_memberships; [] restores automatic grouping. Apply one item at a time and retry only failures."),
			list: func(_ context.Context, req configReadInput) ([]any, any, error) {
				items, err := store.ListAll()
				out, q := []any{}, strings.ToLower(req.Query)
				for _, it := range items {
					if q == "" || strings.Contains(strings.ToLower(it.ID), q) || strings.Contains(strings.ToLower(it.Name), q) {
						out = append(out, loreMembershipDoc(it))
					}
				}
				return out, nil, err
			},
			get: func(_ context.Context, req configReadInput) (any, error) {
				item, err := store.Get(req.IDs[0])
				return loreMembershipDoc(item), err
			},
			apply: func(ctx context.Context, m configApplyInput) (string, string, error) {
				val, err := decode[struct {
					IndexMemberships []lore.IndexMembership `json:"index_memberships"`
				}](m.Value)
				if err != nil {
					return "", "", err
				}
				if val.IndexMemberships == nil {
					return "", "", errors.New("index_memberships must be an array; use [] to remove all custom-group associations")
				}
				if _, err := store.Get(m.ID); err != nil {
					return "", "", err
				}
				res, err := store.ApplyOperations("Update lore index memberships", []lore.Operation{{Op: "update", ID: m.ID, Item: lore.ItemInput{IndexMemberships: val.IndexMemberships, BaseRevision: m.Revision}}})
				if err != nil {
					return "", "", conflictErr("lore_index_membership", "item", err)
				}
				it := res.Updated[0]
				slog.InfoContext(ctx, "[lore] index memberships updated", "item_id", it.ID, "groups", len(it.IndexMemberships))
				return it.ID, it.UpdatedAt, nil
			},
		},
	}
}
