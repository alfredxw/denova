package lore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"denova/internal/revisionfile"
	"github.com/google/uuid"
)

const (
	ClassificationModeHeuristic = "heuristic"
	ClassificationModeSemantic  = "semantic"

	ClassificationConfidenceHigh   = "high"
	ClassificationConfidenceMedium = "medium"
	ClassificationConfidenceLow    = "low"
)

// Category is a project-owned directory entry. Empty names use localized built-in
// labels. Only the stable character ID carries behavior; names never grant it.
type Category struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// CategoryMutation edits one category under the same lock as its items.
type CategoryMutation struct {
	Op            string `json:"op"`
	ID            string `json:"id,omitempty"`
	Name          string `json:"name,omitempty"`
	DestinationID string `json:"destination_id,omitempty"`
	Index         int    `json:"index,omitempty"`
}

// ClassificationInput is the bounded semantic-classification payload.
type ClassificationInput struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Tags             []string `json:"tags,omitempty"`
	Keywords         []string `json:"keywords,omitempty"`
	BriefDescription string   `json:"brief_description,omitempty"`
	Content          string   `json:"content,omitempty"`
	CurrentType      string   `json:"current_type,omitempty"`
}

type ClassificationSuggestion struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	Confidence string `json:"confidence"`
	Reason     string `json:"reason,omitempty"`
}

type SemanticClassifier func([]ClassificationInput) ([]ClassificationSuggestion, error)

type TypeChange struct {
	ID   string `json:"id"`
	Type string `json:"type"`
}

type TypeApplyResult struct {
	Revision string `json:"revision"`
	Items    []Item `json:"items"`
	Updated  []Item `json:"updated"`
}

var ErrCategory = errors.New("invalid lore category operation")

var builtinCategoryDisplay = map[string][2]string{
	"character": {"Character", "角色"},
	"location":  {"Location", "地点"},
	"faction":   {"Organization", "组织"},
	"item":      {"Item", "物品"},
	"world":     {"Worldbuilding", "世界设定"},
}

func DefaultCategories() []Category {
	return []Category{{ID: "character"}, {ID: "location"}, {ID: "faction"}, {ID: "item"}, {ID: "world"}}
}

// DefaultCategoryID chooses "world", or the first non-character category if removed.
func DefaultCategoryID(categories []Category) string {
	if HasCategory(categories, "world") {
		return "world"
	}
	for _, c := range categories {
		if c.ID != "character" {
			return c.ID
		}
	}
	return ""
}

func (c Category) DisplayName() string {
	if c.Name != "" {
		return c.Name
	}
	if pair, ok := builtinCategoryDisplay[c.ID]; ok {
		return pair[0]
	}
	return c.ID
}

func (s *Store) Categories() ([]Category, error) {
	collection, err := s.loadOrCreate()
	return collection.Categories, err
}

func HasCategory(categories []Category, id string) bool {
	return slices.ContainsFunc(categories, func(c Category) bool { return c.ID == id })
}

// CategoryNameConflict uses both localized default labels so import collision
// handling and interactive edits agree in either supported UI language.
func CategoryNameConflict(categories []Category, candidate Category) bool {
	for _, existing := range categories {
		for _, left := range categoryNames(existing) {
			for _, right := range categoryNames(candidate) {
				if strings.EqualFold(left, right) {
					return true
				}
			}
		}
	}
	return false
}

func categoryNames(c Category) []string {
	names := []string{c.DisplayName()}
	if c.Name == "" {
		if pair, ok := builtinCategoryDisplay[c.ID]; ok {
			names = append(names, pair[1])
		}
	}
	return names
}

func validateCategories(collection Collection) error {
	if len(collection.Categories) == 0 || len(collection.Categories) > 256 {
		return fmt.Errorf("%w: require between 1 and 256 categories", ErrCategory)
	}
	ids := map[string]bool{}
	for i, c := range collection.Categories {
		if c.ID == "" || normalizeLoreID(c.ID) != c.ID || len(c.ID) > 64 || ids[c.ID] || len(c.Name) > 128 || strings.TrimSpace(c.Name) != c.Name || strings.ContainsAny(c.Name, "\r\n\t") || (c.ID == "character" && c.Name != "") {
			return fmt.Errorf("%w: invalid category identity or name %q", ErrCategory, c.ID)
		}
		if c.Name == "" && !HasCategory(DefaultCategories(), c.ID) {
			return fmt.Errorf("%w: custom category requires a name", ErrCategory)
		}
		if CategoryNameConflict(collection.Categories[:i], c) {
			return fmt.Errorf("%w: duplicate category name", ErrCategory)
		}
		ids[c.ID] = true
	}
	if !ids["character"] {
		return fmt.Errorf("%w: character category is required", ErrCategory)
	}
	for _, item := range collection.Items {
		if !ids[item.Type] {
			return fmt.Errorf("%w: item %q references unknown category %q; read the category catalog before writing", ErrCategory, item.ID, item.Type)
		}
	}
	return nil
}

func (s *Store) MutateCategory(input CategoryMutation) ([]Category, error) {
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()
	collection, err := s.loadOrCreate()
	if err != nil {
		return nil, err
	}
	index := slices.IndexFunc(collection.Categories, func(c Category) bool { return c.ID == input.ID })
	name := strings.TrimSpace(input.Name)
	switch input.Op {
	case "create":
		if name == "" {
			return nil, fmt.Errorf("%w: name is required", ErrCategory)
		}
		input.ID = uuid.NewString()
		collection.Categories = append(collection.Categories, Category{ID: input.ID, Name: name})
	case "rename":
		if index < 0 || input.ID == "character" || name == "" {
			return nil, fmt.Errorf("%w: category cannot be renamed", ErrCategory)
		}
		collection.Categories[index].Name = name
	case "delete":
		if index < 0 || input.ID == "character" || input.DestinationID == "character" || input.DestinationID == input.ID || !HasCategory(collection.Categories, input.DestinationID) {
			return nil, fmt.Errorf("%w: choose an existing destination category", ErrCategory)
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		for i := range collection.Items {
			if collection.Items[i].Type == input.ID {
				collection.Items[i].Type = input.DestinationID
				collection.Items[i].TypeSource = TypeSourceManual
				collection.Items[i].UpdatedAt = now
			}
		}
		collection.Categories = slices.Delete(collection.Categories, index, index+1)
		delete(collection.IndexGuide.AutomaticDetails, automaticGroupKey(LoadModeAuto, input.ID))
		delete(collection.IndexGuide.AutomaticDetails, automaticGroupKey(LoadModeManual, input.ID))
		snapshot, err := revisionfile.Read(context.Background(), s.itemsPath())
		if err != nil {
			return nil, err
		}
		if err := s.backupCategorySnapshot("removal", snapshot); err != nil {
			return nil, err
		}
	case "move":
		if index < 0 || input.Index < 0 || input.Index >= len(collection.Categories) {
			return nil, fmt.Errorf("%w: invalid category position", ErrCategory)
		}
		category := collection.Categories[index]
		collection.Categories = slices.Insert(slices.Delete(collection.Categories, index, index+1), input.Index, category)
	default:
		return nil, fmt.Errorf("%w: unknown operation %q", ErrCategory, input.Op)
	}
	if err := s.save(collection); err != nil {
		return nil, err
	}
	slog.Info("[lore] category updated", "operation", input.Op, "category_id", input.ID, "destination_id", input.DestinationID)
	return collection.Categories, nil
}

// AllRevision includes disabled entries and derived type metadata.
func (s *Store) AllRevision() (string, error) {
	collection, err := s.loadOrCreate()
	if err != nil {
		return "", err
	}
	return loreAllRevision(collection.Items, collection.Categories), nil
}

// ApplyTypeChanges atomically updates type metadata after verifying preview revision.
func (s *Store) ApplyTypeChanges(expectedRevision string, changes []TypeChange) (TypeApplyResult, error) {
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()

	collection, err := s.loadOrCreate()
	if err != nil {
		return TypeApplyResult{}, err
	}
	if strings.TrimSpace(expectedRevision) == "" || strings.TrimSpace(expectedRevision) != loreAllRevision(collection.Items, collection.Categories) {
		return TypeApplyResult{}, ErrRevisionConflict
	}
	if len(changes) == 0 {
		return TypeApplyResult{}, fmt.Errorf("没有选中需要应用的分类")
	}
	byID := make(map[string]int, len(collection.Items))
	for i, item := range collection.Items {
		byID[item.ID] = i
	}
	seen := map[string]bool{}
	updated := make([]Item, 0, len(changes))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, change := range changes {
		id := normalizeLoreID(change.ID)
		if id == "" || seen[id] {
			return TypeApplyResult{}, fmt.Errorf("分类变更包含空或重复 ID: %s", change.ID)
		}
		seen[id] = true
		if !HasCategory(collection.Categories, change.Type) {
			return TypeApplyResult{}, fmt.Errorf("资料 %s 的分类无效: %s", id, change.Type)
		}
		idx, ok := byID[id]
		if !ok {
			return TypeApplyResult{}, fmt.Errorf("资料不存在: %s", id)
		}
		item := collection.Items[idx]
		item.Type = strings.TrimSpace(change.Type)
		item.TypeSource = TypeSourceManual
		item.UpdatedAt = now
		item = normalizeLoreItem(item)
		collection.Items[idx] = item
		updated = append(updated, item)
	}
	if err := s.save(collection); err != nil {
		return TypeApplyResult{}, err
	}
	items, err := s.ListAll()
	if err != nil {
		return TypeApplyResult{}, err
	}
	return TypeApplyResult{Revision: loreAllRevision(collection.Items, collection.Categories), Items: items, Updated: updated}, nil
}

func loreAllRevision(items []Item, categories []Category) string {
	normalized := normalizeLoreItems(slices.Clone(items))
	sort.Slice(normalized, func(i, j int) bool { return normalized[i].ID < normalized[j].ID })
	data, _ := json.Marshal(struct {
		Items      []Item
		Categories []Category
	}{normalized, categories})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:12])
}

type loreTypeSignal struct {
	Type     string
	Prefixes []string
	Pattern  *regexp.Regexp
}

var loreTypeSignals = []loreTypeSignal{
	{
		Type:     "character",
		Prefixes: []string{"角色", "人物", "npc", "character", "characterprofile", "人物详情", "详细人物", "人物详细", "角色详情", "详细角色", "角色档案", "人物档案", "角色设定", "人物设定", "人设"},
		Pattern:  regexp.MustCompile(`(?im)^\s*(?:#{1,4}\s*)?(?:角色|人物|npc|人物详情|详细人物|人物详细|角色详情|角色档案|人物档案|人设)(?:设定|资料|信息|详情|档案)?\s*[:：]`),
	},
	{
		Type:     "location",
		Prefixes: []string{"地点", "场景", "区域", "地理", "地图", "城镇", "城市", "建筑", "副本", "location", "place", "region", "map", "city"},
		Pattern:  regexp.MustCompile(`(?im)^\s*(?:#{1,4}\s*)?(?:地点|场景|区域|地理|地图|城镇|城市|建筑|副本)(?:设定|资料|信息|详情|档案)?\s*[:：]`),
	},
	{
		Type:     "faction",
		Prefixes: []string{"势力", "组织", "门派", "阵营", "宗门", "家族", "公会", "公司", "政权", "faction", "organization", "organisation", "guild", "clan"},
		Pattern:  regexp.MustCompile(`(?im)^\s*(?:#{1,4}\s*)?(?:势力|组织|门派|阵营|宗门|家族|公会|公司|政权)(?:设定|资料|信息|详情|档案)?\s*[:：]`),
	},
	{
		Type:     "world",
		Prefixes: []string{"规则", "机制", "法则", "系统", "能力体系", "力量体系", "魔法体系", "修炼体系", "rule", "rules", "mechanic", "mechanics", "system"},
		Pattern:  regexp.MustCompile(`(?im)^\s*(?:#{1,4}\s*)?(?:规则|机制|法则|系统|能力体系|力量体系|魔法体系|修炼体系)(?:设定|资料|信息|详情)?\s*[:：]`),
	},
	{
		Type:     "item",
		Prefixes: []string{"物品", "道具", "装备", "武器", "宝物", "法宝", "药剂", "材料", "item", "equipment", "weapon", "artifact"},
		Pattern:  regexp.MustCompile(`(?im)^\s*(?:#{1,4}\s*)?(?:物品|道具|装备|武器|宝物|法宝|药剂|材料)(?:设定|资料|信息|详情|档案)?\s*[:：]`),
	},
	{
		Type:     "world",
		Prefixes: []string{"世界", "世界观", "背景", "历史", "纪年", "种族", "文化", "社会", "时代", "world", "worldbuilding", "history", "culture"},
		Pattern:  regexp.MustCompile(`(?im)^\s*(?:#{1,4}\s*)?(?:世界|世界观|背景|历史|纪年|种族|文化|社会|时代)(?:设定|资料|信息|详情)?\s*[:：]`),
	},
}

// ClassifyItemHeuristic performs a deterministic name-first classification pass.
func ClassifyItemHeuristic(input ClassificationInput) ClassificationSuggestion {
	name := strings.Join(strings.Fields(strings.Trim(strings.ToLower(strings.TrimSpace(strings.TrimLeft(input.Name, "# "))), "【】[]（）()<>《》 ")), "")
	for _, signal := range loreTypeSignals {
		for _, prefix := range signal.Prefixes {
			if loreNameHasTypeSignal(name, prefix) {
				return ClassificationSuggestion{ID: input.ID, Type: signal.Type, Confidence: ClassificationConfidenceHigh, Reason: "名称包含明确类型信号：" + prefix}
			}
		}
	}
	probe := strings.Join([]string{
		input.Name, strings.Join(input.Tags, " "), strings.Join(input.Keywords, " "),
		input.BriefDescription, prefixRunes(input.Content, 600),
	}, "\n")
	for _, signal := range loreTypeSignals {
		if signal.Pattern.MatchString(probe) {
			return ClassificationSuggestion{ID: input.ID, Type: signal.Type, Confidence: ClassificationConfidenceMedium, Reason: "简介或正文标题包含类型信号"}
		}
	}
	return ClassificationSuggestion{ID: input.ID, Type: "world", Confidence: ClassificationConfidenceLow, Reason: "未发现稳定类型信号"}
}

func loreNameHasTypeSignal(name, signal string) bool {
	signal = strings.ToLower(strings.TrimSpace(signal))
	if name == "" || signal == "" {
		return false
	}
	if strings.HasPrefix(name, signal) || strings.HasSuffix(name, signal) {
		return true
	}
	for _, sep := range []string{":", "：", "-", "—", "_", "/", "·"} {
		if strings.Contains(name, sep+signal) || strings.Contains(name, signal+sep) {
			return true
		}
	}
	return false
}

func NormalizeClassificationMode(value string) string {
	if strings.EqualFold(strings.TrimSpace(value), ClassificationModeSemantic) {
		return ClassificationModeSemantic
	}
	return ClassificationModeHeuristic
}

func ValidClassificationType(value string) bool {
	value = strings.TrimSpace(value)
	return value != "" && normalizeLoreID(value) == value && len(value) <= 64
}
