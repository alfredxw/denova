package book

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	textunicode "golang.org/x/text/encoding/unicode"
)

const (
	NovelImportMaxPreviewChapters = 12
	NovelImportDefaultSampleChars = 20000
	NovelImportMinSampleChars     = 2000
	NovelImportMaxSampleChars     = 100000

	NovelImportSplitStrategyBuiltin = "builtin"
	NovelImportSplitStrategyLocal   = "local_regex"
	NovelImportSplitStrategyAgent   = "tool_agent_regex"
	NovelImportSplitStrategyCustom  = "custom_regex"

	NovelImportSingleChapterWarning       = "novel_import_single_chapter"
	NovelImportAgentFallbackWarning       = "novel_import_agent_fallback"
	NovelImportRegexFewChaptersWarning    = "novel_import_regex_few_chapters"
	NovelImportRegexFallbackWarningPrefix = "novel_import_regex_fallback:"

	NovelImportLanguageChinese = "zh"
	NovelImportLanguageEnglish = "en"
	NovelImportLanguageUnknown = "unknown"
)

var (
	prefaceLineRe    = regexp.MustCompile(`^(?:(?:序章|楔子|引子|前言|序幕|序言|尾声|后记|番外)(?:\s*[0-9零〇一二三四五六七八九十百千万两]*\s*(?:[:：、\-—.．]\s*)?[^\n\r]{0,80})?|序(?:\s*[:：、\-—.．]\s*[^\n\r]{0,80})?)$`)
	numberedLineRe   = regexp.MustCompile(`^[0-9]{1,4}[\.、]\s*[^\n\r]{1,80}$`)
	blankLinePattern = regexp.MustCompile(`\n{3,}`)

	localChapterRegexCandidates = []struct{ name, pattern string }{
		{"common_novel_title", `(?i)^\s*((?:第[0-9零〇一二三四五六七八九十百千万两]+[章节卷回部集]|卷[0-9零〇一二三四五六七八九十百千万两]+|[0-9零〇一二三四五六七八九十百千万两]+卷|[上下前后终][卷部]|序章|楔子|引子|前言|序幕|序言|尾声|后记|番外|chapter\s+[0-9ivxlcdm]+|part\s+[0-9ivxlcdm]+|volume\s+[0-9ivxlcdm]+|section\s+[0-9ivxlcdm]+)[^\n\r]{0,80})$`},
		{"markdown", `^\s{0,3}#{1,6}\s+(.+?)\s*$`},
		{"cn_chapter", `^\s*(第[0-9零〇一二三四五六七八九十百千万两]+[章节回集][^\n\r]{0,80})$`},
		{"cn_volume", `^\s*((?:第[0-9零〇一二三四五六七八九十百千万两]+[卷部]|卷[0-9零〇一二三四五六七八九十百千万两]+|[0-9零〇一二三四五六七八九十百千万两]+卷|[上下前后终][卷部])[^\n\r]{0,80})$`},
		{"preface_or_epilogue", `^\s*((?:(?:序章|楔子|引子|前言|序幕|序言|尾声|后记|番外)(?:\s*[0-9零〇一二三四五六七八九十百千万两]*\s*(?:[:：、\-—.．]\s*)?[^\n\r]{0,80})?|序(?:\s*[:：、\-—.．]\s*[^\n\r]{0,80})?))\s*$`},
		{"en_chapter", `(?i)^\s*(chapter\s+[0-9ivxlcdm]+[^\n\r]{0,80})$`},
		{"en_volume", `(?i)^\s*((?:part|volume)\s+[0-9ivxlcdm]+[^\n\r]{0,80})$`},
		{"numbered_title", `^\s*([0-9]{1,4}[\.、]\s*[^\n\r]{1,80})$`},
		{"cn_numbered_title", `^\s*([一二三四五六七八九十百千万两〇零]{1,8}[、\.．]\s*[^\n\r]{1,80})$`},
		{"bracket_numbered_title", `^\s*([（(]?[0-9一二三四五六七八九十百千万两〇零]{1,8}[）)]\s*[^\n\r]{1,80})$`},
	}
)

type NovelImportOptions struct {
	Structure       ChapterStructure
	SampleChars     int
	SplitStrategy   string
	SplitRegex      string
	InferSplitRegex func(sample string) (string, error)
	sourceExt       string
}

type NovelImportPreview struct {
	Structure             ChapterStructure     `json:"structure"`
	Title                 string               `json:"title"`
	Language              string               `json:"language,omitempty"`
	ChapterFilenameFormat string               `json:"chapter_filename_format,omitempty"`
	VolumeDirFormat       string               `json:"volume_dir_format,omitempty"`
	SplitStrategy         string               `json:"split_strategy"`
	SplitRegex            string               `json:"split_regex"`
	SampleChars           int                  `json:"sample_chars"`
	ChapterCount          int                  `json:"chapter_count"`
	TotalChars            int                  `json:"total_chars"`
	Chapters              []NovelImportChapter `json:"chapters"`
	Warnings              []string             `json:"warnings,omitempty"`
}

type NovelImportChapter struct {
	Index      int    `json:"index"`
	Title      string `json:"title"`
	Chars      int    `json:"chars"`
	Path       string `json:"path,omitempty"`
	Volume     string `json:"volume,omitempty"`
	VolumePath string `json:"volume_path,omitempty"`
}

type NovelImportResult struct {
	Workspace    string    `json:"workspace"`
	BookMeta     *BookMeta `json:"book_meta,omitempty"`
	Title        string    `json:"title"`
	ChapterCount int       `json:"chapter_count"`
	TotalChars   int       `json:"total_chars"`
	ChapterPaths []string  `json:"chapter_paths"`
	Message      string    `json:"message"`
}

type parsedNovelChapter struct {
	parent                     string
	parentOrder, volumeOrder   int
	emptyContainer, volumeOnly bool
	NovelImportChapter
	Content string
}

type parsedNovel struct {
	containers []string
	Preview    NovelImportPreview
	Chapters   []parsedNovelChapter
}

type novelImportTitleKind string

const (
	novelImportTitleChapter novelImportTitleKind = "chapter"
	novelImportTitleSection novelImportTitleKind = "section"
	novelImportTitleVolume  novelImportTitleKind = "volume"
)

type novelImportTitle struct {
	title string
	kind  novelImportTitleKind
}

type novelImportMarker struct {
	line int
	info novelImportTitle
}

func PreviewNovelImport(filename string, data []byte, opts ...NovelImportOptions) (NovelImportPreview, error) {
	parsed, err := parseNovelImport(filename, data, mergeNovelImportOptions(opts...))
	if err != nil {
		return NovelImportPreview{}, err
	}
	return parsed.Preview, nil
}

func ImportNovelToWorkspace(workspace, filename string, data []byte, opts ...NovelImportOptions) (NovelImportPreview, []string, error) {
	parsed, err := parseNovelImport(filename, data, mergeNovelImportOptions(opts...))
	if err != nil {
		return NovelImportPreview{}, nil, err
	}
	if err := os.MkdirAll(filepath.Join(workspace, "chapters"), 0o755); err != nil {
		return NovelImportPreview{}, nil, fmt.Errorf("创建章节目录失败: %w", err)
	}
	if err := InitializeChapterStructure(workspace, parsed.Preview.Structure); err != nil {
		return NovelImportPreview{}, nil, err
	}
	svc := NewService(workspace)
	for _, path := range parsed.containers {
		if err := svc.Create(path, "dir", ""); err != nil && !os.IsExist(err) {
			return NovelImportPreview{}, nil, err
		}
	}
	paths := make([]string, 0, len(parsed.Chapters))
	for _, ch := range parsed.Chapters {
		dst := filepath.Join(workspace, filepath.FromSlash(ch.Path))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return NovelImportPreview{}, nil, fmt.Errorf("创建章节子目录失败: %w", err)
		}
		if err := os.WriteFile(dst, []byte(ch.Content), 0o644); err != nil {
			return NovelImportPreview{}, nil, fmt.Errorf("写入章节失败 %s: %w", ch.Path, err)
		}
		paths = append(paths, ch.Path)
	}
	preview := parsed.Preview
	for i := range preview.Chapters {
		if i < len(paths) {
			preview.Chapters[i].Path = paths[i]
		}
	}
	return preview, paths, nil
}

func parseNovelImport(filename string, data []byte, opts NovelImportOptions) (parsedNovel, error) {
	if opts.Structure != "" && !opts.Structure.Valid() {
		return parsedNovel{}, ErrInvalidStructure
	}
	name := strings.TrimSpace(filename)
	ext := strings.ToLower(filepath.Ext(name))
	if ext != ".txt" && ext != ".md" && ext != ".markdown" {
		return parsedNovel{}, fmt.Errorf("只支持 txt/md 文件")
	}
	if len(data) == 0 {
		return parsedNovel{}, fmt.Errorf("文件为空")
	}
	decoded, err := decodeNovelTextBytes(data)
	if err != nil {
		return parsedNovel{}, fmt.Errorf("只支持 UTF-8、UTF-16 或 GB18030 编码的 txt/md 文件")
	}
	text := normalizeNovelText(decoded)
	if strings.TrimSpace(text) == "" {
		return parsedNovel{}, fmt.Errorf("文件内容为空")
	}
	opts.sourceExt = ext
	language := detectNovelImportLanguage(text)
	title := strings.TrimSuffix(filepath.Base(name), filepath.Ext(name))
	chapters, splitStrategy, splitRegex, warnings, err := splitNovelChaptersWithOptions(text, opts)
	if err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[novel-import] parse failed filename=%q err=%v", name, err))
		return parsedNovel{}, err
	}
	if ext == ".txt" {
		for i := range chapters {
			chapters[i].Content = formatPlainTextChapterForMarkdown(chapters[i].Content)
		}
	}
	chapters, structure, containers := reshapeNovelChapters(chapters, opts.Structure, language)
	totalChars := 0
	for i := range chapters {
		chapters[i].Index = i + 1
		chapters[i].Chars = utf8.RuneCountInString(chapters[i].Content)
		totalChars += chapters[i].Chars
	}
	if len(chapters) == 1 {
		warnings = append(warnings, NovelImportSingleChapterWarning)
	}
	previewCount := min(len(chapters), NovelImportMaxPreviewChapters)
	previewChapters := make([]NovelImportChapter, previewCount)
	for i := 0; i < previewCount; i++ {
		previewChapters[i] = chapters[i].NovelImportChapter
	}
	return parsedNovel{
		containers: containers,
		Preview: NovelImportPreview{
			Structure: structure, Title: title, Language: language,
			ChapterFilenameFormat: DefaultChapterFilenameFormat, VolumeDirFormat: DefaultVolumeDirFormat,
			SplitStrategy: splitStrategy, SplitRegex: splitRegex, SampleChars: opts.SampleChars,
			ChapterCount: len(chapters), TotalChars: totalChars, Chapters: previewChapters, Warnings: warnings,
		},
		Chapters: chapters,
	}, nil
}

func mergeNovelImportOptions(opts ...NovelImportOptions) NovelImportOptions {
	out := NovelImportOptions{SampleChars: NovelImportDefaultSampleChars}
	if len(opts) > 0 {
		out = opts[0]
	}
	if out.SampleChars <= 0 {
		out.SampleChars = NovelImportDefaultSampleChars
	}
	out.SampleChars = min(max(out.SampleChars, NovelImportMinSampleChars), NovelImportMaxSampleChars)
	out.SplitStrategy, out.SplitRegex = strings.TrimSpace(out.SplitStrategy), strings.TrimSpace(out.SplitRegex)
	return out
}

func normalizeNovelText(text string) string {
	text = strings.TrimPrefix(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\ufeff")
	return strings.TrimSpace(blankLinePattern.ReplaceAllString(text, "\n\n"))
}

func formatPlainTextChapterForMarkdown(content string) string {
	var paragraphs []string
	for _, line := range strings.Split(strings.TrimSpace(content), "\n") {
		if line = normalizePlainTextLineForMarkdown(line); strings.TrimSpace(line) != "" {
			paragraphs = append(paragraphs, line)
		}
	}
	if len(paragraphs) == 0 {
		return "\n"
	}
	return strings.Join(paragraphs, "\n\n") + "\n"
}

func normalizePlainTextLineForMarkdown(line string) string {
	line = strings.Trim(line, " \t")
	if line == "" {
		return ""
	}
	if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
		return "\\" + line
	}
	switch line[0] {
	case '#', '>':
		return "\\" + line
	case '-', '+', '*':
		if len(line) == 1 || line[1] == ' ' || line[1] == '\t' || line[1] == line[0] {
			return "\\" + line
		}
	}
	for i := 0; i < len(line); i++ {
		if ch := line[i]; ch >= '0' && ch <= '9' {
			continue
		} else if i > 0 && (ch == '.' || ch == ')') && i+1 < len(line) && (line[i+1] == ' ' || line[i+1] == '\t') {
			return line[:i] + "\\" + line[i:]
		}
		break
	}
	return line
}

func splitNovelChaptersWithOptions(text string, opts NovelImportOptions) ([]parsedNovelChapter, string, string, []string, error) {
	warnings, allowMD := []string{}, opts.sourceExt == ".md" || opts.sourceExt == ".markdown"
	if opts.SplitRegex != "" {
		chapters, err := splitNovelChaptersByRegex(text, opts.SplitRegex)
		if err != nil {
			return nil, "", "", nil, err
		}
		if len(chapters) < 2 {
			return nil, "", "", nil, fmt.Errorf("自定义章节正则至少需要识别 2 个章节标题")
		}
		strategy := NovelImportSplitStrategyCustom
		if opts.SplitStrategy == NovelImportSplitStrategyAgent {
			strategy = NovelImportSplitStrategyAgent
		}
		return chapters, strategy, opts.SplitRegex, warnings, nil
	}
	if opts.SplitStrategy == NovelImportSplitStrategyBuiltin || opts.InferSplitRegex == nil {
		return splitNovelChapters(text, allowMD), NovelImportSplitStrategyBuiltin, "", warnings, nil
	}
	sample := firstRunes(text, opts.SampleChars)
	if opts.SplitStrategy != NovelImportSplitStrategyAgent {
		if regex, ok := inferLocalChapterSplitRegex(sample, allowMD); ok {
			if chapters, err := splitNovelChaptersByRegex(text, regex); err == nil && len(chapters) >= 2 {
				return chapters, NovelImportSplitStrategyLocal, regex, warnings, nil
			}
		}
	}
	regex, err := opts.InferSplitRegex(buildChapterSplitInferenceContext(sample))
	if err != nil {
		return splitNovelChapters(text, allowMD), NovelImportSplitStrategyBuiltin, "", append(warnings, NovelImportAgentFallbackWarning), nil
	}
	regex = strings.TrimSpace(regex)
	chapters, splitErr := splitNovelChaptersByRegex(text, regex)
	if splitErr != nil {
		return splitNovelChapters(text, allowMD), NovelImportSplitStrategyBuiltin, "", append(warnings, NovelImportRegexFallbackWarningPrefix+splitErr.Error()), nil
	}
	if len(chapters) < 2 {
		return splitNovelChapters(text, allowMD), NovelImportSplitStrategyBuiltin, "", append(warnings, NovelImportRegexFewChaptersWarning), nil
	}
	return chapters, NovelImportSplitStrategyAgent, regex, warnings, nil
}

func splitNovelChapters(text string, allowMarkdownHeadings bool) []parsedNovelChapter {
	lines := strings.Split(text, "\n")
	var markers []novelImportMarker
	for i, line := range lines {
		if info, ok := novelImportLineTitle(line, allowMarkdownHeadings); ok {
			markers = append(markers, novelImportMarker{line: i, info: info})
		}
	}
	if len(markers) == 0 {
		return []parsedNovelChapter{{NovelImportChapter: NovelImportChapter{Title: "正文"}, Content: text + "\n"}}
	}
	if chapters, err := chaptersFromMarkers(lines, markers); err == nil {
		return chapters
	}
	return []parsedNovelChapter{{NovelImportChapter: NovelImportChapter{Title: "正文"}, Content: text + "\n"}}
}

func splitNovelChaptersByRegex(text, pattern string) ([]parsedNovelChapter, error) {
	if pattern = strings.TrimSpace(pattern); pattern == "" {
		return nil, fmt.Errorf("章节正则不能为空")
	}
	lines := strings.Split(text, "\n")
	markers, err := scanRegexMarkersLines(lines, pattern, false)
	if err != nil {
		return nil, fmt.Errorf("章节正则无效: %w", err)
	}
	if len(markers) == 0 {
		return []parsedNovelChapter{{NovelImportChapter: NovelImportChapter{Title: "正文"}, Content: text + "\n"}}, nil
	}
	return chaptersFromMarkers(lines, markers)
}

func inferLocalChapterSplitRegex(sample string, allowMarkdownHeadings bool) (string, bool) {
	lines := strings.Split(sample, "\n")
	bestPattern, bestCount := "", 0
	for _, c := range localChapterRegexCandidates {
		if c.name == "markdown" && !allowMarkdownHeadings {
			continue
		}
		if markers, err := scanRegexMarkersLines(lines, c.pattern, true); err == nil && len(markers) >= 2 && len(markers) > bestCount {
			bestPattern, bestCount = c.pattern, len(markers)
		}
	}
	return bestPattern, bestCount >= 2
}

func scanRegexMarkersLines(lines []string, pattern string, requireStandalone bool) ([]novelImportMarker, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	var markers []novelImportMarker
	for i, line := range lines {
		matches := re.FindStringSubmatch(line)
		if len(matches) == 0 {
			continue
		}
		title := strings.TrimSpace(matches[0])
		if len(matches) > 1 && strings.TrimSpace(matches[1]) != "" {
			title = strings.TrimSpace(matches[1])
		}
		if title = strings.Trim(title, "# \t"); title == "" || (requireStandalone && !isLikelyStandaloneChapterTitle(title)) {
			continue
		}
		markers = append(markers, novelImportMarker{line: i, info: classifyNovelImportTitle(title)})
	}
	return markers, nil
}

func buildChapterSplitInferenceContext(sample string) string {
	var sb strings.Builder
	sb.WriteString("The following short-line candidates were extracted from a novel sample; they are not complete prose. Infer the chapter or volume title-line regex only from these candidates.\nCandidate lines:\n")
	count := 0
	for i, line := range strings.Split(sample, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || utf8.RuneCountInString(trimmed) > 100 ||
			(!isLikelyStandaloneChapterTitle(trimmed) && (strings.ContainsAny(trimmed, "。！？；!?;") ||
				!strings.ContainsAny(trimmed, "#第章节卷回部集序楔子引前言幕尾声后记番外上下前后终ChapterchapterPARTPartVolumevolume0123456789一二三四五六七八九十百千万〇零、．."))) {
			continue
		}
		fmt.Fprintf(&sb, "%d: %s\n", i+1, trimmed)
		if count++; count >= 160 {
			break
		}
	}
	if count == 0 {
		sb.WriteString("No short-line candidate was extracted; the beginning of the sample follows.\n")
		sb.WriteString(firstRunes(sample, 3000))
	}
	return sb.String()
}

func isLikelyStandaloneChapterTitle(title string) bool {
	title = strings.TrimSpace(title)
	return title != "" && utf8.RuneCountInString(title) <= 100 && !strings.ContainsAny(title, "。！？；!?;")
}

func chaptersFromMarkers(lines []string, markers []novelImportMarker) ([]parsedNovelChapter, error) {
	classifyMarkdownStructure(lines, markers)
	for _, m := range markers {
		if m.info.kind == novelImportTitleSection {
			return threeLevelChaptersFromMarkers(lines, markers), nil
		}
	}
	chapters := []parsedNovelChapter{}
	currentVolume, volumeOrder := "", 0
	if preface := strings.TrimSpace(strings.Join(lines[:markers[0].line], "\n")); preface != "" {
		chapters = append(chapters, parsedNovelChapter{NovelImportChapter: NovelImportChapter{Title: "序章"}, Content: preface + "\n"})
	}
	for i, cur := range markers {
		end := len(lines)
		if i+1 < len(markers) {
			end = markers[i+1].line
		}
		if cur.info.kind == novelImportTitleVolume {
			currentVolume, volumeOrder = cur.info.title, volumeOrder+1
			if strings.TrimSpace(strings.Join(lines[cur.line+1:end], "\n")) == "" {
				continue
			}
			chapters = append(chapters, parsedNovelChapter{
				volumeOrder: volumeOrder, NovelImportChapter: NovelImportChapter{Title: cur.info.title, Volume: currentVolume},
				Content: strings.TrimSpace(strings.Join(lines[cur.line:end], "\n")) + "\n",
			})
			continue
		}
		if content := strings.TrimSpace(strings.Join(lines[cur.line:end], "\n")); content != "" {
			chapters = append(chapters, parsedNovelChapter{
				volumeOrder: volumeOrder, NovelImportChapter: NovelImportChapter{Title: cur.info.title, Volume: currentVolume},
				Content: content + "\n",
			})
		}
	}
	if len(chapters) == 0 {
		return []parsedNovelChapter{{NovelImportChapter: NovelImportChapter{Title: "正文"}, Content: strings.TrimSpace(strings.Join(lines, "\n")) + "\n"}}, nil
	}
	return chapters, nil
}

func isNovelVolumeTitle(title string) bool {
	if utf8.RuneCountInString(title) > 90 || strings.ContainsAny(title, "。！？；，,.!?;") {
		return false
	}
	if parsed, ok := parseVolumeVisibleOrdinal(title); ok {
		return parsed.kind != visibleOrdinalEnglish || (!strings.EqualFold(parsed.word, "book") && !strings.EqualFold(parsed.word, "vol"))
	}
	return cnVolumeExtraRe.MatchString(title)
}

func isNovelChapterOrSectionTitle(title string) (novelImportTitleKind, bool) {
	if utf8.RuneCountInString(title) > 90 {
		return "", false
	}
	if parsed, ok := parseChapterVisibleOrdinal(title, false, 0, 0); ok {
		switch parsed.kind {
		case visibleOrdinalChinese:
			if strings.ContainsAny(title, "。！？；，,.!?;") {
				return "", false
			}
			if parsed.unit == "节" {
				return novelImportTitleSection, true
			}
			return novelImportTitleChapter, true
		case visibleOrdinalEnglish:
			if parsed.separator == "" || strings.EqualFold(parsed.word, "ch") {
				return "", false
			}
			if strings.EqualFold(parsed.word, "section") {
				return novelImportTitleSection, true
			}
			return novelImportTitleChapter, true
		}
	}
	return "", false
}

func novelImportLineTitle(line string, allowMarkdownHeading bool) (novelImportTitle, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return novelImportTitle{}, false
	}
	if idx := markdownATXHeadingRe.FindStringSubmatchIndex(trimmed); len(idx) == 8 {
		title := strings.TrimSpace(trimmed[idx[4]:idx[5]])
		if allowMarkdownHeading || isNovelVolumeTitle(title) || prefaceLineRe.MatchString(title) {
			return classifyNovelImportTitle(title), true
		}
		if _, ok := isNovelChapterOrSectionTitle(title); ok {
			return classifyNovelImportTitle(title), true
		}
	}
	if isNovelVolumeTitle(trimmed) {
		return novelImportTitle{title: strings.Trim(trimmed, "# \t"), kind: novelImportTitleVolume}, true
	}
	if kind, ok := isNovelChapterOrSectionTitle(trimmed); ok {
		return novelImportTitle{title: strings.Trim(trimmed, "# \t"), kind: kind}, true
	}
	if (prefaceLineRe.MatchString(trimmed) && !strings.ContainsAny(trimmed, "。！？；，,.!?;")) || numberedLineRe.MatchString(trimmed) {
		return classifyNovelImportTitle(trimmed), true
	}
	return novelImportTitle{}, false
}

func classifyNovelImportTitle(title string) novelImportTitle {
	title = strings.Trim(title, "# \t")
	if kind, ok := isNovelChapterOrSectionTitle(title); ok && kind == novelImportTitleSection {
		return novelImportTitle{title: title, kind: novelImportTitleSection}
	}
	if isNovelVolumeTitle(title) {
		return novelImportTitle{title: title, kind: novelImportTitleVolume}
	}
	return novelImportTitle{title: title, kind: novelImportTitleChapter}
}

func classifyMarkdownStructure(lines []string, markers []novelImportMarker) {
	levels := map[int]bool{}
	for _, m := range markers {
		if _, ok := isNovelChapterOrSectionTitle(m.info.title); ok || isNovelVolumeTitle(m.info.title) {
			return
		}
		line := strings.TrimSpace(lines[m.line])
		if level := len(line) - len(strings.TrimLeft(line, "#")); level > 0 {
			levels[level] = true
		}
	}
	if len(levels) != 3 {
		return
	}
	var ordered []int
	for l := range levels {
		ordered = append(ordered, l)
	}
	sort.Ints(ordered)
	kinds := map[int]novelImportTitleKind{ordered[0]: novelImportTitleVolume, ordered[1]: novelImportTitleChapter, ordered[2]: novelImportTitleSection}
	for i := range markers {
		line := strings.TrimSpace(lines[markers[i].line])
		if k, ok := kinds[len(line)-len(strings.TrimLeft(line, "#"))]; ok {
			markers[i].info.kind = k
		}
	}
}

func threeLevelChaptersFromMarkers(lines []string, markers []novelImportMarker) []parsedNovelChapter {
	chapters := []parsedNovelChapter{}
	volume, parent, volumeOrder, parentOrder := "", "", 0, 0
	if preface := strings.TrimSpace(strings.Join(lines[:markers[0].line], "\n")); preface != "" {
		chapters = append(chapters, parsedNovelChapter{NovelImportChapter: NovelImportChapter{Title: "序章"}, Content: preface + "\n"})
	}
	for i, m := range markers {
		end := len(lines)
		if i+1 < len(markers) {
			end = markers[i+1].line
		}
		body := strings.TrimSpace(strings.Join(lines[m.line+1:end], "\n"))
		entry := parsedNovelChapter{
			NovelImportChapter: NovelImportChapter{Title: m.info.title},
			Content:            strings.TrimSpace(strings.Join(lines[m.line:end], "\n")) + "\n",
		}
		switch m.info.kind {
		case novelImportTitleVolume:
			volume, parent, volumeOrder, parentOrder, entry.volumeOnly = m.info.title, "", volumeOrder+1, parentOrder+1, body == ""
		case novelImportTitleChapter:
			parent, parentOrder, entry.emptyContainer = m.info.title, parentOrder+1, body == ""
		case novelImportTitleSection:
			if parent == "" {
				parent, parentOrder = m.info.title, parentOrder+1
			}
		}
		entry.Volume, entry.volumeOrder, entry.parent, entry.parentOrder = volume, volumeOrder, parent, parentOrder
		chapters = append(chapters, entry)
	}
	return chapters
}

func reshapeNovelChapters(chapters []parsedNovelChapter, target ChapterStructure, language string) ([]parsedNovelChapter, ChapterStructure, []string) {
	detected := StructureChapters
	for _, ch := range chapters {
		if ch.parent != "" {
			detected = StructureSections
			break
		}
		if ch.Volume != "" {
			detected = StructureVolumes
		}
	}
	if target == "" {
		target = detected
	}
	if target == detected && detected != StructureSections {
		volumePaths := map[int]string{}
		for i := range chapters {
			parent := "chapters"
			if chapters[i].Volume != "" {
				order := chapters[i].volumeOrder
				if volumePaths[order] == "" {
					volumePaths[order] = prefixedVolumePath(len(volumePaths)+1, chapters[i].Volume)
				}
				parent, chapters[i].VolumePath = volumePaths[order], volumePaths[order]
			}
			chapters[i].Path = parent + "/" + chapterFilename(i+1, chapters[i].Title, language)
		}
		return chapters, target, nil
	}
	titles := StructureTitles{Volume: "Volume 1", Section: "Section 1"}
	if language == NovelImportLanguageChinese {
		titles = StructureTitles{Volume: "第一卷", Section: "第一节"}
	}
	var volumes []manuscriptVolume
	lastVolume, lastParent, lastOrder, lastVolumeOrder := "", "", -1, -1
	for _, src := range chapters {
		if len(volumes) == 0 || src.Volume != lastVolume || src.volumeOrder != lastVolumeOrder {
			volumes = append(volumes, manuscriptVolume{title: src.Volume})
			lastVolume, lastVolumeOrder, lastParent, lastOrder = src.Volume, src.volumeOrder, "", -1
		}
		vol := &volumes[len(volumes)-1]
		if src.volumeOnly {
			continue
		}
		if src.parent == "" || src.parent != lastParent || src.parentOrder != lastOrder || len(vol.chapters) == 0 {
			title := firstNonEmptyText(src.parent, src.Title)
			vol.chapters = append(vol.chapters, manuscriptChapter{title: title, container: src.parent != ""})
			lastParent, lastOrder = src.parent, src.parentOrder
		}
		if ch := &vol.chapters[len(vol.chapters)-1]; !src.emptyContainer {
			ch.parts = append(ch.parts, manuscriptPart{title: src.Title, content: src.Content})
		}
	}
	plan := buildStructure(volumes, target, titles)
	result, containers := []parsedNovelChapter{}, []string{}
	var visit func([]ManuscriptNode, string, string)
	visit = func(nodes []ManuscriptNode, volume, volumePath string) {
		for _, node := range nodes {
			if node.Directory {
				containers = append(containers, node.Path)
				if filepath.Dir(node.Path) == "chapters" {
					volume, volumePath = node.Title, node.Path
				}
				visit(node.Children, volume, volumePath)
			} else {
				result = append(result, parsedNovelChapter{
					NovelImportChapter: NovelImportChapter{Title: node.Title, Path: node.Path, Volume: volume, VolumePath: volumePath},
					Content:            string(plan.files[node.Path]),
				})
			}
		}
	}
	visit(plan.After, "", "")
	return result, target, containers
}

func firstRunes(value string, max int) string {
	if max <= 0 || utf8.RuneCountInString(value) <= max {
		return value
	}
	return string([]rune(value)[:max])
}

func chapterFilename(index int, title, language string) string {
	cleanTitle := firstNonEmptyText(safeFilenamePart(title), "chapter")
	chapterPart, titlePart := cleanTitle, ""
	if ch, rest := splitChapterTitleForFilename(title, language); ch != "" {
		chapterPart, titlePart = safeFilenamePart(ch), safeFilenamePart(rest)
	}
	parts := []string{fmt.Sprintf("ch%05d", index), chapterPart}
	if titlePart != "" {
		parts = append(parts, titlePart)
	}
	return strings.Join(parts, "-") + ".md"
}

func prefixedVolumePath(index int, volume string) string {
	if clean := safeFilenamePart(volume); clean != "" {
		return filepath.ToSlash(filepath.Join("chapters", fmt.Sprintf("v%05d-%s", index, clean)))
	}
	return "chapters"
}

func splitChapterTitleForFilename(title, language string) (string, string) {
	title = strings.TrimSpace(strings.Trim(title, "# \t"))
	const trimCutset = " \t:：、-—.．"
	if language == NovelImportLanguageEnglish {
		if parsed, ok := parseEnglishOrdinal(title, enChapterDigitsRe, enChapterRomanRe); ok && parsed.separator != "" && !strings.EqualFold(parsed.word, "section") {
			return strings.TrimSpace(title[:parsed.numEnd]), strings.TrimLeft(parsed.rest, trimCutset)
		}
		if m := specialUnnumberedENRe.FindStringSubmatch(title); len(m) == 2 && (strings.EqualFold(m[1], "prologue") || strings.EqualFold(m[1], "epilogue")) {
			return m[1], strings.TrimLeft(title[len(m[1]):], trimCutset)
		}
		return "", ""
	}
	if parsed, ok := parseChapterVisibleOrdinal(title, false, 0, 0); ok && parsed.kind == visibleOrdinalChinese {
		return title[:parsed.numEnd] + parsed.unit, strings.TrimLeft(parsed.rest, trimCutset)
	}
	if m := specialUnnumberedCNRe.FindStringSubmatch(title); len(m) == 2 && m[1] != "正文" {
		return m[1], strings.TrimLeft(title[len(m[1]):], trimCutset)
	}
	return "", ""
}

func detectNovelImportLanguage(text string) string {
	han, latin := 0, 0
	for _, r := range text {
		switch {
		case unicode.Is(unicode.Han, r):
			han++
		case (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z'):
			latin++
		}
		if han+latin >= 4000 {
			break
		}
	}
	if han > 0 && han*4 >= latin {
		return NovelImportLanguageChinese
	}
	if latin > 0 {
		return NovelImportLanguageEnglish
	}
	return NovelImportLanguageUnknown
}

func safeFilenamePart(input string) string {
	var out []rune
	lastDash := false
	for _, r := range strings.TrimSpace(input) {
		if unicode.IsSpace(r) || strings.ContainsRune(`/\:*?"<>|`, r) {
			if !lastDash {
				out, lastDash = append(out, '-'), true
			}
			continue
		}
		out, lastDash = append(out, r), false
		if len(out) >= 48 {
			break
		}
	}
	return strings.Trim(strings.TrimSpace(string(out)), "-.")
}

func decodeNovelTextBytes(data []byte) (string, error) {
	decodeWith := func(fn func([]byte) ([]byte, error)) (string, error) {
		decoded, err := fn(data)
		if err != nil || !utf8.Valid(decoded) {
			return "", fmt.Errorf("不支持的文本编码")
		}
		return string(decoded), nil
	}
	if len(data) >= 3 && bytes.Equal(data[:3], []byte{0xef, 0xbb, 0xbf}) {
		if !utf8.Valid(data[3:]) {
			return "", fmt.Errorf("不支持的文本编码")
		}
		return string(data[3:]), nil
	}
	if len(data) >= 2 {
		if bytes.Equal(data[:2], []byte{0xff, 0xfe}) {
			return decodeWith(textunicode.UTF16(textunicode.LittleEndian, textunicode.ExpectBOM).NewDecoder().Bytes)
		}
		if bytes.Equal(data[:2], []byte{0xfe, 0xff}) {
			return decodeWith(textunicode.UTF16(textunicode.BigEndian, textunicode.ExpectBOM).NewDecoder().Bytes)
		}
	}
	if utf8.Valid(data) {
		if text := string(data); decodedTextPenalty(text) == 0 {
			return text, nil
		}
	}
	bestText, bestScore := "", int(^uint(0)>>1)
	for _, fn := range []func([]byte) ([]byte, error){
		simplifiedchinese.GB18030.NewDecoder().Bytes,
		textunicode.UTF16(textunicode.LittleEndian, textunicode.IgnoreBOM).NewDecoder().Bytes,
		textunicode.UTF16(textunicode.BigEndian, textunicode.IgnoreBOM).NewDecoder().Bytes,
	} {
		if text, err := decodeWith(fn); err == nil {
			if score := decodedTextPenalty(text); score < bestScore {
				bestText, bestScore = text, score
			}
		}
	}
	if bestText == "" {
		return "", fmt.Errorf("不支持的文本编码")
	}
	return bestText, nil
}

func decodedTextPenalty(text string) int {
	score := 0
	for _, r := range text {
		switch {
		case r == utf8.RuneError:
			score += 100
		case r == '\n' || r == '\r' || r == '\t':
		case r < 0x20:
			score += 20
		}
	}
	return score
}
