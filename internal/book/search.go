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

	"denova/internal/assetstore"
	"denova/internal/portablepath"
)

const (
	DefaultSearchLimit = 100
	MaxSearchLimit     = 500
	maxSearchFileSize  = 2 * 1024 * 1024
	searchPreviewRunes = 48
)

var (
	searchableTextExtensions = map[string]bool{".csv": true, ".json": true, ".md": true, ".toml": true, ".txt": true, ".yaml": true, ".yml": true}
	searchIgnoredDirs        = map[string]bool{"node_modules": true, "dist": true, "build": true, "target": true, "vendor": true, "__pycache__": true}
	ErrInvalidSearchRegex    = errors.New("invalid search regex")
	ErrRegexMatchesEmpty     = errors.New("regex matches empty string")
	errSearchLimitReached    = errors.New("search limit reached")
)

type SearchOptions struct {
	TextMentions             bool
	Regex                    bool
	ExcludeManagedStructured bool
}

// ReplaceCandidateOptions scopes workspace files eligible for raw-text replace.
type ReplaceCandidateOptions struct {
	ExcludedRoots            []string
	ExcludeManagedStructured bool
}

// IsManagedStructuredPath reports whether rel points to a Denova-managed
// structured store inside a Book workspace root (Lore DB/backups, Game index/
// schemas, opening presets, asset metadata, or legacy book.json) that must not
// be read or rewritten as raw prose text.
func IsManagedStructuredPath(rel string) bool {
	rel = strings.TrimPrefix(filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(rel)))), "./")
	if rel == "" || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return false
	}
	lower := strings.ToLower(rel)
	return lower == "setting/lore" || strings.HasPrefix(lower, "setting/lore/") ||
		lower == "setting/interactive-openings.json" ||
		lower == "interactive" || strings.HasPrefix(lower, "interactive/") ||
		lower == "book.json" ||
		assetstore.IsMetadata(rel) || assetstore.IsMetadata(lower)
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
	literal      string
	lowerLiteral string
	queryRunes   []rune
	asciiOnly    bool
	regex        *regexp.Regexp
}

type Replacer struct {
	matcher     *searchMatcher
	replacement string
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
	err = walkVisibleWorkspaceFiles(workspace, opts.ExcludeManagedStructured || opts.TextMentions, func(path, rel string) error {
		if !opts.TextMentions {
			if spans := matcher.findAll(rel); len(spans) > 0 {
				runes := []rune(rel)
				results = append(results, SearchResult{Path: rel, Column: spans[0][0] + 1, Preview: rel, MatchText: string(runes[spans[0][0]:spans[0][1]])})
			}
		}
		if len(results) >= limit {
			return errSearchLimitReached
		}
		results = append(results, searchFile(path, rel, matcher, limit-len(results))...)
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
	return results[:min(len(results), limit)], nil
}

func walkVisibleWorkspaceFiles(workspace string, excludeManagedStructured bool, visit func(absPath, rel string) error) error {
	return filepath.WalkDir(workspace, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if name := entry.Name(); name != "." && strings.HasPrefix(name, ".") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if entry.IsDir() {
			if name := entry.Name(); name != "." && searchIgnoredDirs[strings.ToLower(name)] {
				return filepath.SkipDir
			}
		}
		rel, err := filepath.Rel(workspace, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if excludeManagedStructured && rel != "." && IsManagedStructuredPath(rel) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		if !isWalkedVisiblePathValid(rel) {
			return nil
		}
		return visit(path, rel)
	})
}

// isWalkedVisiblePathValid validates relative paths already enumerated by
// WalkDir without repeating O(N) per-directory CheckNoCollision ReadDir scans.
func isWalkedVisiblePathValid(rel string) bool {
	if rel == "" || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return false
	}
	return portablepath.Validate(rel) == nil
}

func newSearchMatcher(query string, opts SearchOptions) (*searchMatcher, error) {
	if !opts.Regex {
		lower := strings.ToLower(query)
		asciiOnly := true
		for i := 0; i < len(query); i++ {
			if query[i] >= utf8.RuneSelf {
				asciiOnly = false
				break
			}
		}
		queryRunes := []rune(lower)
		return &searchMatcher{literal: query, lowerLiteral: lower, queryRunes: queryRunes, asciiOnly: asciiOnly}, nil
	}
	re, err := regexp.Compile(query)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidSearchRegex, err)
	}
	return &searchMatcher{regex: re}, nil
}

func (m *searchMatcher) findAll(text string) [][2]int {
	if m.regex != nil {
		if !m.regex.MatchString(text) {
			return nil
		}
		var spans [][2]int
		for _, match := range m.regex.FindAllStringIndex(text, -1) {
			if match[0] != match[1] {
				start := utf8.RuneCountInString(text[:match[0]])
				spans = append(spans, [2]int{start, start + utf8.RuneCountInString(text[match[0]:match[1]])})
			}
		}
		return spans
	}
	if len(m.queryRunes) == 0 || len(text) < len(m.queryRunes) {
		return nil
	}
	// Fast precheck skips non-matching lines before allocating []rune slices.
	if m.asciiOnly {
		if !containsFoldASCII(text, m.lowerLiteral) {
			return nil
		}
	} else if !strings.Contains(strings.ToLower(text), m.lowerLiteral) {
		return nil
	}
	textRunes := []rune(text)
	if len(m.queryRunes) > len(textRunes) {
		return nil
	}
	var spans [][2]int
	for i := 0; i <= len(textRunes)-len(m.queryRunes); {
		if foldMatchAt(textRunes, m.queryRunes, i) {
			spans, i = append(spans, [2]int{i, i + len(m.queryRunes)}), i+len(m.queryRunes)
		} else {
			i++
		}
	}
	return spans
}

func containsFoldASCII(text, lowerNeedle string) bool {
	n := len(lowerNeedle)
	if n == 0 {
		return true
	}
	if len(text) < n {
		return false
	}
	first := lowerNeedle[0]
	firstUpper := first
	if first >= 'a' && first <= 'z' {
		firstUpper = first - ('a' - 'A')
	}
	limit := len(text) - n
	for i := 0; i <= limit; i++ {
		c := text[i]
		if c != first && c != firstUpper {
			continue
		}
		matched := true
		for j := 1; j < n; j++ {
			tc := text[i+j]
			if tc >= 'A' && tc <= 'Z' {
				tc += 'a' - 'A'
			}
			if tc != lowerNeedle[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func searchFile(path, relPath string, matcher *searchMatcher, limit int) []SearchResult {
	if limit <= 0 || !searchableTextExtensions[strings.ToLower(filepath.Ext(relPath))] {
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
		spans := matcher.findAll(line)
		if len(spans) == 0 {
			continue
		}
		lineRunes := []rune(line)
		for _, span := range spans {
			s, e := span[0], span[1]
			from, to := max(s-searchPreviewRunes, 0), min(e+searchPreviewRunes, len(lineRunes))
			preview := strings.TrimSpace(string(lineRunes[from:to]))
			if from > 0 {
				preview = "..." + preview
			}
			if to < len(lineRunes) {
				preview += "..."
			}
			results = append(results, SearchResult{Path: relPath, Line: lineIdx + 1, Column: s + 1, Preview: preview, MatchText: string(lineRunes[s:e])})
			if len(results) >= limit {
				return results
			}
		}
	}
	return results
}

func IsSearchableContent(data []byte) bool {
	return utf8.Valid(data) && bytes.IndexByte(data[:min(len(data), 4096)], 0) < 0
}

func foldMatchAt(textRunes, lowerQueryRunes []rune, i int) bool {
	for j := range lowerQueryRunes {
		if unicode.ToLower(textRunes[i+j]) != lowerQueryRunes[j] {
			return false
		}
	}
	return true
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
	if len(r.matcher.queryRunes) == 0 || len(content) < len(r.matcher.queryRunes) {
		return content, 0
	}
	if r.matcher.asciiOnly {
		if !containsFoldASCII(content, r.matcher.lowerLiteral) {
			return content, 0
		}
	} else if !strings.Contains(strings.ToLower(content), r.matcher.lowerLiteral) {
		return content, 0
	}
	runes, queryRunes := []rune(content), r.matcher.queryRunes
	if len(queryRunes) > len(runes) {
		return content, 0
	}
	var b strings.Builder
	b.Grow(len(content))
	count, i := 0, 0
	for i <= len(runes)-len(queryRunes) {
		if foldMatchAt(runes, queryRunes, i) {
			b.WriteString(r.replacement)
			i, count = i+len(queryRunes), count+1
		} else {
			b.WriteRune(runes[i])
			i++
		}
	}
	if count == 0 {
		return content, 0
	}
	b.WriteString(string(runes[i:]))
	return b.String(), count
}

func ListReplaceCandidateFiles(workspace string, opts ReplaceCandidateOptions) ([]string, error) {
	var exclusions []string
	if wsAbs, err := filepath.Abs(workspace); err == nil {
		wsAbs = filepath.Clean(wsAbs)
		for _, r := range opts.ExcludedRoots {
			if r = strings.TrimSpace(r); r != "" {
				if abs, err := filepath.Abs(r); err == nil && pathWithinRoot(filepath.Clean(abs), wsAbs) {
					exclusions = append(exclusions, filepath.Clean(abs))
				}
			}
		}
	}
	paths := []string{}
	err := walkVisibleWorkspaceFiles(workspace, opts.ExcludeManagedStructured, func(absPath, rel string) error {
		for _, root := range exclusions {
			if pathWithinRoot(absPath, root) {
				return nil
			}
		}
		if searchableTextExtensions[strings.ToLower(filepath.Ext(rel))] {
			if info, err := os.Stat(absPath); err == nil && !info.IsDir() && info.Size() <= maxSearchFileSize {
				paths = append(paths, rel)
			}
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
