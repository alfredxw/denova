package book

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
)

// ErrNoExportableChapters indicates that a book or selected export scope has no non-empty chapters to export.
var ErrNoExportableChapters = errors.New("no non-empty chapters to export")

// ErrInvalidExportScope indicates that export scope parameters are malformed, conflicting, out of bounds, or out of order.
var ErrInvalidExportScope = errors.New("invalid export scope")

// ErrExportScopeNotFound indicates that the requested manuscript node does not exist in the book outline.
var ErrExportScopeNotFound = errors.New("export scope target not found")

// TextExportScope restricts a plain-text export to either the whole book (zero value),
// a single manuscript node (Target), or an inclusive reading-order range between two
// manuscript nodes (From and To). Paths are canonical forward-slash relative paths under chapters/.
type TextExportScope struct {
	Target string
	From   string
	To     string
}

// IsScoped reports whether the scope narrows the export below the full manuscript.
func (scope TextExportScope) IsScoped() bool {
	target := strings.TrimSpace(scope.Target)
	if target != "" {
		cleaned := filepath.ToSlash(filepath.Clean(filepath.FromSlash(target)))
		if cleaned != "chapters" {
			return true
		}
	}
	return strings.TrimSpace(scope.From) != "" || strings.TrimSpace(scope.To) != ""
}

// TextExport is the assembled plain-text reading export for a book workspace.
type TextExport struct {
	Content      string
	ChapterCount int
	// ScopeTitles holds resolved display titles for the selected export scope:
	// empty for a full book, [node] for a single node, or [from, to] for a multi-node range.
	ScopeTitles []string
}

// ExportText assembles all non-empty chapters into a single plain-text manuscript.
func (s *Service) ExportText(meta BookMeta) (TextExport, error) {
	return s.ExportTextWithScope(meta, TextExportScope{})
}

// ExportTextWithScope assembles non-empty chapters matching scope in manuscript directory order.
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
	headerLines := []string{}
	if title != "" {
		headerLines = append(headerLines, title)
	}
	if author != "" {
		headerLines = append(headerLines, "作者: "+author)
	}
	if len(headerLines) > 0 {
		blocks = append(blocks, strings.Join(headerLines, "\n"))
	}

	lastAncestors := []ManuscriptNode{}
	chapterCount := 0
	for _, chapter := range chapters {
		if chapter.Words == 0 {
			continue
		}
		content, err := s.ReadFile(chapter.Path)
		if err != nil {
			return TextExport{}, err
		}
		body := exportChapterBody(content, chapter.DisplayTitle)
		if strings.TrimSpace(body) == "" {
			continue
		}
		for i, ancestor := range chapter.Ancestors {
			if i >= len(lastAncestors) || lastAncestors[i].Path != ancestor.Path {
				blocks = append(blocks, ancestor.Title)
			}
		}
		lastAncestors = chapter.Ancestors
		blocks = append(blocks, chapter.DisplayTitle, body)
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
	node  ManuscriptNode
	entry int
	exit  int
}

func filterChaptersForExportScope(
	workspace string,
	manuscript []ManuscriptNode,
	chapters []ChapterSummary,
	scope TextExportScope,
) ([]ChapterSummary, []string, error) {
	target := strings.TrimSpace(scope.Target)
	from := strings.TrimSpace(scope.From)
	to := strings.TrimSpace(scope.To)

	if target != "" && (from != "" || to != "") {
		return nil, nil, fmt.Errorf("%w: target cannot be combined with from/to", ErrInvalidExportScope)
	}
	if (from == "") != (to == "") {
		return nil, nil, fmt.Errorf("%w: both from and to are required for range export", ErrInvalidExportScope)
	}
	if target == "" && from == "" {
		return chapters, nil, nil
	}

	spans := indexManuscriptSpans(manuscript)
	var minEntry, maxExit int
	var scopeTitles []string

	if target != "" {
		cleanTarget, err := validateExportScopePath(workspace, target, true)
		if err != nil {
			return nil, nil, err
		}
		if cleanTarget == "chapters" {
			return chapters, nil, nil
		}
		span, ok := spans[cleanTarget]
		if !ok {
			return nil, nil, fmt.Errorf("%w: %s", ErrExportScopeNotFound, cleanTarget)
		}
		minEntry, maxExit = span.entry, span.exit
		scopeTitles = []string{span.node.Title}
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
			if spanContains(fromSpan, toSpan) || spanContains(toSpan, fromSpan) {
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
	for _, chapter := range chapters {
		span, ok := spans[chapter.Path]
		if !ok {
			continue
		}
		if span.entry >= minEntry && span.entry <= maxExit {
			selected = append(selected, chapter)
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

func indexManuscriptSpans(nodes []ManuscriptNode) map[string]manuscriptNodeSpan {
	spans := make(map[string]manuscriptNodeSpan)
	seq := 0
	var visit func(items []ManuscriptNode)
	visit = func(items []ManuscriptNode) {
		for _, item := range items {
			seq++
			entry := seq
			if len(item.Children) > 0 {
				visit(item.Children)
			}
			spans[item.Path] = manuscriptNodeSpan{
				node:  item,
				entry: entry,
				exit:  seq,
			}
		}
	}
	visit(nodes)
	return spans
}

func spanContains(outer, inner manuscriptNodeSpan) bool {
	return outer.entry <= inner.entry && inner.exit <= outer.exit
}

func exportChapterBody(content, displayTitle string) string {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.ReplaceAll(content, "\r", "\n")
	content = strings.TrimPrefix(content, "\ufeff")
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
	left := normalizeExportTitle(line)
	right := normalizeExportTitle(title)
	return left != "" && left == right
}

func normalizeExportTitle(value string) string {
	value = strings.TrimSpace(value)
	value = strings.Trim(value, "# \t")
	value = strings.TrimSpace(value)
	var b strings.Builder
	for _, r := range value {
		if unicode.IsSpace(r) || isExportTitlePunctuation(r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

func isExportTitlePunctuation(r rune) bool {
	return strings.ContainsRune("#*_`~[]()（）【】《》<>:：-—_、，,.．。", r)
}

func firstNonEmptyText(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
