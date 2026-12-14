package lore

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

func normalizeLoreItems(items []Item) []Item {
	normalized := make([]Item, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		item = normalizeLoreItem(item)
		if item.ID == "" || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		normalized = append(normalized, item)
	}
	return normalized
}

func normalizeLoreItem(item Item) Item {
	item.ID = normalizeLoreID(item.ID)
	item.Type = NormalizeType(item.Type)
	item.TypeSource = normalizeLoreTypeSource(item.TypeSource)
	item.Name = strings.TrimSpace(item.Name)
	item.Importance = normalizeLoreImportance(item.Importance)
	item.LoadMode = normalizeLoreLoadMode(item.LoadMode, item.Importance)
	item.Content = strings.TrimSpace(item.Content)
	item.Tags = normalizeLoreStringList(item.Tags)
	item.Keywords = normalizeLoreStringList(item.Keywords)
	item.BriefDescription = strings.TrimSpace(item.BriefDescription)
	if item.BriefDescription == "" {
		item.BriefDescription = defaultLoreBriefDescription(item)
	}
	item.Image = normalizeLoreItemImage(item.Image)
	item.Provenance = normalizeLoreProvenance(item.Provenance)
	return item
}

func normalizeLoreTypeSource(value string) string {
	switch v := strings.TrimSpace(value); v {
	case TypeSourceHeuristic, TypeSourceSemantic, TypeSourceManual, TypeSourceLegacy:
		return v
	default:
		return TypeSourceLegacy
	}
}

func normalizeLoreProvenance(value *Provenance) *Provenance {
	if value == nil {
		return nil
	}
	n := &Provenance{
		Kind:           strings.TrimSpace(value.Kind),
		SourceName:     strings.TrimSpace(value.SourceName),
		SourceRecordID: strings.TrimSpace(value.SourceRecordID),
		SourceHash:     strings.TrimSpace(value.SourceHash),
	}
	if n.Kind == "" && n.SourceName == "" && n.SourceRecordID == "" && n.SourceHash == "" {
		return nil
	}
	return n
}

func normalizeLoreItemImage(image *Image) *Image {
	if image == nil {
		return nil
	}
	n := *image
	// Remote covers are resolved from Materials; legacy images only persist files.
	n.ImageURL = ""
	n.ImagePath = filepath.ToSlash(strings.TrimSpace(n.ImagePath))
	if n.ImagePath == "" {
		return nil
	}
	n.MetaPath = filepath.ToSlash(strings.TrimSpace(n.MetaPath))
	for _, field := range []*string{
		&n.Schema, &n.AltText, &n.ImagePresetID, &n.ProfileID, &n.Provider,
		&n.Model, &n.Size, &n.Quality, &n.OutputFormat, &n.CreatedAt, &n.RevisedPrompt, &n.MIMEType,
	} {
		*field = strings.TrimSpace(*field)
	}
	return &n
}

func loreInputEnabled(enabled *bool, fallback bool) bool {
	if enabled == nil {
		return fallback
	}
	return *enabled
}

func defaultLoreBriefDescription(item Item) string {
	item.Type = NormalizeType(item.Type)
	name := strings.TrimSpace(item.Name)
	subject := TypeLabel(item.Type)
	if name != "" {
		subject += " " + name
	}
	if summary := lorePlainTextSummary(item.Content, 72); summary != "" {
		return truncateRunes(subject+"。"+summary, 240)
	}
	signals := normalizeLoreStringList(append(append([]string{}, item.Tags...), item.Keywords...))
	if len(signals) > 0 {
		return truncateRunes(subject+"。触发词："+strings.Join(signals, "、"), 240)
	}
	if name != "" {
		return subject + "。请补充 3-5 句身份、别名、关键事实、适用场景和触发词。"
	}
	return "资料库条目。请补充 3-5 句类型、名称、关键事实、适用场景和触发词。"
}

func lorePlainTextSummary(content string, limit int) string {
	content = strings.TrimSpace(content)
	if content == "" {
		return ""
	}
	if limit <= 0 {
		limit = 72
	}
	var lines []string
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#>*-+ \t"))
		if line == "" || strings.Trim(line, "-|: ") == "" {
			continue
		}
		for _, marker := range []string{"**", "__", "`"} {
			line = strings.ReplaceAll(line, marker, "")
		}
		line = strings.Join(strings.Fields(line), " ")
		lines = append(lines, line)
		if utf8.RuneCountInString(strings.Join(lines, " / ")) >= limit {
			break
		}
	}
	return truncateRunes(strings.Join(lines, " / "), limit)
}

func normalizeLoreID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	var sb strings.Builder
	for _, r := range id {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func (item Item) EffectiveKeywords() []string {
	return normalizeLoreStringList(append(append([]string{item.Name}, item.Tags...), item.Keywords...))
}

// NormalizeType normalizes a category reference while preserving custom IDs.
func NormalizeType(t string) string {
	if t = strings.TrimSpace(t); t == "" {
		return "world"
	}
	return t
}

func normalizeLoreImportance(v string) string {
	switch v = strings.TrimSpace(v); v {
	case "major", "important", "minor":
		return v
	default:
		return "important"
	}
}

func normalizeLoreLoadMode(v, importance string) string {
	switch v = strings.TrimSpace(v); v {
	case LoadModeResident, LoadModeAuto, LoadModeManual:
		return v
	}
	if normalizeLoreImportance(importance) == "major" {
		return LoadModeResident
	}
	return LoadModeAuto
}

func normalizeLoreStringList(values []string) []string {
	result := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result
}

// NewItemID derives a permanent, readable identity from the initial name.
func NewItemID(items []Item, name string) (string, error) {
	base := loreIDBaseFromName(name)
	if base == "" {
		return "", ErrNameRequiredForID
	}
	base = normalizeLoreID(base)
	if loreItemIndex(items, base) < 0 {
		return base, nil
	}
	for suffix := 2; ; suffix++ {
		if candidate := fmt.Sprintf("%s-%d", base, suffix); loreItemIndex(items, candidate) < 0 {
			return candidate, nil
		}
	}
}

func loreIDBaseFromName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	var sb strings.Builder
	lastSep := false
	for _, r := range name {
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
	return strings.Trim(sb.String(), "_-")
}

func loreItemIndex(items []Item, id string) int {
	id = normalizeLoreID(id)
	for i, item := range items {
		if item.ID == id {
			return i
		}
	}
	return -1
}

func loreItemNameIndex(items []Item, name, exceptID string) int {
	key := NameKey(name)
	if key == "" {
		return -1
	}
	exceptID = normalizeLoreID(exceptID)
	for i, item := range items {
		if exceptID != "" && item.ID == exceptID {
			continue
		}
		if NameKey(item.Name) == key {
			return i
		}
	}
	return -1
}

// NameKey normalizes a lore name for case-insensitive identity comparison.
func NameKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// NewNameAllocator seeds a name allocator from existing items.
func NewNameAllocator(items []Item) *NameAllocator {
	a := &NameAllocator{used: make(map[string]bool, len(items))}
	for _, item := range items {
		if key := NameKey(item.Name); key != "" {
			a.used[key] = true
		}
	}
	return a
}

func (a *NameAllocator) Claim(name string) string {
	name = strings.TrimSpace(name)
	if name == "" || a == nil {
		return name
	}
	if key := NameKey(name); key != "" && !a.used[key] {
		a.used[key] = true
		return name
	}
	for suffix := 2; ; suffix++ {
		candidate := fmt.Sprintf("%s-%d", name, suffix)
		if key := NameKey(candidate); key != "" && !a.used[key] {
			a.used[key] = true
			return candidate
		}
	}
}

func firstNonEmptyLoreValue(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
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

// TypeLabel returns the Chinese display label for a canonical lore type.
func TypeLabel(t string) string {
	labels := map[string]string{
		"character": "角色", "world": "世界设定", "location": "地点",
		"faction": "组织", "rule": "规则", "item": "物品",
	}
	if label, ok := labels[NormalizeType(t)]; ok {
		return label
	}
	return "其他"
}
