package lore

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

type QueryOptions struct {
	IDs   []string
	Names []string
	IndexOptions
}

type QueryResult struct {
	Items      []Item
	Missing    []string
	Groups     []IndexGroup
	Total      int
	NextOffset *int
}

type NameCatalogOptions struct {
	Offset          int
	MaxBytes        int
	ExcludeResident bool
	OmitWhenEmpty   bool
}

func (s *Store) Read(id string) (Item, error)    { return s.readByID(id, false) }
func (s *Store) ReadAny(id string) (Item, error) { return s.readByID(id, true) }

func (s *Store) readByID(id string, includeDisabled bool) (Item, error) {
	if id = normalizeLoreID(id); id == "" {
		return Item{}, errors.New("资料 ID 不能为空")
	}
	items, err := s.list(includeDisabled)
	if err != nil {
		return Item{}, err
	}
	if i := slices.IndexFunc(items, func(it Item) bool { return it.ID == id }); i >= 0 {
		return items[i], nil
	}
	return Item{}, fmt.Errorf("资料不存在: %s", id)
}

func (s *Store) ReadMany(ids []string) (ReadResult, error) {
	return s.readManyBy(ids, "资料 ID 列表不能为空", normalizeLoreID, func(it Item) string { return it.ID }, func(_, key string) string { return key })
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
	for _, it := range items {
		byKey[itemKey(it)] = it
	}
	result, seen := ReadResult{Items: make([]Item, 0, len(keys))}, make(map[string]bool, len(keys))
	for _, raw := range keys {
		key := normKey(raw)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		if it, ok := byKey[key]; ok {
			result.Items = append(result.Items, it)
		} else {
			result.Missing = append(result.Missing, missingLabel(raw, key))
		}
	}
	if len(result.Items) == 0 && len(result.Missing) == 0 {
		return ReadResult{}, errors.New(emptyErr)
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
	limit := options.Limit
	if limit <= 0 {
		limit = IndexDefaultLimit
	}
	if exact {
		var (
			read ReadResult
			err  error
		)
		if len(options.Names) > 0 {
			read, err = s.readManyBy(options.Names, "资料名称列表不能为空", NameKey, func(it Item) string { return NameKey(it.Name) }, func(raw, _ string) string { return strings.TrimSpace(raw) })
		} else {
			read, err = s.ReadMany(options.IDs)
		}
		if err != nil {
			return result, err
		}
		result.Missing, result.Total = read.Missing, len(read.Items)
		start := min(options.Offset, result.Total)
		result.Items = read.Items[start : start+min(limit, result.Total-start)]
	} else {
		items, groups, err := s.indexQueryItems(options.IndexOptions)
		if err != nil {
			return result, err
		}
		options.Paginate = true
		entries, total := filterLoreIndexEntries(items, options.IndexOptions, limit)
		result.Total, result.Groups = total, groups
		for _, e := range entries {
			result.Items = append(result.Items, e.Item)
		}
	}
	if next := options.Offset + len(result.Items); next < result.Total {
		result.NextOffset = &next
	}
	return result, nil
}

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
	for _, it := range items {
		if !options.ExcludeResident || it.LoadMode != LoadModeResident {
			entries = append(entries, loreIndexEntry{Item: it})
		}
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

	renderHeader := func(shown int) string {
		omitted := max(len(entries)-offset-shown, 0)
		nextOffset := "null"
		if omitted > 0 {
			nextOffset = fmt.Sprintf("%d", offset+shown)
		}
		return fmt.Sprintf("# Lore Name Catalog\nsource: %s\nrevision: %s\ntotal: %d\nshown: %d\nomitted: %d\nnext_offset: %s\n\nThere are %d enabled lore items. This catalog is for candidate discovery only; read a complete body directly by unique name or search with filters.\n\n",
			ItemsRelativePath, revision, len(entries), shown, omitted, nextOffset, len(entries))
	}

	lines := make([]string, 0, len(entries)-offset)
	for _, e := range entries[offset:] {
		lines = append(lines, fmt.Sprintf("- [%s/%s] %s\n", e.Item.Type, e.Item.Importance, boundedLoreCatalogName(e.Item.Name, 512)))
	}
	shown, shownBytes := 0, 0
	for shown < len(lines) && len(prefix)+len(renderHeader(shown+1))+shownBytes+len(lines[shown]) <= maxBytes {
		shownBytes += len(lines[shown])
		shown++
	}
	if result := prefix + renderHeader(shown) + strings.Join(lines[:shown], ""); len(result) <= maxBytes {
		return strings.TrimSpace(result), nil
	}
	minimal := fmt.Sprintf("# Lore Name Catalog\nsource: %s\nrevision: %s\ntotal: %d\nshown: 0\nomitted: %d", ItemsRelativePath, revision, len(entries), len(entries)-offset)
	if len(minimal) <= maxBytes {
		return minimal, nil
	}
	if compact := fmt.Sprintf("# Lore Name Catalog\nTotal: %d; omitted: %d. Use query_lore_items.", len(entries), len(entries)-offset); len(compact) <= maxBytes {
		return compact, nil
	}
	return "", fmt.Errorf("lore name catalog limit is too small; at least %d bytes are required", len(minimal))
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
	if cut == 0 {
		if _, size := utf8.DecodeRuneInString(value); size <= limit {
			cut = size
		}
	}
	return strings.TrimSpace(value[:cut]) + suffix
}

func (s *Store) ProgressiveContextMarkdown() (string, error) {
	c, err := s.loadOrCreate()
	if err != nil {
		return "", err
	}
	return renderIndexGuide(c)
}
