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

type Category struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

type CategoryMutation struct {
	Op            string `json:"op"`
	ID            string `json:"id,omitempty"`
	Name          string `json:"name,omitempty"`
	DestinationID string `json:"destination_id,omitempty"`
	Index         int    `json:"index,omitempty"`
}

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

var (
	ErrCategory            = errors.New("invalid lore category operation")
	builtinCategoryDisplay = map[string][2]string{
		"character": {"Character", "角色"},
		"location":  {"Location", "地点"},
		"faction":   {"Organization", "组织"},
		"item":      {"Item", "物品"},
		"world":     {"Worldbuilding", "世界设定"},
	}
)

func DefaultCategories() []Category {
	return []Category{{ID: "character"}, {ID: "location"}, {ID: "faction"}, {ID: "item"}, {ID: "world"}}
}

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
	c, err := s.loadOrCreate()
	return c.Categories, err
}

func HasCategory(categories []Category, id string) bool {
	return slices.ContainsFunc(categories, func(c Category) bool { return c.ID == id })
}

func CategoryNameConflict(categories []Category, candidate Category) bool {
	names := func(c Category) []string {
		if c.Name == "" {
			if pair, ok := builtinCategoryDisplay[c.ID]; ok {
				return pair[:]
			}
		}
		return []string{c.DisplayName()}
	}
	for _, existing := range categories {
		for _, left := range names(existing) {
			for _, right := range names(candidate) {
				if strings.EqualFold(left, right) {
					return true
				}
			}
		}
	}
	return false
}

func validateCategories(c Collection) error {
	if len(c.Categories) == 0 || len(c.Categories) > 256 {
		return fmt.Errorf("%w: require between 1 and 256 categories", ErrCategory)
	}
	ids := map[string]bool{}
	for i, cat := range c.Categories {
		if cat.ID == "" || normalizeLoreID(cat.ID) != cat.ID || len(cat.ID) > 64 || ids[cat.ID] || len(cat.Name) > 128 || strings.TrimSpace(cat.Name) != cat.Name || strings.ContainsAny(cat.Name, "\r\n\t") || (cat.ID == "character" && cat.Name != "") {
			return fmt.Errorf("%w: invalid category identity or name %q", ErrCategory, cat.ID)
		}
		if cat.Name == "" && !HasCategory(DefaultCategories(), cat.ID) {
			return fmt.Errorf("%w: custom category requires a name", ErrCategory)
		}
		if CategoryNameConflict(c.Categories[:i], cat) {
			return fmt.Errorf("%w: duplicate category name", ErrCategory)
		}
		ids[cat.ID] = true
	}
	if !ids["character"] {
		return fmt.Errorf("%w: character category is required", ErrCategory)
	}
	for _, it := range c.Items {
		if !ids[it.Type] {
			return fmt.Errorf("%w: item %q references unknown category %q; read the category catalog before writing", ErrCategory, it.ID, it.Type)
		}
	}
	return nil
}

func (s *Store) MutateCategory(input CategoryMutation) ([]Category, error) {
	c, err := s.mutate(func(col *Collection) error {
		index := slices.IndexFunc(col.Categories, func(cat Category) bool { return cat.ID == input.ID })
		name := strings.TrimSpace(input.Name)
		switch input.Op {
		case "create":
			if name == "" {
				return fmt.Errorf("%w: name is required", ErrCategory)
			}
			input.ID = uuid.NewString()
			col.Categories = append(col.Categories, Category{ID: input.ID, Name: name})
		case "rename":
			if index < 0 || input.ID == "character" || name == "" {
				return fmt.Errorf("%w: category cannot be renamed", ErrCategory)
			}
			col.Categories[index].Name = name
		case "delete":
			if index < 0 || input.ID == "character" || input.DestinationID == "character" || input.DestinationID == input.ID || !HasCategory(col.Categories, input.DestinationID) {
				return fmt.Errorf("%w: choose an existing destination category", ErrCategory)
			}
			now := time.Now().UTC().Format(time.RFC3339Nano)
			for i := range col.Items {
				if col.Items[i].Type == input.ID {
					col.Items[i].Type, col.Items[i].TypeSource, col.Items[i].UpdatedAt = input.DestinationID, TypeSourceManual, now
				}
			}
			col.Categories = slices.Delete(col.Categories, index, index+1)
			delete(col.IndexGuide.AutomaticDetails, automaticGroupKey(LoadModeAuto, input.ID))
			delete(col.IndexGuide.AutomaticDetails, automaticGroupKey(LoadModeManual, input.ID))
			snap, err := revisionfile.Read(context.Background(), s.itemsPath())
			if err != nil {
				return err
			}
			return s.backupCategorySnapshot("removal", snap)
		case "move":
			if index < 0 || input.Index < 0 || input.Index >= len(col.Categories) {
				return fmt.Errorf("%w: invalid category position", ErrCategory)
			}
			cat := col.Categories[index]
			col.Categories = slices.Insert(slices.Delete(col.Categories, index, index+1), input.Index, cat)
		default:
			return fmt.Errorf("%w: unknown operation %q", ErrCategory, input.Op)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slog.Info("[lore] category updated", "operation", input.Op, "category_id", input.ID, "destination_id", input.DestinationID)
	return c.Categories, nil
}

func (s *Store) AllRevision() (string, error) {
	c, err := s.loadOrCreate()
	if err != nil {
		return "", err
	}
	return loreAllRevision(c.Items, c.Categories), nil
}

func (s *Store) ApplyTypeChanges(expectedRevision string, changes []TypeChange) (TypeApplyResult, error) {
	var updated []Item
	c, err := s.mutate(func(col *Collection) error {
		if strings.TrimSpace(expectedRevision) == "" || strings.TrimSpace(expectedRevision) != loreAllRevision(col.Items, col.Categories) {
			return ErrRevisionConflict
		}
		if len(changes) == 0 {
			return fmt.Errorf("没有选中需要应用的分类")
		}
		byID := make(map[string]int, len(col.Items))
		for i, it := range col.Items {
			byID[it.ID] = i
		}
		seen, now := map[string]bool{}, time.Now().UTC().Format(time.RFC3339Nano)
		for _, ch := range changes {
			id := normalizeLoreID(ch.ID)
			if id == "" || seen[id] {
				return fmt.Errorf("分类变更包含空或重复 ID: %s", ch.ID)
			}
			seen[id] = true
			if !HasCategory(col.Categories, ch.Type) {
				return fmt.Errorf("资料 %s 的分类无效: %s", id, ch.Type)
			}
			idx, ok := byID[id]
			if !ok {
				return fmt.Errorf("资料不存在: %s", id)
			}
			it := col.Items[idx]
			it.Type, it.TypeSource, it.UpdatedAt = strings.TrimSpace(ch.Type), TypeSourceManual, now
			it = normalizeLoreItem(it)
			col.Items[idx] = it
			updated = append(updated, it)
		}
		return nil
	})
	if err != nil {
		return TypeApplyResult{}, err
	}
	items, err := s.ListAll()
	return TypeApplyResult{Revision: loreAllRevision(c.Items, c.Categories), Items: items, Updated: updated}, err
}

func loreAllRevision(items []Item, categories []Category) string {
	norm := normalizeLoreItems(slices.Clone(items))
	sort.Slice(norm, func(i, j int) bool { return norm[i].ID < norm[j].ID })
	data, _ := json.Marshal(struct {
		Items      []Item
		Categories []Category
	}{norm, categories})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:12])
}

var loreTypeSignals = []struct {
	Type     string
	Prefixes []string
	Pattern  *regexp.Regexp
}{
	{"character", []string{"角色", "人物", "npc", "character", "characterprofile", "人物详情", "详细人物", "人物详细", "角色详情", "详细角色", "角色档案", "人物档案", "角色设定", "人物设定", "人设"}, regexp.MustCompile(`(?im)^\s*(?:#{1,4}\s*)?(?:角色|人物|npc|人物详情|详细人物|人物详细|角色详情|角色档案|人物档案|人设)(?:设定|资料|信息|详情|档案)?\s*[:：]`)},
	{"location", []string{"地点", "场景", "区域", "地理", "地图", "城镇", "城市", "建筑", "副本", "location", "place", "region", "map", "city"}, regexp.MustCompile(`(?im)^\s*(?:#{1,4}\s*)?(?:地点|场景|区域|地理|地图|城镇|城市|建筑|副本)(?:设定|资料|信息|详情|档案)?\s*[:：]`)},
	{"faction", []string{"势力", "组织", "门派", "阵营", "宗门", "家族", "公会", "公司", "政权", "faction", "organization", "organisation", "guild", "clan"}, regexp.MustCompile(`(?im)^\s*(?:#{1,4}\s*)?(?:势力|组织|门派|阵营|宗门|家族|公会|公司|政权)(?:设定|资料|信息|详情|档案)?\s*[:：]`)},
	{"world", []string{"规则", "机制", "法则", "系统", "能力体系", "力量体系", "魔法体系", "修炼体系", "rule", "rules", "mechanic", "mechanics", "system"}, regexp.MustCompile(`(?im)^\s*(?:#{1,4}\s*)?(?:规则|机制|法则|系统|能力体系|力量体系|魔法体系|修炼体系)(?:设定|资料|信息|详情)?\s*[:：]`)},
	{"item", []string{"物品", "道具", "装备", "武器", "宝物", "法宝", "药剂", "材料", "item", "equipment", "weapon", "artifact"}, regexp.MustCompile(`(?im)^\s*(?:#{1,4}\s*)?(?:物品|道具|装备|武器|宝物|法宝|药剂|材料)(?:设定|资料|信息|详情|档案)?\s*[:：]`)},
	{"world", []string{"世界", "世界观", "背景", "历史", "纪年", "种族", "文化", "社会", "时代", "world", "worldbuilding", "history", "culture"}, regexp.MustCompile(`(?im)^\s*(?:#{1,4}\s*)?(?:世界|世界观|背景|历史|纪年|种族|文化|社会|时代)(?:设定|资料|信息|详情)?\s*[:：]`)},
}

func ClassifyItemHeuristic(input ClassificationInput) ClassificationSuggestion {
	name := strings.Join(strings.Fields(strings.Trim(strings.ToLower(strings.TrimSpace(strings.TrimLeft(input.Name, "# "))), "【】[]（）()<>《》 ")), "")
	for _, sig := range loreTypeSignals {
		for _, p := range sig.Prefixes {
			if name != "" && (strings.HasPrefix(name, p) || strings.HasSuffix(name, p) || slices.ContainsFunc([]string{":", "：", "-", "—", "_", "/", "·"}, func(sep string) bool {
				return strings.Contains(name, sep+p) || strings.Contains(name, p+sep)
			})) {
				return ClassificationSuggestion{ID: input.ID, Type: sig.Type, Confidence: ClassificationConfidenceHigh, Reason: "名称包含明确类型信号：" + p}
			}
		}
	}
	content := input.Content
	if r := []rune(content); len(r) > 600 {
		content = string(r[:600])
	}
	probe := strings.Join([]string{input.Name, strings.Join(input.Tags, " "), strings.Join(input.Keywords, " "), input.BriefDescription, content}, "\n")
	for _, sig := range loreTypeSignals {
		if sig.Pattern.MatchString(probe) {
			return ClassificationSuggestion{ID: input.ID, Type: sig.Type, Confidence: ClassificationConfidenceMedium, Reason: "简介或正文标题包含类型信号"}
		}
	}
	return ClassificationSuggestion{ID: input.ID, Type: "world", Confidence: ClassificationConfidenceLow, Reason: "未发现稳定类型信号"}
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
