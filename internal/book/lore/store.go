package lore

import (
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

	"denova/internal/revisionfile"
	workspacelayout "denova/internal/workspace"
)

const (
	// ItemsRelativePath is the canonical user-visible Lore collection.
	ItemsRelativePath = "setting/lore/items.json"
)

// ItemsPath returns the canonical public storage path for a book.
func ItemsPath(workspace string) string {
	return filepath.Join(workspace, filepath.FromSlash(ItemsRelativePath))
}

func NewStore(workspace string) *Store {
	path := ItemsPath(workspace)
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	lock, _ := loreMutationLocks.LoadOrStore(filepath.Clean(path), &sync.Mutex{})
	return &Store{workspace: workspace, mutationMu: lock.(*sync.Mutex)}
}

// WithMutationLock coordinates an application-level resource transaction with
// normal Lore mutations. The callback must not call this Store's mutators.
func (s *Store) WithMutationLock(operation func() error) error {
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()
	return operation()
}

func (s *Store) itemsPath() string { return ItemsPath(s.workspace) }

func (s *Store) Ensure() error {
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()

	sourcePath, legacy := s.readableItemsPath()
	collection, err := s.loadOrCreate()
	if err != nil {
		return err
	}
	if data, err := os.ReadFile(s.itemsPath()); err == nil {
		var header struct {
			Version int `json:"version"`
		}
		if err := json.Unmarshal(data, &header); err != nil {
			return err
		}
		if header.Version == loreItemsVersion {
			return nil
		}
		return s.save(collection)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := s.save(collection); err != nil {
		return err
	}
	if legacy {
		slog.InfoContext(context.Background(), fmt.Sprintf("[lore-store] migrated legacy Lore collection source=%s target=%s", sourcePath, s.itemsPath()))
	}
	return nil
}

func (s *Store) List() ([]Item, error)    { return s.list(false) }
func (s *Store) ListAll() ([]Item, error) { return s.list(true) }

// Get resolves one lore item by stable ID, including disabled items.
func (s *Store) Get(id string) (Item, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Item{}, fmt.Errorf("资料 ID 不能为空: %w", os.ErrNotExist)
	}
	collection, err := s.loadOrCreate()
	if err != nil {
		return Item{}, err
	}
	for _, item := range collection.Items {
		if item.ID == id {
			return resolveItem(item, collection.Assets), nil
		}
	}
	return Item{}, fmt.Errorf("资料不存在: %s: %w", id, os.ErrNotExist)
}

// Revision identifies the current enabled Lore catalog for model-context invalidation.
func (s *Store) Revision() (string, error) {
	items, err := s.List()
	if err != nil {
		return "", err
	}
	collection, err := s.loadOrCreate()
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(struct {
		Items      []Item
		Categories []Category
		Guide      IndexGuide
	}{items, collection.Categories, collection.IndexGuide})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:12]), nil
}

func (s *Store) list(includeDisabled bool) ([]Item, error) {
	collection, err := s.loadOrCreate()
	if err != nil {
		return nil, err
	}
	items := make([]Item, 0, len(collection.Items))
	for _, item := range collection.Items {
		if !includeDisabled && !item.Enabled {
			continue
		}
		items = append(items, resolveItem(item, collection.Assets))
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
	return items, nil
}

func buildCreatedItem(existing []Item, categories []Category, input ItemInput, emptyNameMsg string) (Item, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	item := normalizeLoreItem(Item{
		ID:               input.ID,
		Enabled:          loreInputEnabled(input.Enabled, true),
		Type:             firstNonEmptyLoreValue(input.Type, DefaultCategoryID(categories)),
		TypeSource:       firstNonEmptyLoreValue(input.TypeSource, TypeSourceManual),
		Name:             input.Name,
		Importance:       input.Importance,
		Tags:             input.Tags,
		BriefDescription: input.BriefDescription,
		Keywords:         input.Keywords,
		LoadMode:         input.LoadMode,
		IndexMemberships: input.IndexMemberships,
		Content:          input.Content,
		DetailFields:     input.DetailFields,
		CreatedAt:        now,
		UpdatedAt:        now,
		Image:            input.Image,
		Provenance:       input.Provenance,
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
	typeName := firstNonEmptyLoreValue(input.Type, prev.Type)
	typeSource := prev.TypeSource
	if NormalizeType(typeName) != prev.Type {
		typeSource = TypeSourceManual
	}
	pick := func(in, fallback string) string {
		if partial {
			return firstNonEmptyLoreValue(in, fallback)
		}
		return in
	}
	updated := normalizeLoreItem(Item{
		ID:               prev.ID,
		Enabled:          loreInputEnabled(input.Enabled, prev.Enabled),
		Type:             typeName,
		TypeSource:       typeSource,
		Name:             pick(input.Name, prev.Name),
		Importance:       pick(input.Importance, prev.Importance),
		Tags:             input.Tags,
		BriefDescription: pick(input.BriefDescription, prev.BriefDescription),
		Keywords:         input.Keywords,
		LoadMode:         pick(input.LoadMode, prev.LoadMode),
		IndexMemberships: prev.IndexMemberships,
		Content:          pick(input.Content, prev.Content),
		DetailFields:     prev.DetailFields,
		CreatedAt:        prev.CreatedAt,
		UpdatedAt:        time.Now().UTC().Format(time.RFC3339Nano),
		Image:            prev.Image,
		Materials:        prev.Materials,
		Provenance:       prev.Provenance,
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

func (s *Store) Create(input ItemInput) (Item, error) {
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()

	collection, err := s.loadOrCreate()
	if err != nil {
		return Item{}, err
	}
	item, err := buildCreatedItem(collection.Items, collection.Categories, input, "资料名称不能为空")
	if err != nil {
		return Item{}, err
	}
	collection.Items = append(collection.Items, item)
	if err := s.save(collection); err != nil {
		return Item{}, err
	}
	return resolveItem(item, collection.Assets), nil
}

func (s *Store) Update(id string, input ItemInput) (Item, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Item{}, errors.New("资料 ID 不能为空")
	}
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()

	collection, err := s.loadOrCreate()
	if err != nil {
		return Item{}, err
	}
	idx := slices.IndexFunc(collection.Items, func(it Item) bool { return it.ID == id })
	if idx < 0 {
		return Item{}, fmt.Errorf("资料不存在: %s", id)
	}
	updated, err := buildUpdatedItem(collection.Items, collection.Items[idx], input, false)
	if err != nil {
		return Item{}, err
	}
	collection.Items[idx] = updated
	if err := s.save(collection); err != nil {
		return Item{}, err
	}
	return resolveItem(updated, collection.Assets), nil
}

func (s *Store) Delete(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("资料 ID 不能为空")
	}
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()

	collection, err := s.loadOrCreate()
	if err != nil {
		return err
	}
	idx := slices.IndexFunc(collection.Items, func(it Item) bool { return it.ID == id })
	if idx < 0 {
		return fmt.Errorf("资料不存在: %s", id)
	}
	collection.Items = slices.Delete(collection.Items, idx, idx+1)
	return s.save(collection)
}

func (s *Store) ApplyOperations(message string, ops []Operation) (ApplyResult, error) {
	if len(ops) == 0 {
		return ApplyResult{}, errors.New("没有可执行的资料库操作")
	}
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()

	collection, err := s.loadOrCreate()
	if err != nil {
		return ApplyResult{}, err
	}
	next := slices.Clone(collection.Items)
	result := ApplyResult{Message: strings.TrimSpace(message)}
	for _, op := range ops {
		switch strings.TrimSpace(op.Op) {
		case "create":
			item, err := buildCreatedItem(next, collection.Categories, op.Item, "创建资料时名称不能为空")
			if err != nil {
				return ApplyResult{}, err
			}
			next = append(next, item)
			result.Created = append(result.Created, resolveItem(item, collection.Assets))
		case "update":
			id := normalizeLoreID(firstNonEmptyLoreValue(op.ID, op.Item.ID))
			if id == "" {
				return ApplyResult{}, errors.New("更新资料时 ID 不能为空")
			}
			idx := loreItemIndex(next, id)
			if idx < 0 {
				return ApplyResult{}, fmt.Errorf("资料不存在: %s", id)
			}
			updated, err := buildUpdatedItem(next, next[idx], op.Item, true)
			if err != nil {
				return ApplyResult{}, err
			}
			next[idx] = updated
			result.Updated = append(result.Updated, resolveItem(updated, collection.Assets))
		case "delete":
			id := normalizeLoreID(firstNonEmptyLoreValue(op.ID, op.Item.ID))
			if id == "" {
				return ApplyResult{}, errors.New("删除资料时 ID 不能为空")
			}
			idx := loreItemIndex(next, id)
			if idx < 0 {
				return ApplyResult{}, fmt.Errorf("资料不存在: %s", id)
			}
			next = slices.Delete(next, idx, idx+1)
			result.DeletedIDs = append(result.DeletedIDs, id)
		default:
			return ApplyResult{}, fmt.Errorf("不支持的资料库操作: %s", op.Op)
		}
	}
	collection.Items = next
	if err := s.save(collection); err != nil {
		return ApplyResult{}, err
	}
	result.Items, err = s.List()
	if err != nil {
		return ApplyResult{}, err
	}
	return result, nil
}

func (s *Store) loadOrCreate() (Collection, error) {
	path, _ := s.readableItemsPath()
	snapshot, err := revisionfile.Read(context.Background(), path)
	if err != nil {
		return Collection{}, err
	}
	if snapshot.Exists {
		collection, decodeErr := decodeCollectionSnapshot(snapshot)
		if decodeErr != nil {
			return Collection{}, fmt.Errorf("解析 Lore items 失败 path=%s: %w", path, decodeErr)
		}
		return collection, nil
	}
	return Collection{Version: loreItemsVersion, Categories: DefaultCategories(), Items: []Item{}}, nil
}

func (s *Store) save(collection Collection) error {
	collection.Version = loreItemsVersion
	if err := validateCategories(collection); err != nil {
		return err
	}
	normalized := make([]Item, 0, len(collection.Items))
	for _, item := range collection.Items {
		item.ResolvedMaterials = nil
		normalized = append(normalized, normalizeLoreItem(item))
	}
	collection.Items = normalized
	if err := validateLoreItemIdentities(collection.Items); err != nil {
		return fmt.Errorf("拒绝保存无效 Lore collection: %w", err)
	}
	if err := validateMaterials(collection); err != nil {
		return err
	}
	if err := validateIndexGuide(collection); err != nil {
		return err
	}
	pruneIndexOrder(&collection)
	path := s.itemsPath()
	if err := s.backupLegacyCategories(path); err != nil {
		return err
	}
	data, err := json.MarshalIndent(collection, "", "  ")
	if err != nil {
		return err
	}
	_, err = revisionfile.ReplaceIfRevision(context.Background(), path, "", append(data, '\n'), revisionfile.Options{})
	return err
}

func (s *Store) backupLegacyCategories(path string) error {
	snapshot, err := revisionfile.Read(context.Background(), path)
	if err != nil || !snapshot.Exists {
		return err
	}
	var header struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(snapshot.Content, &header); err != nil {
		return err
	}
	if header.Version >= loreItemsVersion {
		return nil
	}
	return s.backupCategorySnapshot("migration", snapshot)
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
	candidates := []string{
		workspacelayout.Path(s.workspace, "lore", "items.json"),
		filepath.Join(s.workspace, workspacelayout.DataDirName, "lore", "items.json"),
		filepath.Join(s.workspace, workspacelayout.LegacyDataDirName, "lore", "items.json"),
	}
	seen := map[string]bool{}
	for _, c := range candidates {
		c = filepath.Clean(c)
		if seen[c] {
			continue
		}
		seen[c] = true
		if _, err := os.Stat(c); err == nil || !os.IsNotExist(err) {
			return c, true
		}
	}
	return canonical, false
}

// DecodeCollection validates a collection and projects released categories into
// the current schema without writing files.
func DecodeCollection(data []byte) (Collection, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(data, &envelope); err != nil {
		return Collection{}, fmt.Errorf("Lore JSON 无效 / invalid Lore JSON: %w", err)
	}
	versionRaw, hasVersion := envelope["version"]
	itemsRaw, hasItems := envelope["items"]
	if !hasVersion || !hasItems {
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
	collection := Collection{Version: loreItemsVersion, Items: normalizeLoreItems(items)}
	if version < 3 {
		collection.Categories = DefaultCategories()
		for i := range collection.Items {
			if !HasCategory(collection.Categories, collection.Items[i].Type) {
				collection.Items[i].Type = "world"
			}
		}
	} else if err := json.Unmarshal(envelope["categories"], &collection.Categories); err != nil {
		return Collection{}, fmt.Errorf("invalid lore categories: %w", err)
	}
	if err := validateCategories(collection); err != nil {
		return Collection{}, err
	}
	if raw, ok := envelope["assets"]; ok {
		if err := json.Unmarshal(raw, &collection.Assets); err != nil {
			return Collection{}, fmt.Errorf("invalid lore assets: %w", err)
		}
	}
	if err := validateMaterials(collection); err != nil {
		return Collection{}, err
	}
	if raw, ok := envelope["index_guide"]; ok {
		if err := json.Unmarshal(raw, &collection.IndexGuide); err != nil {
			return Collection{}, fmt.Errorf("invalid lore index guide: %w", err)
		}
	}
	if err := validateIndexGuide(collection); err != nil {
		return Collection{}, err
	}
	return collection, nil
}

func validateLoreItemIdentities(items []Item) error {
	ids := make(map[string]bool, len(items))
	names := make(map[string]bool, len(items))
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
		nameKey := NameKey(name)
		if names[nameKey] {
			return fmt.Errorf("Lore name 重复 / duplicate Lore name: %s", name)
		}
		names[nameKey] = true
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

func decodeCollectionSnapshot(snapshot revisionfile.Snapshot) (Collection, error) {
	decodedCollections.Lock()
	defer decodedCollections.Unlock()
	for entry := decodedCollections.entries.Front(); entry != nil; entry = entry.Next() {
		cached := entry.Value.(decodedCollection)
		if cached.revision == snapshot.Revision {
			decodedCollections.entries.MoveToFront(entry)
			return cloneCollection(cached.value), nil
		}
	}
	collection, err := DecodeCollection(snapshot.Content)
	if err != nil {
		return Collection{}, err
	}
	const maxBytes = 32 << 20
	if len(snapshot.Content) <= maxBytes {
		for decodedCollections.entries.Len() >= 8 || decodedCollections.bytes+len(snapshot.Content) > maxBytes {
			last := decodedCollections.entries.Back()
			decodedCollections.bytes -= last.Value.(decodedCollection).bytes
			decodedCollections.entries.Remove(last)
		}
		decodedCollections.entries.PushFront(decodedCollection{snapshot.Revision, cloneCollection(collection), len(snapshot.Content)})
		decodedCollections.bytes += len(snapshot.Content)
	}
	return collection, nil
}

func cloneCollection(v Collection) Collection {
	v.Categories = slices.Clone(v.Categories)
	v.Assets = slices.Clone(v.Assets)
	v.Items = slices.Clone(v.Items)
	for i := range v.Items {
		it := &v.Items[i]
		it.Tags = slices.Clone(it.Tags)
		it.Keywords = slices.Clone(it.Keywords)
		it.IndexMemberships = slices.Clone(it.IndexMemberships)
		it.ResolvedMaterials = slices.Clone(it.ResolvedMaterials)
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
