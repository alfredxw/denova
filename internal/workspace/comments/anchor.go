// Package comments stores one-shot review comments for a Project in one
// atomically rewritten JSON document (<store>/reviews/comments.json).
package comments

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	TargetKindFile = "file"
	TargetKindLore = "lore"
	TargetKindDiff = "diff"

	TargetFieldLoreContent = "content"

	SideBefore = "before"
	SideAfter  = "after"

	AnchorKindTextRange = "text-range"
	AnchorKindTextBlock = "text-block"
	AnchorEncodingUTF8  = "utf8-bytes-v1"

	ErrorCodeNotFound = "not_found"
	ErrorCodeConflict = "conflict"
	ErrorCodeInvalid  = "invalid_edit"

	MaxPendingComments   = 256
	MaxCommentBodyBytes  = 64 * 1024
	maxAnchorBytes       = 128 * 1024
	maxDisplayQuoteBytes = 32 * 1024
)

type Error struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func newError(code, message string, details map[string]any) *Error {
	return &Error{Code: code, Message: message, Details: details}
}

type Target struct {
	Kind       string `json:"kind"`
	Path       string `json:"path,omitempty"`
	LoreID     string `json:"lore_id,omitempty"`
	Field      string `json:"field,omitempty"`
	SnapshotID string `json:"snapshot_id,omitempty"`
	Side       string `json:"side,omitempty"`
}

type Anchor struct {
	Kind          string `json:"kind,omitempty"`
	Encoding      string `json:"encoding,omitempty"`
	ContentSHA256 string `json:"content_sha256,omitempty"`
	StartLine     int    `json:"start_line,omitempty"`
	EndLine       int    `json:"end_line,omitempty"`
	Start         int    `json:"start"`
	End           int    `json:"end"`
	Quote         string `json:"quote,omitempty"`
	Prefix        string `json:"prefix,omitempty"`
	Suffix        string `json:"suffix,omitempty"`
	DisplayQuote  string `json:"display_quote,omitempty"`
	EditorFrom    int    `json:"editor_from,omitempty"`
	EditorTo      int    `json:"editor_to,omitempty"`
}

type Comment struct {
	ID               string    `json:"id"`
	SessionID        string    `json:"session_id,omitempty"`
	Target           Target    `json:"target"`
	Anchor           Anchor    `json:"anchor"`
	Body             string    `json:"body"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
	ConsumedEffectID string    `json:"consumed_effect_id,omitempty"`
	ConsumedAt       time.Time `json:"consumed_at,omitempty"`
}

func (c Comment) Consumed() bool { return strings.TrimSpace(c.ConsumedEffectID) != "" }

type Filter struct {
	Kind            string
	Path            string
	LoreID          string
	SnapshotID      string
	SessionID       string
	IncludeConsumed bool
}

type AddRequest struct {
	SessionID string `json:"session_id,omitempty"`
	Target    Target `json:"target"`
	Anchor    Anchor `json:"anchor"`
	Body      string `json:"body"`
}

type Snapshot struct {
	Content  string
	Revision string
}

type ResolvedTarget struct {
	Target          Target
	Name            string
	Snapshot        Snapshot
	ContextSnapshot *Snapshot
}

type SnapshotResolver interface {
	ResolveTarget(ctx context.Context, target Target) (ResolvedTarget, error)
}

func NormalizeTarget(t Target) (Target, error) {
	t.Kind = strings.TrimSpace(t.Kind)
	t.Path = strings.TrimSpace(strings.ReplaceAll(t.Path, `\`, "/"))
	t.LoreID, t.Field = strings.TrimSpace(t.LoreID), strings.TrimSpace(t.Field)
	t.SnapshotID, t.Side = strings.TrimSpace(t.SnapshotID), strings.TrimSpace(t.Side)
	switch t.Kind {
	case TargetKindFile:
		if t.Path == "" {
			return Target{}, newError(ErrorCodeInvalid, "file comment target requires path", nil)
		}
		return Target{Kind: TargetKindFile, Path: t.Path}, nil
	case TargetKindLore:
		if t.LoreID == "" {
			return Target{}, newError(ErrorCodeInvalid, "lore comment target requires lore_id", nil)
		}
		if t.Field == "" {
			t.Field = TargetFieldLoreContent
		}
		if t.Field != TargetFieldLoreContent {
			return Target{}, newError(ErrorCodeInvalid, fmt.Sprintf("unsupported lore comment field %q", t.Field), nil)
		}
		return Target{Kind: TargetKindLore, LoreID: t.LoreID, Field: t.Field}, nil
	case TargetKindDiff:
		if t.Path == "" || t.SnapshotID == "" {
			return Target{}, newError(ErrorCodeInvalid, "diff comment target requires path and snapshot_id", nil)
		}
		if t.Side == "" {
			t.Side = SideAfter
		}
		if t.Side != SideBefore && t.Side != SideAfter {
			return Target{}, newError(ErrorCodeInvalid, fmt.Sprintf("invalid diff comment side %q", t.Side), nil)
		}
		return Target{Kind: TargetKindDiff, Path: t.Path, SnapshotID: t.SnapshotID, Side: t.Side}, nil
	default:
		return Target{}, newError(ErrorCodeInvalid, fmt.Sprintf("unsupported comment target kind %q", t.Kind), nil)
	}
}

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
			"expected_revision": expectedRev, "actual_revision": anchor.ContentSHA256,
		})
	}
	if !utf8.ValidString(snapshot.Content) || anchor.Start < 0 || anchor.End < anchor.Start || anchor.End > len(snapshot.Content) ||
		!utf8ByteBoundary(snapshot.Content, anchor.Start) || !utf8ByteBoundary(snapshot.Content, anchor.End) {
		return Anchor{}, newError(ErrorCodeInvalid, "comment anchor range is invalid", map[string]any{
			"start": anchor.Start, "end": anchor.End, "content_bytes": len(snapshot.Content),
		})
	}
	if anchor.Quote != "" && snapshot.Content[anchor.Start:anchor.End] != anchor.Quote {
		return Anchor{}, newError(ErrorCodeConflict, "comment quote no longer matches target content", map[string]any{"start": anchor.Start, "end": anchor.End})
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
	if len(anchor.Kind)+len(anchor.Encoding)+len(anchor.ContentSHA256)+len(anchor.Quote)+len(anchor.Prefix)+len(anchor.Suffix) > maxAnchorBytes || len(anchor.DisplayQuote) > maxDisplayQuoteBytes {
		return Anchor{}, newError(ErrorCodeInvalid, "comment anchor is too large", map[string]any{"max_anchor_bytes": maxAnchorBytes, "max_display_quote_bytes": maxDisplayQuoteBytes})
	}
	if anchor.EditorFrom < 0 || anchor.EditorTo < anchor.EditorFrom {
		return Anchor{}, newError(ErrorCodeInvalid, "comment editor range is invalid", nil)
	}
	return anchor, nil
}

// ProjectAnchor relocates a stored anchor onto current text when unambiguous.
func ProjectAnchor(content, revision string, anchor Anchor) (Anchor, bool) {
	anchor, revision = normalizeAnchor(anchor), strings.TrimSpace(revision)
	if anchor.ContentSHA256 == revision && exactAnchorMatch(content, anchor) {
		return anchor, false
	}
	start, ok := uniqueAnchorStart(content, anchor)
	if !ok {
		return anchor, true
	}
	projected := anchor
	projected.ContentSHA256, projected.Start, projected.End = revision, start, start+len(anchor.Quote)
	projected.StartLine = 1 + strings.Count(content[:projected.Start], "\n")
	projected.EndLine = 1 + strings.Count(content[:projected.End], "\n")
	return projected, false
}

func uniqueAnchorStart(content string, anchor Anchor) (int, bool) {
	if anchor.Quote != "" {
		match := -1
		for offset := 0; offset <= len(content); {
			idx := strings.Index(content[offset:], anchor.Quote)
			if idx < 0 {
				break
			}
			start := offset + idx
			if contextMatches(content, start, start+len(anchor.Quote), anchor) {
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

func exactAnchorMatch(content string, a Anchor) bool {
	return a.Start >= 0 && a.End >= a.Start && a.End <= len(content) &&
		utf8ByteBoundary(content, a.Start) && utf8ByteBoundary(content, a.End) &&
		content[a.Start:a.End] == a.Quote && contextMatches(content, a.Start, a.End, a)
}

func contextMatches(content string, start, end int, a Anchor) bool {
	if a.Prefix != "" && (start < len(a.Prefix) || content[start-len(a.Prefix):start] != a.Prefix) {
		return false
	}
	return a.Suffix == "" || (end+len(a.Suffix) <= len(content) && content[end:end+len(a.Suffix)] == a.Suffix)
}

func normalizeAnchor(a Anchor) Anchor {
	a.Kind, a.Encoding, a.ContentSHA256 = strings.TrimSpace(a.Kind), strings.TrimSpace(a.Encoding), strings.TrimSpace(a.ContentSHA256)
	return a
}

func utf8ByteBoundary(s string, off int) bool {
	return off == 0 || off == len(s) || (off > 0 && off < len(s) && utf8.RuneStart(s[off]))
}
