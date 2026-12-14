package character

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"denova/internal/book"
	"denova/internal/book/lore"
)

const (
	semanticLoreClassificationMaxBytes  = 256 * 1024
	semanticLoreClassificationBodyBytes = 8 * 1024
)

type tavernImportStats struct {
	EnabledEntryCount, DisabledEntryCount, ResidentEntryCount int
	ResidentEntryBytes, ResidentLoreBytes, AutoEntryCount     int
	RemovedRuntimeCount, SanitizedMixedCount                  int
	Warnings                                                  []string
	ClassificationMode                                        string
	ClassificationCounts                                      map[string]int
	UncertainTypeCount                                        int
	UncertainOpIndexes                                        []int
}

type openingPresetFile struct {
	Version int             `json:"version"`
	Presets []openingPreset `json:"presets"`
}

type openingPreset struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Content string `json:"content"`
}

type characterCardFileSnapshot struct {
	path    string
	data    []byte
	existed bool
}

func (s *Service) ImportTavernCard(filename string, data []byte, opts ...ImportOptions) (ImportResult, error) {
	card, err := parseTavernCharacterCard(filename, data)
	if err != nil {
		return ImportResult{}, err
	}
	var options ImportOptions
	for _, opt := range opts {
		options.UserCharacterName = firstNonEmpty(opt.UserCharacterName, options.UserCharacterName)
		options.ClassificationMode = firstNonEmpty(opt.ClassificationMode, options.ClassificationMode)
		if opt.ClassifyLore != nil {
			options.ClassifyLore = opt.ClassifyLore
		}
	}
	options.ClassificationMode = lore.NormalizeClassificationMode(options.ClassificationMode)

	loreStore := lore.NewStore(s.workspace)
	existingItems, err := loreStore.ListAll()
	if err != nil {
		return ImportResult{}, err
	}
	ops, stats := buildTavernCardLoreOperations(card, filename, options.UserCharacterName, lore.NewNameAllocator(existingItems))
	stats.ClassificationMode = options.ClassificationMode
	if stats.ClassificationMode == lore.ClassificationModeSemantic && options.ClassifyLore != nil {
		if err := applySemanticTavernLoreClassification(ops, &stats, options.ClassifyLore); err != nil {
			stats.Warnings = append(stats.Warnings, "语义资料分类失败，已保留名称优先的本地分类结果："+err.Error())
		}
	}
	categories, err := loreStore.Categories()
	if err != nil {
		return ImportResult{}, err
	}
	for i := range ops {
		if !lore.HasCategory(categories, ops[i].Item.Type) {
			ops[i].Item.Type, ops[i].Item.TypeSource = lore.DefaultCategoryID(categories), lore.TypeSourceHeuristic
		}
	}
	stats.ClassificationCounts = tavernWorldbookTypeCounts(ops)

	snapshots, err := snapshotCharacterCardImportFiles(s.workspace)
	if err != nil {
		return ImportResult{}, err
	}
	rollback := func(cause error) (ImportResult, error) {
		if rbErr := restoreCharacterCardImportFiles(snapshots); rbErr != nil {
			return ImportResult{}, fmt.Errorf("%w；回滚导入文件失败: %v", cause, rbErr)
		}
		return ImportResult{}, cause
	}
	coverPath, err := s.importTavernCardCover(card, data)
	if err != nil {
		return rollback(err)
	}
	openingCount, err := s.importTavernCardOpeningPresets(card)
	if err != nil {
		return rollback(err)
	}
	applyResult, err := loreStore.ApplyOperations(fmt.Sprintf("导入酒馆角色卡「%s」", card.Name), ops)
	if err != nil {
		return rollback(err)
	}
	if card.IsPNG {
		if _, err := loreStore.SaveMaterial(context.Background(), applyResult.Created[0].ID, lore.MaterialFile{
			Filename: filename, Data: data, Source: lore.AssetSource{Kind: "upload"},
			Entry: lore.MaterialEntry{Name: card.Name}, Cover: lore.CoverIfMissing,
		}); err != nil {
			return rollback(err)
		}
	}
	itemIDs := make([]string, len(applyResult.Created))
	for i, item := range applyResult.Created {
		itemIDs[i] = item.ID
	}
	openingPath, userName := "", ""
	if openingCount > 0 {
		openingPath = interactiveOpeningPresetPath
	}
	if card.HasUserPlaceholder {
		userName = firstNonEmpty(options.UserCharacterName, "玩家角色")
	}
	result := ImportResult{
		Name: card.Name, TargetPath: lore.ItemsRelativePath, EntryCount: card.entryCount(),
		ItemCount: len(itemIDs), ItemIDs: itemIDs, CoverPath: coverPath, OpeningPresetPath: openingPath,
		OpeningPresetCount: openingCount, UserPlaceholderFound: card.HasUserPlaceholder, UserCharacterName: userName,
		Compatibility: tavernCardCompatibility(card), Message: fmt.Sprintf("已导入酒馆角色卡「%s」到互动资料库", card.Name),
		ResidentLoreBytes: stats.ResidentLoreBytes, ClassificationMode: stats.ClassificationMode,
		ClassificationCounts: maps.Clone(stats.ClassificationCounts), UncertainTypeCount: stats.UncertainTypeCount,
	}
	result.Compatibility.Warnings = append(result.Compatibility.Warnings, stats.Warnings...)
	return result, nil
}

func PreviewTavernCard(filename string, data []byte) (Preview, error) {
	card, err := parseTavernCharacterCard(filename, data)
	if err != nil {
		return Preview{}, err
	}
	_, stats := buildTavernCardLoreOperations(card, filename, "玩家角色", lore.NewNameAllocator(nil))
	truncated := 0
	for _, value := range append([]string{card.FirstMes}, card.AlternateGreetings...) {
		if text, ok := sanitizeTavernOpening(value); text != "" && ok {
			truncated++
		}
	}
	return Preview{
		Name: card.Name, EntryCount: card.entryCount(), Tags: dedupeTrimmed(nil, card.Tags...),
		OpeningPresetCount: len(tavernCardOpeningPresets(card)), UserPlaceholderFound: card.HasUserPlaceholder,
		WillImportCover: card.IsPNG, Compatibility: tavernCardCompatibility(card),
		EnabledEntryCount: stats.EnabledEntryCount, DisabledEntryCount: stats.DisabledEntryCount,
		ResidentEntryCount: stats.ResidentEntryCount, ResidentEntryBytes: stats.ResidentEntryBytes,
		ResidentLoreBytes: stats.ResidentLoreBytes, AutoEntryCount: stats.AutoEntryCount,
		RemovedRuntimeCount: stats.RemovedRuntimeCount, SanitizedMixedCount: stats.SanitizedMixedCount,
		OpeningTruncatedCount: truncated, ResidentLoreWarning: stats.ResidentLoreBytes > lore.ResidentLoreWarningBytes,
		ResidentLoreWarningKB: (lore.ResidentLoreWarningBytes + 1023) / 1024,
		ClassificationMode:    lore.ClassificationModeHeuristic,
		ClassificationCounts:  maps.Clone(stats.ClassificationCounts), UncertainTypeCount: stats.UncertainTypeCount,
	}, nil
}

func buildTavernCardLoreOperations(card normalizedTavernCard, source, userCharacterName string, names *lore.NameAllocator) ([]lore.Operation, tavernImportStats) {
	if names == nil {
		names = lore.NewNameAllocator(nil)
	}
	boolPtr := func(v bool) *bool { return &v }
	stats := tavernImportStats{ClassificationMode: lore.ClassificationModeHeuristic, ClassificationCounts: map[string]int{}}
	cardLoreName := names.Claim(card.Name)
	cardContent, detailCount := renderTavernCardLoreContent(card)
	cardKeywords := dedupeTrimmed(nil, card.Tags...)
	ops := []lore.Operation{{
		Op: "create",
		Item: lore.ItemInput{
			Enabled: boolPtr(true), Type: "character", TypeSource: lore.TypeSourceHeuristic,
			Name: cardLoreName, Importance: "major",
			Tags:             dedupeTrimmed([]string{"酒馆角色卡", card.Name}, card.Tags...),
			BriefDescription: tavernLoreSearchBrief("character", cardLoreName, cardKeywords),
			Keywords:         cardKeywords, LoadMode: lore.LoadModeResident, Content: cardContent,
			DetailFields: detailCount, Provenance: tavernLoreProvenance("tavern_character_card", source, "character", card),
		},
	}}
	stats.ResidentLoreBytes += len(cardContent)
	if card.HasUserPlaceholder {
		name := names.Claim(firstNonEmpty(userCharacterName, "玩家角色"))
		content := strings.TrimSpace(fmt.Sprintf("%s 是与 %s 互动的玩家角色。请补充姓名、身份、关系与需要保持稳定的个人事实。", name, card.Name))
		ops = append(ops, lore.Operation{
			Op: "create",
			Item: lore.ItemInput{
				Enabled: boolPtr(true), Type: "character", TypeSource: lore.TypeSourceHeuristic,
				Name: name, Importance: "major", Tags: dedupeTrimmed(nil, "酒馆角色卡", "{{user}}", "玩家角色"),
				BriefDescription: tavernLoreSearchBrief("character", name, []string{"{{user}}", card.Name}),
				Keywords:         dedupeTrimmed(nil, "{{user}}", card.Name), LoadMode: lore.LoadModeResident,
				Content: content, DetailFields: 1, Provenance: tavernLoreProvenance("tavern_character_card", source, "user", card),
			},
		})
		stats.ResidentLoreBytes += len(content)
	}
	if card.CharacterBook == nil {
		return ops, stats
	}
	for i, entry := range card.CharacterBook.Entries {
		if entry.Enabled != nil && !*entry.Enabled {
			stats.DisabledEntryCount++
		} else {
			stats.EnabledEntryCount++
		}
		sanitized := sanitizeTavernBookEntry(entry)
		if sanitized.Removed {
			stats.RemovedRuntimeCount++
			continue
		}
		if sanitized.MixedCleaned {
			stats.SanitizedMixedCount++
		}
		title := names.Claim(firstNonEmpty(entry.Comment, strings.Join(entry.Keys, "、"), fmt.Sprintf("条目 %d", i+1)))
		content, loadMode := sanitized.Content, lore.LoadModeAuto
		if entry.Constant {
			loadMode = lore.LoadModeResident
			stats.ResidentEntryCount++
			if entry.Enabled == nil || *entry.Enabled {
				stats.ResidentLoreBytes += len(content)
				stats.ResidentEntryBytes += len(content)
			}
		} else {
			stats.AutoEntryCount++
		}
		keywords := dedupeTrimmed(dedupeTrimmed(nil, entry.Keys...), entry.SecondaryKeys...)
		suggestion := lore.ClassifyItemHeuristic(lore.ClassificationInput{
			Name: title, Tags: []string{"酒馆世界书", card.Name}, Keywords: keywords, Content: content,
		})
		enabled, recordID := entry.Enabled == nil || *entry.Enabled, fmt.Sprintf("entry-%d", i+1)
		if entry.ID != 0 {
			recordID = fmt.Sprintf("%d", entry.ID)
		}
		ops = append(ops, lore.Operation{
			Op: "create",
			Item: lore.ItemInput{
				Enabled: boolPtr(enabled), Type: suggestion.Type, TypeSource: lore.TypeSourceHeuristic,
				Name: title, Importance: "important", Tags: dedupeTrimmed(nil, "酒馆世界书", card.Name),
				Keywords: keywords, BriefDescription: tavernLoreSearchBrief(suggestion.Type, title, keywords),
				LoadMode: loadMode, Content: content, DetailFields: 1,
				Provenance: tavernLoreProvenance("tavern_worldbook_entry", source, recordID, entry),
			},
		})
		stats.ClassificationCounts[suggestion.Type]++
		if suggestion.Confidence != lore.ClassificationConfidenceHigh {
			stats.UncertainTypeCount++
			stats.UncertainOpIndexes = append(stats.UncertainOpIndexes, len(ops)-1)
		}
	}
	return ops, stats
}

func tavernLoreSearchBrief(itemType, name string, keywords []string) string {
	subject := fmt.Sprintf("%s「%s」", lore.TypeLabel(itemType), strings.TrimSpace(name))
	if keywords = dedupeTrimmed(nil, keywords...); len(keywords) == 0 {
		return subject + "；无额外搜索关键词，可按名称读取正文。"
	}
	text := subject + "；搜索关键词：" + strings.Join(keywords, "、") + "。"
	if runes := []rune(text); len(runes) > 240 {
		return string(runes[:240]) + "…"
	}
	return text
}

func renderTavernCardLoreContent(card normalizedTavernCard) (string, int) {
	fields := [][2]string{
		{"角色描述", sanitizeTavernNaturalLanguage(card.Description)},
		{"性格", sanitizeTavernNaturalLanguage(card.Personality)},
		{"场景", sanitizeTavernNaturalLanguage(card.Scenario)},
		{"对话示例", sanitizeTavernNaturalLanguage(card.MesExample)},
		{"作者备注", sanitizeTavernRuntimeProneField(card.CreatorNotes)},
		{"创建者备注", sanitizeTavernRuntimeProneField(card.CreatorComment)},
		{"系统提示", sanitizeTavernRuntimeProneField(card.SystemPrompt)},
		{"历史后置提示", sanitizeTavernRuntimeProneField(card.PostHistoryInstructions)},
	}
	var sb strings.Builder
	count := 0
	for _, f := range fields {
		if content := normalizeCardText(f[1]); content != "" {
			count++
			fmt.Fprintf(&sb, "### %s\n\n%s\n\n", f[0], content)
		}
	}
	return strings.TrimSpace(sb.String()), count
}

func tavernLoreProvenance(kind, source, recordID string, record any) *lore.Provenance {
	data, _ := json.Marshal(record)
	sum := sha256.Sum256(data)
	return &lore.Provenance{Kind: kind, SourceName: source, SourceRecordID: recordID, SourceHash: fmt.Sprintf("%x", sum[:])}
}

func applySemanticTavernLoreClassification(ops []lore.Operation, stats *tavernImportStats, classifier lore.SemanticClassifier) error {
	if stats == nil || classifier == nil || len(stats.UncertainOpIndexes) == 0 {
		return nil
	}
	inputs := make([]lore.ClassificationInput, 0, len(stats.UncertainOpIndexes))
	indexByToken, usedBytes := map[string]int{}, 2
	for _, opIndex := range stats.UncertainOpIndexes {
		if opIndex < 0 || opIndex >= len(ops) {
			continue
		}
		item, token := ops[opIndex].Item, fmt.Sprintf("entry-%d", opIndex)
		body := item.Content
		if len(body) > semanticLoreClassificationBodyBytes {
			end := 0
			for i, r := range body {
				if next := i + utf8.RuneLen(r); next <= semanticLoreClassificationBodyBytes {
					end = next
				} else {
					break
				}
			}
			body = body[:end]
		}
		input := lore.ClassificationInput{
			ID: token, Name: item.Name, Tags: append([]string(nil), item.Tags...),
			Keywords: append([]string(nil), item.Keywords...), BriefDescription: item.BriefDescription,
			Content: body, CurrentType: item.Type,
		}
		encoded, err := json.Marshal(input)
		if err != nil {
			return err
		}
		if usedBytes+len(encoded)+1 > semanticLoreClassificationMaxBytes {
			break
		}
		usedBytes += len(encoded) + 1
		inputs, indexByToken[token] = append(inputs, input), opIndex
	}
	if len(inputs) == 0 {
		return nil
	}
	if omitted := len(stats.UncertainOpIndexes) - len(inputs); omitted > 0 {
		stats.Warnings = append(stats.Warnings, fmt.Sprintf(
			"语义分类输入达到 %d KiB 上限；其余 %d 条保留本地分类结果 / Semantic classification input reached the %d KiB limit; %d remaining items keep local results",
			semanticLoreClassificationMaxBytes/1024, omitted, semanticLoreClassificationMaxBytes/1024, omitted,
		))
	}
	suggestions, err := classifier(inputs)
	if err != nil {
		return err
	}
	recognized, seen := 0, map[string]bool{}
	for _, s := range suggestions {
		token := strings.TrimSpace(s.ID)
		opIndex, ok := indexByToken[token]
		if !ok || seen[token] || !lore.ValidClassificationType(s.Type) {
			continue
		}
		seen[token] = true
		recognized++
		if s.Confidence != lore.ClassificationConfidenceHigh && s.Confidence != lore.ClassificationConfidenceMedium {
			continue
		}
		item := &ops[opIndex].Item
		item.Type, item.TypeSource = strings.TrimSpace(s.Type), lore.TypeSourceSemantic
		item.BriefDescription = tavernLoreSearchBrief(item.Type, item.Name, item.Keywords)
		stats.UncertainTypeCount--
	}
	if recognized == 0 {
		return fmt.Errorf("语义分类没有返回可应用的条目")
	}
	stats.UncertainTypeCount = max(stats.UncertainTypeCount, 0)
	stats.ClassificationCounts = tavernWorldbookTypeCounts(ops)
	return nil
}

func tavernWorldbookTypeCounts(ops []lore.Operation) map[string]int {
	counts := map[string]int{}
	for _, op := range ops {
		if op.Item.Provenance != nil && op.Item.Provenance.Kind == "tavern_worldbook_entry" {
			counts[lore.NormalizeType(op.Item.Type)]++
		}
	}
	return counts
}

func snapshotCharacterCardImportFiles(workspace string) ([]characterCardFileSnapshot, error) {
	relPaths := []string{tavernCardCoverPath, interactiveOpeningPresetPath, lore.ItemsRelativePath}
	snapshots := make([]characterCardFileSnapshot, 0, len(relPaths))
	for _, relPath := range relPaths {
		absPath := lore.ItemsPath(workspace)
		if relPath != lore.ItemsRelativePath {
			var err error
			if absPath, err = book.SafePath(workspace, relPath); err != nil {
				return nil, err
			}
		}
		data, err := os.ReadFile(absPath)
		if errors.Is(err, os.ErrNotExist) {
			snapshots = append(snapshots, characterCardFileSnapshot{path: absPath})
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("读取导入事务快照失败: %w", err)
		}
		snapshots = append(snapshots, characterCardFileSnapshot{path: absPath, data: data, existed: true})
	}
	return snapshots, nil
}

func restoreCharacterCardImportFiles(snapshots []characterCardFileSnapshot) error {
	var firstErr error
	for _, snap := range snapshots {
		if !snap.existed {
			if err := os.Remove(snap.path); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(snap.path), 0o755); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err := os.WriteFile(snap.path, snap.data, 0o644); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (s *Service) importTavernCardCover(card normalizedTavernCard, data []byte) (string, error) {
	if !card.IsPNG {
		return "", nil
	}
	absPath, err := book.SafePath(s.workspace, tavernCardCoverPath)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return "", fmt.Errorf("创建封面目录失败: %w", err)
	}
	if err := os.WriteFile(absPath, data, 0o644); err != nil {
		return "", fmt.Errorf("写入酒馆角色卡封面失败: %w", err)
	}
	return tavernCardCoverPath, nil
}

func (s *Service) importTavernCardOpeningPresets(card normalizedTavernCard) (int, error) {
	presets := tavernCardOpeningPresets(card)
	if len(presets) == 0 {
		return 0, nil
	}
	absPath, err := book.SafePath(s.workspace, interactiveOpeningPresetPath)
	if err != nil {
		return 0, err
	}
	existing, err := readOpeningPresetFile(absPath)
	if err != nil {
		return 0, err
	}
	importedIDs := make(map[string]bool, len(presets))
	for _, p := range presets {
		importedIDs[p.ID] = true
	}
	merged := make([]openingPreset, 0, len(existing)+len(presets))
	for _, p := range existing {
		if !importedIDs[p.ID] {
			merged = append(merged, p)
		}
	}
	out, err := json.MarshalIndent(openingPresetFile{Version: 1, Presets: normalizeOpeningPresets(append(merged, presets...))}, "", "  ")
	if err != nil {
		return 0, fmt.Errorf("序列化互动开场白预设失败: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return 0, fmt.Errorf("创建互动开场白预设目录失败: %w", err)
	}
	if err := os.WriteFile(absPath, append(out, '\n'), 0o644); err != nil {
		return 0, fmt.Errorf("写入互动开场白预设失败: %w", err)
	}
	return len(presets), nil
}

func readOpeningPresetFile(absPath string) ([]openingPreset, error) {
	data, err := os.ReadFile(absPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取互动开场白预设失败: %w", err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, nil
	}
	var file openingPresetFile
	if json.Unmarshal(trimmed, &file) == nil {
		return normalizeOpeningPresets(file.Presets), nil
	}
	var list []openingPreset
	if json.Unmarshal(trimmed, &list) == nil {
		return normalizeOpeningPresets(list), nil
	}
	content, _ := sanitizeTavernOpening(string(trimmed))
	return []openingPreset{{ID: "legacy", Title: "默认开场白", Content: content}}, nil
}

func tavernCardOpeningPresets(card normalizedTavernCard) []openingPreset {
	baseID := "tavern-" + firstNonEmpty(sanitizeOpeningPresetID(card.Name), "card")
	presets := make([]openingPreset, 0, 1+len(card.AlternateGreetings))
	if text, _ := sanitizeTavernOpening(card.FirstMes); text != "" {
		presets = append(presets, openingPreset{ID: baseID + "-main", Title: card.Name + " · 主开场白", Content: text})
	}
	for i, greeting := range card.AlternateGreetings {
		if text, _ := sanitizeTavernOpening(greeting); text != "" {
			presets = append(presets, openingPreset{
				ID: fmt.Sprintf("%s-alt-%d", baseID, i+1), Title: fmt.Sprintf("%s · 备用开场白 %d", card.Name, i+1), Content: text,
			})
		}
	}
	return normalizeOpeningPresets(presets)
}

func normalizeOpeningPresets(presets []openingPreset) []openingPreset {
	next, seen := make([]openingPreset, 0, len(presets)), map[string]bool{}
	for i, p := range presets {
		title := strings.TrimSpace(p.Title)
		content, _ := sanitizeTavernOpening(p.Content)
		if title == "" && content == "" {
			continue
		}
		id := firstNonEmpty(sanitizeOpeningPresetID(p.ID), fmt.Sprintf("opening-%d", i+1))
		for base, suffix := id, 2; seen[id]; suffix++ {
			id = fmt.Sprintf("%s-%d", base, suffix)
		}
		seen[id] = true
		if title == "" {
			title = fmt.Sprintf("开场白 %d", len(next)+1)
		}
		if runes := []rune(title); len(runes) > 80 {
			title = string(runes[:80])
		}
		next = append(next, openingPreset{ID: id, Title: title, Content: content})
	}
	return next
}

func sanitizeOpeningPresetID(value string) string {
	var sb strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(value)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || (r > 127 && (unicode.IsLetter(r) || unicode.IsDigit(r))) {
			sb.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			sb.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(sb.String(), "-")
}
