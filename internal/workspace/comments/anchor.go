package comments

import (
	"strings"
	"unicode/utf8"
)

const (
	maxAnchorBytes       = 128 * 1024
	maxDisplayQuoteBytes = 32 * 1024
)

// ValidateAnchor verifies that an incoming anchor matches the resolved snapshot.
func ValidateAnchor(snapshot Snapshot, anchor Anchor) (Anchor, error) {
	anchor = normalizeAnchor(anchor)
	if anchor.Kind == "" {
		anchor.Kind = AnchorKindTextRange
	}
	if anchor.Kind != AnchorKindTextRange && anchor.Kind != AnchorKindTextBlock {
		return Anchor{}, newError(ErrorCodeInvalid, "comment anchor kind is invalid", map[string]any{"kind": anchor.Kind})
	}
	if anchor.Encoding == "" {
		anchor.Encoding = AnchorEncodingUTF8
	}
	if anchor.Encoding != AnchorEncodingUTF8 {
		return Anchor{}, newError(ErrorCodeInvalid, "comment anchor encoding is invalid", map[string]any{"encoding": anchor.Encoding})
	}
	expectedRev := strings.TrimSpace(snapshot.Revision)
	if anchor.ContentSHA256 == "" {
		anchor.ContentSHA256 = expectedRev
	} else if expectedRev != "" && anchor.ContentSHA256 != expectedRev {
		return Anchor{}, newError(ErrorCodeConflict, "target content changed before the comment was created", map[string]any{
			"expected_revision": expectedRev,
			"actual_revision":   anchor.ContentSHA256,
		})
	}
	if !utf8.ValidString(snapshot.Content) || anchor.Start < 0 || anchor.End < anchor.Start || anchor.End > len(snapshot.Content) ||
		!utf8ByteBoundary(snapshot.Content, anchor.Start) || !utf8ByteBoundary(snapshot.Content, anchor.End) {
		return Anchor{}, newError(ErrorCodeInvalid, "comment anchor range is invalid", map[string]any{
			"start": anchor.Start, "end": anchor.End, "content_bytes": len(snapshot.Content),
		})
	}
	if anchor.Quote != "" && snapshot.Content[anchor.Start:anchor.End] != anchor.Quote {
		return Anchor{}, newError(ErrorCodeConflict, "comment quote no longer matches target content", map[string]any{
			"start": anchor.Start, "end": anchor.End,
		})
	}
	if anchor.Quote == "" && anchor.End > anchor.Start {
		anchor.Quote = snapshot.Content[anchor.Start:anchor.End]
	}
	if anchor.Prefix != "" && (anchor.Start < len(anchor.Prefix) || snapshot.Content[anchor.Start-len(anchor.Prefix):anchor.Start] != anchor.Prefix) {
		return Anchor{}, newError(ErrorCodeConflict, "comment prefix no longer matches target content", nil)
	}
	if anchor.Suffix != "" && (anchor.End+len(anchor.Suffix) > len(snapshot.Content) || snapshot.Content[anchor.End:anchor.End+len(anchor.Suffix)] != anchor.Suffix) {
		return Anchor{}, newError(ErrorCodeConflict, "comment suffix no longer matches target content", nil)
	}
	if anchor.StartLine <= 0 && len(snapshot.Content) > 0 {
		anchor.StartLine = 1 + strings.Count(snapshot.Content[:anchor.Start], "\n")
	}
	if anchor.EndLine < anchor.StartLine && anchor.StartLine > 0 {
		anchor.EndLine = 1 + strings.Count(snapshot.Content[:anchor.End], "\n")
	}
	anchorBytes := len(anchor.Kind) + len(anchor.Encoding) + len(anchor.ContentSHA256) + len(anchor.Quote) + len(anchor.Prefix) + len(anchor.Suffix)
	if anchorBytes > maxAnchorBytes || len(anchor.DisplayQuote) > maxDisplayQuoteBytes {
		return Anchor{}, newError(ErrorCodeInvalid, "comment anchor is too large", map[string]any{
			"max_anchor_bytes": maxAnchorBytes, "max_display_quote_bytes": maxDisplayQuoteBytes,
		})
	}
	if anchor.EditorFrom < 0 || anchor.EditorTo < anchor.EditorFrom {
		return Anchor{}, newError(ErrorCodeInvalid, "comment editor range is invalid", nil)
	}
	return anchor, nil
}

// ProjectAnchor relocates a stored anchor onto current text when its quote and
// context identify a single unambiguous range. Returns (projected, historical).
func ProjectAnchor(content, revision string, anchor Anchor) (Anchor, bool) {
	anchor = normalizeAnchor(anchor)
	revision = strings.TrimSpace(revision)
	if anchor.ContentSHA256 == revision && exactAnchorMatch(content, anchor) {
		return anchor, false
	}
	start, ok := uniqueAnchorStart(content, anchor)
	if !ok {
		return anchor, true
	}
	projected := anchor
	projected.ContentSHA256 = revision
	projected.Start = start
	projected.End = start + len(anchor.Quote)
	projected.StartLine = 1 + strings.Count(content[:projected.Start], "\n")
	projected.EndLine = 1 + strings.Count(content[:projected.End], "\n")
	return projected, false
}

func uniqueAnchorStart(content string, anchor Anchor) (int, bool) {
	if anchor.Quote != "" {
		match := -1
		for offset := 0; offset <= len(content); {
			index := strings.Index(content[offset:], anchor.Quote)
			if index < 0 {
				break
			}
			start := offset + index
			end := start + len(anchor.Quote)
			if contextMatches(content, start, end, anchor) {
				if match >= 0 {
					return 0, false
				}
				match = start
			}
			offset = start + 1
		}
		return match, match >= 0
	}
	if anchor.Prefix == "" && anchor.Suffix == "" {
		return 0, false
	}
	needle := anchor.Prefix + anchor.Suffix
	first := strings.Index(content, needle)
	if first < 0 || strings.LastIndex(content, needle) != first {
		return 0, false
	}
	return first + len(anchor.Prefix), true
}

func exactAnchorMatch(content string, anchor Anchor) bool {
	return anchor.Start >= 0 && anchor.End >= anchor.Start && anchor.End <= len(content) &&
		utf8ByteBoundary(content, anchor.Start) && utf8ByteBoundary(content, anchor.End) &&
		content[anchor.Start:anchor.End] == anchor.Quote && contextMatches(content, anchor.Start, anchor.End, anchor)
}

func contextMatches(content string, start, end int, anchor Anchor) bool {
	if anchor.Prefix != "" && (start < len(anchor.Prefix) || content[start-len(anchor.Prefix):start] != anchor.Prefix) {
		return false
	}
	if anchor.Suffix != "" && (end+len(anchor.Suffix) > len(content) || content[end:end+len(anchor.Suffix)] != anchor.Suffix) {
		return false
	}
	return true
}

func normalizeAnchor(anchor Anchor) Anchor {
	anchor.Kind = strings.TrimSpace(anchor.Kind)
	anchor.Encoding = strings.TrimSpace(anchor.Encoding)
	anchor.ContentSHA256 = strings.TrimSpace(anchor.ContentSHA256)
	return anchor
}

func utf8ByteBoundary(content string, offset int) bool {
	return offset == 0 || offset == len(content) || (offset > 0 && offset < len(content) && utf8.RuneStart(content[offset]))
}
