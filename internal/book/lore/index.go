package lore

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/lithammer/fuzzysearch/fuzzy"
)

type loreIndexEntry struct {
	Item         Item
	MatchedTerms []string
	MatchSources []string
	Score        int
}

func filterLoreIndexEntries(items []Item, options IndexOptions) ([]loreIndexEntry, int, int) {
	keywords := normalizeLoreIndexKeywords(options.Keywords)
	types := normalizeLoreIndexTypes(options.Types)
	loadModes := normalizeLoreIndexLoadModes(options.LoadModes)
	matchAll := strings.EqualFold(strings.TrimSpace(options.Match), IndexMatchAll)
	shouldLimit := options.Paginate || len(keywords) > 0 || len(types) > 0 || len(loadModes) > 0
	limit := normalizeLoreIndexLimit(options.Limit)

	matched := make([]loreIndexEntry, 0, len(items))
	libraryTotal := 0
	for _, item := range items {
		if options.ExcludeResident && item.LoadMode == LoadModeResident {
			continue
		}
		libraryTotal++
		if (len(types) > 0 && !types[item.Type]) || (len(loadModes) > 0 && !loadModes[item.LoadMode]) {
			continue
		}
		entry := matchLoreIndexEntry(item, keywords)
		if len(keywords) > 0 && ((matchAll && len(entry.MatchedTerms) != len(keywords)) || (!matchAll && len(entry.MatchedTerms) == 0)) {
			continue
		}
		matched = append(matched, entry)
	}
	sortLoreIndexEntries(matched, len(keywords) > 0)
	matchedTotal := len(matched)
	if !shouldLimit {
		return matched, matchedTotal, libraryTotal
	}
	offset := max(options.Offset, 0)
	if offset >= len(matched) {
		return nil, matchedTotal, libraryTotal
	}
	return matched[offset : offset+min(limit, len(matched)-offset)], matchedTotal, libraryTotal
}

func normalizeLoreIndexLoadModes(values []string) map[string]bool {
	result := map[string]bool{}
	for _, v := range values {
		switch v = strings.TrimSpace(v); v {
		case LoadModeResident, LoadModeAuto, LoadModeManual:
			result[v] = true
		}
	}
	return result
}

func normalizeLoreIndexKeywords(keywords []string) []string {
	result := make([]string, 0, len(keywords))
	seen := map[string]bool{}
	for _, k := range keywords {
		if k = normalizeLoreSearchText(k); k != "" && !seen[k] {
			seen[k] = true
			result = append(result, k)
		}
	}
	return result
}

func normalizeLoreIndexTypes(types []string) map[string]bool {
	result := map[string]bool{}
	for _, t := range types {
		if t = strings.TrimSpace(t); t != "" {
			result[NormalizeType(t)] = true
		}
	}
	return result
}

func normalizeLoreSearchText(value string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(value)), " "))
}

func matchLoreIndexEntry(item Item, keywords []string) loreIndexEntry {
	entry := loreIndexEntry{Item: item}
	for _, kw := range keywords {
		score, sources := matchLoreIndexTerm(item, kw)
		if score <= 0 {
			continue
		}
		entry.MatchedTerms = append(entry.MatchedTerms, kw)
		entry.Score += score
		for _, src := range sources {
			if !slices.Contains(entry.MatchSources, src) {
				entry.MatchSources = append(entry.MatchSources, src)
			}
		}
	}
	return entry
}

func matchLoreIndexTerm(item Item, keyword string) (int, []string) {
	bestScore := 0
	var sources []string
	record := func(label string, weight int) {
		if weight > bestScore {
			bestScore, sources = weight, []string{label}
		} else if weight == bestScore && !slices.Contains(sources, label) {
			sources = append(sources, label)
		}
	}
	matchContains := func(label string, weight int, values ...string) {
		if bestScore > weight {
			return
		}
		for _, v := range values {
			if strings.Contains(normalizeLoreSearchText(v), keyword) {
				record(label, weight)
				return
			}
		}
	}
	matchFuzzy := func(label string, weight int, values ...string) {
		if bestScore > weight {
			return
		}
		for i, v := range values {
			if i >= 32 {
				return
			}
			norm := normalizeLoreSearchText(v)
			if !strings.Contains(norm, keyword) && loreShortMetadataFuzzyMatch(keyword, norm) {
				record(label, weight)
				return
			}
		}
	}
	matchContains("ID", 120, item.ID)
	matchContains("name", 115, item.Name)
	matchContains("keywords", 105, item.Keywords...)
	matchContains("tags", 95, item.Tags...)
	matchFuzzy("fuzzy name", 85, item.Name)
	matchFuzzy("fuzzy keywords", 75, item.Keywords...)
	matchFuzzy("fuzzy tags", 65, item.Tags...)
	matchContains("brief", 60, item.BriefDescription)
	matchContains("content", 40, item.Content)
	return bestScore, sources
}

func loreShortMetadataFuzzyMatch(keyword, candidate string) bool {
	kwLen, candLen := utf8.RuneCountInString(keyword), utf8.RuneCountInString(candidate)
	if kwLen < 3 || candLen < 3 || kwLen > 48 || candLen > 48 {
		return false
	}
	maxDist := 1
	if kwLen >= 16 {
		maxDist = 3
	} else if kwLen >= 8 {
		maxDist = 2
	}
	candRunes := []rune(candidate)
	minWin := max(kwLen-maxDist, 3)
	maxWin := min(kwLen+maxDist, candLen)
	for w := minWin; w <= maxWin; w++ {
		for start := 0; start+w <= candLen; start++ {
			if fuzzy.LevenshteinDistance(keyword, string(candRunes[start:start+w])) <= maxDist {
				return true
			}
		}
	}
	return false
}

func sortLoreIndexEntries(entries []loreIndexEntry, ranked bool) {
	sort.SliceStable(entries, func(i, j int) bool {
		if ranked && entries[i].Score != entries[j].Score {
			return entries[i].Score > entries[j].Score
		}
		if ranked && len(entries[i].MatchedTerms) != len(entries[j].MatchedTerms) {
			return len(entries[i].MatchedTerms) > len(entries[j].MatchedTerms)
		}
		if ri, rj := loreImportanceRank(entries[i].Item.Importance), loreImportanceRank(entries[j].Item.Importance); ri != rj {
			return ri < rj
		}
		if entries[i].Item.Type != entries[j].Item.Type {
			return entries[i].Item.Type < entries[j].Item.Type
		}
		if entries[i].Item.Name != entries[j].Item.Name {
			return entries[i].Item.Name < entries[j].Item.Name
		}
		return entries[i].Item.ID < entries[j].Item.ID
	})
}

func normalizeLoreIndexLimit(limit int) int {
	if limit <= 0 {
		return IndexDefaultLimit
	}
	return limit
}

func renderLoreIndexMarkdown(entries []loreIndexEntry, matchedTotal, libraryTotal int, options IndexOptions) string {
	maxBytes := options.MaxBytes
	if maxBytes <= 0 {
		maxBytes = IndexDefaultMaxBytes
	}
	candidates := []struct {
		briefRunes int
		nameOnly   bool
		hint       string
	}{
		{briefRunes: 180},
		{briefRunes: 72, hint: "[Index compressed: briefs were truncated. Narrow with keywords/types, then call query_lore_items with detail=full for complete bodies.]"},
		{nameOnly: true, hint: "[Index too large: showing IDs and names only. Narrow with keywords/types, then call query_lore_items with detail=full for complete bodies.]"},
	}
	for _, c := range candidates {
		var sb strings.Builder
		writeLoreIndexHeader(&sb, matchedTotal, libraryTotal, len(entries), options)
		if c.hint != "" {
			sb.WriteString(c.hint + "\n\n")
		}
		for _, entry := range entries {
			sb.WriteString(formatCompactLoreIndexEntry(entry, c.briefRunes, c.nameOnly))
		}
		if out := strings.TrimSpace(sb.String()); len(out) <= maxBytes {
			return out
		}
	}
	return renderBoundedLoreNameIndex(entries, matchedTotal, libraryTotal, options, maxBytes)
}

func writeLoreIndexHeader(sb *strings.Builder, matchedTotal, libraryTotal, returned int, options IndexOptions) {
	if !options.OmitTitle {
		sb.WriteString("# Lore Index\n\n")
	}
	filtered := len(normalizeLoreIndexKeywords(options.Keywords)) > 0 || len(normalizeLoreIndexTypes(options.Types)) > 0 || len(normalizeLoreIndexLoadModes(options.LoadModes)) > 0
	if libraryTotal == 0 {
		sb.WriteString("The lore library has no enabled items.\n")
		return
	}
	if filtered && matchedTotal == 0 {
		fmt.Fprintf(sb, "The lore library has %d enabled items; this search matched none. No match does not mean the library is empty. Adjust keywords/types or use empty arguments to browse the catalog.\n", libraryTotal)
		return
	}
	if options.Paginate || filtered {
		offset := max(options.Offset, 0)
		if filtered {
			fmt.Fprintf(sb, "The lore library has %d enabled items; this search matched %d and returned %d on this page (offset=%d).", libraryTotal, matchedTotal, returned, offset)
		} else {
			fmt.Fprintf(sb, "The lore library has %d enabled items and returned %d on this page (offset=%d).", libraryTotal, returned, offset)
		}
		if matchedTotal > offset+returned {
			fmt.Fprintf(sb, " Use offset=%d for the next page.", offset+returned)
		}
		sb.WriteString("\n\n")
		return
	}
	scope := "enabled lore items"
	if options.ExcludeResident {
		scope = "non-resident lore items"
	}
	fmt.Fprintf(sb, "Total: %d %s. The default index contains only ID, name, and brief; call query_lore_items with detail=full for complete bodies.\n\n", matchedTotal, scope)
}

func formatCompactLoreIndexEntry(entry loreIndexEntry, briefRunes int, nameOnly bool) string {
	item := entry.Item
	if nameOnly {
		return fmt.Sprintf("- id: %s | name: %s\n", item.ID, item.Name)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "- id: %s\n  name: %s\n", item.ID, item.Name)
	if brief := compactLoreBrief(item.BriefDescription, briefRunes); brief != "" {
		fmt.Fprintf(&sb, "  brief: %s\n", brief)
	}
	if len(item.Keywords) > 0 {
		fmt.Fprintf(&sb, "  keywords: %s\n", compactLoreBrief(strings.Join(item.Keywords, ", "), 120))
	}
	if len(entry.MatchedTerms) > 0 {
		fmt.Fprintf(&sb, "  matched_terms: %s\n", strings.Join(entry.MatchedTerms, ", "))
	}
	if len(entry.MatchSources) > 0 {
		fmt.Fprintf(&sb, "  match_sources: %s\n", strings.Join(entry.MatchSources, ", "))
	}
	return sb.String()
}

func compactLoreBrief(brief string, limit int) string {
	brief = strings.Join(strings.Fields(strings.TrimSpace(brief)), " ")
	if brief == "" || limit <= 0 || utf8.RuneCountInString(brief) <= limit {
		return brief
	}
	if limit <= 3 {
		return truncateRunes(brief, limit)
	}
	return truncateRunes(brief, limit-3) + "..."
}

func renderBoundedLoreNameIndex(entries []loreIndexEntry, matchedTotal, libraryTotal int, options IndexOptions, maxBytes int) string {
	var sb strings.Builder
	writeLoreIndexHeader(&sb, matchedTotal, libraryTotal, len(entries), options)
	hint := "[Index budget is limited. Only IDs and names that fit are shown; narrow with keywords/types to find omitted items.]\n\n"
	if rem := maxBytes - sb.Len(); rem > 0 {
		sb.WriteString(truncateStringBytes(hint, rem))
	}
	omitted := 0
	for idx, entry := range entries {
		line := formatCompactLoreIndexEntry(entry, 0, true)
		if sb.Len()+len(line) > maxBytes {
			omitted = len(entries) - idx
			break
		}
		sb.WriteString(line)
	}
	if omitted > 0 {
		notice := fmt.Sprintf("\n[%d more lore items were omitted by the index budget. Narrow with keywords/types.]\n", omitted)
		if sb.Len()+len(notice) <= maxBytes {
			sb.WriteString(notice)
		}
	}
	return strings.TrimSpace(truncateStringBytes(strings.TrimSpace(sb.String()), maxBytes))
}

func truncateStringBytes(text string, maxBytes int) string {
	if maxBytes <= 0 || text == "" {
		return ""
	}
	if len(text) <= maxBytes {
		return text
	}
	end := 0
	for idx, r := range text {
		if next := idx + utf8.RuneLen(r); next > maxBytes {
			break
		} else {
			end = next
		}
	}
	return text[:end]
}

func loreItemMatchesQuery(item Item, query string) bool {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return false
	}
	fields := []string{item.ID, item.Name, item.Type, TypeLabel(item.Type), item.BriefDescription, item.Content}
	fields = append(fields, item.Tags...)
	fields = append(fields, item.Keywords...)
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), query) {
			return true
		}
	}
	return false
}
