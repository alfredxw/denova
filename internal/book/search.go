package book

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	DefaultSearchLimit = 100
	MaxSearchLimit     = 500
	maxSearchFileSize  = 2 * 1024 * 1024
	searchPreviewRunes = 48
)

var (
	searchableTextExtensions = map[string]struct{}{".csv": {}, ".json": {}, ".md": {}, ".toml": {}, ".txt": {}, ".yaml": {}, ".yml": {}}
	ErrInvalidSearchRegex    = errors.New("invalid search regex")
	ErrRegexMatchesEmpty     = errors.New("regex matches empty string")
	errSearchLimitReached    = errors.New("search limit reached")
)

type SearchOptions struct {
	TextMentions bool
	Regex        bool
}

type SearchResult struct {
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Column    int    `json:"column"`
	Preview   string `json:"preview"`
	MatchText string `json:"match_text"`
}

type ReplaceFileResult struct {
	Path         string `json:"path"`
	Replacements int    `json:"replacements"`
}

type searchMatcher struct {
	literal string
	regex   *regexp.Regexp
}

type Replacer struct {
	matcher     *searchMatcher
	replacement string
}

func (s *Service) Search(query string, limit int, opts SearchOptions) ([]SearchResult, error) {
	return SearchWorkspace(s.workspace, query, limit, opts)
}

func SearchWorkspace(workspace, query string, limit int, opts SearchOptions) ([]SearchResult, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return []SearchResult{}, nil
	}
	matcher, err := newSearchMatcher(q, opts)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = DefaultSearchLimit
	}
	limit = min(limit, MaxSearchLimit)

	var results []SearchResult
	err = walkVisibleWorkspaceFiles(workspace, func(path, rel string) error {
		if opts.TextMentions && (strings.HasPrefix(rel, "interactive/") || strings.HasPrefix(rel, "setting/lore/")) {
			return nil
		}
		if !opts.TextMentions {
			if spans := matcher.findAll(rel); len(spans) > 0 {
				runes := []rune(rel)
				results = append(results, SearchResult{
					Path: rel, Line: 0, Column: spans[0][0] + 1, Preview: rel, MatchText: string(runes[spans[0][0]:spans[0][1]]),
				})
			}
		}
		if len(results) >= limit {
			return errSearchLimitReached
		}
		if fileRes := searchFile(path, rel, matcher, limit-len(results)); len(fileRes) > 0 {
			results = append(results, fileRes...)
		}
		if len(results) >= limit {
			return errSearchLimitReached
		}
		return nil
	})
	if err != nil && !errors.Is(err, errSearchLimitReached) {
		return nil, err
	}
	sort.SliceStable(results, func(i, j int) bool {
		if results[i].Path != results[j].Path {
			return results[i].Path < results[j].Path
		}
		if results[i].Line != results[j].Line {
			return results[i].Line < results[j].Line
		}
		return results[i].Column < results[j].Column
	})
	if len(results) > limit {
		results = results[:limit]
	}
	return results, nil
}

func walkVisibleWorkspaceFiles(workspace string, visit func(absPath, rel string) error) error {
	return filepath.WalkDir(workspace, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := entry.Name()
		if name != "." && strings.HasPrefix(name, ".") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(workspace, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if _, err := SafePath(workspace, rel); err != nil {
			return nil
		}
		return visit(path, rel)
	})
}

func newSearchMatcher(query string, opts SearchOptions) (*searchMatcher, error) {
	if !opts.Regex {
		return &searchMatcher{literal: query}, nil
	}
	re, err := regexp.Compile(query)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidSearchRegex, err)
	}
	return &searchMatcher{regex: re}, nil
}

func (m *searchMatcher) findAll(text string) [][2]int {
	if m.regex != nil {
		matches := m.regex.FindAllStringIndex(text, -1)
		spans := make([][2]int, 0, len(matches))
		for _, match := range matches {
			if match[0] == match[1] {
				continue
			}
			start := utf8.RuneCountInString(text[:match[0]])
			spans = append(spans, [2]int{start, start + utf8.RuneCountInString(text[match[0]:match[1]])})
		}
		return spans
	}
	textRunes, queryRunes := []rune(text), []rune(m.literal)
	if len(queryRunes) == 0 || len(queryRunes) > len(textRunes) {
		return nil
	}
	var spans [][2]int
	for i := 0; i <= len(textRunes)-len(queryRunes); {
		if foldMatchAt(textRunes, queryRunes, i) {
			spans = append(spans, [2]int{i, i + len(queryRunes)})
			i += len(queryRunes)
			continue
		}
		i++
	}
	return spans
}

func searchFile(path, relPath string, matcher *searchMatcher, limit int) []SearchResult {
	if limit <= 0 || !isSearchableTextFile(relPath) {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() > maxSearchFileSize {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil || !IsSearchableContent(data) {
		return nil
	}
	var results []SearchResult
	for lineIdx, line := range strings.Split(string(data), "\n") {
		lineRunes := []rune(line)
		for _, span := range matcher.findAll(line) {
			s, e := span[0], span[1]
			results = append(results, SearchResult{
				Path: relPath, Line: lineIdx + 1, Column: s + 1,
				Preview: buildSearchPreview(lineRunes, s, e), MatchText: string(lineRunes[s:e]),
			})
			if len(results) >= limit {
				return results
			}
		}
	}
	return results
}

func isSearchableTextFile(path string) bool {
	_, ok := searchableTextExtensions[strings.ToLower(filepath.Ext(path))]
	return ok
}

func IsSearchableContent(data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	sample := data
	if len(sample) > 4096 {
		sample = sample[:4096]
	}
	return bytes.IndexByte(sample, 0) < 0
}

func foldMatchAt(textRunes, queryRunes []rune, i int) bool {
	for j := range queryRunes {
		if unicode.ToLower(textRunes[i+j]) != unicode.ToLower(queryRunes[j]) {
			return false
		}
	}
	return true
}

func buildSearchPreview(lineRunes []rune, start, end int) string {
	from, to := max(start-searchPreviewRunes, 0), min(end+searchPreviewRunes, len(lineRunes))
	preview := strings.TrimSpace(string(lineRunes[from:to]))
	if from > 0 {
		preview = "..." + preview
	}
	if to < len(lineRunes) {
		preview += "..."
	}
	return preview
}

func NewReplacer(query, replacement string, opts SearchOptions) (*Replacer, error) {
	matcher, err := newSearchMatcher(query, opts)
	if err != nil {
		return nil, err
	}
	if matcher.regex != nil && matcher.regex.MatchString("") {
		return nil, ErrRegexMatchesEmpty
	}
	tmpl := replacement
	if matcher.regex != nil {
		tmpl = convertReplacementTemplate(replacement, matcher.regex.NumSubexp())
	}
	return &Replacer{matcher: matcher, replacement: tmpl}, nil
}

func convertReplacementTemplate(replacement string, numSubexp int) string {
	if !strings.Contains(replacement, "$") {
		return replacement
	}
	var b strings.Builder
	b.Grow(len(replacement))
	for i := 0; i < len(replacement); i++ {
		if replacement[i] != '$' {
			b.WriteByte(replacement[i])
			continue
		}
		if i+1 >= len(replacement) {
			b.WriteString("$$")
			continue
		}
		switch next := replacement[i+1]; {
		case next == '$':
			b.WriteString("$$")
			i++
		case next == '&':
			b.WriteString("${0}")
			i++
		case next >= '0' && next <= '9':
			j := i + 1
			for j < len(replacement) && replacement[j] >= '0' && replacement[j] <= '9' {
				j++
			}
			digits := replacement[i+1 : j]
			if n := parsePositiveInt(digits); n >= 1 && n <= numSubexp {
				b.WriteString("${" + digits + "}")
			} else {
				b.WriteString("$$" + digits)
			}
			i = j - 1
		case next == '<':
			if end := strings.IndexByte(replacement[i+2:], '>'); end >= 0 {
				b.WriteString("${" + replacement[i+2:i+2+end] + "}")
				i += end + 2
			} else {
				b.WriteString("$$")
			}
		default:
			b.WriteString("$$")
		}
	}
	return b.String()
}

func (r *Replacer) ReplaceAll(content string) (string, int) {
	if r.matcher.regex != nil {
		matches := r.matcher.regex.FindAllStringIndex(content, -1)
		if len(matches) == 0 {
			return content, 0
		}
		return r.matcher.regex.ReplaceAllString(content, r.replacement), len(matches)
	}
	runes, queryRunes := []rune(content), []rune(r.matcher.literal)
	if len(queryRunes) == 0 || len(queryRunes) > len(runes) {
		return content, 0
	}
	var b strings.Builder
	b.Grow(len(content))
	count, i := 0, 0
	for i <= len(runes)-len(queryRunes) {
		if foldMatchAt(runes, queryRunes, i) {
			b.WriteString(r.replacement)
			i, count = i+len(queryRunes), count+1
			continue
		}
		b.WriteRune(runes[i])
		i++
	}
	if count == 0 {
		return content, 0
	}
	b.WriteString(string(runes[i:]))
	return b.String(), count
}

func ListReplaceCandidateFiles(workspace string, excludedRoots ...string) ([]string, error) {
	var exclusions []string
	if wsAbs, err := filepath.Abs(workspace); err == nil {
		wsAbs = filepath.Clean(wsAbs)
		for _, r := range excludedRoots {
			if r = strings.TrimSpace(r); r != "" {
				if abs, err := filepath.Abs(r); err == nil && pathWithinRoot(filepath.Clean(abs), wsAbs) {
					exclusions = append(exclusions, filepath.Clean(abs))
				}
			}
		}
	}
	paths := []string{}
	err := walkVisibleWorkspaceFiles(workspace, func(absPath, rel string) error {
		for _, root := range exclusions {
			if pathWithinRoot(absPath, root) {
				return nil
			}
		}
		if !isSearchableTextFile(rel) {
			return nil
		}
		if info, err := os.Stat(absPath); err == nil && !info.IsDir() && info.Size() <= maxSearchFileSize {
			paths = append(paths, rel)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	return paths, nil
}

func pathWithinRoot(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
