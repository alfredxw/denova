// Package comments stores all one-shot review comments for a Project (diff,
// manuscript file, and lore item comments) inside one atomically rewritten
// JSON document (<store>/reviews/comments.json). Single-file atomic replacement
// removes the dual append-only JSONL WALs and cross-ledger two-phase commit.
package comments

import (
	"context"
	"fmt"
	"strings"
	"time"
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

	MaxPendingComments = 256
	MaxCommentBodyBytes = 64 * 1024
)

// Error is a stable transport-neutral failure returned by comments.Service.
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

// Target identifies the resource or snapshot diff side to which a comment belongs.
type Target struct {
	Kind       string `json:"kind"`
	Path       string `json:"path,omitempty"`
	LoreID     string `json:"lore_id,omitempty"`
	Field      string `json:"field,omitempty"`
	SnapshotID string `json:"snapshot_id,omitempty"`
	Side       string `json:"side,omitempty"`
}

// NormalizeTarget canonicalizes target fields and rejects invalid combinations.
func NormalizeTarget(target Target) (Target, error) {
	target.Kind = strings.TrimSpace(target.Kind)
	target.Path = strings.TrimSpace(strings.ReplaceAll(target.Path, `\`, "/"))
	target.LoreID = strings.TrimSpace(target.LoreID)
	target.Field = strings.TrimSpace(target.Field)
	target.SnapshotID = strings.TrimSpace(target.SnapshotID)
	target.Side = strings.TrimSpace(target.Side)

	switch target.Kind {
	case TargetKindFile:
		if target.Path == "" {
			return Target{}, newError(ErrorCodeInvalid, "file comment target requires path", nil)
		}
		target.LoreID = ""
		target.Field = ""
		target.SnapshotID = ""
		target.Side = ""
	case TargetKindLore:
		if target.LoreID == "" {
			return Target{}, newError(ErrorCodeInvalid, "lore comment target requires lore_id", nil)
		}
		if target.Field == "" {
			target.Field = TargetFieldLoreContent
		}
		if target.Field != TargetFieldLoreContent {
			return Target{}, newError(ErrorCodeInvalid, fmt.Sprintf("unsupported lore comment field %q", target.Field), nil)
		}
		target.Path = ""
		target.SnapshotID = ""
		target.Side = ""
	case TargetKindDiff:
		if target.Path == "" || target.SnapshotID == "" {
			return Target{}, newError(ErrorCodeInvalid, "diff comment target requires path and snapshot_id", nil)
		}
		if target.Side == "" {
			target.Side = SideAfter
		}
		if target.Side != SideBefore && target.Side != SideAfter {
			return Target{}, newError(ErrorCodeInvalid, fmt.Sprintf("invalid diff comment side %q", target.Side), nil)
		}
		target.LoreID = ""
		target.Field = ""
	default:
		return Target{}, newError(ErrorCodeInvalid, fmt.Sprintf("unsupported comment target kind %q", target.Kind), nil)
	}
	return target, nil
}

// Anchor locates a comment inside text content using UTF-8 byte offsets,
// optional 1-based line numbers, surrounding context, and a SHA-256 digest.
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

// Comment is a single author-created, one-shot review instruction.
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

// Consumed reports whether the comment was already attached to a committed chat turn.
func (c Comment) Consumed() bool {
	return strings.TrimSpace(c.ConsumedEffectID) != ""
}

// Filter constrains List results.
type Filter struct {
	Kind            string
	Path            string
	LoreID          string
	SnapshotID      string
	SessionID       string
	IncludeConsumed bool
}

// AddRequest creates one pending review comment.
type AddRequest struct {
	SessionID string `json:"session_id,omitempty"`
	Target    Target `json:"target"`
	Anchor    Anchor `json:"anchor"`
	Body      string `json:"body"`
}

// Snapshot is the authoritative text and SHA-256 digest of a resolved target.
type Snapshot struct {
	Content  string
	Revision string
}

// ResolvedTarget bundles the canonical target, display name, and snapshot.
type ResolvedTarget struct {
	Target          Target
	Name            string
	Snapshot        Snapshot
	ContextSnapshot *Snapshot
}

// SnapshotResolver loads the canonical text snapshot for a comment target.
type SnapshotResolver interface {
	ResolveTarget(ctx context.Context, target Target) (ResolvedTarget, error)
}
