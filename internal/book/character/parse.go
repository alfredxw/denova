// Package character imports third-party character cards into Denova's native
// lore and interactive-opening formats.
package character

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"denova/internal/assetstore"
	"denova/internal/book"
	"denova/internal/book/lore"
)

const (
	tavernCardCoverPath          = assetstore.CoverPath
	interactiveOpeningPresetPath = "setting/interactive-openings.json"
)

var (
	pngSignature        = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	cardRuntimeCleaners = []*regexp.Regexp{
		regexp.MustCompile(`(?s)<!--.*?-->`),
		regexp.MustCompile(`(?is)<(?:script|style)\b[^>]*>.*?</(?:script|style)>`),
		regexp.MustCompile(`(?is)<(?:UpdateVariable|JSONPatch|variables?|state|statusbar|initvar)\b[^>]*>.*?</(?:UpdateVariable|JSONPatch|variables?|state|statusbar|initvar)>`),
		regexp.MustCompile(`(?is)<(?:UpdateVariable|JSONPatch|StatusPlaceHolderImpl)\b[^>]*/>`),
		regexp.MustCompile(`(?s)<%.*?%>`),
		regexp.MustCompile(`(?is)<StatusPlaceHolderImpl\s*/?>`),
	}
	cardCodeFencePattern = regexp.MustCompile("(?is)```(?:json|javascript|js|typescript|ts|html|css)?\\s*.*?```")
	cardTagPattern       = regexp.MustCompile(`(?s)<[^>]+>`)
	cardGameTextPattern  = regexp.MustCompile(`(?is)<gametxt\b[^>]*>(.*?)</gametxt>`)
	cardOnlyTitlePattern = regexp.MustCompile(`^\s*(?:[【\[《].{1,80}[】\]》]|#{1,3}\s*.{1,80})\s*$`)
	cardRuntimeStripper  = strings.NewReplacer("<UpdateVariable>", "", "</UpdateVariable>", "", "<JSONPatch>", "", "</JSONPatch>", "")
	cardRuntimeMarkers   = []string{
		"mvu", "zod", "output format", "输出格式", "变量定义", "变量初始化",
		"状态栏", "statusbar", "regex", "正则", "<updatevariable", "<jsonpatch",
		"<statusplaceholderimpl", "tavern_helper", "xiaobaix", "创意工坊", "资源预载",
	}
)

type Service struct{ workspace string }

func NewService(workspace string) *Service { return &Service{workspace: workspace} }

type ImportResult struct {
	ProjectID            string                   `json:"project_id,omitempty"`
	Name                 string                   `json:"name"`
	TargetPath           string                   `json:"target_path"`
	EntryCount           int                      `json:"entry_count"`
	ItemCount            int                      `json:"item_count"`
	ItemIDs              []string                 `json:"item_ids"`
	CoverPath            string                   `json:"cover_path,omitempty"`
	OpeningPresetPath    string                   `json:"opening_preset_path,omitempty"`
	OpeningPresetCount   int                      `json:"opening_preset_count"`
	UserPlaceholderFound bool                     `json:"user_placeholder_found"`
	UserCharacterName    string                   `json:"user_character_name,omitempty"`
	Workspace            string                   `json:"workspace,omitempty"`
	BookMeta             *book.BookMeta           `json:"book_meta,omitempty"`
	Compatibility        CompatibilityReport      `json:"compatibility"`
	Message              string                   `json:"message"`
	ResidentLoreBytes    int                      `json:"resident_lore_bytes"`
	ClassificationMode   string                   `json:"classification_mode"`
	ClassificationCounts map[string]int           `json:"classification_counts"`
	UncertainTypeCount   int                      `json:"uncertain_type_count"`
	Overridden           []string                 `json:"overridden,omitempty"`
	Skipped              []string                 `json:"skipped,omitempty"`
	PendingOverrides     []ImportDuplicatePreview `json:"pending_overrides,omitempty"`
	ReviewPlanID         string                   `json:"review_plan_id,omitempty"`
	ReviewChanged        bool                     `json:"review_changed,omitempty"`
}

type ImportDuplicatePreview struct {
	Name            string `json:"name"`
	ExistingPreview string `json:"existing_preview"`
	IncomingPreview string `json:"incoming_preview"`
	Suggested       string `json:"suggested"`
	ExistingID      string `json:"existing_id"`
	ExistingVersion string `json:"existing_version"`
}

type Preview struct {
	Name                  string              `json:"name"`
	EntryCount            int                 `json:"entry_count"`
	Tags                  []string            `json:"tags"`
	OpeningPresetCount    int                 `json:"opening_preset_count"`
	UserPlaceholderFound  bool                `json:"user_placeholder_found"`
	WillImportCover       bool                `json:"will_import_cover"`
	Compatibility         CompatibilityReport `json:"compatibility"`
	EnabledEntryCount     int                 `json:"enabled_entry_count"`
	DisabledEntryCount    int                 `json:"disabled_entry_count"`
	ResidentEntryCount    int                 `json:"resident_entry_count"`
	ResidentEntryBytes    int                 `json:"resident_entry_bytes"`
	ResidentLoreBytes     int                 `json:"resident_lore_bytes"`
	AutoEntryCount        int                 `json:"auto_entry_count"`
	RemovedRuntimeCount   int                 `json:"removed_runtime_entry_count"`
	SanitizedMixedCount   int                 `json:"sanitized_mixed_entry_count"`
	OpeningTruncatedCount int                 `json:"opening_truncated_count"`
	ResidentLoreWarning   bool                `json:"resident_lore_warning"`
	ResidentLoreWarningKB int                 `json:"resident_lore_warning_threshold_kb"`
	ClassificationMode    string              `json:"classification_mode"`
	ClassificationCounts  map[string]int      `json:"classification_counts"`
	UncertainTypeCount    int                 `json:"uncertain_type_count"`
}

type CompatibilityReport struct {
	Capabilities        []string `json:"capabilities"`
	SanitizedRuntime    []string `json:"sanitized_runtime"`
	DiscardedExtensions []string `json:"discarded_extensions"`
	Warnings            []string `json:"warnings"`
	IgnoredLoadingRules bool     `json:"ignored_loading_rules"`
}

type ImportOptions struct {
	UserCharacterName  string
	ClassificationMode string
	ClassifyLore       lore.SemanticClassifier
}

type tavernCardData struct {
	Name                    string               `json:"name"`
	Description             string               `json:"description"`
	Personality             string               `json:"personality"`
	Scenario                string               `json:"scenario"`
	FirstMes                string               `json:"first_mes"`
	MesExample              string               `json:"mes_example"`
	CreatorNotes            string               `json:"creator_notes"`
	SystemPrompt            string               `json:"system_prompt"`
	PostHistoryInstructions string               `json:"post_history_instructions"`
	Creator                 string               `json:"creator"`
	CharacterVersion        string               `json:"character_version"`
	Extensions              map[string]any       `json:"extensions"`
	Tags                    []string             `json:"tags"`
	AlternateGreetings      []string             `json:"alternate_greetings"`
	CharacterBook           *tavernCharacterBook `json:"character_book"`
}

type tavernCharacterBook struct {
	Name    string            `json:"name"`
	Entries []tavernBookEntry `json:"entries"`
}

type tavernBookEntry struct {
	ID                  int      `json:"id"`
	Keys                []string `json:"keys"`
	SecondaryKeys       []string `json:"secondary_keys"`
	Comment             string   `json:"comment"`
	Content             string   `json:"content"`
	Constant            bool     `json:"constant"`
	Selective           bool     `json:"selective"`
	Enabled             *bool    `json:"enabled"`
	Position            any      `json:"position"`
	InsertionOrder      int      `json:"insertion_order"`
	SelectiveLogic      any      `json:"selectiveLogic"`
	Probability         any      `json:"probability"`
	UseProbability      bool     `json:"useProbability"`
	Group               string   `json:"group"`
	Depth               any      `json:"depth"`
	Role                any      `json:"role"`
	PreventRecursion    bool     `json:"preventRecursion"`
	DelayUntilRecursion bool     `json:"delayUntilRecursion"`
	Sticky              any      `json:"sticky"`
	Cooldown            any      `json:"cooldown"`
	Vectorized          any      `json:"vectorized"`
}

type normalizedTavernCard struct {
	tavernCardData
	CreatorComment            string
	Warnings                  []string
	IsPNG, HasUserPlaceholder bool
}

type sanitizedTavernEntry struct {
	Content               string
	Removed, MixedCleaned bool
}

func (c normalizedTavernCard) entryCount() int {
	if c.CharacterBook == nil {
		return 0
	}
	return len(c.CharacterBook.Entries)
}

func parseTavernCharacterCard(filename string, data []byte) (normalizedTavernCard, error) {
	if len(data) == 0 {
		return normalizedTavernCard{}, errors.New("角色卡文件为空")
	}
	var rawJSON []byte
	var warnings []string
	ext := strings.ToLower(filepath.Ext(filename))
	isPNG := bytes.HasPrefix(data, pngSignature) || ext == ".png"
	switch {
	case isPNG:
		var err error
		if rawJSON, warnings, err = extractTavernPayloadFromPNG(data); err != nil {
			return normalizedTavernCard{}, err
		}
	case ext == ".json" || bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")):
		rawJSON = bytes.TrimSpace(data)
	default:
		return normalizedTavernCard{}, errors.New("仅支持导入 PNG 或 JSON 格式的酒馆角色卡")
	}
	var raw struct {
		tavernCardData
		CreatorComment string          `json:"creatorcomment"`
		Data           *tavernCardData `json:"data"`
	}
	if err := json.Unmarshal(rawJSON, &raw); err != nil {
		return normalizedTavernCard{}, fmt.Errorf("解析角色卡 JSON 失败: %w", err)
	}
	card := normalizedTavernCard{tavernCardData: raw.tavernCardData, CreatorComment: raw.CreatorComment, IsPNG: isPNG, Warnings: warnings}
	if d := raw.Data; d != nil {
		for _, pair := range [][2]*string{
			{&card.Name, &d.Name}, {&card.Description, &d.Description}, {&card.Personality, &d.Personality},
			{&card.Scenario, &d.Scenario}, {&card.FirstMes, &d.FirstMes}, {&card.MesExample, &d.MesExample},
			{&card.CreatorNotes, &d.CreatorNotes}, {&card.SystemPrompt, &d.SystemPrompt},
			{&card.PostHistoryInstructions, &d.PostHistoryInstructions},
		} {
			*pair[0] = firstNonEmpty(*pair[1], *pair[0])
		}
		card.Creator, card.CharacterVersion = strings.TrimSpace(d.Creator), strings.TrimSpace(d.CharacterVersion)
		if len(d.Extensions) > 0 {
			card.Extensions = d.Extensions
		}
		if len(d.Tags) > 0 {
			card.Tags = d.Tags
		}
		if len(d.AlternateGreetings) > 0 {
			card.AlternateGreetings = d.AlternateGreetings
		}
		if d.CharacterBook != nil {
			card.CharacterBook = d.CharacterBook
		}
	}
	if card.Name = strings.TrimSpace(card.Name); card.Name == "" {
		return normalizedTavernCard{}, errors.New("角色卡缺少 name 字段")
	}
	card.HasUserPlaceholder = tavernCardContainsUserPlaceholder(card)
	return card, nil
}

func extractTavernPayloadFromPNG(data []byte) ([]byte, []string, error) {
	if !bytes.HasPrefix(data, pngSignature) {
		return nil, nil, errors.New("不是有效的 PNG 文件")
	}
	encoded := map[string]string{}
	for offset := len(pngSignature); offset+12 <= len(data); {
		length := int(binary.BigEndian.Uint32(data[offset : offset+4]))
		chunkType := string(data[offset+4 : offset+8])
		offset += 8
		if length < 0 || offset+length+4 > len(data) {
			return nil, nil, errors.New("PNG 数据块长度不合法")
		}
		chunkData := data[offset : offset+length]
		offset += length + 4
		if chunkType == "IEND" {
			break
		}
		kw, text, err := parsePNGTextChunk(chunkType, chunkData)
		if err != nil {
			return nil, nil, err
		}
		if kw == "chara" || kw == "ccv3" {
			encoded[kw] = text
		}
	}
	if text, ok := encoded["ccv3"]; ok {
		payload, err := decodeTavernTextPayload(text)
		if err != nil {
			return nil, nil, fmt.Errorf("解析 PNG 角色卡 ccv3 元数据失败: %w", err)
		}
		var warnings []string
		if legacyText, exists := encoded["chara"]; exists {
			if legacy, legacyErr := decodeTavernTextPayload(legacyText); legacyErr != nil || !jsonPayloadEqual(payload, legacy) {
				warnings = append(warnings, "ccv3_conflict")
			}
		}
		return payload, warnings, nil
	}
	if text, ok := encoded["chara"]; ok {
		payload, err := decodeTavernTextPayload(text)
		if err != nil {
			return nil, nil, fmt.Errorf("解析 PNG 角色卡 chara 元数据失败: %w", err)
		}
		return payload, nil, nil
	}
	return nil, nil, errors.New("PNG 中未找到酒馆角色卡 ccv3 或 chara 元数据")
}

func parsePNGTextChunk(chunkType string, data []byte) (string, string, error) {
	idx := bytes.IndexByte(data, 0)
	if idx <= 0 {
		return "", "", nil
	}
	kw := string(data[:idx])
	switch chunkType {
	case "tEXt":
		return kw, string(data[idx+1:]), nil
	case "zTXt":
		if idx+2 > len(data) {
			return "", "", nil
		}
		if data[idx+1] != 0 {
			return "", "", errors.New("PNG zTXt 使用了不支持的压缩方法")
		}
		text, err := inflateZlib(data[idx+2:])
		return kw, text, err
	case "iTXt":
		if idx+3 > len(data) {
			return "", "", nil
		}
		if data[idx+2] != 0 {
			return "", "", errors.New("PNG iTXt 使用了不支持的压缩方法")
		}
		rest := data[idx+3:]
		for range 2 {
			sep := bytes.IndexByte(rest, 0)
			if sep < 0 {
				return "", "", nil
			}
			rest = rest[sep+1:]
		}
		if data[idx+1] == 1 {
			text, err := inflateZlib(rest)
			return kw, text, err
		}
		return kw, string(rest), nil
	default:
		return "", "", nil
	}
}

func inflateZlib(data []byte) (string, error) {
	r, err := zlib.NewReader(bytes.NewReader(data))
	if err != nil {
		return "", fmt.Errorf("解压 PNG 文本块失败: %w", err)
	}
	defer r.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		return "", fmt.Errorf("读取 PNG 文本块失败: %w", err)
	}
	return string(out), nil
}

func jsonPayloadEqual(left, right []byte) bool {
	var a, b any
	if json.Unmarshal(left, &a) == nil && json.Unmarshal(right, &b) == nil {
		l, _ := json.Marshal(a)
		r, _ := json.Marshal(b)
		return bytes.Equal(l, r)
	}
	return bytes.Equal(bytes.TrimSpace(left), bytes.TrimSpace(right))
}

func decodeTavernTextPayload(text string) ([]byte, error) {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "{") {
		return []byte(trimmed), nil
	}
	compacted := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, trimmed)
	var lastErr error
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if decoded, err := enc.DecodeString(compacted); err == nil {
			return bytes.TrimSpace(decoded), nil
		} else {
			lastErr = err
		}
	}
	return nil, lastErr
}

func sanitizeTavernBookEntry(entry tavernBookEntry) sanitizedTavernEntry {
	original := normalizeCardText(entry.Content)
	if original == "" {
		return sanitizedTavernEntry{Removed: true}
	}
	cleaned := sanitizeTavernNaturalLanguage(original)
	changed := cleaned != original
	if cleaned == "" || isPureTavernRuntimeEntry(entry, cleaned) {
		return sanitizedTavernEntry{Removed: true, MixedCleaned: changed}
	}
	return sanitizedTavernEntry{Content: cleaned, MixedCleaned: changed}
}

func sanitizeTavernRuntimeProneField(value string) string {
	comment := value
	if runes := []rune(value); len(runes) > 120 {
		comment = string(runes[:120])
	}
	if s := sanitizeTavernBookEntry(tavernBookEntry{Comment: comment, Content: value}); !s.Removed {
		return s.Content
	}
	return ""
}

func sanitizeTavernNaturalLanguage(value string) string {
	value = normalizeCardText(value)
	for _, re := range cardRuntimeCleaners {
		value = re.ReplaceAllString(value, "")
	}
	return compactCardBlankLines(cardRuntimeStripper.Replace(value))
}

func isPureTavernRuntimeEntry(entry tavernBookEntry, cleaned string) bool {
	title, original := strings.ToLower(strings.TrimSpace(entry.Comment)), strings.ToLower(entry.Content)
	titleMarked := false
	for _, marker := range cardRuntimeMarkers {
		if strings.Contains(title, marker) {
			titleMarked = true
			break
		}
	}
	runtimeBody := strings.Contains(original, "<updatevariable") || strings.Contains(original, "<jsonpatch") || strings.Contains(original, "<statusplaceholderimpl")
	if !titleMarked && !runtimeBody {
		return false
	}
	withoutTags := strings.TrimSpace(cardTagPattern.ReplaceAllString(cardCodeFencePattern.ReplaceAllString(cleaned, ""), ""))
	return withoutTags == "" || (titleMarked && utf8.RuneCountInString(withoutTags) < 80)
}

func compactCardBlankLines(value string) string {
	lines := strings.Split(normalizeCardText(value), "\n")
	out, blank := make([]string, 0, len(lines)), false
	for _, line := range lines {
		if line = strings.TrimRight(line, " \t"); strings.TrimSpace(line) == "" {
			if !blank && len(out) > 0 {
				blank, out = true, append(out, "")
			}
			continue
		}
		blank, out = false, append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func sanitizeTavernOpening(value string) (string, bool) {
	original := normalizeCardText(value)
	lower := strings.ToLower(original)
	if original == "" || strings.Contains(lower, "<customized") {
		return "", false
	}
	if matches := cardGameTextPattern.FindStringSubmatch(original); len(matches) > 1 {
		original = matches[1]
	} else if strings.Contains(lower, "<!doctype") || strings.Contains(lower, "<html") || strings.Contains(lower, "<script") || strings.Contains(lower, "<style") {
		return "", false
	}
	cleaned := compactCardBlankLines(cardTagPattern.ReplaceAllString(sanitizeTavernNaturalLanguage(original), "\n"))
	if cleaned == "" || cardOnlyTitlePattern.MatchString(cleaned) {
		return "", false
	}
	if runes := []rune(cleaned); len(runes) > 4000 {
		return string(runes[:4000]), true
	}
	return cleaned, false
}

func tavernCardContainsUserPlaceholder(card normalizedTavernCard) bool {
	has := func(parts ...string) bool {
		return strings.Contains(strings.ToLower(strings.Join(parts, "\n")), "{{user}}")
	}
	if has(card.Name, card.Description, card.Personality, card.Scenario, card.FirstMes, card.MesExample,
		card.CreatorNotes, card.CreatorComment, card.SystemPrompt, card.PostHistoryInstructions,
		card.Creator, card.CharacterVersion, strings.Join(card.Tags, "\n"), strings.Join(card.AlternateGreetings, "\n")) {
		return true
	}
	if card.CharacterBook != nil {
		for _, e := range card.CharacterBook.Entries {
			if has(e.Comment, e.Content, strings.Join(e.Keys, "\n"), strings.Join(e.SecondaryKeys, "\n")) {
				return true
			}
		}
	}
	return false
}

func tavernCardCompatibility(card normalizedTavernCard) CompatibilityReport {
	report := CompatibilityReport{Capabilities: []string{"character_lore"}, Warnings: append([]string(nil), card.Warnings...)}
	if card.CharacterBook != nil {
		for _, e := range card.CharacterBook.Entries {
			if e.Selective || e.Position != nil || e.InsertionOrder != 0 || len(e.SecondaryKeys) > 0 ||
				e.SelectiveLogic != nil || e.Probability != nil || e.UseProbability || strings.TrimSpace(e.Group) != "" ||
				e.Depth != nil || e.Role != nil || e.PreventRecursion || e.DelayUntilRecursion || e.Sticky != nil ||
				e.Cooldown != nil || e.Vectorized != nil {
				report.IgnoredLoadingRules = true
			}
			sanitized := sanitizeTavernBookEntry(e)
			if sanitized.Removed || sanitized.MixedCleaned {
				report.SanitizedRuntime = dedupeTrimmed(report.SanitizedRuntime, "worldbook_runtime")
			}
			if sanitized.Removed {
				continue
			}
			capName := "on_demand_lore"
			if e.Constant {
				capName = "resident_lore"
			}
			report.Capabilities = dedupeTrimmed(report.Capabilities, capName)
			if e.Enabled != nil && !*e.Enabled {
				report.Capabilities = dedupeTrimmed(report.Capabilities, "disabled_lore")
			}
		}
	}
	if len(tavernCardOpeningPresets(card)) > 0 {
		report.Capabilities = dedupeTrimmed(report.Capabilities, "narrative_openings")
	}
	if card.IsPNG {
		report.Capabilities = dedupeTrimmed(report.Capabilities, "cover")
	}
	if card.HasUserPlaceholder {
		report.Capabilities = dedupeTrimmed(report.Capabilities, "player_character")
	}
	for key := range card.Extensions {
		lower, summary := strings.ToLower(key), "unknown"
		switch {
		case strings.Contains(lower, "regex"):
			summary = "regex"
		case strings.Contains(lower, "mvu") || strings.Contains(lower, "zod"):
			summary = "mvu"
		case strings.Contains(lower, "helper"):
			summary = "helper"
		case strings.Contains(lower, "xiaobaix"):
			summary = "workshop"
		}
		report.DiscardedExtensions = dedupeTrimmed(report.DiscardedExtensions, summary)
	}
	sort.Strings(report.DiscardedExtensions)
	return report
}

func dedupeTrimmed(existing []string, values ...string) []string {
	seen := make(map[string]bool, len(existing)+len(values))
	out := make([]string, 0, len(existing)+len(values))
	for _, v := range existing {
		seen[v] = true
		out = append(out, v)
	}
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func normalizeCardText(text string) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"))
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}
