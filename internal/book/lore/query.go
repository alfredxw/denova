package lore

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// QueryOptions selects either exact identities or a filtered search.
type QueryOptions struct {
	IDs   []string
	Names []string
	IndexOptions
}

// QueryResult is one page of enabled items.
type QueryResult struct {
	Items      []Item
	Missing    []string
	Groups     []IndexGroup
	Total      int
	NextOffset *int
}

// NameCatalogOptions controls the compact, model-visible name catalog.
type NameCatalogOptions struct {
	Offset          int
	MaxBytes        int
	ExcludeResident bool
	OmitWhenEmpty   bool
}

func (s *Store) Read(id string) (Item, error)    { return s.readByID(id, false) }
func (s *Store) ReadAny(id string) (Item, error) { return s.readByID(id, true) }

func (s *Store) readByID(id string, includeDisabled bool) (Item, error) {
	id = normalizeLoreID(id)
	if id == "" {
		return Item{}, errors.New("资料 ID 不能为空")
	}
	items, err := s.list(includeDisabled)
	if err != nil {
		return Item{}, err
	}
	for _, item := range items {
		if item.ID == id {
			return item, nil
		}
	}
	return Item{}, fmt.Errorf("资料不存在: %s", id)
}

func (s *Store) ReadMany(ids []string) (ReadResult, error) {
	return s.readManyBy(ids, "资料 ID 列表不能为空", normalizeLoreID, func(it Item) string { return it.ID }, func(raw, key string) string { return key })
}

// ReadManyNames resolves user-facing unique lore names in request order.
func (s *Store) ReadManyNames(names []string) (ReadResult, error) {
	return s.readManyBy(names, "资料名称列表不能为空", NameKey, func(it Item) string { return NameKey(it.Name) }, func(raw, _ string) string { return strings.TrimSpace(raw) })
}

func (s *Store) readManyBy(keys []string, emptyErr string, normKey func(string) string, itemKey func(Item) string, missingLabel func(raw, key string) string) (ReadResult, error) {
	if len(keys) == 0 {
		return ReadResult{}, errors.New(emptyErr)
	}
	items, err := s.List()
	if err != nil {
		return ReadResult{}, err
	}
	byKey := make(map[string]Item, len(items))
	for _, item := range items {
		byKey[itemKey(item)] = item
	}
	result := ReadResult{Items: make([]Item, 0, len(keys))}
	seen := make(map[string]bool, len(keys))
	for _, raw := range keys {
		key := normKey(raw)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		if item, ok := byKey[key]; ok {
			result.Items = append(result.Items, item)
		} else {
			result.Missing = append(result.Missing, missingLabel(raw, key))
		}
	}
	if len(result.Items) == 0 && len(result.Missing) == 0 {
		return ReadResult{}, errors.New(emptyErr)
	}
	return result, nil
}

func (s *Store) Search(query, itemType string, limit int) ([]Item, error) {
	items, err := s.List()
	if err != nil {
		return nil, err
	}
	query = strings.ToLower(strings.TrimSpace(query))
	if itemType = strings.TrimSpace(itemType); itemType != "" {
		itemType = NormalizeType(itemType)
	}
	if limit <= 0 {
		limit = 8
	}
	limit = min(limit, 20)
	result := make([]Item, 0, limit)
	for _, item := range items {
		if (itemType != "" && item.Type != itemType) || (query != "" && !loreItemMatchesQuery(item, query)) {
			continue
		}
		result = append(result, item)
		if len(result) >= limit {
			break
		}
	}
	return result, nil
}

func (s *Store) Query(options QueryOptions) (QueryResult, error) {
	var result QueryResult
	exact := len(options.IDs) > 0 || len(options.Names) > 0
	if len(options.IDs) > 0 && len(options.Names) > 0 {
		return result, fmt.Errorf("provide either ids or names, not both")
	}
	if exact && (len(options.GroupNames) > 0 || len(options.Keywords) > 0 || len(options.Types) > 0 || len(options.LoadModes) > 0 || options.Match != "") {
		return result, fmt.Errorf("exact ids or names cannot be combined with search filters")
	}
	if options.Offset < 0 || options.Limit < 0 {
		return result, fmt.Errorf("offset and limit must not be negative")
	}
	if exact {
		var (
			read ReadResult
			err  error
		)
		if len(options.Names) > 0 {
			read, err = s.ReadManyNames(options.Names)
		} else {
			read, err = s.ReadMany(options.IDs)
		}
		if err != nil {
			return result, err
		}
		result.Missing, result.Total = read.Missing, len(read.Items)
		start := min(options.Offset, result.Total)
		end := start + min(normalizeLoreIndexLimit(options.Limit), result.Total-start)
		result.Items = read.Items[start:end]
	} else {
		items, groups, err := s.indexQueryItems(options.IndexOptions)
		if err != nil {
			return result, err
		}
		options.Paginate = true
		entries, total, _ := filterLoreIndexEntries(items, options.IndexOptions)
		result.Total, result.Groups = total, groups
		for _, entry := range entries {
			result.Items = append(result.Items, entry.Item)
		}
	}
	if next := options.Offset + len(result.Items); next < result.Total {
		result.NextOffset = &next
	}
	return result, nil
}

func (s *Store) SearchIndexMarkdown(options IndexOptions) (string, error) {
	items, _, err := s.indexQueryItems(options)
	if err != nil {
		return "", err
	}
	entries, matchedTotal, libraryTotal := filterLoreIndexEntries(items, options)
	if len(entries) == 0 && options.OmitTitle {
		return "", nil
	}
	return renderLoreIndexMarkdown(entries, matchedTotal, libraryTotal, options), nil
}

// NameRosterMarkdown returns a compact, deterministic discovery roster.
func (s *Store) NameRosterMarkdown(maxBytes int, excludeResident bool) (string, error) {
	return s.NameCatalogMarkdown(NameCatalogOptions{
		MaxBytes:        maxBytes,
		ExcludeResident: excludeResident,
		OmitWhenEmpty:   true,
	})
}

// NameCatalogMarkdown returns a bounded catalog for candidate discovery.
func (s *Store) NameCatalogMarkdown(options NameCatalogOptions) (string, error) {
	items, err := s.List()
	if err != nil {
		return "", err
	}
	categories, err := s.Categories()
	if err != nil {
		return "", err
	}
	var catBuf strings.Builder
	catBuf.WriteString("Category catalog (project reference data; use exact IDs):\n")
	for _, cat := range categories {
		fmt.Fprintf(&catBuf, "- %s: %s\n", cat.ID, cat.DisplayName())
	}
	catBuf.WriteByte('\n')
	prefix := catBuf.String()

	entries := make([]loreIndexEntry, 0, len(items))
	for _, item := range items {
		if options.ExcludeResident && item.LoadMode == LoadModeResident {
			continue
		}
		entries = append(entries, loreIndexEntry{Item: item})
	}
	if options.OmitWhenEmpty && len(entries) == 0 {
		return "", nil
	}
	sortLoreIndexEntries(entries, false)

	maxBytes := options.MaxBytes
	if maxBytes <= 0 || maxBytes > IndexDefaultMaxBytes {
		maxBytes = IndexDefaultMaxBytes
	}
	offset := min(max(options.Offset, 0), len(entries))
	revision, err := s.Revision()
	if err != nil {
		return "", err
	}

	lines := make([]string, 0, len(entries)-offset)
	for _, e := range entries[offset:] {
		lines = append(lines, fmt.Sprintf("- [%s/%s] %s\n", e.Item.Type, e.Item.Importance, boundedLoreCatalogName(e.Item.Name, 512)))
	}
	shown, shownBytes := 0, 0
	for shown < len(lines) {
		hdr := renderLoreNameCatalogHeader(revision, len(entries), offset, shown+1)
		if len(prefix)+len(hdr)+shownBytes+len(lines[shown]) > maxBytes {
			break
		}
		shownBytes += len(lines[shown])
		shown++
	}
	result := prefix + renderLoreNameCatalogHeader(revision, len(entries), offset, shown) + strings.Join(lines[:shown], "")
	if len(result) <= maxBytes {
		return strings.TrimSpace(result), nil
	}
	minimal := fmt.Sprintf("# Lore Name Catalog\nsource: %s\nrevision: %s\ntotal: %d\nshown: 0\nomitted: %d", ItemsRelativePath, revision, len(entries), len(entries)-offset)
	if len(minimal) <= maxBytes {
		return minimal, nil
	}
	compact := fmt.Sprintf("# Lore Name Catalog\nTotal: %d; omitted: %d. Use query_lore_items.", len(entries), len(entries)-offset)
	if len(compact) <= maxBytes {
		return compact, nil
	}
	return "", fmt.Errorf("lore name catalog limit is too small; at least %d bytes are required", len(minimal))
}

func renderLoreNameCatalogHeader(revision string, total, offset, shown int) string {
	omitted := max(total-offset-shown, 0)
	nextOffset := "null"
	if omitted > 0 {
		nextOffset = fmt.Sprintf("%d", offset+shown)
	}
	return fmt.Sprintf(
		"# Lore Name Catalog\nsource: %s\nrevision: %s\ntotal: %d\nshown: %d\nomitted: %d\nnext_offset: %s\n\nThere are %d enabled lore items. This catalog is for candidate discovery only; read a complete body directly by unique name or search with filters.\n\n",
		ItemsRelativePath, revision, total, shown, omitted, nextOffset, total,
	)
}

func boundedLoreCatalogName(value string, maxBytes int) string {
	value = strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
	if value == "" {
		return "(unnamed)"
	}
	if maxBytes <= 0 || len(value) <= maxBytes {
		return value
	}
	const suffix = "…"
	limit := maxBytes - len(suffix)
	if limit <= 0 {
		return suffix
	}
	cut := 0
	for idx := range value {
		if idx > limit {
			break
		}
		cut = idx
	}
	if cut == 0 && utf8.RuneCountInString(value) > 0 {
		if _, size := utf8.DecodeRuneInString(value); size <= limit {
			cut = size
		}
	}
	return strings.TrimSpace(value[:cut]) + suffix
}

func (s *Store) ResidentContextMarkdown() (string, error) {
	items, err := s.List()
	if err != nil {
		return "", err
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	var sb strings.Builder
	for _, item := range items {
		if item.LoadMode != LoadModeResident || strings.TrimSpace(item.Content) == "" {
			continue
		}
		sb.WriteString(formatLoreItemMarkdown(item, true, false))
		sb.WriteString("\n\n")
	}
	return strings.TrimSpace(sb.String()), nil
}

func (s *Store) ProgressiveContextMarkdown() (string, error) {
	collection, err := s.loadOrCreate()
	if err != nil {
		return "", err
	}
	return renderIndexGuide(collection)
}
