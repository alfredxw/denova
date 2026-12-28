package lore

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"denova/internal/revisionfile"
	workspacelayout "denova/internal/workspace"
)

const (
	loreItemsVersion  = 3
	ItemsRelativePath = "setting/lore/items.json"

	LoadModeResident = "resident"
	LoadModeAuto     = "auto"
	LoadModeManual   = "manual"

	ResidentLoreWarningBytes   = 32 * 1024
	ResidentLoreSafetyMaxBytes = 1024 * 1024

	IndexDefaultMaxBytes = 64 * 1024
	IndexDefaultLimit    = 10

	IndexMatchAny = "any"
	IndexMatchAll = "all"

	TypeSourceHeuristic = "heuristic"
	TypeSourceSemantic  = "semantic"
	TypeSourceManual    = "manual"
	TypeSourceLegacy    = "legacy"
)

var (
	ErrRevisionConflict  = errors.New("资料已被其他操作更新，请重新加载后再保存")
	ErrNameRequiredForID = errors.New("lore name must contain a letter or digit to generate an ID")
	loreMutationLocks    sync.Map
)

// Item is a user-editable lore record. Fixed fields drive indexing and display;
// Content remains freeform Markdown.
type Item struct {
	ID                string            `json:"id"`
	Enabled           bool              `json:"enabled"`
	Type              string            `json:"type"`
	TypeSource        string            `json:"type_source"`
	Name              string            `json:"name"`
	Importance        string            `json:"importance"`
	Tags              []string          `json:"tags"`
	BriefDescription  string            `json:"brief_description"`
	Keywords          []string          `json:"keywords"`
	LoadMode          string            `json:"load_mode"`
	IndexMemberships  []IndexMembership `json:"index_memberships,omitempty"`
	Content           string            `json:"content"`
	DetailFields      int               `json:"detail_fields,omitempty"`
	CreatedAt         string            `json:"created_at"`
	UpdatedAt         string            `json:"updated_at"`
	Image             *Image            `json:"image,omitempty"`
	Materials         *Materials        `json:"materials,omitempty"`
	ResolvedMaterials []Material        `json:"resolved_materials,omitempty"`
	Provenance        *Provenance       `json:"provenance,omitempty"`
}

type ItemInput struct {
	ID               string            `json:"id"`
	Enabled          *bool             `json:"enabled,omitempty"`
	Type             string            `json:"type"`
	TypeSource       string            `json:"type_source,omitempty"`
	Name             string            `json:"name"`
	Importance       string            `json:"importance"`
	Tags             []string          `json:"tags"`
	BriefDescription string            `json:"brief_description"`
	Keywords         []string          `json:"keywords"`
	LoadMode         string            `json:"load_mode"`
	IndexMemberships []IndexMembership `json:"index_memberships"`
	Content          string            `json:"content"`
	DetailFields     int               `json:"detail_fields,omitempty"`
	Image            *Image            `json:"image,omitempty"`
	Provenance       *Provenance       `json:"provenance,omitempty"`
	BaseRevision     string            `json:"base_revision,omitempty"`
}

type ReadResult struct {
	Items   []Item
	Missing []string
}

type Provenance struct {
	Kind           string `json:"kind"`
	SourceName     string `json:"source_name"`
	SourceRecordID string `json:"source_record_id"`
	SourceHash     string `json:"source_hash"`
}

type Image struct {
	Schema        string `json:"schema"`
	ImagePath     string `json:"image_path"`
	ImageURL      string `json:"image_url,omitempty"`
	MetaPath      string `json:"meta_path"`
	AltText       string `json:"alt_text,omitempty"`
	ImagePresetID string `json:"image_preset_id,omitempty"`
	ProfileID     string `json:"profile_id"`
	Provider      string `json:"provider"`
	Model         string `json:"model"`
	Size          string `json:"size,omitempty"`
	Quality       string `json:"quality,omitempty"`
	OutputFormat  string `json:"output_format,omitempty"`
	CreatedAt     string `json:"created_at,omitempty"`
	RevisedPrompt string `json:"revised_prompt,omitempty"`
	MIMEType      string `json:"mime_type,omitempty"`
	SizeBytes     int    `json:"size_bytes,omitempty"`
}

type Collection struct {
	Version    int        `json:"version"`
	Categories []Category `json:"categories"`
	Items      []Item     `json:"items"`
	Assets     []Asset    `json:"assets,omitempty"`
	IndexGuide IndexGuide `json:"index_guide"`
}

type Operation struct {
	Op   string    `json:"op"`
	ID   string    `json:"id,omitempty"`
	Item ItemInput `json:"item,omitempty"`
}

type ApplyResult struct {
	Message    string   `json:"message"`
	Items      []Item   `json:"items"`
	Created    []Item   `json:"created"`
	Updated    []Item   `json:"updated"`
	DeletedIDs []string `json:"deleted_ids"`
}

type Store struct {
	workspace  string
	mutationMu *sync.Mutex
}

type NameAllocator struct{ used map[string]bool }

type IndexOptions struct {
	GroupNames      []string
	Keywords        []string
	Match           string
	Types           []string
	LoadModes       []string
	Limit           int
	Offset          int
	Paginate        bool
	MaxBytes        int
	ExcludeResident bool
	OmitTitle       bool
}

func (item *Item) UnmarshalJSON(data []byte) error {
	type alias Item
	raw := struct {
		Enabled   *bool           `json:"enabled"`
		Materials json.RawMessage `json:"materials"`
		*alias
	}{alias: (*alias)(item)}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if mat := bytes.TrimSpace(raw.Materials); len(mat) > 0 {
		if bytes.Equal(mat, []byte("null")) {
			return errors.New("materials must be an object, not null")
		}
		var m Materials
		if err := json.Unmarshal(mat, &m); err != nil {
			return err
		}
		item.Materials = &m
	}
	item.Enabled = raw.Enabled == nil || *raw.Enabled
	return nil
}

func ItemsPath(workspace string) string {
	return filepath.Join(workspace, filepath.FromSlash(ItemsRelativePath))
}

func NewStore(workspace string) *Store {
	p := ItemsPath(workspace)
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	lock, _ := loreMutationLocks.LoadOrStore(filepath.Clean(p), &sync.Mutex{})
	return &Store{workspace: workspace, mutationMu: lock.(*sync.Mutex)}
}

// WithMutationLock coordinates an application-level resource transaction with
// normal Lore mutations. The callback must not call this Store's mutators.
func (s *Store) WithMutationLock(op func() error) error {
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()
	return op()
}

func (s *Store) itemsPath() string { return ItemsPath(s.workspace) }

func (s *Store) mutate(fn func(*Collection) error) (Collection, error) {
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()
	c, err := s.loadOrCreate()
	if err != nil {
		return Collection{}, err
	}
	if err := fn(&c); err != nil {
		return Collection{}, err
	}
	return c, s.save(c)
}

func (s *Store) Ensure() error {
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()
	sourcePath, legacy := s.readableItemsPath()
	c, err := s.loadOrCreate()
	if err != nil {
		return err
	}
	if ver, exists, err := readFileVersion(s.itemsPath()); err != nil {
		return err
	} else if exists {
		if ver == loreItemsVersion {
			return nil
		}
		return s.save(c)
	}
	if err := s.save(c); err != nil {
		return err
	}
	if legacy {
		slog.InfoContext(context.Background(), fmt.Sprintf("[lore-store] migrated legacy Lore collection source=%s target=%s", sourcePath, s.itemsPath()))
	}
	return nil
}

func (s *Store) List() ([]Item, error)    { return s.list(false) }
func (s *Store) ListAll() ([]Item, error) { return s.list(true) }

func (s *Store) list(includeDisabled bool) ([]Item, error) {
	c, err := s.loadOrCreate()
	if err != nil {
		return nil, err
	}
	return sortedResolvedItems(c, includeDisabled), nil
}

func sortedResolvedItems(c Collection, includeDisabled bool) []Item {
	byID := assetIndex(c.Assets)
	items := make([]Item, 0, len(c.Items))
	for _, it := range c.Items {
		if includeDisabled || it.Enabled {
			items = append(items, resolveItemWithIndex(it, byID))
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Enabled != items[j].Enabled {
			return items[i].Enabled
		}
		if ri, rj := loreImportanceRank(items[i].Importance), loreImportanceRank(items[j].Importance); ri != rj {
			return ri < rj
		}
		if items[i].Type != items[j].Type {
			return items[i].Type < items[j].Type
		}
		return items[i].Name < items[j].Name
	})
	return items
}

func (s *Store) Get(id string) (Item, error) {
	if id = strings.TrimSpace(id); id == "" {
		return Item{}, fmt.Errorf("资料 ID 不能为空: %w", os.ErrNotExist)
	}
	c, err := s.loadOrCreate()
	if err != nil {
		return Item{}, err
	}
	if i := slices.IndexFunc(c.Items, func(it Item) bool { return it.ID == id }); i >= 0 {
		return resolveItem(c.Items[i], c.Assets), nil
	}
	return Item{}, fmt.Errorf("资料不存在: %s: %w", id, os.ErrNotExist)
}

func (s *Store) Revision() (string, error) {
	c, err := s.loadOrCreate()
	if err != nil {
		return "", err
	}
	items := sortedResolvedItems(c, false)
	data, err := json.Marshal(struct {
		Items      []Item
		Categories []Category
		Guide      IndexGuide
	}{items, c.Categories, c.IndexGuide})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:12]), nil
}

func (s *Store) Create(input ItemInput) (Item, error) {
	var created Item
	c, err := s.mutate(func(col *Collection) error {
		var err error
		if created, err = buildCreatedItem(col.Items, col.Categories, input, "资料名称不能为空"); err != nil {
			return err
		}
		col.Items = append(col.Items, created)
		return nil
	})
	if err != nil {
		return Item{}, err
	}
	return resolveItem(created, c.Assets), nil
}

func (s *Store) Update(id string, input ItemInput) (Item, error) {
	if id = strings.TrimSpace(id); id == "" {
		return Item{}, errors.New("资料 ID 不能为空")
	}
	var updated Item
	c, err := s.mutate(func(col *Collection) error {
		idx := slices.IndexFunc(col.Items, func(it Item) bool { return it.ID == id })
		if idx < 0 {
			return fmt.Errorf("资料不存在: %s", id)
		}
		var err error
		if updated, err = buildUpdatedItem(col.Items, col.Items[idx], input, false); err != nil {
			return err
		}
		col.Items[idx] = updated
		return nil
	})
	if err != nil {
		return Item{}, err
	}
	return resolveItem(updated, c.Assets), nil
}

func (s *Store) Delete(id string) error {
	if id = strings.TrimSpace(id); id == "" {
		return errors.New("资料 ID 不能为空")
	}
	_, err := s.mutate(func(col *Collection) error {
		idx := slices.IndexFunc(col.Items, func(it Item) bool { return it.ID == id })
		if idx < 0 {
			return fmt.Errorf("资料不存在: %s", id)
		}
		col.Items = slices.Delete(col.Items, idx, idx+1)
		return nil
	})
	return err
}

func (s *Store) ApplyOperations(message string, ops []Operation) (ApplyResult, error) {
	if len(ops) == 0 {
		return ApplyResult{}, errors.New("没有可执行的资料库操作")
	}
	result := ApplyResult{Message: strings.TrimSpace(message)}
	_, err := s.mutate(func(col *Collection) error {
		next := slices.Clone(col.Items)
		for _, op := range ops {
			switch strings.TrimSpace(op.Op) {
			case "create":
				item, err := buildCreatedItem(next, col.Categories, op.Item, "创建资料时名称不能为空")
				if err != nil {
					return err
				}
				next = append(next, item)
				result.Created = append(result.Created, resolveItem(item, col.Assets))
			case "update", "delete":
				id := normalizeLoreID(firstNonEmpty(op.ID, op.Item.ID))
				if id == "" {
					if strings.TrimSpace(op.Op) == "delete" {
						return errors.New("删除资料时 ID 不能为空")
					}
					return errors.New("更新资料时 ID 不能为空")
				}
				idx := loreItemIndex(next, id)
				if idx < 0 {
					return fmt.Errorf("资料不存在: %s", id)
				}
				if strings.TrimSpace(op.Op) == "delete" {
					next = slices.Delete(next, idx, idx+1)
					result.DeletedIDs = append(result.DeletedIDs, id)
				} else {
					updated, err := buildUpdatedItem(next, next[idx], op.Item, true)
					if err != nil {
						return err
					}
					next[idx] = updated
					result.Updated = append(result.Updated, resolveItem(updated, col.Assets))
				}
			default:
				return fmt.Errorf("不支持的资料库操作: %s", op.Op)
			}
		}
		col.Items = next
		return nil
	})
	if err != nil {
		return ApplyResult{}, err
	}
	result.Items, err = s.List()
	return result, err
}

func buildCreatedItem(existing []Item, categories []Category, input ItemInput, emptyNameMsg string) (Item, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	enabled := input.Enabled == nil || *input.Enabled
	item := normalizeLoreItem(Item{
		ID: input.ID, Enabled: enabled, Type: firstNonEmpty(input.Type, DefaultCategoryID(categories)),
		TypeSource: firstNonEmpty(input.TypeSource, TypeSourceManual), Name: input.Name, Importance: input.Importance,
		Tags: input.Tags, BriefDescription: input.BriefDescription, Keywords: input.Keywords, LoadMode: input.LoadMode,
		IndexMemberships: input.IndexMemberships, Content: input.Content, DetailFields: input.DetailFields,
		CreatedAt: now, UpdatedAt: now, Image: input.Image, Provenance: input.Provenance,
	})
	if item.Name == "" {
		return Item{}, errors.New(emptyNameMsg)
	}
	if err := validateLoreReferenceName(item.Name); err != nil {
		return Item{}, err
	}
	if loreItemNameIndex(existing, item.Name, "") >= 0 {
		return Item{}, fmt.Errorf("资料名称已存在: %s", item.Name)
	}
	if item.ID == "" {
		var err error
		if item.ID, err = NewItemID(existing, item.Name); err != nil {
			return Item{}, err
		}
	}
	if loreItemIndex(existing, item.ID) >= 0 {
		return Item{}, fmt.Errorf("资料 ID 已存在: %s", item.ID)
	}
	return item, nil
}

func buildUpdatedItem(existing []Item, prev Item, input ItemInput, partial bool) (Item, error) {
	if input.BaseRevision != "" && prev.UpdatedAt != input.BaseRevision {
		return Item{}, ErrRevisionConflict
	}
	typeName, typeSource := firstNonEmpty(input.Type, prev.Type), prev.TypeSource
	if NormalizeType(typeName) != prev.Type {
		typeSource = TypeSourceManual
	}
	pick := func(in, fb string) string {
		if partial {
			return firstNonEmpty(in, fb)
		}
		return in
	}
	enabled := prev.Enabled
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	updated := normalizeLoreItem(Item{
		ID: prev.ID, Enabled: enabled, Type: typeName, TypeSource: typeSource,
		Name: pick(input.Name, prev.Name), Importance: pick(input.Importance, prev.Importance),
		Tags: input.Tags, BriefDescription: pick(input.BriefDescription, prev.BriefDescription),
		Keywords: input.Keywords, LoadMode: pick(input.LoadMode, prev.LoadMode),
		IndexMemberships: prev.IndexMemberships, Content: pick(input.Content, prev.Content),
		DetailFields: prev.DetailFields, CreatedAt: prev.CreatedAt, UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Image: prev.Image, Materials: prev.Materials, Provenance: prev.Provenance,
	})
	if input.IndexMemberships != nil {
		updated.IndexMemberships = input.IndexMemberships
	}
	if partial && input.Tags == nil {
		updated.Tags = slices.Clone(prev.Tags)
	}
	if partial && input.Keywords == nil {
		updated.Keywords = slices.Clone(prev.Keywords)
	}
	if updated.Name == "" {
		if partial {
			return Item{}, fmt.Errorf("资料名称不能为空: %s", prev.ID)
		}
		return Item{}, errors.New("资料名称不能为空")
	}
	if err := validateLoreReferenceName(updated.Name); err != nil {
		return Item{}, err
	}
	if loreItemNameIndex(existing, updated.Name, prev.ID) >= 0 {
		return Item{}, fmt.Errorf("资料名称已存在: %s", updated.Name)
	}
	return updated, nil
}

func (s *Store) loadOrCreate() (Collection, error) {
	c, _, _, err := s.loadCollectionWithRevision()
	return c, err
}

// HasItems checks whether any Lore items exist without deep-cloning the full collection.
func (s *Store) HasItems() (bool, error) {
	p, _ := s.readableItemsPath()
	snap, err := revisionfile.Read(context.Background(), p)
	if err != nil || !snap.Exists {
		return false, err
	}
	decodedCollections.Lock()
	for e := decodedCollections.entries.Front(); e != nil; e = e.Next() {
		if cached := e.Value.(decodedCollection); cached.revision == snap.Revision {
			decodedCollections.entries.MoveToFront(e)
			has := len(cached.value.Items) > 0
			decodedCollections.Unlock()
			return has, nil
		}
	}
	decodedCollections.Unlock()
	c, err := decodeCollectionSnapshot(snap)
	if err != nil {
		return false, err
	}
	return len(c.Items) > 0, nil
}

func (s *Store) loadCollectionWithRevision() (Collection, string, bool, error) {
	p, _ := s.readableItemsPath()
	snap, err := revisionfile.Read(context.Background(), p)
	if err != nil {
		return Collection{}, "", false, err
	}
	if !snap.Exists {
		return Collection{Version: loreItemsVersion, Categories: DefaultCategories(), Items: []Item{}}, snap.Revision, false, nil
	}
	c, err := decodeCollectionSnapshot(snap)
	if err != nil {
		return Collection{}, "", false, fmt.Errorf("解析 Lore items 失败 path=%s: %w", p, err)
	}
	return c, snap.Revision, true, nil
}

func (s *Store) save(c Collection) error {
	c.Version = loreItemsVersion
	if err := validateCategories(c); err != nil {
		return err
	}
	for i := range c.Items {
		c.Items[i].ResolvedMaterials = nil
		c.Items[i] = normalizeLoreItem(c.Items[i])
	}
	if err := validateLoreItemIdentities(c.Items); err != nil {
		return fmt.Errorf("拒绝保存无效 Lore collection: %w", err)
	}
	if err := validateMaterials(c); err != nil {
		return err
	}
	if err := validateIndexGuide(c); err != nil {
		return err
	}
	pruneIndexOrder(&c)
	p := s.itemsPath()
	if snap, err := revisionfile.Read(context.Background(), p); err != nil {
		return err
	} else if snap.Exists {
		if ver, err := parseCollectionVersion(snap.Content); err != nil {
			return err
		} else if ver < loreItemsVersion {
			if err := s.backupCategorySnapshot("migration", snap); err != nil {
				return err
			}
		}
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	_, err = revisionfile.ReplaceIfRevision(context.Background(), p, "", append(data, '\n'), revisionfile.Options{})
	return err
}

func parseCollectionVersion(data []byte) (int, error) {
	var hdr struct {
		Version int `json:"version"`
	}
	return hdr.Version, json.Unmarshal(data, &hdr)
}

func readFileVersion(path string) (int, bool, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	ver, err := parseCollectionVersion(data)
	return ver, true, err
}

func (s *Store) backupCategorySnapshot(reason string, snapshot revisionfile.Snapshot) error {
	if !snapshot.Exists {
		return nil
	}
	backup := filepath.Join(s.workspace, "setting", "lore", "backups", "categories-"+reason+"-"+snapshot.Revision[7:]+".json")
	_, err := revisionfile.ReplaceIfRevision(context.Background(), backup, revisionfile.MissingRevision, snapshot.Content, revisionfile.Options{})
	if errors.Is(err, revisionfile.ErrRevisionConflict) {
		return nil
	}
	if err == nil {
		slog.Info("[lore] saved category backup", "path", backup, "reason", reason)
	}
	return err
}

func (s *Store) readableItemsPath() (string, bool) {
	canonical := ItemsPath(s.workspace)
	if _, err := os.Stat(canonical); err == nil || !os.IsNotExist(err) {
		return canonical, false
	}
	seen := map[string]bool{}
	for _, c := range []string{
		workspacelayout.Path(s.workspace, "lore", "items.json"),
		filepath.Join(s.workspace, workspacelayout.DataDirName, "lore", "items.json"),
		filepath.Join(s.workspace, workspacelayout.LegacyDataDirName, "lore", "items.json"),
	} {
		c = filepath.Clean(c)
		if !seen[c] {
			seen[c] = true
			if _, err := os.Stat(c); err == nil || !os.IsNotExist(err) {
				return c, true
			}
		}
	}
	return canonical, false
}

func DecodeCollection(data []byte) (Collection, error) {
	var env map[string]json.RawMessage
	if err := json.Unmarshal(data, &env); err != nil {
		return Collection{}, fmt.Errorf("Lore JSON 无效 / invalid Lore JSON: %w", err)
	}
	versionRaw, hasVer := env["version"]
	itemsRaw, hasItems := env["items"]
	if !hasVer || !hasItems {
		return Collection{}, errors.New("Lore JSON 必须包含 version 和 items / must contain version and items")
	}
	var version int
	if err := json.Unmarshal(versionRaw, &version); err != nil {
		return Collection{}, errors.New("Lore version 必须是整数 / must be an integer")
	}
	if version < 1 || version > loreItemsVersion {
		return Collection{}, fmt.Errorf("不支持 Lore version %d / unsupported Lore version %d", version, version)
	}
	if string(itemsRaw) == "null" {
		return Collection{}, errors.New("Lore items 必须是数组 / must be an array")
	}
	var items []Item
	if err := json.Unmarshal(itemsRaw, &items); err != nil {
		return Collection{}, fmt.Errorf("Lore items 必须是数组 / must be an array: %w", err)
	}
	if err := validateLoreItemIdentities(items); err != nil {
		return Collection{}, err
	}
	c := Collection{Version: loreItemsVersion, Items: normalizeLoreItems(items)}
	if version < 3 {
		c.Categories = DefaultCategories()
		for i := range c.Items {
			if !HasCategory(c.Categories, c.Items[i].Type) {
				c.Items[i].Type = "world"
			}
		}
	} else if err := json.Unmarshal(env["categories"], &c.Categories); err != nil {
		return Collection{}, fmt.Errorf("invalid lore categories: %w", err)
	}
	if err := validateCategories(c); err != nil {
		return Collection{}, err
	}
	if raw, ok := env["assets"]; ok {
		if err := json.Unmarshal(raw, &c.Assets); err != nil {
			return Collection{}, fmt.Errorf("invalid lore assets: %w", err)
		}
	}
	if err := validateMaterials(c); err != nil {
		return Collection{}, err
	}
	if raw, ok := env["index_guide"]; ok {
		if err := json.Unmarshal(raw, &c.IndexGuide); err != nil {
			return Collection{}, fmt.Errorf("invalid lore index guide: %w", err)
		}
	}
	return c, validateIndexGuide(c)
}

func validateLoreItemIdentities(items []Item) error {
	ids, names := make(map[string]bool, len(items)), make(map[string]bool, len(items))
	for i, item := range items {
		id := normalizeLoreID(item.ID)
		if id == "" {
			return fmt.Errorf("Lore items[%d].id 不能为空 / cannot be empty", i)
		}
		if ids[id] {
			return fmt.Errorf("Lore id 重复 / duplicate Lore id: %s", id)
		}
		ids[id] = true
		name := strings.TrimSpace(item.Name)
		if name == "" {
			return fmt.Errorf("Lore items[%d].name 不能为空 / cannot be empty", i)
		}
		if err := validateLoreReferenceName(name); err != nil {
			return fmt.Errorf("Lore items[%d].name 无效 / is invalid: %w", i, err)
		}
		if key := NameKey(name); names[key] {
			return fmt.Errorf("Lore name 重复 / duplicate Lore name: %s", name)
		} else {
			names[key] = true
		}
	}
	return nil
}

// Cache only decoding, keyed by the exact content revision read under the file lock.
var decodedCollections = struct {
	sync.Mutex
	entries list.List
	bytes   int
}{}

type decodedCollection struct {
	revision string
	value    Collection
	bytes    int
}

func decodeCollectionSnapshot(snap revisionfile.Snapshot) (Collection, error) {
	decodedCollections.Lock()
	for e := decodedCollections.entries.Front(); e != nil; e = e.Next() {
		if cached := e.Value.(decodedCollection); cached.revision == snap.Revision {
			decodedCollections.entries.MoveToFront(e)
			val := cached.value
			decodedCollections.Unlock()
			return cloneCollection(val), nil
		}
	}
	decodedCollections.Unlock()

	c, err := DecodeCollection(snap.Content)
	if err != nil {
		return Collection{}, err
	}
	const maxBytes = 32 << 20
	if len(snap.Content) <= maxBytes {
		cloned := cloneCollection(c)
		decodedCollections.Lock()
		for e := decodedCollections.entries.Front(); e != nil; e = e.Next() {
			if e.Value.(decodedCollection).revision == snap.Revision {
				decodedCollections.entries.MoveToFront(e)
				decodedCollections.Unlock()
				return c, nil
			}
		}
		for decodedCollections.entries.Len() >= 8 || decodedCollections.bytes+len(snap.Content) > maxBytes {
			last := decodedCollections.entries.Back()
			if last == nil {
				break
			}
			decodedCollections.bytes -= last.Value.(decodedCollection).bytes
			decodedCollections.entries.Remove(last)
		}
		decodedCollections.entries.PushFront(decodedCollection{snap.Revision, cloned, len(snap.Content)})
		decodedCollections.bytes += len(snap.Content)
		decodedCollections.Unlock()
	}
	return c, nil
}

func cloneCollection(v Collection) Collection {
	v.Categories, v.Assets, v.Items = slices.Clone(v.Categories), slices.Clone(v.Assets), slices.Clone(v.Items)
	for i := range v.Items {
		it := &v.Items[i]
		it.Tags, it.Keywords = slices.Clone(it.Tags), slices.Clone(it.Keywords)
		it.IndexMemberships, it.ResolvedMaterials = slices.Clone(it.IndexMemberships), slices.Clone(it.ResolvedMaterials)
		if it.Image != nil {
			cp := *it.Image
			it.Image = &cp
		}
		if it.Provenance != nil {
			cp := *it.Provenance
			it.Provenance = &cp
		}
		if it.Materials != nil {
			cp := *it.Materials
			cp.Entries = slices.Clone(cp.Entries)
			it.Materials = &cp
		}
	}
	v.IndexGuide.Groups = slices.Clone(v.IndexGuide.Groups)
	v.IndexGuide.GroupOrder = slices.Clone(v.IndexGuide.GroupOrder)
	v.IndexGuide.AutomaticDetails = maps.Clone(v.IndexGuide.AutomaticDetails)
	v.IndexGuide.ItemOrder = maps.Clone(v.IndexGuide.ItemOrder)
	for k, ids := range v.IndexGuide.ItemOrder {
		v.IndexGuide.ItemOrder[k] = slices.Clone(ids)
	}
	return v
}

// --- Normalization & formatting helpers ---

func normalizeLoreItems(items []Item) []Item {
	out, seen := make([]Item, 0, len(items)), make(map[string]bool, len(items))
	for _, it := range items {
		if it = normalizeLoreItem(it); it.ID != "" && !seen[it.ID] {
			seen[it.ID] = true
			out = append(out, it)
		}
	}
	return out
}

func normalizeLoreItem(item Item) Item {
	item.ID = normalizeLoreID(item.ID)
	item.Type = NormalizeType(item.Type)
	if !slices.Contains([]string{TypeSourceHeuristic, TypeSourceSemantic, TypeSourceManual, TypeSourceLegacy}, strings.TrimSpace(item.TypeSource)) {
		item.TypeSource = TypeSourceLegacy
	} else {
		item.TypeSource = strings.TrimSpace(item.TypeSource)
	}
	item.Name = strings.TrimSpace(item.Name)
	item.Importance = normalizeLoreImportance(item.Importance)
	if m := strings.TrimSpace(item.LoadMode); slices.Contains([]string{LoadModeResident, LoadModeAuto, LoadModeManual}, m) {
		item.LoadMode = m
	} else if item.Importance == "major" {
		item.LoadMode = LoadModeResident
	} else {
		item.LoadMode = LoadModeAuto
	}
	item.Content = strings.TrimSpace(item.Content)
	item.Tags = normalizeLoreStringList(item.Tags)
	item.Keywords = normalizeLoreStringList(item.Keywords)
	if item.BriefDescription = strings.TrimSpace(item.BriefDescription); item.BriefDescription == "" {
		item.BriefDescription = defaultLoreBriefDescription(item)
	}
	if item.Image != nil {
		n := *item.Image
		n.ImageURL, n.ImagePath = "", filepath.ToSlash(strings.TrimSpace(n.ImagePath))
		if n.ImagePath == "" {
			item.Image = nil
		} else {
			n.MetaPath = filepath.ToSlash(strings.TrimSpace(n.MetaPath))
			for _, f := range []*string{&n.Schema, &n.AltText, &n.ImagePresetID, &n.ProfileID, &n.Provider, &n.Model, &n.Size, &n.Quality, &n.OutputFormat, &n.CreatedAt, &n.RevisedPrompt, &n.MIMEType} {
				*f = strings.TrimSpace(*f)
			}
			item.Image = &n
		}
	}
	if item.Provenance != nil {
		n := Provenance{
			Kind: strings.TrimSpace(item.Provenance.Kind), SourceName: strings.TrimSpace(item.Provenance.SourceName),
			SourceRecordID: strings.TrimSpace(item.Provenance.SourceRecordID), SourceHash: strings.TrimSpace(item.Provenance.SourceHash),
		}
		if n == (Provenance{}) {
			item.Provenance = nil
		} else {
			item.Provenance = &n
		}
	}
	return item
}

func defaultLoreBriefDescription(item Item) string {
	subject := TypeLabel(NormalizeType(item.Type))
	if name := strings.TrimSpace(item.Name); name != "" {
		subject += " " + name
	}
	if summary := lorePlainTextSummary(item.Content, 72); summary != "" {
		return truncateRunes(subject+"。"+summary, 240)
	}
	if signals := normalizeLoreStringList(append(slices.Clone(item.Tags), item.Keywords...)); len(signals) > 0 {
		return truncateRunes(subject+"。触发词："+strings.Join(signals, "、"), 240)
	}
	if strings.TrimSpace(item.Name) != "" {
		return subject + "。请补充 3-5 句身份、别名、关键事实、适用场景和触发词。"
	}
	return "资料库条目。请补充 3-5 句类型、名称、关键事实、适用场景和触发词。"
}

func lorePlainTextSummary(content string, limit int) string {
	if content = strings.TrimSpace(content); content == "" {
		return ""
	}
	var lines []string
	for line := range strings.SplitSeq(content, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#>*-+ \t"))
		if line == "" || strings.Trim(line, "-|: ") == "" {
			continue
		}
		line = strings.Join(strings.Fields(strings.NewReplacer("**", "", "__", "", "`", "").Replace(line)), " ")
		lines = append(lines, line)
		if len([]rune(strings.Join(lines, " / "))) >= limit {
			break
		}
	}
	return truncateRunes(strings.Join(lines, " / "), limit)
}

func normalizeLoreID(id string) string {
	var sb strings.Builder
	for _, r := range strings.TrimSpace(id) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func NormalizeType(t string) string {
	if t = strings.TrimSpace(t); t == "" {
		return "world"
	}
	return t
}

func normalizeLoreImportance(v string) string {
	if v = strings.TrimSpace(v); v == "major" || v == "important" || v == "minor" {
		return v
	}
	return "important"
}

func loreImportanceRank(v string) int {
	switch normalizeLoreImportance(v) {
	case "major":
		return 0
	case "important":
		return 1
	default:
		return 2
	}
}

func normalizeLoreStringList(values []string) []string {
	out, seen := make([]string, 0, len(values)), map[string]bool{}
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func NewItemID(items []Item, name string) (string, error) {
	var sb strings.Builder
	lastSep := false
	for _, r := range strings.TrimSpace(name) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			sb.WriteRune(unicode.ToLower(r))
			lastSep = false
		case r == '-' || r == '_':
			if sb.Len() > 0 && !lastSep {
				sb.WriteRune(r)
				lastSep = true
			}
		default:
			if sb.Len() > 0 && !lastSep {
				sb.WriteRune('_')
				lastSep = true
			}
		}
	}
	base := normalizeLoreID(strings.Trim(sb.String(), "_-"))
	if base == "" {
		return "", ErrNameRequiredForID
	}
	if loreItemIndex(items, base) < 0 {
		return base, nil
	}
	for suffix := 2; ; suffix++ {
		if cand := fmt.Sprintf("%s-%d", base, suffix); loreItemIndex(items, cand) < 0 {
			return cand, nil
		}
	}
}

func loreItemIndex(items []Item, id string) int {
	id = normalizeLoreID(id)
	return slices.IndexFunc(items, func(it Item) bool { return it.ID == id })
}

func loreItemNameIndex(items []Item, name, exceptID string) int {
	key, exceptID := NameKey(name), normalizeLoreID(exceptID)
	if key == "" {
		return -1
	}
	return slices.IndexFunc(items, func(it Item) bool { return (exceptID == "" || it.ID != exceptID) && NameKey(it.Name) == key })
}

func NameKey(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

func NewNameAllocator(items []Item) *NameAllocator {
	a := &NameAllocator{used: make(map[string]bool, len(items))}
	for _, it := range items {
		if key := NameKey(it.Name); key != "" {
			a.used[key] = true
		}
	}
	return a
}

func (a *NameAllocator) Claim(name string) string {
	if name = strings.TrimSpace(name); name == "" || a == nil {
		return name
	}
	for suffix := 1; ; suffix++ {
		cand := name
		if suffix > 1 {
			cand = fmt.Sprintf("%s-%d", name, suffix)
		}
		if key := NameKey(cand); key != "" && !a.used[key] {
			a.used[key] = true
			return cand
		}
	}
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func validateLoreReferenceName(name string) error {
	if strings.Contains(name, "[[") || strings.Contains(name, "]]") {
		return fmt.Errorf("资料名称不能包含引用保留符号 [[ 或 ]] / Lore names cannot contain reserved reference markers [[ or ]]")
	}
	return nil
}

func truncateRunes(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return text
}

func TypeLabel(t string) string {
	if label, ok := map[string]string{"character": "角色", "world": "世界设定", "location": "地点", "faction": "组织", "rule": "规则", "item": "物品"}[NormalizeType(t)]; ok {
		return label
	}
	return "其他"
}

// ReferenceMarkdown renders one complete lore item for Agent context and tool results.
func ReferenceMarkdown(item Item) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "## %s (%s / %s / %s)\nID: %s\n", item.Name, item.Type, item.Importance, item.LoadMode, item.ID)
	if len(item.Tags) > 0 {
		fmt.Fprintf(&sb, "Tags: %s\n", strings.Join(item.Tags, ", "))
	}
	if item.BriefDescription != "" {
		fmt.Fprintf(&sb, "Brief: %s\n", item.BriefDescription)
	}
	if content := strings.TrimSpace(item.Content); content != "" {
		fmt.Fprintf(&sb, "\n```markdown\n%s\n```\n", content)
	}
	return strings.TrimSpace(sb.String())
}
