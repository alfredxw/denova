package resourceexchange

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"denova/config"
	"denova/internal/app/resourcecatalog"
	"denova/internal/assetstore"
	"denova/internal/book"
	"denova/internal/book/lore"
	imagepreset "denova/internal/image/preset"
	"denova/internal/interactive"
	"denova/internal/interactive/teller"
	"denova/internal/portablepath"
	"denova/internal/project"
	"denova/internal/revisionfile"
	"denova/internal/style"
	"github.com/google/uuid"
)

const (
	openingPath = "setting/interactive-openings.json"
	coverPath   = assetstore.CoverPath
)

type portableImage struct {
	AssetPath string `json:"asset_path"`
	AltText   string `json:"alt_text,omitempty"`
}

type portableCollection[T any] struct {
	Version    int              `json:"version"`
	Items      []T              `json:"items"`
	Categories []lore.Category  `json:"categories,omitempty"`
	IndexGuide *lore.IndexGuide `json:"index_guide,omitempty"`
}

type opening struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Content string `json:"content"`
}

type openings struct {
	Version int       `json:"version"`
	Presets []opening `json:"presets"`
}

type portableMaterials struct {
	Entries   []portableMaterial `json:"entries"`
	CoverPath string             `json:"cover_asset_path,omitempty"`
	CoverURL  string             `json:"cover_url,omitempty"`
}

type portableMaterial struct {
	AssetPath    string `json:"asset_path,omitempty"`
	URL          string `json:"url,omitempty"`
	SourceURL    string `json:"source_url,omitempty"`
	OriginalName string `json:"original_name,omitempty"`
	Name         string `json:"name,omitempty"`
	Description  string `json:"description,omitempty"`
}

type kindSpec struct {
	scope, projectPath, fixedID, exportFile string
	isDir, isCollection, autoUpdatable      bool
	portableFields, extraAllowed            []string
}

type presetAdapter struct {
	kind  string
	list  func(*resourcecatalog.Service) ([]ExportResource, error)
	get   func(*resourcecatalog.Service, string) (any, error)
	stage func(*resourcecatalog.Service, string, []byte, map[string]string) (string, error)
}

var kindSpecs = map[string]kindSpec{
	"preset.narrative":     {scope: "global", autoUpdatable: true, exportFile: "resource.json", portableFields: []string{"name", "description", "style_refs", "style_rules", "context_policy", "slots"}},
	"preset.image":         {scope: "global", autoUpdatable: true, exportFile: "resource.json", portableFields: []string{"name", "description", "prompt", "slots"}},
	"preset.game_planning": {scope: "global", autoUpdatable: true, exportFile: "resource.json", portableFields: []string{"name", "description", "sections"}},
	"preset.events":        {scope: "global", autoUpdatable: true, exportFile: "resource.json", portableFields: []string{"name", "description", "events"}},
	"preset.rules":         {scope: "global", autoUpdatable: true, exportFile: "resource.json", portableFields: []string{"name", "description", "actor_state_id", "trpg_system"}, extraAllowed: []string{"actor_state_ref"}},
	"preset.actor_state":   {scope: "global", autoUpdatable: true, exportFile: "resource.json", portableFields: []string{"name", "description", "actor_state"}},
	"style.reference":      {scope: "global", autoUpdatable: true, exportFile: "resource.md"},
	"skill":                {scope: "skill", isDir: true, autoUpdatable: true},
	"lore.collection":      {scope: "project", projectPath: lore.ItemsRelativePath, isCollection: true, exportFile: "resource.json"},
	"game.openings":        {scope: "project", projectPath: openingPath, isCollection: true, exportFile: "resource.json"},
	"project.cover":        {scope: "project", projectPath: coverPath, fixedID: "cover", exportFile: "resource.json", extraAllowed: []string{"asset_path", "alt_text"}},
	"project.creator":      {scope: "project", projectPath: book.CreatorFileName, fixedID: "creator", exportFile: book.CreatorFileName},
	"extension.plugin":     {scope: "global", isDir: true},
	"extension.game":       {scope: "global", isDir: true},
}

var loreEntryPortableFields = []string{"id", "enabled", "type", "name", "importance", "tags", "brief_description", "keywords", "load_mode", "content", "index_memberships", "detail_fields"}

func validKind(kind string) bool { _, ok := kindSpecs[kind]; return ok }
func isDirKind(kind string) bool { return kindSpecs[kind].isDir }
func collectionPath(kind string) string {
	if s := kindSpecs[kind]; s.isCollection {
		return s.projectPath
	}
	return ""
}

func indexBy[T any, K comparable](items []T, key func(T) K) map[K]T {
	out := make(map[K]T, len(items))
	for _, it := range items {
		out[key(it)] = it
	}
	return out
}

func makePresetAdapter[T any](
	kind string,
	list func(*resourcecatalog.Service) ([]T, error),
	get func(*resourcecatalog.Service, string) (T, error),
	idField func(*T) *string,
	prepare func(*T, []byte, map[string]string) error,
	create func(*resourcecatalog.Service, T) (string, error),
) presetAdapter {
	return presetAdapter{
		kind: kind,
		list: func(c *resourcecatalog.Service) ([]ExportResource, error) {
			items, err := list(c)
			if err != nil {
				return nil, err
			}
			raw, err := json.Marshal(items)
			if err != nil {
				return nil, err
			}
			rows, err := fromJSON[[]struct {
				ID, Name, Description string
				Invalid, Custom       bool
				BuiltinOverridden     bool `json:"builtin_overridden"`
			}](raw)
			if err != nil {
				return nil, err
			}
			out := []ExportResource{}
			for _, r := range rows {
				if !r.Invalid && (r.Custom || r.BuiltinOverridden) {
					out = append(out, ExportResource{Local: LocalRef{Kind: kind, Scope: "global", ID: r.ID}, Name: r.Name, Description: r.Description})
				}
			}
			return out, nil
		},
		get: func(c *resourcecatalog.Service, id string) (any, error) { return get(c, id) },
		stage: func(c *resourcecatalog.Service, id string, raw []byte, refs map[string]string) (string, error) {
			v, err := fromJSON[T](raw)
			if err != nil {
				return "", err
			}
			*idField(&v) = id
			if prepare != nil {
				if err := prepare(&v, raw, refs); err != nil {
					return "", err
				}
			}
			return create(c, v)
		},
	}
}

var presetAdapters = []presetAdapter{
	makePresetAdapter("preset.narrative", (*resourcecatalog.Service).Tellers, (*resourcecatalog.Service).Teller,
		func(v *teller.Definition) *string { return &v.ID },
		func(v *teller.Definition, _ []byte, refs map[string]string) error {
			rewrite := func(vals []string) error {
				for i, ref := range vals {
					mapped, ok := refs["style.reference:"+ref]
					if !ok {
						return fmt.Errorf("unresolved style reference %s", ref)
					}
					vals[i] = style.StoragePath(mapped)
				}
				return nil
			}
			if err := rewrite(v.StyleRefs); err != nil {
				return err
			}
			for i := range v.StyleRules {
				if err := rewrite(v.StyleRules[i].StyleRefs); err != nil {
					return err
				}
			}
			return nil
		},
		func(c *resourcecatalog.Service, v teller.Definition) (string, error) {
			out, err := c.CreateTeller(v)
			return out.Path, err
		},
	),
	makePresetAdapter("preset.image", (*resourcecatalog.Service).ImagePresets, (*resourcecatalog.Service).ImagePreset,
		func(v *imagepreset.Preset) *string { return &v.ID }, nil,
		func(c *resourcecatalog.Service, v imagepreset.Preset) (string, error) {
			out, err := c.CreateImagePreset(v)
			return out.Path, err
		},
	),
	makePresetAdapter("preset.game_planning", (*resourcecatalog.Service).GamePlanningTemplates, (*resourcecatalog.Service).GamePlanningTemplate,
		func(v *interactive.GamePlanningTemplate) *string { return &v.ID }, nil,
		func(c *resourcecatalog.Service, v interactive.GamePlanningTemplate) (string, error) {
			out, err := c.CreateGamePlanningTemplate(v)
			return out.Path, err
		},
	),
	makePresetAdapter("preset.events", (*resourcecatalog.Service).EventPackages, (*resourcecatalog.Service).EventPackage,
		func(v *interactive.EventPackageModule) *string { return &v.ID }, nil,
		func(c *resourcecatalog.Service, v interactive.EventPackageModule) (string, error) {
			out, err := c.CreateEventPackage(v)
			return out.Path, err
		},
	),
	makePresetAdapter("preset.rules", (*resourcecatalog.Service).RuleSystems, (*resourcecatalog.Service).RuleSystem,
		func(v *interactive.RuleSystemModule) *string { return &v.ID },
		func(v *interactive.RuleSystemModule, raw []byte, refs map[string]string) error {
			ref, err := fromJSON[struct {
				ActorStateRef string `json:"actor_state_ref"`
			}](raw)
			if err != nil {
				return err
			}
			if v.ActorStateID = firstNonEmpty(ref.ActorStateRef, v.ActorStateID); v.ActorStateID != "" {
				mapped, ok := refs["preset.actor_state:"+v.ActorStateID]
				if !ok {
					return fmt.Errorf("unresolved actor state %s", v.ActorStateID)
				}
				v.ActorStateID = mapped
			}
			return nil
		},
		func(c *resourcecatalog.Service, v interactive.RuleSystemModule) (string, error) {
			out, err := c.CreateRuleSystem(v)
			return out.Path, err
		},
	),
	makePresetAdapter("preset.actor_state", (*resourcecatalog.Service).ActorStates, (*resourcecatalog.Service).ActorState,
		func(v *interactive.ActorStateModule) *string { return &v.ID }, nil,
		func(c *resourcecatalog.Service, v interactive.ActorStateModule) (string, error) {
			out, err := c.CreateActorState(v)
			return out.Path, err
		},
	),
}

var presetAdapterByKind = indexBy(presetAdapters, func(a presetAdapter) string { return a.kind })

func portableFieldsFor(kind string) []string {
	if kind == "lore.entry" {
		return loreEntryPortableFields
	}
	return kindSpecs[kind].portableFields
}

func portableJSON(kind string, value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	fields, err := fromJSON[map[string]json.RawMessage](raw)
	if err != nil {
		return nil, err
	}
	out := map[string]json.RawMessage{}
	for _, k := range portableFieldsFor(kind) {
		if field, ok := fields[k]; ok {
			out[k] = field
		}
	}
	return json.MarshalIndent(out, "", "  ")
}

func resourceAsset(dir string, resource PreviewResource, name string) ([]byte, error) {
	if err := portablepath.Validate(name); err != nil {
		return nil, err
	}
	full := path.Join(resource.Root, name)
	if !slices.Contains(resource.Assets, full) {
		return nil, fmt.Errorf("image reference is not a declared asset")
	}
	return os.ReadFile(previewFile(dir, full))
}

func stageDefinition(resource PreviewResource, id string, raw []byte, refs map[string]string) (string, []byte, error) {
	dir, err := os.MkdirTemp("", "denova-definition-")
	if err != nil {
		return "", nil, err
	}
	defer os.RemoveAll(dir)
	var file string
	if adapter, ok := presetAdapterByKind[resource.Kind]; ok {
		file, err = adapter.stage(resourcecatalog.NewService(dir, nil), id, raw, refs)
	} else if resource.Kind == "style.reference" {
		created, cErr := style.NewLibrary(dir).Create(style.WriteRequest{Name: strings.TrimSuffix(resource.Name, path.Ext(resource.Name)), Filename: id, Content: string(raw)})
		file, err = created.Path, cErr
	} else {
		return "", nil, fmt.Errorf("unsupported definition kind %s", resource.Kind)
	}
	if err != nil {
		return "", nil, err
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(dir, file)
	}
	content, err := os.ReadFile(file)
	if err != nil {
		return "", nil, err
	}
	rel, err := filepath.Rel(dir, file)
	return filepath.ToSlash(rel), content, err
}

func (s *Service) stageProject(ctx context.Context, previewDir string, extra *[]FileTarget, resource PreviewResource, binding *Binding, raw []byte, review *updateReview, staged map[FileTarget][]byte, expected map[FileTarget]string, importedAssets map[FileTarget]lore.Asset) (FileTarget, error) {
	relPath := kindSpecs[resource.Kind].projectPath
	if relPath == "" {
		return FileTarget{}, fmt.Errorf("invalid Project resource")
	}
	target := FileTarget{ProjectID: binding.Local.ProjectID, Path: relPath}
	if _, ok := staged[target]; !ok {
		snap, err := s.snapshot(ctx, target)
		if err != nil {
			return target, err
		}
		staged[target], expected[target] = snap.Content, snap.Revision
	}
	switch resource.Kind {
	case "project.creator":
		if err := s.validateCreatorForProject(binding.Local.ProjectID, raw); err != nil {
			return target, err
		}
		staged[target] = raw
	case "project.cover":
		var payload portableImage
		if err := decode(raw, &payload); err != nil {
			return target, err
		}
		imgBytes, err := resourceAsset(previewDir, resource, payload.AssetPath)
		if err != nil {
			return target, err
		}
		if cfg, format, err := image.DecodeConfig(bytes.NewReader(imgBytes)); err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 16384 || cfg.Height > 16384 || format != "png" {
			return target, fmt.Errorf("Project cover must be a bounded PNG image")
		}
		staged[target] = imgBytes
	case "game.openings":
		content, err := stageOpeningCollection(binding, raw, staged[target], review)
		if err != nil {
			return target, err
		}
		staged[target] = content
	case "lore.collection":
		if err := s.stageLoreCollection(ctx, previewDir, resource, binding, raw, review, staged, extra, importedAssets); err != nil {
			return target, err
		}
	}
	return target, nil
}

func validateCreator(raw []byte) error {
	content := book.ProjectInstructionsContent(book.CreatorInstructionsHeading, string(raw))
	if len(raw) > config.MaxAgentContextFragmentBytes || !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 || len(bytes.TrimSpace(raw)) == 0 || len(content) > config.MaxAgentContextFragmentBytes {
		return ErrCreatorInvalid
	}
	return nil
}

func (s *Service) validateCreatorForProject(projectID string, raw []byte) error {
	if err := validateCreator(raw); err != nil {
		return err
	}
	_, layout, err := s.registry.Resolve(projectID, true)
	if err != nil {
		return err
	}
	settings, err := config.LoadLayeredWithGlobalAt(s.root, layout.ContentRoot, layout.ConfigPath(), config.Settings{})
	if err != nil {
		return err
	}
	content := book.ProjectInstructionsContent(book.CreatorInstructionsHeading, string(raw))
	for kind, policy := range settings.ResolvedAgentContexts {
		if len(content) > policy.MaxFragmentBytes {
			return fmt.Errorf("%w: %s limit is %d bytes", ErrCreatorInvalid, kind, policy.MaxFragmentBytes)
		}
	}
	return nil
}

func (s *Service) readSkillBaseline(projectID, skillID string) (map[string]string, bool, error) {
	prefix := path.Join("skills", skillID)
	dir, err := resolveTarget(s.root, s.registry, FileTarget{ProjectID: projectID, Path: prefix})
	if err != nil {
		return nil, false, err
	}
	files, err := readFiles(dir)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	out := make(map[string]string, len(files))
	for name, content := range files {
		if !strings.HasPrefix(name, ".denova-locks/") {
			out[path.Join(prefix, name)] = revisionfile.Revision(content)
		}
	}
	return out, true, nil
}

func (s *Service) skillLocalState(ctx context.Context, binding Binding) (string, error) {
	current, exists, err := s.readSkillBaseline(binding.Local.ProjectID, binding.Local.ID)
	if err != nil {
		return "unavailable", err
	}
	if !exists {
		return "missing", nil
	}
	for name, rev := range current {
		if binding.Baseline[name] != rev {
			return "modified", nil
		}
	}
	for name := range binding.Baseline {
		if _, ok := current[name]; !ok {
			return "missing", nil
		}
	}
	return "unchanged", ctx.Err()
}

func inferReferences(dir string, candidate *PackagePreview) error {
	identities := map[string]string{}
	for _, r := range candidate.Resources {
		identities[r.Kind+":"+r.ID], identities[r.Kind+":"+r.Path] = r.ID, r.ID
	}
	for i := range candidate.Resources {
		r := &candidate.Resources[i]
		if r.Kind != "preset.narrative" && r.Kind != "preset.rules" {
			continue
		}
		fields, err := readJSONFile[struct {
			StyleRefs  []string `json:"style_refs"`
			StyleRules []struct {
				StyleRefs []string `json:"style_refs"`
			} `json:"style_rules"`
			ActorStateRef string `json:"actor_state_ref"`
			ActorStateID  string `json:"actor_state_id"`
		}](previewFile(dir, r.Path))
		if err != nil {
			return err
		}
		deps := map[string]string{}
		if r.Kind == "preset.narrative" {
			for _, ref := range fields.StyleRefs {
				deps[ref] = "style.reference"
			}
			for _, rule := range fields.StyleRules {
				for _, ref := range rule.StyleRefs {
					deps[ref] = "style.reference"
				}
			}
		} else if ref := firstNonEmpty(fields.ActorStateRef, fields.ActorStateID); ref != "" {
			deps[ref] = "preset.actor_state"
		}
		for key, kind := range deps {
			id, ok := identities[kind+":"+key]
			if !ok {
				return fmt.Errorf("missing typed dependency %s", key)
			}
			if !slices.Contains(r.Requires, id) {
				r.Requires = append(r.Requires, id)
			}
		}
	}
	return nil
}

func validateResourcePaths(resources []Resource) error {
	paths, creatorID := map[string]string{}, ""
	for _, r := range resources {
		if r.Kind == "project.creator" {
			if creatorID != "" || len(r.Assets) > 0 {
				return fmt.Errorf("a package can contain only one creator resource without assets")
			}
			creatorID = r.ID
		}
	}
	for _, r := range resources {
		if creatorID != "" && slices.Contains(r.Requires, creatorID) {
			return fmt.Errorf("creator instructions cannot be a required dependency")
		}
		name := strings.ToLower(r.Path)
		if prev, ok := paths[name]; ok {
			return fmt.Errorf("resources %s and %s share a path", prev, r.ID)
		}
		paths[name] = r.ID
		if r.Path == "." && !isDirKind(r.Kind) {
			return fmt.Errorf("resource requires a file path")
		}
		if isDirKind(r.Kind) {
			for _, other := range resources {
				if other.ID != r.ID && (r.Path == "." || strings.HasPrefix(strings.ToLower(other.Path), name+"/")) {
					return fmt.Errorf("resource directories overlap")
				}
			}
		}
		if slices.ContainsFunc(r.Assets, func(a string) bool { return path.Base(a) == "denova-pack.json" }) {
			return fmt.Errorf("manifest cannot be an asset")
		}
	}
	return nil
}

func validateLocalRef(ref LocalRef) error {
	spec, ok := kindSpecs[ref.Kind]
	if !ok || portablepath.ValidateComponent(ref.ID) != nil {
		return fmt.Errorf("invalid resource reference")
	}
	if ref.ProjectID != "" {
		if err := project.ValidateID(ref.ProjectID); err != nil {
			return err
		}
	}
	switch spec.scope {
	case "skill":
		if !slices.Contains([]string{"builtin", "user", "workspace", "shared"}, ref.Scope) || (ref.Scope == "workspace") != (ref.ProjectID != "") {
			return fmt.Errorf("invalid Skill scope or Project pairing")
		}
	case "project":
		if (spec.fixedID == "creator" && ref.ID != "creator") || ref.Scope != "project" || ref.ProjectID == "" {
			return fmt.Errorf("invalid Project resource identity or scope")
		}
	default:
		if ref.Scope != "global" || ref.ProjectID != "" {
			return fmt.Errorf("resource requires global scope")
		}
	}
	return nil
}

func validatePayload(kind string, raw []byte) error {
	switch kind {
	case "project.creator":
		return validateCreator(raw)
	case "lore.collection":
		_, _, err := readLoreCollection(raw)
		return err
	case "game.openings":
		_, err := readOpeningCollection(raw)
		return err
	}
	fields, err := fromJSON[map[string]json.RawMessage](raw)
	if err != nil {
		return err
	}
	allowed := append(slices.Clone(portableFieldsFor(kind)), kindSpecs[kind].extraAllowed...)
	if kind == "lore.entry" {
		allowed = append(allowed, "materials")
	}
	for key := range fields {
		if !slices.Contains(allowed, key) {
			return fmt.Errorf("non-portable field %s in %s", key, kind)
		}
	}
	return nil
}

func fileContentDigest(kind string, content []byte) string {
	if strings.HasPrefix(kind, "preset.") {
		if m, err := fromJSON[map[string]json.RawMessage](content); err == nil {
			delete(m, "created_at")
			delete(m, "updated_at")
			if stripped, err := json.Marshal(m); err == nil {
				content = stripped
			}
		}
	}
	return revisionfile.Revision(content)
}

func decodePortableMaterials(raw json.RawMessage) (*portableMaterials, error) {
	p, err := fromJSON[struct {
		Materials *portableMaterials `json:"materials"`
	}](raw)
	return p.Materials, err
}

func exportedMaterialPath(projectID, localPath string) string {
	return "assets/" + uuid.NewSHA1(uuid.NameSpaceURL, []byte(projectID+":"+localPath)).String() + path.Ext(localPath)
}

func collectionMembersState(digests map[string]string, binding Binding) string {
	for _, m := range binding.Members {
		if d, ok := digests[m.ID]; !ok {
			return "missing"
		} else if d != m.Digest {
			return "modified"
		}
	}
	return "unchanged"
}

func markUpstreamRemoved(binding *Binding, present map[string]bool, review *updateReview) {
	for id, m := range binding.Members {
		if !present[id] {
			m.UpstreamRemoved = true
			binding.Members[id] = m
			review.items = append(review.items, UpdateItem{ResourceID: binding.ResourceID, MemberID: id, Name: id, State: "upstream_removed"})
		}
	}
}

func (s *Service) collectionLocalState(ctx context.Context, binding Binding) (string, error) {
	digests := map[string]string{}
	switch binding.Local.Kind {
	case "lore.collection":
		store, err := s.loreStore(binding.Local.ProjectID)
		if err != nil {
			return "", err
		}
		items, err := store.ListAll()
		if err != nil {
			return "", err
		}
		for _, it := range items {
			digests[it.ID] = loreDigest(it)
		}
	case "game.openings":
		snap, err := s.snapshot(ctx, FileTarget{ProjectID: binding.Local.ProjectID, Path: openingPath})
		if err != nil {
			return "", err
		}
		if !snap.Exists {
			return "missing", nil
		}
		cur, err := fromJSON[openings](snap.Content)
		if err != nil {
			return "", err
		}
		for _, it := range cur.Presets {
			digests[it.ID] = openingDigest(it)
		}
	default:
		return "", fmt.Errorf("invalid collection kind %s", binding.Local.Kind)
	}
	return collectionMembersState(digests, binding), nil
}

func (s *Service) collectionSourceIDs(ctx context.Context, ref LocalRef) (map[string]string, error) {
	if ref.ID == "all" {
		return nil, nil
	}
	installs, err := s.installations(ctx)
	if err != nil {
		return nil, err
	}
	for _, inst := range installs {
		if b, ok := findBy(inst.Bindings, func(b Binding) bool { return b.Local == ref }); ok {
			ids := make(map[string]string, len(b.Members))
			for src, m := range b.Members {
				ids[m.ID] = src
			}
			return ids, nil
		}
	}
	return nil, fmt.Errorf("collection not found")
}

func collectionSourceID(raw json.RawMessage) string {
	v, _ := fromJSON[struct {
		ID string `json:"id"`
	}](raw)
	return v.ID
}

func readOpeningCollection(raw []byte) (portableCollection[opening], error) {
	var col portableCollection[opening]
	if err := decode(raw, &col); err != nil {
		return col, err
	}
	if col.Version != 1 || len(col.Items) == 0 {
		return col, fmt.Errorf("opening collection requires version 1 and nonempty items")
	}
	seen := map[string]bool{}
	for _, it := range col.Items {
		if strings.TrimSpace(it.ID) == "" || it.ID != strings.TrimSpace(it.ID) || seen[it.ID] || strings.TrimSpace(it.Title) == "" || strings.TrimSpace(it.Content) == "" || len(it.Content) > 64*1024 {
			return col, fmt.Errorf("invalid or duplicate game opening %q", it.ID)
		}
		seen[it.ID] = true
	}
	return col, nil
}

func openingDigest(item opening) string {
	raw, _ := json.Marshal(item)
	return revisionfile.Revision(raw)
}

func stageOpeningCollection(binding *Binding, raw, current []byte, review *updateReview) ([]byte, error) {
	incoming, err := readOpeningCollection(raw)
	if err != nil {
		return nil, err
	}
	next := openings{Version: 1, Presets: []opening{}}
	if len(current) > 0 {
		if err := json.Unmarshal(current, &next); err != nil {
			return nil, err
		}
	}
	if binding.Members == nil {
		binding.Members = map[string]CollectionMember{}
	}
	present := make(map[string]bool, len(incoming.Items))
	for _, it := range incoming.Items {
		sourceID := it.ID
		present[sourceID] = true
		m, found := binding.Members[sourceID]
		if !found {
			m.ID = uuid.NewString()
		}
		srcDigest := openingDigest(it)
		it.ID = m.ID
		idx, curDigest := slices.IndexFunc(next.Presets, func(ex opening) bool { return ex.ID == it.ID }), "missing"
		if idx >= 0 {
			curDigest = openingDigest(next.Presets[idx])
		}
		inDigest := openingDigest(it)
		apply, ack := review.decide(binding.ResourceID, sourceID, it.Title, m.SourceDigest, srcDigest, m.Digest, curDigest, inDigest)
		if apply {
			if idx < 0 {
				next.Presets = append(next.Presets, it)
			} else {
				next.Presets[idx] = it
			}
			m.Digest = inDigest
		} else if curDigest == inDigest {
			m.Digest = curDigest
		}
		if ack {
			m.SourceDigest = srcDigest
		}
		m.UpstreamRemoved = false
		binding.Members[sourceID] = m
	}
	markUpstreamRemoved(binding, present, review)
	return json.MarshalIndent(next, "", "  ")
}

func (s *Service) exportOpeningCollection(ctx context.Context, ref LocalRef) (map[string][]byte, error) {
	snap, err := s.snapshot(ctx, FileTarget{ProjectID: ref.ProjectID, Path: openingPath})
	if err != nil {
		return nil, err
	}
	native, err := fromJSON[openings](snap.Content)
	if err != nil {
		return nil, err
	}
	sourceIDs, err := s.collectionSourceIDs(ctx, ref)
	if err != nil {
		return nil, err
	}
	col := portableCollection[opening]{Version: 1, Items: []opening{}}
	for _, it := range native.Presets {
		if ref.ID != "all" {
			srcID, ok := sourceIDs[it.ID]
			if !ok {
				continue
			}
			it.ID = srcID
		}
		col.Items = append(col.Items, it)
	}
	raw, err := json.MarshalIndent(col, "", "  ")
	if err != nil {
		return nil, err
	}
	_, err = readOpeningCollection(raw)
	return map[string][]byte{"resource.json": raw}, err
}

func readLoreCollection(raw []byte) (portableCollection[json.RawMessage], []lore.Item, error) {
	var col portableCollection[json.RawMessage]
	if err := decode(raw, &col); err != nil {
		return col, nil, err
	}
	if col.Version != 1 || len(col.Items) == 0 {
		return col, nil, fmt.Errorf("Lore collection requires version 1 and nonempty items")
	}
	native := lore.Collection{Version: 3, Categories: col.Categories, Items: []lore.Item{}}
	if col.IndexGuide != nil {
		native.IndexGuide = *col.IndexGuide
	}
	if len(native.Categories) == 0 {
		native.Version = 2
	}
	ids := make([]string, 0, len(col.Items))
	for _, rawItem := range col.Items {
		if err := validatePayload("lore.entry", rawItem); err != nil {
			return col, nil, err
		}
		item, err := fromJSON[lore.Item](rawItem)
		if err != nil {
			return col, nil, err
		}
		if item.ID == "" || item.ID != strings.TrimSpace(item.ID) {
			return col, nil, fmt.Errorf("invalid Lore item ID %q", item.ID)
		}
		item.Materials = nil
		ids, native.Items = append(ids, item.ID), append(native.Items, item)
	}
	data, err := json.Marshal(native)
	if err != nil {
		return col, nil, err
	}
	validated, err := lore.DecodeCollection(data)
	if err != nil {
		return col, nil, err
	}
	for i, it := range validated.Items {
		if it.ID != ids[i] {
			return col, nil, fmt.Errorf("Lore item ID must be canonical: %q", ids[i])
		}
	}
	col.Categories = validated.Categories
	return col, validated.Items, nil
}

func loreDigest(item lore.Item) string {
	item.CreatedAt, item.UpdatedAt = "", ""
	raw, _ := json.Marshal(item)
	return revisionfile.Revision(raw)
}

func loreUpdateDigest(item lore.Item, mats portableMaterials, read func(string) ([]byte, error)) (string, error) {
	mats.Entries = slices.Clone(mats.Entries)
	item.ID, item.CreatedAt, item.UpdatedAt, item.Image, item.Materials, item.ResolvedMaterials = "", "", "", nil, nil, nil
	for i := range mats.Entries {
		m := &mats.Entries[i]
		m.Name, m.Description = strings.TrimSpace(m.Name), strings.TrimSpace(m.Description)
		if m.URL != "" {
			u, err := url.Parse(m.URL)
			if err != nil {
				return "", err
			}
			m.OriginalName = path.Base(u.Path)
			if m.OriginalName == "." || m.OriginalName == "/" || m.OriginalName == "" {
				m.OriginalName = u.Hostname()
			}
			m.SourceURL = ""
		} else if m.OriginalName == "" {
			m.OriginalName = path.Base(m.AssetPath)
		}
		m.Name = firstNonEmpty(m.Name, m.OriginalName)
		if m.AssetPath == "" {
			continue
		}
		raw, err := read(m.AssetPath)
		if err != nil {
			return "", err
		}
		digest := revisionfile.Revision(raw)
		if mats.CoverPath == m.AssetPath {
			mats.CoverPath = digest
		}
		m.AssetPath = digest
	}
	if len(mats.Entries) == 0 {
		mats.Entries = nil
	}
	raw, err := json.Marshal(struct {
		Item      lore.Item
		Materials portableMaterials
	}{item, mats})
	if err != nil {
		return "", err
	}
	return revisionfile.Revision(raw), nil
}

func localLoreUpdateDigest(item lore.Item, cache map[string][]byte) (string, error) {
	mats := portableMaterials{}
	for _, m := range item.ResolvedMaterials {
		mats.Entries = append(mats.Entries, portableMaterial{AssetPath: m.Path, URL: m.URL, SourceURL: m.Source.URL, OriginalName: m.OriginalName, Name: m.Name, Description: m.Description})
		if item.Materials != nil && item.Materials.CoverAssetID == m.ID {
			mats.CoverPath, mats.CoverURL = m.Path, m.URL
		}
	}
	return loreUpdateDigest(item, mats, func(name string) ([]byte, error) {
		if raw, ok := cache[name]; ok {
			return raw, nil
		}
		return nil, fmt.Errorf("lore material missing: %s: %w", name, os.ErrNotExist)
	})
}

func encodePortableLoreEntry(item lore.Item, mats *portableMaterials) ([]byte, error) {
	raw, err := portableJSON("lore.entry", item)
	if err != nil || mats == nil {
		return raw, err
	}
	return editJSONObject(raw, func(body map[string]json.RawMessage) error {
		delete(body, "image")
		var mErr error
		body["materials"], mErr = json.Marshal(*mats)
		return mErr
	})
}

func (s *Service) exportLoreCollection(ctx context.Context, ref LocalRef) (map[string][]byte, error) {
	store, err := s.loreStore(ref.ProjectID)
	if err != nil {
		return nil, err
	}
	items, err := store.ListAll()
	if err != nil {
		return nil, err
	}
	categories, err := store.Categories()
	if err != nil {
		return nil, err
	}
	guide, err := store.IndexGuide()
	if err != nil {
		return nil, err
	}
	sourceIDs, err := s.collectionSourceIDs(ctx, ref)
	if err != nil {
		return nil, err
	}
	col := portableCollection[json.RawMessage]{Version: 1, Items: []json.RawMessage{}, IndexGuide: &guide.Guide}
	files, usedCats, exportedIDs := map[string][]byte{}, map[string]bool{"character": true}, map[string]string{}
	for _, item := range items {
		sourceID := item.ID
		if ref.ID != "all" {
			var ok bool
			if sourceID, ok = sourceIDs[item.ID]; !ok {
				continue
			}
		}
		usedCats[item.Type], exportedIDs[item.ID], item.ID = true, sourceID, sourceID
		payload := portableMaterials{Entries: []portableMaterial{}}
		for _, m := range item.ResolvedMaterials {
			if m.URL != "" {
				payload.Entries = append(payload.Entries, portableMaterial{URL: m.URL, OriginalName: m.OriginalName, Name: m.Name, Description: m.Description})
				if item.Materials != nil && item.Materials.CoverAssetID == m.ID {
					payload.CoverURL = m.URL
				}
				continue
			}
			snap, err := s.snapshot(ctx, FileTarget{ProjectID: ref.ProjectID, Path: m.Path})
			if err != nil {
				return nil, err
			}
			if !snap.Exists {
				return nil, fmt.Errorf("lore material missing: %s", m.Path)
			}
			name := exportedMaterialPath(ref.ProjectID, m.Path)
			files[name] = snap.Content
			payload.Entries = append(payload.Entries, portableMaterial{AssetPath: name, SourceURL: m.Source.URL, OriginalName: m.OriginalName, Name: m.Name, Description: m.Description})
			if item.Image != nil && item.Image.ImagePath == m.Path {
				payload.CoverPath = name
			}
		}
		entryRaw, err := encodePortableLoreEntry(item, &payload)
		if err != nil {
			return nil, err
		}
		col.Items = append(col.Items, entryRaw)
	}
	if len(col.Items) == 0 {
		return nil, fmt.Errorf("Lore collection is empty")
	}
	col.IndexGuide.ItemOrder = remapLoreIndexItemOrder(col.IndexGuide.ItemOrder, exportedIDs)
	for _, c := range categories {
		if usedCats[c.ID] {
			col.Categories = append(col.Categories, c)
		}
	}
	files["resource.json"], err = json.MarshalIndent(col, "", "  ")
	return files, err
}

func (s *Service) stageLoreCollection(ctx context.Context, previewDir string, resource PreviewResource, binding *Binding, raw []byte, review *updateReview, staged map[FileTarget][]byte, extra *[]FileTarget, importedAssets map[FileTarget]lore.Asset) error {
	portable, incoming, err := readLoreCollection(raw)
	if err != nil {
		return err
	}
	target := FileTarget{ProjectID: binding.Local.ProjectID, Path: lore.ItemsRelativePath}
	dir, err := os.MkdirTemp("", "denova-lore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	collection := lore.Collection{Version: 3, Categories: lore.DefaultCategories()}
	if len(staged[target]) > 0 {
		if err := writeFiles(dir, map[string][]byte{target.Path: staged[target]}); err != nil {
			return err
		}
		if collection, err = lore.DecodeCollection(staged[target]); err != nil {
			return err
		}
	}
	store := lore.NewStore(dir)
	current, err := store.ListAll()
	if err != nil {
		return err
	}
	mergeLoreCategoriesAndGuide(&collection, portable)
	if binding.Members == nil {
		binding.Members = map[string]CollectionMember{}
	}
	reserved := slices.Clone(collection.Items)
	for _, m := range binding.Members {
		reserved = append(reserved, lore.Item{ID: m.ID})
	}
	existingByName := map[string]lore.Item{}
	for _, it := range collection.Items {
		if key := lore.NameKey(it.Name); key != "" {
			existingByName[key] = it
		}
	}
	currentByID := indexBy(current, func(it lore.Item) string { return it.ID })
	applied, present, decodedMats := map[string]bool{}, make(map[string]bool, len(incoming)), make([]*portableMaterials, len(incoming))
	for i := range incoming {
		sourceID := incoming[i].ID
		present[sourceID] = true
		member, found := binding.Members[sourceID]
		if !found {
			reviewed, wasReviewed := review.confirmDuplicate(incoming[i].Name)
			if existing, ok := existingByName[lore.NameKey(incoming[i].Name)]; ok && review.overrideByDetail {
				suggested := "keep"
				if moreDetailed(incoming[i], existing) {
					suggested = "override"
				}
				dup := ImportDuplicate{
					Name: incoming[i].Name, ExistingPreview: duplicatePreview(existing), IncomingPreview: duplicatePreview(incoming[i]),
					Suggested: suggested, ExistingID: existing.ID, ExistingVersion: loreDigest(existing),
				}
				review.duplicates = append(review.duplicates, dup)
				switch {
				case review.confirm == nil:
					continue
				case !wasReviewed || review.confirm.Choices[incoming[i].Name] == "":
					review.unreviewed = append(review.unreviewed, incoming[i].Name)
					continue
				case reviewed.ExistingID != dup.ExistingID || reviewed.ExistingVersion != dup.ExistingVersion:
					review.changed = append(review.changed, incoming[i].Name)
					continue
				case review.confirm.Choices[incoming[i].Name] != "override":
					review.skipped = append(review.skipped, incoming[i].Name)
					continue
				}
				review.overrides, member.ID = append(review.overrides, incoming[i].Name), existing.ID
			} else if wasReviewed {
				review.changed = append(review.changed, incoming[i].Name)
				continue
			} else {
				if member.ID, err = lore.NewItemID(reserved, incoming[i].Name); err != nil {
					return err
				}
				reserved = append(reserved, lore.Item{ID: member.ID})
			}
		}
		matsPtr, err := decodePortableMaterials(portable.Items[i])
		if err != nil {
			return err
		}
		decodedMats[i] = matsPtr
		var mats portableMaterials
		if matsPtr != nil {
			mats = *matsPtr
		}
		sourceDigest, err := loreUpdateDigest(incoming[i], mats, func(name string) ([]byte, error) { return resourceAsset(previewDir, resource, name) })
		if err != nil {
			return err
		}
		currentDigest, localComparable, localBaselines := "missing", "missing", map[string]string{}
		curItem, hasCur := currentByID[member.ID]
		if hasCur {
			currentDigest = loreDigest(curItem)
			matBytes := map[string][]byte{}
			for _, m := range curItem.ResolvedMaterials {
				if m.Path == "" {
					continue
				}
				snap, readErr := s.snapshot(ctx, FileTarget{ProjectID: binding.Local.ProjectID, Path: m.Path})
				if readErr != nil {
					return readErr
				}
				localBaselines[m.Path] = snap.Revision
				if snap.Exists {
					matBytes[m.Path] = snap.Content
				}
				if base, tracked := binding.Baseline[m.Path]; tracked && snap.Revision != base {
					currentDigest = "modified-material:" + snap.Revision
				}
			}
			if localComparable, err = localLoreUpdateDigest(curItem, matBytes); err != nil {
				if !os.IsNotExist(err) {
					return err
				}
				localComparable = "missing-material"
			}
		}
		inDigest := sourceDigest
		if localComparable == sourceDigest {
			inDigest = currentDigest
		}
		apply, ack := review.decide(binding.ResourceID, sourceID, incoming[i].Name, member.SourceDigest, sourceDigest, member.Digest, currentDigest, inDigest)
		if ack {
			member.SourceDigest = sourceDigest
		}
		member.UpstreamRemoved = false
		if !apply {
			if localComparable == sourceDigest {
				member.Digest = loreDigest(curItem)
				maps.Copy(binding.Baseline, localBaselines)
				if matsPtr != nil {
					for idx, m := range matsPtr.Entries {
						if m.AssetPath != "" && idx < len(curItem.ResolvedMaterials) {
							importedAssets[FileTarget{ProjectID: binding.Local.ProjectID, Path: path.Join(resource.Root, m.AssetPath)}] = curItem.ResolvedMaterials[idx].Asset
						}
					}
				}
			}
			binding.Members[sourceID] = member
			continue
		}
		applied[sourceID], incoming[i].ID = true, member.ID
		if at := slices.IndexFunc(collection.Items, func(it lore.Item) bool { return it.ID == member.ID }); at >= 0 {
			prev := collection.Items[at]
			incoming[i].CreatedAt, incoming[i].Materials, incoming[i].Image = prev.CreatedAt, prev.Materials, prev.Image
			if portable.IndexGuide == nil {
				incoming[i].IndexMemberships = prev.IndexMemberships
			}
			collection.Items[at] = incoming[i]
		} else {
			collection.Items = append(collection.Items, incoming[i])
		}
		binding.Members[sourceID] = member
	}
	if portable.IndexGuide != nil {
		localIDs := make(map[string]string, len(binding.Members))
		for srcID, m := range binding.Members {
			localIDs[srcID] = m.ID
		}
		if collection.IndexGuide.ItemOrder == nil {
			collection.IndexGuide.ItemOrder = map[string][]string{}
		}
		for key, order := range remapLoreIndexItemOrder(portable.IndexGuide.ItemOrder, localIDs) {
			for _, id := range order {
				if !slices.Contains(collection.IndexGuide.ItemOrder[key], id) {
					collection.IndexGuide.ItemOrder[key] = append(collection.IndexGuide.ItemOrder[key], id)
				}
			}
		}
	}
	content, err := json.Marshal(collection)
	if err != nil {
		return err
	}
	if err := writeFiles(dir, map[string][]byte{target.Path: content}); err != nil {
		return err
	}
	for i, item := range incoming {
		if !applied[collectionSourceID(portable.Items[i])] {
			continue
		}
		mats := decodedMats[i]
		if item.Materials == nil && item.Image == nil && (mats == nil || (mats.Entries != nil && len(mats.Entries) == 0 && mats.CoverPath == "" && mats.CoverURL == "")) {
			continue
		}
		local := binding.Local
		local.ID = item.ID
		if err := importLoreMaterials(ctx, dir, previewDir, resource, local, mats, staged, extra, importedAssets); err != nil {
			return err
		}
	}
	items, err := store.ListAll()
	if err != nil {
		return err
	}
	byID := indexBy(items, func(it lore.Item) string { return it.ID })
	for i, rawItem := range portable.Items {
		if srcID := collectionSourceID(rawItem); applied[srcID] {
			m := binding.Members[srcID]
			m.Digest = loreDigest(byID[incoming[i].ID])
			binding.Members[srcID] = m
		}
	}
	retained := map[string]bool{}
	for _, m := range binding.Members {
		for _, mat := range byID[m.ID].ResolvedMaterials {
			if mat.Path != "" {
				retained[mat.Path] = true
			}
		}
	}
	maps.DeleteFunc(binding.Baseline, func(name, _ string) bool { return !retained[name] })
	markUpstreamRemoved(binding, present, review)
	staged[target], err = os.ReadFile(filepath.Join(dir, filepath.FromSlash(target.Path)))
	return err
}

func mergeLoreCategoriesAndGuide(collection *lore.Collection, portable portableCollection[json.RawMessage]) {
	for _, cat := range portable.Categories {
		if lore.HasCategory(collection.Categories, cat.ID) {
			continue
		}
		for base, suffix := cat.DisplayName(), 2; lore.CategoryNameConflict(collection.Categories, cat); suffix++ {
			cat.Name = fmt.Sprintf("%s (%d)", base, suffix)
		}
		collection.Categories = append(collection.Categories, cat)
	}
	if portable.IndexGuide == nil {
		return
	}
	if collection.IndexGuide.AutomaticDetails == nil {
		collection.IndexGuide.AutomaticDetails = map[string]string{}
	}
	for k, d := range portable.IndexGuide.AutomaticDetails {
		if _, ok := collection.IndexGuide.AutomaticDetails[k]; !ok {
			collection.IndexGuide.AutomaticDetails[k] = d
		}
	}
	collection.IndexGuide.IntroMarkdown = firstNonEmpty(collection.IndexGuide.IntroMarkdown, portable.IndexGuide.IntroMarkdown)
	for _, g := range portable.IndexGuide.Groups {
		if slices.ContainsFunc(collection.IndexGuide.Groups, func(ex lore.IndexGroup) bool { return ex.ID == g.ID }) {
			continue
		}
		for base, suffix := g.Name, 2; slices.ContainsFunc(collection.IndexGuide.Groups, func(ex lore.IndexGroup) bool { return strings.EqualFold(ex.Name, g.Name) }); suffix++ {
			g.Name = fmt.Sprintf("%s (%d)", base, suffix)
		}
		collection.IndexGuide.Groups = append(collection.IndexGuide.Groups, g)
	}
	for _, key := range portable.IndexGuide.GroupOrder {
		if !slices.Contains(collection.IndexGuide.GroupOrder, key) {
			collection.IndexGuide.GroupOrder = append(collection.IndexGuide.GroupOrder, key)
		}
	}
}

func importLoreMaterials(ctx context.Context, dir, previewDir string, resource PreviewResource, local LocalRef, mats *portableMaterials, staged map[FileTarget][]byte, extra *[]FileTarget, importedAssets map[FileTarget]lore.Asset) error {
	if mats == nil {
		mats = &portableMaterials{Entries: []portableMaterial{}}
	}
	if mats.Entries == nil {
		return fmt.Errorf("material entries must be an array")
	}
	store := lore.NewStore(dir)
	item, err := store.ReadAny(local.ID)
	if err != nil {
		return err
	}
	if len(item.ResolvedMaterials) == 0 && len(mats.Entries) == 0 && mats.CoverPath == "" && mats.CoverURL == "" {
		return nil
	}
	for _, m := range item.ResolvedMaterials {
		if _, err = store.MutateMaterial(local.ID, lore.MaterialMutation{Op: "remove", AssetID: m.ID}); err != nil {
			return err
		}
	}
	if _, err = store.MutateMaterial(local.ID, lore.MaterialMutation{Op: "cover"}); err != nil {
		return err
	}
	if mats.CoverPath != "" && mats.CoverURL != "" {
		return fmt.Errorf("multiple material covers")
	}
	seen, coverFound := map[string]bool{}, mats.CoverPath == "" && mats.CoverURL == ""
	for _, m := range mats.Entries {
		if (m.AssetPath == "") == (m.URL == "") {
			return fmt.Errorf("material must have exactly one location")
		}
		key := "file:" + m.AssetPath
		if m.URL != "" {
			key = "url:" + m.URL
		}
		if seen[key] {
			return fmt.Errorf("duplicate material location")
		}
		seen[key] = true
		var asset lore.Asset
		if m.URL != "" {
			linked, err := store.RemoteMaterial(ctx, local.ID, lore.MaterialMutation{Op: "remote", URL: m.URL})
			if err != nil {
				return err
			}
			if found, ok := findBy(linked.ResolvedMaterials, func(mat lore.Material) bool { return mat.URL == m.URL }); ok {
				asset = found.Asset
			}
		} else {
			data, err := resourceAsset(previewDir, resource, m.AssetPath)
			if err != nil {
				return err
			}
			assetKey := FileTarget{ProjectID: local.ProjectID, Path: path.Join(resource.Root, m.AssetPath)}
			if asset = importedAssets[assetKey]; asset.ID == "" {
				source := lore.AssetSource{Kind: "upload"}
				if m.SourceURL != "" {
					source = lore.AssetSource{Kind: "web", URL: m.SourceURL}
				}
				uploaded, err := store.SaveMaterial(ctx, local.ID, lore.MaterialFile{Filename: firstNonEmpty(m.OriginalName, path.Base(m.AssetPath)), Data: data, Source: source})
				if err != nil {
					return err
				}
				asset = uploaded.ResolvedMaterials[len(uploaded.ResolvedMaterials)-1].Asset
				content, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(asset.Path)))
				if err != nil {
					return err
				}
				target := FileTarget{ProjectID: local.ProjectID, Path: asset.Path}
				staged[target], *extra = content, append(*extra, target)
			} else if _, err = store.AttachAsset(local.ID, asset, lore.MaterialEntry{}); err != nil {
				return err
			}
			importedAssets[assetKey] = asset
		}
		if _, err = store.MutateMaterial(local.ID, lore.MaterialMutation{Op: "update", AssetID: asset.ID, Name: m.Name, Description: m.Description}); err != nil {
			return err
		}
		if (m.AssetPath != "" && m.AssetPath == mats.CoverPath) || (m.URL != "" && m.URL == mats.CoverURL) {
			coverFound = true
			if _, err = store.MutateMaterial(local.ID, lore.MaterialMutation{Op: "cover", AssetID: asset.ID}); err != nil {
				return err
			}
		}
	}
	if !coverFound {
		return fmt.Errorf("cover references an unlisted material")
	}
	return nil
}

func remapLoreIndexItemOrder(orders map[string][]string, ids map[string]string) map[string][]string {
	result := map[string][]string{}
	for key, order := range orders {
		for _, id := range order {
			if mapped := ids[id]; mapped != "" {
				result[key] = append(result[key], mapped)
			}
		}
	}
	return result
}

func detailFields(item lore.Item) int {
	if item.DetailFields > 0 {
		return item.DetailFields
	}
	if strings.TrimSpace(item.Content) != "" {
		return 1
	}
	return 0
}

func moreDetailed(a, b lore.Item) bool {
	if af, bf := detailFields(a), detailFields(b); af != bf {
		return af > bf
	}
	return utf8.RuneCountInString(a.Content) > utf8.RuneCountInString(b.Content)
}

func duplicatePreview(item lore.Item) string {
	out := fmt.Sprintf("%d field(s)", detailFields(item))
	if text := strings.TrimSpace(item.Content); text != "" {
		if runes := []rune(text); len(runes) > 80 {
			text = string(runes[:80]) + "…"
		}
		out += " · " + text
	}
	return out
}
