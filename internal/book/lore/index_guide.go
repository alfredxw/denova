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
	IndexDetailInherit   = "inherit"
	IndexDetailName      = "name"
	IndexDetailBrief     = "brief"
	IndexDetailFull      = "full"
	IndexContextMaxBytes = ResidentLoreSafetyMaxBytes + IndexDefaultMaxBytes
)

var (
	ErrIndexGuide           = errors.New("invalid lore index guide")
	ErrIndexContextTooLarge = errors.New("lore index context too large")
)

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
	p, _ := s.readableItemsPath()
	snap, err := revisionfile.Read(context.Background(), p)
	if err != nil {
		return IndexGuideSnapshot{}, err
	}
	var c Collection
	if snap.Exists {
		if c, err = DecodeCollection(snap.Content); err != nil {
			return IndexGuideSnapshot{}, err
		}
	}
	if c.IndexGuide.Groups == nil {
		c.IndexGuide.Groups = []IndexGroup{}
	}
	return IndexGuideSnapshot{Guide: c.IndexGuide, Revision: snap.Revision}, nil
}

func (s *Store) UpdateIndexGuide(input IndexGuideUpdate) (IndexGuideSnapshot, error) {
	var removed bool
	var groupCount int
	_, err := s.mutate(func(c *Collection) error {
		current, err := s.IndexGuide()
		if err != nil {
			return err
		}
		if input.BaseRevision == "" || input.BaseRevision != current.Revision {
			return ErrRevisionConflict
		}
		c.IndexGuide = input.Guide
		groups := map[string]bool{}
		for i := range c.IndexGuide.Groups {
			g := &c.IndexGuide.Groups[i]
			g.Name, g.Purpose = strings.TrimSpace(g.Name), strings.TrimSpace(g.Purpose)
			groups[g.ID] = true
		}
		for _, g := range current.Guide.Groups {
			removed = removed || !groups[g.ID]
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		for i := range c.Items {
			it := &c.Items[i]
			if next := slices.DeleteFunc(slices.Clone(it.IndexMemberships), func(m IndexMembership) bool { return !groups[m.GroupID] }); len(next) != len(it.IndexMemberships) {
				it.IndexMemberships, it.UpdatedAt = next, now
			}
		}
		if err := validateIndexGuide(*c); err != nil {
			return err
		}
		if removed {
			snap, err := revisionfile.Read(context.Background(), s.itemsPath())
			if err != nil {
				return err
			}
			if err := s.backupCategorySnapshot("index-removal", snap); err != nil {
				return err
			}
		}
		groupCount = len(c.IndexGuide.Groups)
		return nil
	})
	if err != nil {
		return IndexGuideSnapshot{}, err
	}
	slog.Info("[lore] index guide updated", "groups", groupCount, "removed_groups", removed)
	return s.IndexGuide()
}

func indexDetailRank(detail string) int {
	return map[string]int{IndexDetailName: 1, IndexDetailBrief: 2, IndexDetailFull: 3}[detail]
}

func validateIndexGuide(c Collection) error {
	g := c.IndexGuide
	validOrderKey := func(key string) bool {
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
	if len(g.GroupOrder) > 769 || len(g.ItemOrder) > 769 {
		return fmt.Errorf("%w: too many ordered groups", ErrIndexGuide)
	}
	seenOrd := map[string]bool{}
	for _, key := range g.GroupOrder {
		if !validOrderKey(key) || seenOrd[key] {
			return fmt.Errorf("%w: invalid or duplicate group order key %q", ErrIndexGuide, key)
		}
		seenOrd[key] = true
	}
	for key, order := range g.ItemOrder {
		if !validOrderKey(key) {
			return fmt.Errorf("%w: invalid item order group %q", ErrIndexGuide, key)
		}
		seen := map[string]bool{}
		for _, id := range order {
			if id == "" || normalizeLoreID(id) != id || seen[id] {
				return fmt.Errorf("%w: invalid or duplicate ordered item %q", ErrIndexGuide, id)
			}
			seen[id] = true
		}
	}
	if len(g.Groups) > 256 || len(g.IntroMarkdown) > IndexDefaultMaxBytes {
		return fmt.Errorf("%w: maximum 256 sections and 64 KiB introduction", ErrIndexGuide)
	}
	ids, names := map[string]bool{}, map[string]bool{}
	for _, grp := range g.Groups {
		name := NameKey(grp.Name)
		if grp.ID == "" || normalizeLoreID(grp.ID) != grp.ID || len(grp.ID) > 64 || ids[grp.ID] || name == "" || names[name] || len(grp.Name) > 256 || strings.ContainsAny(grp.Name, "\r\n\t") || len(grp.Purpose) > 1024 {
			return fmt.Errorf("%w: sections need unique IDs and names (256 bytes) and a short purpose (1024 bytes)", ErrIndexGuide)
		}
		if indexDetailRank(grp.DefaultDetail) == 0 {
			return fmt.Errorf("%w: default detail must be name, brief or full", ErrIndexGuide)
		}
		ids[grp.ID], names[name] = true, true
	}
	if len(g.AutomaticDetails) > 513 {
		return fmt.Errorf("%w: too many automatic group presets", ErrIndexGuide)
	}
	for key, detail := range g.AutomaticDetails {
		mode, cat, _ := strings.Cut(key, ":")
		if indexDetailRank(detail) == 0 || (key != LoadModeResident && ((mode != LoadModeAuto && mode != LoadModeManual) || cat == "")) {
			return fmt.Errorf("%w: invalid automatic group preset %q", ErrIndexGuide, key)
		}
	}
	for _, it := range c.Items {
		seen := map[string]bool{}
		for _, m := range it.IndexMemberships {
			if !ids[m.GroupID] || seen[m.GroupID] || (m.Detail != IndexDetailInherit && indexDetailRank(m.Detail) == 0) {
				return fmt.Errorf("%w: invalid membership on item %q", ErrIndexGuide, it.ID)
			}
			seen[m.GroupID] = true
		}
	}
	return nil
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

func (guide IndexGuide) IncludesFullBody(item Item) bool {
	return item.Enabled && guide.itemDetail(item) == IndexDetailFull
}

func (guide IndexGuide) itemDetail(item Item) string {
	detail := ""
	for _, g := range guide.Groups {
		if cand := membershipDetail(item, g); indexDetailRank(cand) > indexDetailRank(detail) {
			detail = cand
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
	c, err := s.loadOrCreate()
	if err != nil {
		return nil, nil, err
	}
	selected := map[string]bool{}
	var guides []IndexGroup
	if len(options.GroupNames) > 0 {
		all := resolveIndexGroups(c)
		seen := map[string]bool{}
		for _, name := range options.GroupNames {
			key := NameKey(name)
			if seen[key] {
				continue
			}
			idx := slices.IndexFunc(all, func(g resolvedIndexGroup) bool { return NameKey(g.Name) == key })
			if idx < 0 {
				return nil, nil, fmt.Errorf("unknown lore group %q; use the exact heading from the Lore Index", name)
			}
			seen[key] = true
			guides = append(guides, all[idx].IndexGroup)
			for _, it := range all[idx].items {
				selected[it.ID] = true
			}
		}
	}
	var items []Item
	for _, it := range c.Items {
		if it.Enabled && (len(options.GroupNames) == 0 || selected[it.ID]) {
			items = append(items, resolveItem(it, c.Assets))
		}
	}
	return items, guides, nil
}

func (s *Store) PreviewIndexGuide(guide IndexGuide) (IndexPreview, error) {
	c, err := s.loadOrCreate()
	if err != nil {
		return IndexPreview{}, err
	}
	if err := validateIndexGuide(Collection{IndexGuide: guide}); err != nil {
		return IndexPreview{}, err
	}
	c.IndexGuide = guide
	preview := IndexPreview{AutomaticGroups: []IndexAutomaticGroup{}, CustomItemIDs: map[string][]string{}}
	for _, g := range resolveIndexGroups(c) {
		if g.automatic != nil {
			preview.AutomaticGroups = append(preview.AutomaticGroups, *g.automatic)
		} else {
			ids := make([]string, len(g.items))
			for i, it := range g.items {
				ids[i] = it.ID
			}
			preview.CustomItemIDs[g.ID] = ids
		}
	}
	preview.Markdown, err = renderIndexGuide(c)
	if errors.Is(err, ErrIndexContextTooLarge) {
		preview.OverBudget = true
		return preview, nil
	}
	return preview, err
}

func resolveIndexGroups(c Collection) []resolvedIndexGroup {
	guide := c.IndexGuide
	items := make([]Item, len(c.Items))
	for i, it := range c.Items {
		items[i] = resolveItem(it, c.Assets)
	}
	var groups []resolvedIndexGroup
	assigned := map[string]bool{}
	orderItems := func(list []Item, order []string) {
		sort.Slice(list, func(i, j int) bool { return NameKey(list[i].Name) < NameKey(list[j].Name) })
		applyIndexOrder(list, order, func(it Item) string { return it.ID })
	}
	for _, g := range guide.Groups {
		res := resolvedIndexGroup{IndexGroup: g}
		for _, it := range items {
			if membershipDetail(it, g) != "" {
				res.items = append(res.items, it)
				assigned[it.ID] = true
			}
		}
		orderItems(res.items, guide.ItemOrder["custom:"+g.ID])
		groups = append(groups, res)
	}
	appendAuto := func(mode, catID, name string) {
		key := automaticGroupKey(mode, catID)
		meta := &IndexAutomaticGroup{Key: key, CategoryID: catID, LoadMode: mode, DefaultDetail: guide.automaticDetail(mode, catID), ItemIDs: []string{}}
		grp := resolvedIndexGroup{IndexGroup: IndexGroup{Name: name, DefaultDetail: meta.DefaultDetail}, automatic: meta}
		for _, it := range items {
			if it.Enabled && !assigned[it.ID] && it.LoadMode == mode && (mode == LoadModeResident || it.Type == catID) {
				grp.items = append(grp.items, it)
			}
		}
		if len(grp.items) == 0 {
			return
		}
		orderItems(grp.items, guide.ItemOrder["automatic:"+key])
		for _, it := range grp.items {
			meta.ItemIDs = append(meta.ItemIDs, it.ID)
		}
		for suffix := 2; slices.ContainsFunc(groups, func(g resolvedIndexGroup) bool { return NameKey(g.Name) == NameKey(grp.Name) }); suffix++ {
			grp.Name = fmt.Sprintf("%s (%d)", name, suffix)
		}
		groups = append(groups, grp)
	}
	appendAuto(LoadModeResident, "", "Resident")
	for _, cat := range c.Categories {
		appendAuto(LoadModeAuto, cat.ID, cat.DisplayName()+" · On demand")
		appendAuto(LoadModeManual, cat.ID, cat.DisplayName()+" · Manual")
	}
	applyIndexOrder(groups, guide.GroupOrder, func(g resolvedIndexGroup) string {
		if g.automatic != nil {
			return "automatic:" + g.automatic.Key
		}
		return "custom:" + g.ID
	})
	return groups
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

func pruneIndexOrder(c *Collection) {
	keys := map[string]bool{"automatic:resident": true}
	for _, g := range c.IndexGuide.Groups {
		keys["custom:"+g.ID] = true
	}
	for _, cat := range c.Categories {
		keys["automatic:auto:"+cat.ID], keys["automatic:manual:"+cat.ID] = true, true
	}
	items := make(map[string]bool, len(c.Items))
	for _, it := range c.Items {
		items[it.ID] = true
	}
	g := &c.IndexGuide
	g.GroupOrder = slices.DeleteFunc(g.GroupOrder, func(k string) bool { return !keys[k] })
	for k, order := range g.ItemOrder {
		if !keys[k] {
			delete(g.ItemOrder, k)
		} else {
			g.ItemOrder[k] = slices.DeleteFunc(order, func(id string) bool { return !items[id] })
		}
	}
}

func renderIndexGuide(c Collection) (string, error) {
	guide, groups := c.IndexGuide, resolveIndexGroups(c)
	if len(groups) == 0 && strings.TrimSpace(guide.IntroMarkdown) == "" {
		return "", nil
	}
	var sb strings.Builder
	sb.WriteString("# Lore Index\n\nEntry metadata is category / importance / detail. Importance indicates narrative prominence, not authority or required use. name and brief omit the body; full includes the complete body. Read missing bodies with `query_lore_items` using names and detail=full. Search with `query_lore_items` keywords; `group_names` filters by heading. Explore existing material before inventing new entities.\n\n")
	if strings.TrimSpace(guide.IntroMarkdown) != "" {
		sb.WriteString(guide.IntroMarkdown + "\n\n")
	}
	catNames := make(map[string]string, len(c.Categories))
	for _, cat := range c.Categories {
		catNames[cat.ID] = cat.DisplayName()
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
