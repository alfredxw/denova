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
	kind      visibleOrdinalKind
	value     int
	style     ordinalStyle
	word      string // e.g. "Chapter", "ch", "Section", "Volume", "Part"
	unit      string // e.g. "章", "节", "回", "集", "卷", "部"
	separator string // separator between word and numeral (or after numeric prefix)
	numStart  int    // byte index of numeral token in input string
	numEnd    int    // exclusive byte index of numeral token in input string
}

var (
	formatOrderPlaceholderRe = regexp.MustCompile(`\{order(?::0?(\d+))?\}`)
	invalidFilenameCharsRe   = regexp.MustCompile(`[\\/:*?"<>|{}\x00]`)

	specialUnnumberedCNRe = regexp.MustCompile(`^(?:序章|序幕|序言|楔子|引子|前言|尾声|后记|番外|正文)(?:$|[-_ 、.．:：\s0-9零〇一二三四五六七八九十百千万两])`)
	specialUnnumberedENRe = regexp.MustCompile(`(?i)^(?:prologue|epilogue|preface|afterword|interlude|extra)(?:$|[-_ .:：\s0-9ivxlcdm])`)

	cnChapterOrdinalRe   = regexp.MustCompile(`^第([0-9零〇一二三四五六七八九十百千万两]+)([章节回集])(.*)$`)
	cnVolumeOrdinalRe    = regexp.MustCompile(`^第([0-9零〇一二三四五六七八九十百千万两]+)([卷部辑篇])(.*)$`)
	cnVolumeShortRe      = regexp.MustCompile(`^卷([0-9零〇一二三四五六七八九十百千万两]+)((?:$|[-_ 、.．:：\s].*))$`)
	enChapterDigitsRe    = regexp.MustCompile(`(?i)^(chapter|ch|section)([-_ ]*)([0-9]+)((?:$|[-_ .:：\s].*))$`)
	enChapterRomanRe     = regexp.MustCompile(`(?i)^(chapter|ch|section)([-_ ]+)([ivxlcdm]+)((?:$|[-_ .:：\s].*))$`)
	enVolumeDigitsRe     = regexp.MustCompile(`(?i)^(volume|vol|part|book)([-_ ]*)([0-9]+)((?:$|[-_ .:：\s].*))$`)
	enVolumeRomanRe      = regexp.MustCompile(`(?i)^(volume|vol|part|book)([-_ ]+)([ivxlcdm]+)((?:$|[-_ .:：\s].*))$`)
	numericPrefixRe      = regexp.MustCompile(`^(\d{1,6})([-_ 、.．]+.*)$`)
	markdownATXHeadingRe = regexp.MustCompile(`^(\s*#{1,6}[ \t]+)(.+?)([ \t]*)$`)
)

// ManuscriptPathRename describes one completed or planned rename from its
// original workspace-relative path to its final workspace-relative path.
type ManuscriptPathRename struct {
	From           string `json:"from"`
	To             string `json:"to"`
	FromTitle      string `json:"from_title"`
	ToTitle        string `json:"to_title"`
	Directory      bool   `json:"directory,omitempty"`
	HeadingUpdated bool   `json:"heading_updated,omitempty"`
}

// RemapManuscriptPath maps a single workspace-relative path across a batch of
// simultaneous renames using exact match first, then longest renamed directory
// prefix. Chained renames (e.g. ch2->ch3, ch3->ch4) never cascade twice.
func RemapManuscriptPath(path string, renames []ManuscriptPathRename) string {
	if path == "" || len(renames) == 0 {
		return path
	}
	bestFrom := ""
	bestTo := ""
	for _, rename := range renames {
		if rename.From == path {
			return rename.To
		}
		if rename.Directory && strings.HasPrefix(path, rename.From+"/") && len(rename.From) > len(bestFrom) {
			bestFrom = rename.From
			bestTo = rename.To
		}
	}
	if bestFrom != "" {
		return bestTo + path[len(bestFrom):]
	}
	return path
}

func isSpecialUnnumberedTitle(base string) bool {
	trimmed := strings.TrimSpace(base)
	if trimmed == "" {
		return false
	}
	return specialUnnumberedCNRe.MatchString(trimmed) || specialUnnumberedENRe.MatchString(trimmed)
}

func splitHiddenPrefix(base string) (prefixKind string, order int, sep string, visible string, ok bool) {
	for _, item := range []struct {
		kind    string
		pattern *regexp.Regexp
	}{
		{"s", hiddenSectionPrefixPattern},
		{"ch", hiddenChapterPrefixPattern},
		{"v", hiddenVolumePrefixPattern},
	} {
		idx := item.pattern.FindStringSubmatchIndex(base)
		if len(idx) == 6 {
			order = parsePositiveInt(base[idx[2]:idx[3]])
			sep = base[idx[3]:idx[4]]
			visible = base[idx[4]:idx[5]]
			if sep == "" {
				sep = "-"
			}
			return item.kind, order, sep, visible, true
		}
	}
	return "", 0, "", base, false
}

func parseChapterVisibleOrdinal(base string, hasHiddenPrefix bool, hiddenOrder int, maxNumericHint int) (parsedVisibleOrdinal, bool) {
	if isSpecialUnnumberedTitle(base) {
		return parsedVisibleOrdinal{}, false
	}
	if idx := cnChapterOrdinalRe.FindStringSubmatchIndex(base); len(idx) == 8 {
		raw := base[idx[2]:idx[3]]
		value := parseChapterOrdinal(raw)
		if value > 0 {
			return parsedVisibleOrdinal{
				kind:     visibleOrdinalChinese,
				value:    value,
				style:    detectNumeralStyle(raw),
				unit:     base[idx[4]:idx[5]],
				numStart: idx[2],
				numEnd:   idx[3],
			}, true
		}
	}
	if parsed, ok := parseEnglishOrdinal(base, enChapterDigitsRe, enChapterRomanRe); ok {
		return parsed, true
	}
	if idx := numericPrefixRe.FindStringSubmatchIndex(base); len(idx) == 6 {
		raw := base[idx[2]:idx[3]]
		value := parsePositiveInt(raw)
		if value > 0 {
			// Guard year-like titles inside already-prefixed files (e.g. ch00001-2026-Winter.md).
			if !hasHiddenPrefix || value == hiddenOrder || (maxNumericHint > 0 && value <= maxNumericHint) {
				return parsedVisibleOrdinal{
					kind:      visibleOrdinalNumeric,
					value:     value,
					style:     detectNumeralStyle(raw),
					separator: base[idx[4]:idx[5]],
					numStart:  idx[2],
					numEnd:    idx[3],
				}, true
			}
		}
	}
	return parsedVisibleOrdinal{}, false
}

func parseVolumeVisibleOrdinal(base string) (parsedVisibleOrdinal, bool) {
	if idx := cnVolumeOrdinalRe.FindStringSubmatchIndex(base); len(idx) == 8 {
		raw := base[idx[2]:idx[3]]
		value := parseChapterOrdinal(raw)
		if value > 0 {
			return parsedVisibleOrdinal{
				kind:     visibleOrdinalChinese,
				value:    value,
				style:    detectNumeralStyle(raw),
				unit:     base[idx[4]:idx[5]],
				numStart: idx[2],
				numEnd:   idx[3],
			}, true
		}
	}
	if idx := cnVolumeShortRe.FindStringSubmatchIndex(base); len(idx) == 6 {
		raw := base[idx[2]:idx[3]]
		value := parseChapterOrdinal(raw)
		if value > 0 {
			return parsedVisibleOrdinal{
				kind:     visibleOrdinalChineseVolShort,
				value:    value,
				style:    detectNumeralStyle(raw),
				unit:     "卷",
				numStart: idx[2],
				numEnd:   idx[3],
			}, true
		}
	}
	if parsed, ok := parseEnglishOrdinal(base, enVolumeDigitsRe, enVolumeRomanRe); ok {
		return parsed, true
	}
	return parsedVisibleOrdinal{}, false
}

func parseEnglishOrdinal(base string, digitsRe, romanRe *regexp.Regexp) (parsedVisibleOrdinal, bool) {
	if idx := digitsRe.FindStringSubmatchIndex(base); len(idx) == 10 {
		raw := base[idx[6]:idx[7]]
		value := parsePositiveInt(raw)
		if value > 0 {
			return parsedVisibleOrdinal{
				kind:      visibleOrdinalEnglish,
				value:     value,
				style:     detectNumeralStyle(raw),
				word:      base[idx[2]:idx[3]],
				separator: base[idx[4]:idx[5]],
				numStart:  idx[6],
				numEnd:    idx[7],
			}, true
		}
	}
	if idx := romanRe.FindStringSubmatchIndex(base); len(idx) == 10 {
		raw := base[idx[6]:idx[7]]
		word := base[idx[2]:idx[3]]
		value := parseRomanNumeral(raw)
		if value > 0 && (raw == strings.ToUpper(raw) || (!strings.EqualFold(word, "ch") && value <= 50)) {
			// Accept only canonical Roman numerals (and avoid lowercase English words like "mix" = 1009).
			if strings.EqualFold(formatRomanNumeral(value, false), raw) {
				return parsedVisibleOrdinal{
					kind:      visibleOrdinalEnglish,
					value:     value,
					style:     detectNumeralStyle(raw),
					word:      word,
					separator: base[idx[4]:idx[5]],
					numStart:  idx[6],
					numEnd:    idx[7],
				}, true
			}
		}
	}
	return parsedVisibleOrdinal{}, false
}

func (p parsedVisibleOrdinal) replaceIn(base string, newValue int) string {
	formatted := formatOrdinalValue(newValue, p.style)
	return base[:p.numStart] + formatted + base[p.numEnd:]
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

func detectNumeralStyle(raw string) ordinalStyle {
	if allASCIIDigits(raw) {
		width := 0
		if len(raw) >= 2 && raw[0] == '0' {
			width = len(raw)
		}
		return ordinalStyle{kind: numeralArabic, width: width}
	}
	if isASCIIRoman(raw) {
		if raw == strings.ToLower(raw) {
			return ordinalStyle{kind: numeralRomanLower}
		}
		return ordinalStyle{kind: numeralRomanUpper}
	}
	return ordinalStyle{kind: numeralChinese}
}

func isASCIIRoman(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		switch value[i] {
		case 'I', 'V', 'X', 'L', 'C', 'D', 'M', 'i', 'v', 'x', 'l', 'c', 'd', 'm':
		default:
			return false
		}
	}
	return true
}

func formatOrdinalValue(n int, style ordinalStyle) string {
	switch style.kind {
	case numeralChinese:
		return formatChineseNumber(n)
	case numeralRomanUpper:
		if formatted := formatRomanNumeral(n, false); formatted != "" {
			return formatted
		}
	case numeralRomanLower:
		if formatted := formatRomanNumeral(n, true); formatted != "" {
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
	table := []struct {
		value  int
		symbol string
	}{
		{1000, "M"}, {900, "CM"}, {500, "D"}, {400, "CD"},
		{100, "C"}, {90, "XC"}, {50, "L"}, {40, "XL"},
		{10, "X"}, {9, "IX"}, {5, "V"}, {4, "IV"}, {1, "I"},
	}
	var b strings.Builder
	for _, entry := range table {
		for n >= entry.value {
			b.WriteString(entry.symbol)
			n -= entry.value
		}
	}
	if lower {
		return strings.ToLower(b.String())
	}
	return b.String()
}

var chineseDigits = [...]string{"零", "一", "二", "三", "四", "五", "六", "七", "八", "九"}

func formatChineseNumber(n int) string {
	if n <= 0 {
		return strconv.Itoa(n)
	}
	if n >= 100000000 {
		return strconv.Itoa(n)
	}
	high := n / 10000
	low := n % 10000
	if high == 0 {
		return formatChineseSection(low, false)
	}
	var b strings.Builder
	b.WriteString(formatChineseSection(high, false))
	b.WriteString("万")
	if low == 0 {
		return b.String()
	}
	if low < 1000 {
		b.WriteString("零")
	}
	b.WriteString(formatChineseSection(low, true))
	return b.String()
}

func formatChineseSection(n int, hasHigher bool) string {
	units := [...]struct {
		divisor int
		label   string
	}{
		{1000, "千"},
		{100, "百"},
		{10, "十"},
		{1, ""},
	}
	var b strings.Builder
	zeroPending := false
	started := false
	for _, unit := range units {
		digit := n / unit.divisor
		n %= unit.divisor
		if digit == 0 {
			if started {
				zeroPending = true
			}
			continue
		}
		if zeroPending {
			b.WriteString("零")
			zeroPending = false
		}
		// Standard chapter style omits leading "一" only for top-level 10..19 (第十章, 第十二章).
		if !(unit.divisor == 10 && digit == 1 && !started && !hasHigher) {
			b.WriteString(chineseDigits[digit])
		}
		b.WriteString(unit.label)
		started = true
	}
	return b.String()
}

// OrdinalLabels formats localized default labels such as "第%d章" / "Chapter %d".
type OrdinalLabels struct {
	Chapter func(order int) string
	Section func(order int) string
}

func (labels OrdinalLabels) chapterLabel(order int) string {
	if labels.Chapter != nil {
		return labels.Chapter(order)
	}
	return fmt.Sprintf("Chapter %d", order)
}

func (labels OrdinalLabels) sectionLabel(order int) string {
	if labels.Section != nil {
		return labels.Section(order)
	}
	return fmt.Sprintf("Section %d", order)
}

func formatNewManuscriptEntryName(
	format string,
	sortOrder int,
	title string,
	chapterLabel string,
	omitChapterLabel bool,
	isDir bool,
) (string, error) {
	safeTitle := safeFilenamePart(title)
	if safeTitle == "" {
		return "", fmt.Errorf("%w: title cannot form a filename", ErrInvalidManuscriptFormat)
	}
	safeChapter := safeFilenamePart(chapterLabel)
	renderedFormat := strings.TrimSpace(format)
	if omitChapterLabel {
		// Remove the {chapter} token and one adjacent separator for standalone
		// prefaces/epilogues so "序章" becomes "ch00001-序章.md" instead of "ch00001-第1章-序章.md".
		renderedFormat = strings.ReplaceAll(renderedFormat, "-{chapter}-", "-")
		renderedFormat = strings.ReplaceAll(renderedFormat, "_{chapter}_", "_")
		renderedFormat = strings.ReplaceAll(renderedFormat, " {chapter} ", " ")
		renderedFormat = strings.ReplaceAll(renderedFormat, "{chapter}-", "")
		renderedFormat = strings.ReplaceAll(renderedFormat, "{chapter}_", "")
		renderedFormat = strings.ReplaceAll(renderedFormat, "{chapter} ", "")
		renderedFormat = strings.ReplaceAll(renderedFormat, "-{chapter}", "")
		renderedFormat = strings.ReplaceAll(renderedFormat, "_{chapter}", "")
		renderedFormat = strings.ReplaceAll(renderedFormat, " {chapter}", "")
		renderedFormat = strings.ReplaceAll(renderedFormat, "{chapter}", "")
	} else {
		renderedFormat = strings.ReplaceAll(renderedFormat, "{chapter}", safeChapter)
	}
	rendered := formatOrderPlaceholderRe.ReplaceAllStringFunc(renderedFormat, func(match string) string {
		sub := formatOrderPlaceholderRe.FindStringSubmatch(match)
		if len(sub) == 2 && sub[1] != "" {
			if width, err := strconv.Atoi(sub[1]); err == nil && width > 0 {
				return fmt.Sprintf("%0*d", width, sortOrder)
			}
		}
		return strconv.Itoa(sortOrder)
	})
	rendered = strings.ReplaceAll(rendered, "{title}", safeTitle)
	rendered = strings.TrimSpace(rendered)
	if isDir {
		ext := strings.ToLower(filepath.Ext(rendered))
		if ext == ".md" || ext == ".txt" {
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

// rewriteLeadingChapterHeading updates only the ordinal token in a chapter's
// first non-empty heading line when that line explicitly carries oldOrdinal.
// Ordinary prose sentences are never modified.
func rewriteLeadingChapterHeading(content string, oldOrdinal, newOrdinal int, oldDisplayTitle string) (string, bool) {
	if content == "" || oldOrdinal <= 0 || newOrdinal <= 0 || oldOrdinal == newOrdinal {
		return content, false
	}
	bom := ""
	rest := content
	if strings.HasPrefix(rest, "\ufeff") {
		bom = "\ufeff"
		rest = rest[len("\ufeff"):]
	}
	offset := 0
	for offset < len(rest) {
		lineEnd := strings.IndexByte(rest[offset:], '\n')
		var lineWithEnding, line, ending string
		if lineEnd < 0 {
			lineWithEnding = rest[offset:]
			line = lineWithEnding
		} else {
			lineWithEnding = rest[offset : offset+lineEnd+1]
			line = rest[offset : offset+lineEnd]
			ending = "\n"
		}
		if strings.HasSuffix(line, "\r") {
			line = line[:len(line)-1]
			ending = "\r" + ending
		}
		if strings.TrimSpace(line) == "" {
			offset += len(lineWithEnding)
			continue
		}
		updatedLine, changed := rewriteHeadingLineOrdinal(line, oldOrdinal, newOrdinal, oldDisplayTitle)
		if !changed {
			return content, false
		}
		return bom + rest[:offset] + updatedLine + ending + rest[offset+len(lineWithEnding):], true
	}
	return content, false
}

func rewriteHeadingLineOrdinal(line string, oldOrdinal, newOrdinal int, oldDisplayTitle string) (string, bool) {
	if idx := markdownATXHeadingRe.FindStringSubmatchIndex(line); len(idx) == 8 {
		prefix := line[idx[2]:idx[3]]
		body := line[idx[4]:idx[5]]
		suffix := line[idx[6]:idx[7]]
		parsed, ok := parseChapterVisibleOrdinal(body, false, 0, 0)
		if !ok || parsed.value != oldOrdinal {
			return line, false
		}
		return prefix + parsed.replaceIn(body, newOrdinal) + suffix, true
	}
	trimmed := strings.TrimSpace(line)
	if !sameExportTitle(trimmed, oldDisplayTitle) {
		return line, false
	}
	leadingLen := len(line) - len(strings.TrimLeft(line, " \t"))
	trailingLen := len(line) - len(strings.TrimRight(line, " \t"))
	core := line[leadingLen : len(line)-trailingLen]
	parsed, ok := parseChapterVisibleOrdinal(core, false, 0, 0)
	if !ok || parsed.value != oldOrdinal {
		return line, false
	}
	return line[:leadingLen] + parsed.replaceIn(core, newOrdinal) + line[len(line)-trailingLen:], true
}

func rewriteEntryName(
	oldName string,
	isDir bool,
	hiddenKind string,
	sortOrder int,
	visibleOrdinal int,
	isVolume bool,
	forceHiddenPrefix bool,
	maxNumericHint int,
) (newName string, oldVisibleOrdinal int, hasVisibleOrdinal bool) {
	ext := ""
	base := oldName
	if !isDir {
		ext = filepath.Ext(oldName)
		base = strings.TrimSuffix(oldName, ext)
	}
	existingHiddenKind, existingHiddenOrder, sep, visible, hasHidden := splitHiddenPrefix(base)
	if isVolume {
		parsed, ok := parseVolumeVisibleOrdinal(visible)
		if ok {
			hasVisibleOrdinal = true
			oldVisibleOrdinal = parsed.value
			if visibleOrdinal > 0 && parsed.value != visibleOrdinal {
				visible = parsed.replaceIn(visible, visibleOrdinal)
			}
		}
	} else {
		parsed, ok := parseChapterVisibleOrdinal(visible, hasHidden, existingHiddenOrder, maxNumericHint)
		if ok {
			hasVisibleOrdinal = true
			oldVisibleOrdinal = parsed.value
			if visibleOrdinal > 0 && parsed.value != visibleOrdinal {
				visible = parsed.replaceIn(visible, visibleOrdinal)
			}
		}
	}
	if hasHidden && existingHiddenKind == hiddenKind {
		return fmt.Sprintf("%s%05d%s%s%s", hiddenKind, sortOrder, sep, visible, ext), oldVisibleOrdinal, hasVisibleOrdinal
	}
	if hasHidden {
		// Preserve mismatched hidden prefix width only by rewriting it to the canonical hidden prefix.
		return fmt.Sprintf("%s%05d%s%s%s", hiddenKind, sortOrder, sep, visible, ext), oldVisibleOrdinal, hasVisibleOrdinal
	}
	if forceHiddenPrefix {
		return fmt.Sprintf("%s%05d-%s%s", hiddenKind, sortOrder, visible, ext), oldVisibleOrdinal, hasVisibleOrdinal
	}
	return visible + ext, oldVisibleOrdinal, hasVisibleOrdinal
}
