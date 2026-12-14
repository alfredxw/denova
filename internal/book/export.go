package book

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
)

var (
	ErrNoExportableChapters = errors.New("no non-empty chapters to export")
	ErrInvalidExportScope   = errors.New("invalid export scope")
	ErrExportScopeNotFound  = errors.New("export scope target not found")
)

type TextExportScope struct {
	Target string
	From   string
	To     string
}

func (scope TextExportScope) IsScoped() bool {
	if target := strings.TrimSpace(scope.Target); target != "" {
		if filepath.ToSlash(filepath.Clean(filepath.FromSlash(target))) != "chapters" {
			return true
		}
	}
	return strings.TrimSpace(scope.From) != "" || strings.TrimSpace(scope.To) != ""
}

type TextExport struct {
	Content      string
	ChapterCount int
	ScopeTitles  []string
}

func (s *Service) ExportText(meta BookMeta) (TextExport, error) {
	return s.ExportTextWithScope(meta, TextExportScope{})
}

func (s *Service) ExportTextWithScope(meta BookMeta, scope TextExportScope) (TextExport, error) {
	summary, err := s.Summary()
	if err != nil {
		return TextExport{}, err
	}
	chapters, scopeTitles, err := filterChaptersForExportScope(s.workspace, summary.Manuscript, summary.Chapters, scope)
	if err != nil {
		return TextExport{}, err
	}
	title := firstNonEmptyText(meta.Title, summary.Title, filepath.Base(s.workspace))
	author := firstNonEmptyText(meta.Author, summary.Author)
	blocks := make([]string, 0, len(chapters)*2+1)
	var header []string
	if title != "" {
		header = append(header, title)
	}
	if author != "" {
		header = append(header, "作者: "+author)
	}
	if len(header) > 0 {
		blocks = append(blocks, strings.Join(header, "\n"))
	}

	var lastAncestors []ManuscriptNode
	chapterCount := 0
	for _, ch := range chapters {
		if ch.Words == 0 {
			continue
		}
		content, err := s.ReadFile(ch.Path)
		if err != nil {
			return TextExport{}, err
		}
		body := exportChapterBody(content, ch.DisplayTitle)
		if strings.TrimSpace(body) == "" {
			continue
		}
		for i, anc := range ch.Ancestors {
			if i >= len(lastAncestors) || lastAncestors[i].Path != anc.Path {
				blocks = append(blocks, anc.Title)
			}
		}
		lastAncestors = ch.Ancestors
		blocks = append(blocks, ch.DisplayTitle, body)
		chapterCount++
	}
	if chapterCount == 0 {
		return TextExport{}, ErrNoExportableChapters
	}
	return TextExport{
		Content:      strings.TrimSpace(strings.Join(blocks, "\n\n")) + "\n",
		ChapterCount: chapterCount,
		ScopeTitles:  scopeTitles,
	}, nil
}

type manuscriptNodeSpan struct {
	node        ManuscriptNode
	entry, exit int
}

func filterChaptersForExportScope(workspace string, manuscript []ManuscriptNode, chapters []ChapterSummary, scope TextExportScope) ([]ChapterSummary, []string, error) {
	target, from, to := strings.TrimSpace(scope.Target), strings.TrimSpace(scope.From), strings.TrimSpace(scope.To)
	if target != "" && (from != "" || to != "") {
		return nil, nil, fmt.Errorf("%w: target cannot be combined with from/to", ErrInvalidExportScope)
	}
	if (from == "") != (to == "") {
		return nil, nil, fmt.Errorf("%w: both from and to are required for range export", ErrInvalidExportScope)
	}
	if target == "" && from == "" {
		return chapters, nil, nil
	}

	spans := map[string]manuscriptNodeSpan{}
	seq := 0
	var visit func([]ManuscriptNode)
	visit = func(items []ManuscriptNode) {
		for _, item := range items {
			seq++
			entry := seq
			if len(item.Children) > 0 {
				visit(item.Children)
			}
			spans[item.Path] = manuscriptNodeSpan{node: item, entry: entry, exit: seq}
		}
	}
	visit(manuscript)

	var minEntry, maxExit int
	var scopeTitles []string
	if target != "" {
		clean, err := validateExportScopePath(workspace, target, true)
		if err != nil {
			return nil, nil, err
		}
		if clean == "chapters" {
			return chapters, nil, nil
		}
		span, ok := spans[clean]
		if !ok {
			return nil, nil, fmt.Errorf("%w: %s", ErrExportScopeNotFound, clean)
		}
		minEntry, maxExit, scopeTitles = span.entry, span.exit, []string{span.node.Title}
	} else {
		cleanFrom, err := validateExportScopePath(workspace, from, false)
		if err != nil {
			return nil, nil, err
		}
		cleanTo, err := validateExportScopePath(workspace, to, false)
		if err != nil {
			return nil, nil, err
		}
		fromSpan, ok := spans[cleanFrom]
		if !ok {
			return nil, nil, fmt.Errorf("%w: %s", ErrExportScopeNotFound, cleanFrom)
		}
		toSpan, ok := spans[cleanTo]
		if !ok {
			return nil, nil, fmt.Errorf("%w: %s", ErrExportScopeNotFound, cleanTo)
		}
		if cleanFrom != cleanTo {
			if (fromSpan.entry <= toSpan.entry && toSpan.exit <= fromSpan.exit) || (toSpan.entry <= fromSpan.entry && fromSpan.exit <= toSpan.exit) {
				return nil, nil, fmt.Errorf("%w: range endpoints cannot overlap hierarchically", ErrInvalidExportScope)
			}
			if fromSpan.entry > toSpan.entry {
				return nil, nil, fmt.Errorf("%w: range start must not follow range end", ErrInvalidExportScope)
			}
			scopeTitles = []string{fromSpan.node.Title, toSpan.node.Title}
		} else {
			scopeTitles = []string{fromSpan.node.Title}
		}
		minEntry, maxExit = fromSpan.entry, toSpan.exit
	}

	selected := make([]ChapterSummary, 0, len(chapters))
	for _, ch := range chapters {
		if span, ok := spans[ch.Path]; ok && span.entry >= minEntry && span.entry <= maxExit {
			selected = append(selected, ch)
		}
	}
	return selected, scopeTitles, nil
}

func validateExportScopePath(workspace, raw string, allowRoot bool) (string, error) {
	if _, err := SafePath(workspace, raw); err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidExportScope, err)
	}
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(raw)))
	if clean == "chapters" {
		if allowRoot {
			return clean, nil
		}
		return "", fmt.Errorf("%w: range endpoint must be inside chapters/", ErrInvalidExportScope)
	}
	if !strings.HasPrefix(clean, "chapters/") {
		return "", fmt.Errorf("%w: path must stay inside chapters/", ErrInvalidExportScope)
	}
	return clean, nil
}

func exportChapterBody(content, displayTitle string) string {
	content = strings.TrimPrefix(strings.ReplaceAll(strings.ReplaceAll(content, "\r\n", "\n"), "\r", "\n"), "\ufeff")
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if sameExportTitle(line, displayTitle) {
			lines = append(lines[:i], lines[i+1:]...)
		}
		break
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func sameExportTitle(line, title string) bool {
	l, r := normalizeExportTitle(line), normalizeExportTitle(title)
	return l != "" && l == r
}

func normalizeExportTitle(value string) string {
	value = strings.TrimSpace(strings.Trim(strings.TrimSpace(value), "# \t"))
	var b strings.Builder
	for _, r := range value {
		if !unicode.IsSpace(r) && !strings.ContainsRune("#*_`~[]()（）【】《》<>:：-—_、，,.．。", r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

func firstNonEmptyText(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
