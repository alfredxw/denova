package book

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	DefaultChapterFilenameFormat = "ch{order:05}-{chapter}-{title}.md"
	DefaultSectionFilenameFormat = "s{order:05}-{chapter}-{title}.md"
	DefaultVolumeDirFormat       = "v{order:05}-{volume}"
)

var (
	ErrInvalidManuscriptFormat = errors.New("invalid manuscript naming format")
	ErrInvalidManuscriptTarget = errors.New("invalid manuscript target")
	ErrRenumberConflict        = errors.New("manuscript changed since preview")
)

type numeralKind uint8

const (
	numeralArabic numeralKind = iota
	numeralChinese
	numeralRomanUpper
	numeralRomanLower
)

type ordinalStyle struct {
	kind  numeralKind
	width int
}

type visibleOrdinalKind uint8

const (
	visibleOrdinalNone visibleOrdinalKind = iota
	visibleOrdinalChinese
	visibleOrdinalChineseVolShort
	visibleOrdinalEnglish
	visibleOrdinalNumeric
)

type parsedVisibleOrdinal struct {
	kind             visibleOrdinalKind
	value            int
	style            ordinalStyle
	word, unit       string
	separator, rest  string
	numStart, numEnd int
}

type chapterNameMeta struct {
	index   int
	display string
}

type chapterSortKey struct {
	ok    bool
	order int
}

var (
	formatOrderPlaceholderRe = regexp.MustCompile(`\{order(?::0?(\d+))?\}`)
	invalidFilenameCharsRe   = regexp.MustCompile(`[\\/:*?"<>|{}\x00]`)
	hiddenPrefixPatterns     = []struct {
		kind    string
		pattern *regexp.Regexp
	}{
		{"s", regexp.MustCompile(`(?i)^s(\d{5})[-_ ]+(.*)$`)},
		{"ch", regexp.MustCompile(`(?i)^ch(\d{5})[-_ ]+(.*)$`)},
		{"v", regexp.MustCompile(`(?i)^v(\d{5})[-_ ]+(.*)$`)},
	}
	specialUnnumberedCNRe     = regexp.MustCompile(`^(序章|序幕|序言|楔子|引子|前言|尾声|后记|番外|正文)(?:$|[-_ 、.．:：\s0-9零〇一二三四五六七八九十百千万两])`)
	specialUnnumberedENRe     = regexp.MustCompile(`(?i)^(prologue|epilogue|preface|afterword|interlude|extra)(?:$|[-_ .:：\s0-9ivxlcdm])`)
	prefaceChapterNamePattern = regexp.MustCompile(`^(序章|序幕|楔子|引子|前言|正文)[-_ 、.．]*(.*)$`)
	shortChNamePattern        = regexp.MustCompile(`(?i)^ch(\d+)[-_ ]*(.*)$`)
	cnChapterOrdinalRe        = regexp.MustCompile(`^第([0-9零〇一二三四五六七八九十百千万两]+)([章节回集])(.*)$`)
	cnVolumeOrdinalRe         = regexp.MustCompile(`^第([0-9零〇一二三四五六七八九十百千万两]+)([卷部辑篇])(.*)$`)
	cnVolumeShortRe           = regexp.MustCompile(`^卷([0-9零〇一二三四五六七八九十百千万两]+)((?:$|[-_ 、.．:：\s].*))$`)
	cnVolumeExtraRe           = regexp.MustCompile(`^(?:[0-9零〇一二三四五六七八九十百千万两]+卷|[上下前后终][卷部])`)
	enChapterDigitsRe         = regexp.MustCompile(`(?i)^(chapter|ch|section)([-_ ]*)([0-9]+)((?:$|[-_ .:：\s].*))$`)
	enChapterRomanRe          = regexp.MustCompile(`(?i)^(chapter|ch|section)([-_ ]+)([ivxlcdm]+)((?:$|[-_ .:：\s].*))$`)
	enVolumeDigitsRe          = regexp.MustCompile(`(?i)^(volume|vol|part|book)([-_ ]*)([0-9]+)((?:$|[-_ .:：\s].*))$`)
	enVolumeRomanRe           = regexp.MustCompile(`(?i)^(volume|vol|part|book)([-_ ]+)([ivxlcdm]+)((?:$|[-_ .:：\s].*))$`)
	numericPrefixRe           = regexp.MustCompile(`^(\d{1,6})([-_ 、.．]+)(.*)$`)
	markdownATXHeadingRe      = regexp.MustCompile(`^(\s*#{1,6}[ \t]+)(.+?)([ \t]*)$`)
	groupNamePattern          = regexp.MustCompile(`(?i)^group(\d+)[-_ ]*(.*)$`)
	omitChapterTokenReplacer  = strings.NewReplacer(
		"-{chapter}-", "-", "_{chapter}_", "_", " {chapter} ", " ",
		"{chapter}-", "", "{chapter}_", "", "{chapter} ", "",
		"-{chapter}", "", "_{chapter}", "", " {chapter}", "", "{chapter}", "",
	)
	chineseDigits = [...]string{"零", "一", "二", "三", "四", "五", "六", "七", "八", "九"}
	romanTable    = []struct {
		v int
		s string
	}{{1000, "M"}, {900, "CM"}, {500, "D"}, {400, "CD"}, {100, "C"}, {90, "XC"}, {50, "L"}, {40, "XL"}, {10, "X"}, {9, "IX"}, {5, "V"}, {4, "IV"}, {1, "I"}}
)

type ManuscriptPathRename struct {
	From           string `json:"from"`
	To             string `json:"to"`
	FromTitle      string `json:"from_title"`
	ToTitle        string `json:"to_title"`
	Directory      bool   `json:"directory,omitempty"`
	HeadingUpdated bool   `json:"heading_updated,omitempty"`
}

func remapManuscriptPath(path string, renames []ManuscriptPathRename) string {
	bestFrom, bestTo := "", ""
	for _, r := range renames {
		if r.From == path {
			return r.To
		}
		if r.Directory && strings.HasPrefix(path, r.From+"/") && len(r.From) > len(bestFrom) {
			bestFrom, bestTo = r.From, r.To
		}
	}
	if bestFrom != "" {
		return bestTo + path[len(bestFrom):]
	}
	return path
}

func isSpecialUnnumberedTitle(base string) bool {
	trimmed := strings.TrimSpace(base)
	return trimmed != "" && (specialUnnumberedCNRe.MatchString(trimmed) || specialUnnumberedENRe.MatchString(trimmed))
}

func splitHiddenPrefix(base string) (prefixKind string, order int, sep, visible string, ok bool) {
	for _, item := range hiddenPrefixPatterns {
		if idx := item.pattern.FindStringSubmatchIndex(base); len(idx) == 6 {
			if sep = base[idx[3]:idx[4]]; sep == "" {
				sep = "-"
			}
			return item.kind, parsePositiveInt(base[idx[2]:idx[3]]), sep, base[idx[4]:idx[5]], true
		}
	}
	return "", 0, "", base, false
}

func visibleNameBase(base string) string { _, _, _, v, _ := splitHiddenPrefix(base); return v }
func hiddenSortOrder(base string) int    { _, o, _, _, _ := splitHiddenPrefix(base); return o }

func parseChapterVisibleOrdinal(base string, hasHiddenPrefix bool, hiddenOrder, maxNumericHint int) (parsedVisibleOrdinal, bool) {
	if isSpecialUnnumberedTitle(base) {
		return parsedVisibleOrdinal{}, false
	}
	if idx := cnChapterOrdinalRe.FindStringSubmatchIndex(base); len(idx) == 8 {
		if raw := base[idx[2]:idx[3]]; parseChapterOrdinal(raw) > 0 {
			return parsedVisibleOrdinal{
				kind: visibleOrdinalChinese, value: parseChapterOrdinal(raw), style: detectNumeralStyle(raw),
				unit: base[idx[4]:idx[5]], numStart: idx[2], numEnd: idx[3], rest: base[idx[6]:idx[7]],
			}, true
		}
	}
	if parsed, ok := parseEnglishOrdinal(base, enChapterDigitsRe, enChapterRomanRe); ok {
		return parsed, true
	}
	if idx := numericPrefixRe.FindStringSubmatchIndex(base); len(idx) == 8 {
		raw := base[idx[2]:idx[3]]
		if value := parsePositiveInt(raw); value > 0 && (!hasHiddenPrefix || value == hiddenOrder || (maxNumericHint > 0 && value <= maxNumericHint)) {
			return parsedVisibleOrdinal{
				kind: visibleOrdinalNumeric, value: value, style: detectNumeralStyle(raw),
				separator: base[idx[4]:idx[5]], numStart: idx[2], numEnd: idx[3], rest: base[idx[6]:idx[7]],
			}, true
		}
	}
	return parsedVisibleOrdinal{}, false
}

func parseVolumeVisibleOrdinal(base string) (parsedVisibleOrdinal, bool) {
	if idx := cnVolumeOrdinalRe.FindStringSubmatchIndex(base); len(idx) == 8 {
		if raw := base[idx[2]:idx[3]]; parseChapterOrdinal(raw) > 0 {
			return parsedVisibleOrdinal{
				kind: visibleOrdinalChinese, value: parseChapterOrdinal(raw), style: detectNumeralStyle(raw),
				unit: base[idx[4]:idx[5]], numStart: idx[2], numEnd: idx[3], rest: base[idx[6]:idx[7]],
			}, true
		}
	}
	if idx := cnVolumeShortRe.FindStringSubmatchIndex(base); len(idx) == 6 {
		if raw := base[idx[2]:idx[3]]; parseChapterOrdinal(raw) > 0 {
			return parsedVisibleOrdinal{
				kind: visibleOrdinalChineseVolShort, value: parseChapterOrdinal(raw), style: detectNumeralStyle(raw),
				unit: "卷", numStart: idx[2], numEnd: idx[3], rest: base[idx[4]:idx[5]],
			}, true
		}
	}
	return parseEnglishOrdinal(base, enVolumeDigitsRe, enVolumeRomanRe)
}

func parseEnglishOrdinal(base string, digitsRe, romanRe *regexp.Regexp) (parsedVisibleOrdinal, bool) {
	if idx := digitsRe.FindStringSubmatchIndex(base); len(idx) == 10 {
		raw := base[idx[6]:idx[7]]
		if value := parsePositiveInt(raw); value > 0 {
			return parsedVisibleOrdinal{
				kind: visibleOrdinalEnglish, value: value, style: detectNumeralStyle(raw),
				word: base[idx[2]:idx[3]], separator: base[idx[4]:idx[5]],
				numStart: idx[6], numEnd: idx[7], rest: base[idx[8]:idx[9]],
			}, true
		}
	}
	if idx := romanRe.FindStringSubmatchIndex(base); len(idx) == 10 {
		raw, word := base[idx[6]:idx[7]], base[idx[2]:idx[3]]
		value := parseRomanNumeral(raw)
		if value > 0 && (raw == strings.ToUpper(raw) || (!strings.EqualFold(word, "ch") && value <= 50)) &&
			strings.EqualFold(formatRomanNumeral(value, false), raw) {
			return parsedVisibleOrdinal{
				kind: visibleOrdinalEnglish, value: value, style: detectNumeralStyle(raw),
				word: word, separator: base[idx[4]:idx[5]],
				numStart: idx[6], numEnd: idx[7], rest: base[idx[8]:idx[9]],
			}, true
		}
	}
	return parsedVisibleOrdinal{}, false
}

func (p parsedVisibleOrdinal) replaceIn(base string, newValue int) string {
	return base[:p.numStart] + formatOrdinalValue(newValue, p.style) + base[p.numEnd:]
}

func (p parsedVisibleOrdinal) formatLabel(newValue int) (string, bool) {
	formatted := formatOrdinalValue(newValue, p.style)
	switch p.kind {
	case visibleOrdinalChinese:
		return "第" + formatted + p.unit, true
	case visibleOrdinalEnglish:
		sep := p.separator
		if sep == "" && len(p.word) > 2 {
			sep = " "
		}
		return p.word + sep + formatted, true
	default:
		return "", false
	}
}

func chapterDisplayTitle(name string) string {
	return manuscriptDisplayTitle(strings.TrimSuffix(name, filepath.Ext(name)))
}

func manuscriptDisplayTitle(name string) string {
	base := visibleNameBase(name)
	if meta, ok := parseChapterNameMeta(base); ok {
		return meta.display
	}
	return displayNameFromFilenameBase(base)
}

func displayNameFromFilenameBase(base string) string {
	return strings.TrimSpace(strings.NewReplacer("-", " ", "_", " ").Replace(base))
}

func formatTitledMeta(index int, prefix, rest, cutset string) chapterNameMeta {
	if title := strings.Trim(rest, cutset); title != "" {
		return chapterNameMeta{index: index, display: prefix + " " + displayNameFromFilenameBase(title)}
	}
	return chapterNameMeta{index: index, display: prefix}
}

func parseChapterNameMeta(base string) (chapterNameMeta, bool) {
	if m := prefaceChapterNamePattern.FindStringSubmatch(base); len(m) > 0 {
		return formatTitledMeta(0, m[1], m[2], "-_ 、.． "), true
	}
	if m := shortChNamePattern.FindStringSubmatch(base); len(m) > 0 {
		if title := strings.Trim(m[2], "-_ "); title != "" {
			return chapterNameMeta{index: parsePositiveInt(m[1]), display: m[1] + " " + displayNameFromFilenameBase(title)}, true
		}
		return chapterNameMeta{index: parsePositiveInt(m[1]), display: "第" + m[1] + "章"}, true
	}
	if parsed, ok := parseChapterVisibleOrdinal(base, false, 0, 0); ok {
		rawNum := base[parsed.numStart:parsed.numEnd]
		switch parsed.kind {
		case visibleOrdinalChinese:
			return formatTitledMeta(parsed.value, "第"+rawNum+parsed.unit, parsed.rest, "-_ 、.． "), true
		case visibleOrdinalEnglish:
			prefix := "Chapter " + rawNum
			if strings.EqualFold(parsed.word, "section") {
				prefix = "Section " + rawNum
			}
			return formatTitledMeta(parsed.value, prefix, parsed.rest, "-_ .:： "), true
		case visibleOrdinalNumeric:
			return formatTitledMeta(parsed.value, rawNum, parsed.rest, "-_ 、.． "), true
		}
	}
	return chapterNameMeta{}, false
}

func chapterIndex(name string) int {
	base := strings.TrimSuffix(name, filepath.Ext(name))
	if order := hiddenSortOrder(base); order > 0 {
		return order
	}
	meta, _ := parseChapterNameMeta(visibleNameBase(base))
	return meta.index
}

func compareChapterLikeNames(left, right string) int {
	l, r := chapterSortKeyForName(left), chapterSortKeyForName(right)
	switch {
	case l.ok && r.ok:
		if l.order < r.order {
			return -1
		}
		if l.order > r.order {
			return 1
		}
		return 0
	case l.ok:
		return -1
	case r.ok:
		return 1
	default:
		return 0
	}
}

func chapterSortKeyForName(name string) chapterSortKey {
	base := strings.TrimSuffix(name, filepath.Ext(name))
	if order := hiddenSortOrder(base); order > 0 {
		return chapterSortKey{ok: true, order: order}
	}
	base = visibleNameBase(base)
	if prefaceChapterNamePattern.MatchString(base) {
		return chapterSortKey{ok: true, order: 0}
	}
	if meta, ok := parseChapterNameMeta(base); ok && meta.index > 0 {
		return chapterSortKey{ok: true, order: meta.index}
	}
	if parsed, ok := parseVolumeVisibleOrdinal(base); ok && parsed.kind == visibleOrdinalChinese && parsed.value > 0 {
		return chapterSortKey{ok: true, order: parsed.value}
	}
	return chapterSortKey{}
}

func detectNumeralStyle(raw string) ordinalStyle {
	if allASCIIDigits(raw) {
		width := 0
		if len(raw) >= 2 && raw[0] == '0' {
			width = len(raw)
		}
		return ordinalStyle{kind: numeralArabic, width: width}
	}
	if raw != "" && !strings.ContainsFunc(raw, func(r rune) bool { return !strings.ContainsRune("IVXLCDMivxlcdm", r) }) {
		if raw == strings.ToLower(raw) {
			return ordinalStyle{kind: numeralRomanLower}
		}
		return ordinalStyle{kind: numeralRomanUpper}
	}
	return ordinalStyle{kind: numeralChinese}
}

func allASCIIDigits(v string) bool {
	return v != "" && !strings.ContainsFunc(v, func(r rune) bool { return r < '0' || r > '9' })
}

func parsePositiveInt(v string) int {
	if !allASCIIDigits(v) {
		return 0
	}
	n, _ := strconv.Atoi(v)
	return n
}

func parseChapterOrdinal(v string) int {
	if v = strings.TrimSpace(v); v == "" {
		return 0
	}
	if allASCIIDigits(v) {
		return parsePositiveInt(v)
	}
	if n := parseRomanNumeral(v); n > 0 {
		return n
	}
	return parseChineseNumber(v)
}

func parseRomanNumeral(v string) int {
	values := map[byte]int{'I': 1, 'V': 5, 'X': 10, 'L': 50, 'C': 100, 'D': 500, 'M': 1000}
	v = strings.ToUpper(v)
	total, prev := 0, 0
	for i := len(v) - 1; i >= 0; i-- {
		cur := values[v[i]]
		if cur == 0 {
			return 0
		}
		if cur < prev {
			total -= cur
		} else {
			total, prev = total+cur, cur
		}
	}
	return total
}

func parseChineseNumber(value string) int {
	digits := map[rune]int{'零': 0, '〇': 0, '一': 1, '二': 2, '两': 2, '三': 3, '四': 4, '五': 5, '六': 6, '七': 7, '八': 8, '九': 9}
	units := map[rune]int{'十': 10, '百': 100, '千': 1000, '万': 10000}
	total, section, number, seen := 0, 0, 0, false
	for _, ch := range value {
		if d, ok := digits[ch]; ok {
			number, seen = d, true
			continue
		}
		u, ok := units[ch]
		if !ok {
			return 0
		}
		seen = true
		if u == 10000 {
			total, section, number = total+max(section+number, 1)*u, 0, 0
			continue
		}
		section, number = section+max(number, 1)*u, 0
	}
	if !seen {
		return 0
	}
	return total + section + number
}

func formatOrdinalValue(n int, style ordinalStyle) string {
	switch style.kind {
	case numeralChinese:
		return formatChineseNumber(n)
	case numeralRomanUpper, numeralRomanLower:
		if formatted := formatRomanNumeral(n, style.kind == numeralRomanLower); formatted != "" {
			return formatted
		}
	}
	if style.width > 1 {
		return fmt.Sprintf("%0*d", style.width, n)
	}
	return strconv.Itoa(n)
}

func formatRomanNumeral(n int, lower bool) string {
	if n <= 0 || n >= 4000 {
		return ""
	}
	var b strings.Builder
	for _, e := range romanTable {
		for n >= e.v {
			b.WriteString(e.s)
			n -= e.v
		}
	}
	if lower {
		return strings.ToLower(b.String())
	}
	return b.String()
}

func formatChineseNumber(n int) string {
	if n <= 0 || n >= 100000000 {
		return strconv.Itoa(n)
	}
	formatSec := func(sec int, hasHigher bool) string {
		units := [...]struct {
			div   int
			label string
		}{{1000, "千"}, {100, "百"}, {10, "十"}, {1, ""}}
		var b strings.Builder
		zeroPending, started := false, false
		for _, u := range units {
			d := sec / u.div
			sec %= u.div
			if d == 0 {
				zeroPending = zeroPending || started
				continue
			}
			if zeroPending {
				b.WriteString("零")
				zeroPending = false
			}
			if !(u.div == 10 && d == 1 && !started && !hasHigher) {
				b.WriteString(chineseDigits[d])
			}
			b.WriteString(u.label)
			started = true
		}
		return b.String()
	}
	high, low := n/10000, n%10000
	if high == 0 {
		return formatSec(low, false)
	}
	out := formatSec(high, false) + "万"
	if low == 0 {
		return out
	}
	if low < 1000 {
		out += "零"
	}
	return out + formatSec(low, true)
}

type OrdinalLabels struct {
	Chapter func(order int) string
	Section func(order int) string
}

func (l OrdinalLabels) chapterLabel(order int) string {
	if l.Chapter != nil {
		return l.Chapter(order)
	}
	return fmt.Sprintf("Chapter %d", order)
}

func (l OrdinalLabels) sectionLabel(order int) string {
	if l.Section != nil {
		return l.Section(order)
	}
	return fmt.Sprintf("Section %d", order)
}

func formatNewManuscriptEntryName(format string, sortOrder int, title, chapterLabel string, omitChapterLabel, isDir bool) (string, error) {
	safeTitle := safeFilenamePart(title)
	if safeTitle == "" {
		return "", fmt.Errorf("%w: title cannot form a filename", ErrInvalidManuscriptFormat)
	}
	renderedFormat := strings.TrimSpace(format)
	if omitChapterLabel {
		renderedFormat = omitChapterTokenReplacer.Replace(renderedFormat)
	} else {
		renderedFormat = strings.ReplaceAll(renderedFormat, "{chapter}", safeFilenamePart(chapterLabel))
	}
	rendered := formatOrderPlaceholderRe.ReplaceAllStringFunc(renderedFormat, func(match string) string {
		if sub := formatOrderPlaceholderRe.FindStringSubmatch(match); len(sub) == 2 && sub[1] != "" {
			if width, err := strconv.Atoi(sub[1]); err == nil && width > 0 {
				return fmt.Sprintf("%0*d", width, sortOrder)
			}
		}
		return strconv.Itoa(sortOrder)
	})
	rendered = strings.TrimSpace(strings.ReplaceAll(rendered, "{title}", safeTitle))
	if isDir {
		if ext := strings.ToLower(filepath.Ext(rendered)); ext == ".md" || ext == ".txt" {
			rendered = strings.TrimSuffix(rendered, filepath.Ext(rendered))
		}
	} else if !isChapterTextFile(rendered) {
		return "", fmt.Errorf("%w: chapter files must use .md or .txt", ErrInvalidManuscriptFormat)
	}
	if rendered == "" || rendered == "." || rendered == ".." || strings.HasPrefix(rendered, ".") || len([]rune(rendered)) > 240 || invalidFilenameCharsRe.MatchString(rendered) {
		return "", fmt.Errorf("%w: invalid generated filename %q", ErrInvalidManuscriptFormat, rendered)
	}
	return rendered, nil
}

func rewriteLeadingChapterHeading(content string, oldOrdinal, newOrdinal int, oldDisplayTitle string) (string, bool) {
	if content == "" || oldOrdinal <= 0 || newOrdinal <= 0 || oldOrdinal == newOrdinal {
		return content, false
	}
	bom, rest := "", content
	if strings.HasPrefix(rest, "\ufeff") {
		bom, rest = "\ufeff", rest[len("\ufeff"):]
	}
	for offset := 0; offset < len(rest); {
		lineEnd := strings.IndexByte(rest[offset:], '\n')
		lineWithEnding, line, ending := rest[offset:], rest[offset:], ""
		if lineEnd >= 0 {
			lineWithEnding, line, ending = rest[offset:offset+lineEnd+1], rest[offset:offset+lineEnd], "\n"
		}
		if strings.HasSuffix(line, "\r") {
			line, ending = line[:len(line)-1], "\r"+ending
		}
		if strings.TrimSpace(line) == "" {
			offset += len(lineWithEnding)
			continue
		}
		if idx := markdownATXHeadingRe.FindStringSubmatchIndex(line); len(idx) == 8 {
			if body := line[idx[4]:idx[5]]; func() bool {
				p, ok := parseChapterVisibleOrdinal(body, false, 0, 0)
				if ok && p.value == oldOrdinal {
					line = line[idx[2]:idx[3]] + p.replaceIn(body, newOrdinal) + line[idx[6]:idx[7]]
					return true
				}
				return false
			}() {
				return bom + rest[:offset] + line + ending + rest[offset+len(lineWithEnding):], true
			}
			return content, false
		}
		if !sameExportTitle(strings.TrimSpace(line), oldDisplayTitle) {
			return content, false
		}
		leading, trailing := len(line)-len(strings.TrimLeft(line, " \t")), len(line)-len(strings.TrimRight(line, " \t"))
		core := line[leading : len(line)-trailing]
		if p, ok := parseChapterVisibleOrdinal(core, false, 0, 0); ok && p.value == oldOrdinal {
			return bom + rest[:offset] + line[:leading] + p.replaceIn(core, newOrdinal) + line[len(line)-trailing:] + ending + rest[offset+len(lineWithEnding):], true
		}
		return content, false
	}
	return content, false
}

func rewriteEntryName(oldName string, isDir bool, hiddenKind string, sortOrder, visibleOrdinal int, isVolume, forceHiddenPrefix bool, maxNumericHint int) (string, int, bool) {
	ext, base := "", oldName
	if !isDir {
		ext = filepath.Ext(oldName)
		base = strings.TrimSuffix(oldName, ext)
	}
	_, existingHiddenOrder, sep, visible, hasHidden := splitHiddenPrefix(base)
	var parsed parsedVisibleOrdinal
	var hasVisible bool
	if isVolume {
		parsed, hasVisible = parseVolumeVisibleOrdinal(visible)
	} else {
		parsed, hasVisible = parseChapterVisibleOrdinal(visible, hasHidden, existingHiddenOrder, maxNumericHint)
	}
	oldVisible := 0
	if hasVisible {
		oldVisible = parsed.value
		if visibleOrdinal > 0 && parsed.value != visibleOrdinal {
			visible = parsed.replaceIn(visible, visibleOrdinal)
		}
	}
	if hasHidden {
		return fmt.Sprintf("%s%05d%s%s%s", hiddenKind, sortOrder, sep, visible, ext), oldVisible, hasVisible
	}
	if forceHiddenPrefix {
		return fmt.Sprintf("%s%05d-%s%s", hiddenKind, sortOrder, visible, ext), oldVisible, hasVisible
	}
	return visible + ext, oldVisible, hasVisible
}
