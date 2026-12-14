package lore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"denova/internal/revisionfile"
)

const (
	IndexDetailInherit = "inherit"
	IndexDetailName    = "name"
	IndexDetailBrief   = "brief"
	IndexDetailFull    = "full"
	// IndexContextMaxBytes includes complete always-loaded bodies. Overflow is
	// an actionable error, never silent truncation of canon or guide prose.
	IndexContextMaxBytes = ResidentLoreSafetyMaxBytes + IndexDefaultMaxBytes
)

var (
	ErrIndexGuide           = errors.New("invalid lore index guide")
	ErrIndexContextTooLarge = errors.New("lore index context too large")
)

// IndexGuide is an authored document with ordered sections. Membership belongs
// exclusively to Item; both editors project and mutate the same relationship.
type IndexGuide struct {
	IntroMarkdown    string              `json:"intro_markdown"`
	Groups           []IndexGroup        `json:"groups"`
	AutomaticDetails map[string]string   `json:"automatic_details,omitempty"`
	GroupOrder       []string            `json:"group_order,omitempty"`
	ItemOrder        map[string][]string `json:"item_order,omitempty"`
}

type IndexGroup struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Purpose       string `json:"purpose"`
	BodyMarkdown  string `json:"body_markdown"`
	DefaultDetail string `json:"default_detail"`
}

type IndexMembership struct {
	GroupID string `json:"group_id"`
	Detail  string `json:"detail"`
}

type IndexGuideSnapshot struct {
	Guide    IndexGuide `json:"guide"`
	Revision string     `json:"revision"`
}

type IndexGuideUpdate struct {
	Guide        IndexGuide `json:"guide"`
	BaseRevision string     `json:"base_revision"`
}

// IndexAutomaticGroup is an editor projection, never a model context fragment.
type IndexAutomaticGroup struct {
	Key           string   `json:"key"`
	CategoryID    string   `json:"category_id,omitempty"`
	LoadMode      string   `json:"load_mode"`
	DefaultDetail string   `json:"default_detail"`
	ItemIDs       []string `json:"item_ids"`
}

type IndexPreview struct {
	Markdown        string                `json:"markdown"`
	AutomaticGroups []IndexAutomaticGroup `json:"automatic_groups"`
	CustomItemIDs   map[string][]string   `json:"custom_item_ids"`
	OverBudget      bool                  `json:"over_budget"`
}

type resolvedIndexGroup struct {
	IndexGroup
	items     []Item
	automatic *IndexAutomaticGroup
}

func (s *Store) IndexGuide() (IndexGuideSnapshot, error) {
	return s.indexGuideSnapshot()
}

func (s *Store) indexGuideSnapshot() (IndexGuideSnapshot, error) {
	path, _ := s.readableItemsPath()
	snapshot, err := revisionfile.Read(context.Background(), path)
	if err != nil {
		return IndexGuideSnapshot{}, err
	}
	var collection Collection
	if snapshot.Exists {
		if collection, err = DecodeCollection(snapshot.Content); err != nil {
			return IndexGuideSnapshot{}, err
		}
	}
	if collection.IndexGuide.Groups == nil {
		collection.IndexGuide.Groups = []IndexGroup{}
	}
	return IndexGuideSnapshot{Guide: collection.IndexGuide, Revision: snapshot.Revision}, nil
}

// UpdateIndexGuide is a compare-and-swap on the canonical collection.
func (s *Store) UpdateIndexGuide(input IndexGuideUpdate) (IndexGuideSnapshot, error) {
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()
	current, err := s.indexGuideSnapshot()
	if err != nil {
		return IndexGuideSnapshot{}, err
	}
	if input.BaseRevision == "" || input.BaseRevision != current.Revision {
		return IndexGuideSnapshot{}, ErrRevisionConflict
	}
	collection, err := s.loadOrCreate()
	if err != nil {
		return IndexGuideSnapshot{}, err
	}
	collection.IndexGuide = input.Guide
	groups := map[string]bool{}
	for i := range collection.IndexGuide.Groups {
		g := &collection.IndexGuide.Groups[i]
		g.Name, g.Purpose = strings.TrimSpace(g.Name), strings.TrimSpace(g.Purpose)
		groups[g.ID] = true
	}
	removed := false
	for _, g := range current.Guide.Groups {
		removed = removed || !groups[g.ID]
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for i := range collection.Items {
		item := &collection.Items[i]
		next := slices.DeleteFunc(slices.Clone(item.IndexMemberships), func(m IndexMembership) bool { return !groups[m.GroupID] })
		if len(next) != len(item.IndexMemberships) {
			item.IndexMemberships, item.UpdatedAt = next, now
		}
	}
	if err := validateIndexGuide(collection); err != nil {
		return IndexGuideSnapshot{}, err
	}
	if removed {
		snapshot, err := revisionfile.Read(context.Background(), s.itemsPath())
		if err != nil {
			return IndexGuideSnapshot{}, err
		}
		if err := s.backupCategorySnapshot("index-removal", snapshot); err != nil {
			return IndexGuideSnapshot{}, err
		}
	}
	if err := s.save(collection); err != nil {
		return IndexGuideSnapshot{}, err
	}
	slog.Info("[lore] index guide updated", "groups", len(collection.IndexGuide.Groups), "removed_groups", removed)
	return s.indexGuideSnapshot()
}

func validateIndexGuide(collection Collection) error {
	guide := collection.IndexGuide
	if err := validateIndexOrder(guide); err != nil {
		return err
	}
	if len(guide.Groups) > 256 || len(guide.IntroMarkdown) > IndexDefaultMaxBytes {
		return fmt.Errorf("%w: maximum 256 sections and 64 KiB introduction", ErrIndexGuide)
	}
	ids, names := map[string]bool{}, map[string]bool{}
	for _, g := range guide.Groups {
		name := NameKey(g.Name)
		if g.ID == "" || normalizeLoreID(g.ID) != g.ID || len(g.ID) > 64 || ids[g.ID] || name == "" || names[name] || len(g.Name) > 256 || strings.ContainsAny(g.Name, "\r\n\t") || len(g.Purpose) > 1024 {
			return fmt.Errorf("%w: sections need unique IDs and names (256 bytes) and a short purpose (1024 bytes)", ErrIndexGuide)
		}
		if indexDetailRank(g.DefaultDetail) == 0 {
			return fmt.Errorf("%w: default detail must be name, brief or full", ErrIndexGuide)
		}
		ids[g.ID], names[name] = true, true
	}
	if len(guide.AutomaticDetails) > 513 {
		return fmt.Errorf("%w: too many automatic group presets", ErrIndexGuide)
	}
	for key, detail := range guide.AutomaticDetails {
		mode, category, _ := strings.Cut(key, ":")
		if indexDetailRank(detail) == 0 || (key != LoadModeResident && ((mode != LoadModeAuto && mode != LoadModeManual) || category == "")) {
			return fmt.Errorf("%w: invalid automatic group preset %q", ErrIndexGuide, key)
		}
	}
	for _, item := range collection.Items {
		seen := map[string]bool{}
		for _, m := range item.IndexMemberships {
			if !ids[m.GroupID] || seen[m.GroupID] || (m.Detail != IndexDetailInherit && indexDetailRank(m.Detail) == 0) {
				return fmt.Errorf("%w: invalid membership on item %q", ErrIndexGuide, item.ID)
			}
			seen[m.GroupID] = true
		}
	}
	return nil
}

func indexDetailRank(detail string) int {
	switch detail {
	case IndexDetailName:
		return 1
	case IndexDetailBrief:
		return 2
	case IndexDetailFull:
		return 3
	default:
		return 0
	}
}

func membershipDetail(item Item, group IndexGroup) string {
	for _, m := range item.IndexMemberships {
		if m.GroupID == group.ID {
			if m.Detail == IndexDetailInherit {
				return group.DefaultDetail
			}
			return m.Detail
		}
	}
	return ""
}

func automaticGroupKey(mode, category string) string {
	if mode == LoadModeResident {
		return mode
	}
	return mode + ":" + category
}

func (guide IndexGuide) automaticDetail(mode, category string) string {
	if detail := guide.AutomaticDetails[automaticGroupKey(mode, category)]; detail != "" {
		return detail
	}
	if mode == LoadModeResident {
		return IndexDetailFull
	}
	return IndexDetailName
}

// IncludesFullBody uses the same effective detail as the initial index.
func (guide IndexGuide) IncludesFullBody(item Item) bool {
	return item.Enabled && guide.itemDetail(item) == IndexDetailFull
}

func (guide IndexGuide) itemDetail(item Item) string {
	detail := ""
	for _, g := range guide.Groups {
		if candidate := membershipDetail(item, g); indexDetailRank(candidate) > indexDetailRank(detail) {
			detail = candidate
		}
	}
	if detail == "" {
		detail = guide.automaticDetail(item.LoadMode, item.Type)
	}
	if detail == IndexDetailFull && strings.TrimSpace(item.Content) == "" {
		return IndexDetailBrief
	}
	return detail
}

func (s *Store) indexQueryItems(options IndexOptions) ([]Item, []IndexGroup, error) {
	collection, err := s.loadOrCreate()
	if err != nil {
		return nil, nil, err
	}
	selected := map[string]bool{}
	var guides []IndexGroup
	if len(options.GroupNames) > 0 {
		groups, err := selectIndexGroups(resolveIndexGroups(collection), options.GroupNames)
		if err != nil {
			return nil, nil, err
		}
		for _, g := range groups {
			guides = append(guides, g.IndexGroup)
			for _, it := range g.items {
				selected[it.ID] = true
			}
		}
	}
	var items []Item
	for _, item := range collection.Items {
		if item.Enabled && (len(options.GroupNames) == 0 || selected[item.ID]) {
			items = append(items, resolveItem(item, collection.Assets))
		}
	}
	return items, guides, nil
}

// PreviewIndexGuide returns exact model Markdown and ordered editor projections.
func (s *Store) PreviewIndexGuide(guide IndexGuide) (IndexPreview, error) {
	collection, err := s.loadOrCreate()
	if err != nil {
		return IndexPreview{}, err
	}
	if err := validateIndexGuide(Collection{IndexGuide: guide}); err != nil {
		return IndexPreview{}, err
	}
	collection.IndexGuide = guide
	preview := IndexPreview{AutomaticGroups: []IndexAutomaticGroup{}, CustomItemIDs: map[string][]string{}}
	for _, g := range resolveIndexGroups(collection) {
		if g.automatic != nil {
			preview.AutomaticGroups = append(preview.AutomaticGroups, *g.automatic)
		} else {
			ids := make([]string, 0, len(g.items))
			for _, it := range g.items {
				ids = append(ids, it.ID)
			}
			preview.CustomItemIDs[g.ID] = ids
		}
	}
	preview.Markdown, err = renderIndexGuide(collection)
	if errors.Is(err, ErrIndexContextTooLarge) {
		preview.OverBudget = true
		return preview, nil
	}
	return preview, err
}

func resolveIndexGroups(collection Collection) []resolvedIndexGroup {
	guide := collection.IndexGuide
	items := make([]Item, 0, len(collection.Items))
	for _, it := range collection.Items {
		items = append(items, resolveItem(it, collection.Assets))
	}
	var groups []resolvedIndexGroup
	assigned := map[string]bool{}
	for _, g := range guide.Groups {
		resolved := resolvedIndexGroup{IndexGroup: g}
		for _, it := range items {
			if membershipDetail(it, g) != "" {
				resolved.items = append(resolved.items, it)
				assigned[it.ID] = true
			}
		}
		orderIndexItems(resolved.items, guide.ItemOrder["custom:"+g.ID])
		groups = append(groups, resolved)
	}
	appendAutomatic := func(mode, categoryID, name string) {
		key := automaticGroupKey(mode, categoryID)
		meta := &IndexAutomaticGroup{Key: key, CategoryID: categoryID, LoadMode: mode, DefaultDetail: guide.automaticDetail(mode, categoryID), ItemIDs: []string{}}
		group := resolvedIndexGroup{IndexGroup: IndexGroup{Name: name, DefaultDetail: meta.DefaultDetail}, automatic: meta}
		for _, it := range items {
			if !it.Enabled || assigned[it.ID] || it.LoadMode != mode || (mode != LoadModeResident && it.Type != categoryID) {
				continue
			}
			group.items = append(group.items, it)
		}
		if len(group.items) == 0 {
			return
		}
		orderIndexItems(group.items, guide.ItemOrder["automatic:"+key])
		for _, it := range group.items {
			meta.ItemIDs = append(meta.ItemIDs, it.ID)
		}
		for suffix := 2; slices.ContainsFunc(groups, func(g resolvedIndexGroup) bool { return NameKey(g.Name) == NameKey(group.Name) }); suffix++ {
			group.Name = fmt.Sprintf("%s (%d)", name, suffix)
		}
		groups = append(groups, group)
	}
	appendAutomatic(LoadModeResident, "", "Resident")
	for _, cat := range collection.Categories {
		appendAutomatic(LoadModeAuto, cat.ID, cat.DisplayName()+" · On demand")
		appendAutomatic(LoadModeManual, cat.ID, cat.DisplayName()+" · Manual")
	}
	applyIndexOrder(groups, guide.GroupOrder, func(g resolvedIndexGroup) string {
		if g.automatic != nil {
			return "automatic:" + g.automatic.Key
		}
		return "custom:" + g.ID
	})
	return groups
}

func selectIndexGroups(groups []resolvedIndexGroup, names []string) ([]resolvedIndexGroup, error) {
	var selected []resolvedIndexGroup
	seen := map[string]bool{}
	for _, name := range names {
		key := NameKey(name)
		if seen[key] {
			continue
		}
		idx := slices.IndexFunc(groups, func(g resolvedIndexGroup) bool { return NameKey(g.Name) == key })
		if idx < 0 {
			return nil, fmt.Errorf("unknown lore group %q; use the exact heading from the Lore Index", name)
		}
		seen[key] = true
		selected = append(selected, groups[idx])
	}
	return selected, nil
}

func applyIndexOrder[T any](values []T, order []string, key func(T) string) {
	ranks := make(map[string]int, len(order))
	for i, id := range order {
		ranks[id] = i
	}
	rank := func(v T) int {
		if pos, ok := ranks[key(v)]; ok {
			return pos
		}
		return len(order)
	}
	sort.SliceStable(values, func(i, j int) bool { return rank(values[i]) < rank(values[j]) })
}

func orderIndexItems(items []Item, order []string) {
	sort.Slice(items, func(i, j int) bool { return NameKey(items[i].Name) < NameKey(items[j].Name) })
	applyIndexOrder(items, order, func(it Item) string { return it.ID })
}

func validateIndexOrder(guide IndexGuide) error {
	validKey := func(key string) bool {
		kind, id, _ := strings.Cut(key, ":")
		if kind == "automatic" && id == LoadModeResident {
			return true
		}
		if kind == "automatic" {
			mode, cat, _ := strings.Cut(id, ":")
			if mode != LoadModeAuto && mode != LoadModeManual {
				return false
			}
			id = cat
		} else if kind != "custom" {
			return false
		}
		return id != "" && len(id) <= 64 && normalizeLoreID(id) == id
	}
	if len(guide.GroupOrder) > 769 || len(guide.ItemOrder) > 769 {
		return fmt.Errorf("%w: too many ordered groups", ErrIndexGuide)
	}
	seen := map[string]bool{}
	for _, key := range guide.GroupOrder {
		if !validKey(key) || seen[key] {
			return fmt.Errorf("%w: invalid or duplicate group order key %q", ErrIndexGuide, key)
		}
		seen[key] = true
	}
	for key, order := range guide.ItemOrder {
		if !validKey(key) {
			return fmt.Errorf("%w: invalid item order group %q", ErrIndexGuide, key)
		}
		itemSeen := map[string]bool{}
		for _, id := range order {
			if id == "" || normalizeLoreID(id) != id || itemSeen[id] {
				return fmt.Errorf("%w: invalid or duplicate ordered item %q", ErrIndexGuide, id)
			}
			itemSeen[id] = true
		}
	}
	return nil
}

func pruneIndexOrder(collection *Collection) {
	keys := map[string]bool{"automatic:resident": true}
	for _, g := range collection.IndexGuide.Groups {
		keys["custom:"+g.ID] = true
	}
	for _, c := range collection.Categories {
		keys["automatic:auto:"+c.ID] = true
		keys["automatic:manual:"+c.ID] = true
	}
	items := make(map[string]bool, len(collection.Items))
	for _, it := range collection.Items {
		items[it.ID] = true
	}
	guide := &collection.IndexGuide
	guide.GroupOrder = slices.DeleteFunc(guide.GroupOrder, func(k string) bool { return !keys[k] })
	for k, order := range guide.ItemOrder {
		if !keys[k] {
			delete(guide.ItemOrder, k)
		} else {
			guide.ItemOrder[k] = slices.DeleteFunc(order, func(id string) bool { return !items[id] })
		}
	}
}

func renderIndexGuide(collection Collection) (string, error) {
	guide := collection.IndexGuide
	groups := resolveIndexGroups(collection)
	if len(groups) == 0 && strings.TrimSpace(guide.IntroMarkdown) == "" {
		return "", nil
	}
	var sb strings.Builder
	sb.WriteString("# Lore Index\n\n")
	sb.WriteString("Entry metadata is category / importance / detail. Importance indicates narrative prominence, not authority or required use. name and brief omit the body; full includes the complete body. Read missing bodies with `query_lore_items` using names and detail=full. Search with `query_lore_items` keywords; `group_names` filters by heading. Explore existing material before inventing new entities.\n\n")
	if strings.TrimSpace(guide.IntroMarkdown) != "" {
		sb.WriteString(guide.IntroMarkdown + "\n\n")
	}
	catNames := make(map[string]string, len(collection.Categories))
	for _, c := range collection.Categories {
		catNames[c.ID] = c.DisplayName()
	}
	emitted := map[string]bool{}
	for _, g := range groups {
		fmt.Fprintf(&sb, "## %s\n\n", g.Name)
		if strings.TrimSpace(g.Purpose) != "" {
			sb.WriteString(g.Purpose + "\n\n")
		}
		if strings.TrimSpace(g.BodyMarkdown) != "" {
			sb.WriteString(g.BodyMarkdown + "\n\n")
		}
		for _, it := range g.items {
			if !it.Enabled {
				continue
			}
			if emitted[it.ID] {
				fmt.Fprintf(&sb, "- %s (included above)\n", it.Name)
				continue
			}
			detail := guide.itemDetail(it)
			meta := fmt.Sprintf("(%s / %s / %s)", catNames[it.Type], it.Importance, detail)
			switch detail {
			case IndexDetailFull:
				fmt.Fprintf(&sb, "### %s %s\n\n%s\n\n", it.Name, meta, strings.TrimSpace(it.Content))
			case IndexDetailBrief:
				fmt.Fprintf(&sb, "- **%s** %s: %s\n\n", it.Name, meta, strings.Join(strings.Fields(it.BriefDescription), " "))
			default:
				fmt.Fprintf(&sb, "- %s %s\n\n", it.Name, meta)
			}
			emitted[it.ID] = true
		}
	}
	if sb.Len() > IndexContextMaxBytes {
		return "", fmt.Errorf("%w: limit %d bytes; lower group detail or shorten guide prose (no entries were truncated)", ErrIndexContextTooLarge, IndexContextMaxBytes)
	}
	return strings.TrimSpace(sb.String()), nil
}
