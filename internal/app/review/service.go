// Package reviewapp resolves caller-supplied comment IDs from the single
// Project Store comment file (<store>/reviews/comments.json) and marks them
// consumed atomically when a durable user message commits.
package reviewapp

import (
	"context"
	"fmt"
	"strings"

	agentchat "denova/internal/agents/chat"
	agentreview "denova/internal/agents/review"
	agentrun "denova/internal/agents/run"
	"denova/internal/workspace/comments"
)

// NormalizeCommentIDs trims blanks and deduplicates while preserving order.
func NormalizeCommentIDs(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		id := strings.TrimSpace(value)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// Resolve populates req.ResolvedReviewFeedback from canonical stored comments.
// Client requests carry IDs only, never raw comment text.
func Resolve(ctx context.Context, runtime Runtime, req *agentchat.ChatRequest) error {
	if req == nil {
		return nil
	}
	ids := NormalizeCommentIDs(req.CommentIDs)
	if len(ids) == 0 {
		req.CommentIDs = nil
		req.ResolvedReviewFeedback = nil
		return nil
	}
	if len(ids) > comments.MaxPendingComments {
		return &comments.Error{
			Code:    comments.ErrorCodeInvalid,
			Message: "invalid review feedback: too many review comments were referenced",
			Details: map[string]any{"maximum": comments.MaxPendingComments, "actual": len(ids)},
		}
	}
	store, err := comments.ForStore(runtime.StateRoot)
	if err != nil {
		return err
	}
	items, err := store.GetPendingByIDs(ids)
	if err != nil {
		return err
	}
	resolver := NewTargetResolver(runtime.Workspace, runtime.StateRoot, runtime.BookService, runtime.VersionService)
	resolved := make(agentreview.Context, 0, len(items))
	for _, item := range items {
		target := agentreview.Target{
			Kind:       item.Target.Kind,
			Path:       item.Target.Path,
			LoreID:     item.Target.LoreID,
			Field:      item.Target.Field,
			SnapshotID: item.Target.SnapshotID,
			Side:       item.Target.Side,
		}
		anchor := item.Anchor
		status := agentreview.AnchorStatusHistorical
		if item.Target.Kind == comments.TargetKindFile || item.Target.Kind == comments.TargetKindLore {
			if current, rErr := resolver.ResolveTarget(ctx, item.Target); rErr == nil {
				target.Name = current.Name
				if current.ContextSnapshot != nil {
					target.Snapshot = &agentreview.Snapshot{
						Revision: current.ContextSnapshot.Revision,
						Content:  current.ContextSnapshot.Content,
					}
				}
				projected, historical := comments.ProjectAnchor(current.Snapshot.Content, current.Snapshot.Revision, item.Anchor)
				anchor = projected
				if !historical {
					status = agentreview.AnchorStatusCurrent
				}
			}
		} else {
			status = ""
		}
		resolved = append(resolved, agentreview.Comment{
			ID:           item.ID,
			Target:       target,
			Body:         item.Body,
			AnchorStatus: status,
			Anchor: agentreview.Anchor{
				Encoding:      anchor.Encoding,
				Kind:          anchor.Kind,
				ContentSHA256: anchor.ContentSHA256,
				StartLine:     anchor.StartLine,
				EndLine:       anchor.EndLine,
				Start:         anchor.Start,
				End:           anchor.End,
				Quote:         anchor.Quote,
				Prefix:        anchor.Prefix,
				Suffix:        anchor.Suffix,
				DisplayQuote:  anchor.DisplayQuote,
			},
		})
	}
	if resolved.EncodedSize() > agentreview.MaxContextBytes {
		return &comments.Error{
			Code:    comments.ErrorCodeInvalid,
			Message: fmt.Sprintf("invalid review feedback: context exceeds %d bytes", agentreview.MaxContextBytes),
			Details: map[string]any{"maximum_bytes": agentreview.MaxContextBytes},
		}
	}
	req.CommentIDs = ids
	req.ResolvedReviewFeedback = resolved
	return nil
}

// Consume atomically marks all referenced comments consumed by effectID.
func Consume(_ context.Context, runtime Runtime, req agentchat.ChatRequest, effectID string) error {
	ids := NormalizeCommentIDs(req.CommentIDs)
	if len(ids) == 0 || req.ResolvedReviewFeedback.Empty() {
		return nil
	}
	store, err := comments.ForStore(runtime.StateRoot)
	if err != nil {
		return err
	}
	return store.Consume(ids, effectID)
}

// BindInputCommit attaches atomic one-shot comment consumption to the durable
// user-message commit boundary before the first model call.
func BindInputCommit(options agentrun.Options, runtime Runtime, req agentchat.ChatRequest) agentrun.Options {
	if req.ResolvedReviewFeedback.Empty() {
		return options
	}
	options.InputCommitEffect = agentrun.InputCommitEffectFuncs{
		ApplyFunc: func(ctx context.Context, effect agentrun.InputCommitEffectRequest) error {
			effectID, err := effect.ID()
			if err != nil {
				return err
			}
			return Consume(context.WithoutCancel(ctx), runtime, req, effectID)
		},
	}
	return options
}
