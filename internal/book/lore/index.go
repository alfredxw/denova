package lore

import (
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/lithammer/fuzzysearch/fuzzy"
)

type loreIndexEntry struct {
	Item         Item
	MatchedTerms []string
	Score        int
}

func normalizeLoreSearchText(value string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(value)), " "))
}

func filterLoreIndexEntries(items []Item, options IndexOptions, limit int) ([]loreIndexEntry, int) {
	keywords, kwSeen := make([]string, 0, len(options.Keywords)), map[string]bool{}
	for _, k := range options.Keywords {
		if k = normalizeLoreSearchText(k); k != "" && !kwSeen[k] {
			kwSeen[k] = true
			keywords = append(keywords, k)
		}
	}
	types, loadModes := map[string]bool{}, map[string]bool{}
	for _, t := range options.Types {
		if t = strings.TrimSpace(t); t != "" {
			types[NormalizeType(t)] = true
		}
	}
	for _, m := range options.LoadModes {
		if m = strings.TrimSpace(m); m == LoadModeResident || m == LoadModeAuto || m == LoadModeManual {
			loadModes[m] = true
		}
	}
	matchAll := strings.EqualFold(strings.TrimSpace(options.Match), IndexMatchAll)
	shouldLimit := options.Paginate || len(keywords) > 0 || len(types) > 0 || len(loadModes) > 0

	matched := make([]loreIndexEntry, 0, len(items))
	for _, item := range items {
		if (options.ExcludeResident && item.LoadMode == LoadModeResident) ||
			(len(types) > 0 && !types[item.Type]) || (len(loadModes) > 0 && !loadModes[item.LoadMode]) {
			continue
		}
		entry := loreIndexEntry{Item: item}
		for _, kw := range keywords {
			if score := matchLoreIndexTerm(item, kw); score > 0 {
				entry.MatchedTerms = append(entry.MatchedTerms, kw)
				entry.Score += score
			}
		}
		if len(keywords) > 0 && ((matchAll && len(entry.MatchedTerms) != len(keywords)) || (!matchAll && len(entry.MatchedTerms) == 0)) {
			continue
		}
		matched = append(matched, entry)
	}
	sortLoreIndexEntries(matched, len(keywords) > 0)
	total := len(matched)
	if !shouldLimit {
		return matched, total
	}
	offset := max(options.Offset, 0)
	if offset >= len(matched) {
		return nil, total
	}
	return matched[offset : offset+min(limit, len(matched)-offset)], total
}

func matchLoreIndexTerm(item Item, keyword string) int {
	best := 0
	checkContains := func(weight int, values ...string) {
		if best >= weight {
			return
		}
		for _, v := range values {
			if strings.Contains(normalizeLoreSearchText(v), keyword) {
				best = weight
				return
			}
		}
	}
	checkFuzzy := func(weight int, values ...string) {
		if best >= weight {
			return
		}
		for i, v := range values {
			if i >= 32 {
				return
			}
			if norm := normalizeLoreSearchText(v); !strings.Contains(norm, keyword) && loreShortMetadataFuzzyMatch(keyword, norm) {
				best = weight
				return
			}
		}
	}
	checkContains(120, item.ID)
	checkContains(115, item.Name)
	checkContains(105, item.Keywords...)
	checkContains(95, item.Tags...)
	checkFuzzy(85, item.Name)
	checkFuzzy(75, item.Keywords...)
	checkFuzzy(65, item.Tags...)
	checkContains(60, item.BriefDescription)
	checkContains(40, item.Content)
	return best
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
	for w := max(kwLen-maxDist, 3); w <= min(kwLen+maxDist, candLen); w++ {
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
