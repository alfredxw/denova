// Package reviewapp resolves caller-supplied comment IDs from the Project Store
// comment file (<store>/reviews/comments.json) and marks them consumed atomically.
package reviewapp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	agentchat "denova/internal/agents/chat"
	agentreview "denova/internal/agents/review"
	agentrun "denova/internal/agents/run"
	"denova/internal/book"
	"denova/internal/book/lore"
	"denova/internal/workspace/comments"
	workspacefs "denova/internal/workspace/fs"
)

// Runtime carries the workspace, Project Store, and optional services for resolving comments.
type Runtime struct {
	Workspace      string
	StateRoot      string
	SessionID      string
	BookService    *book.Service
	VersionService *book.VersionService
}

func NormalizeCommentIDs(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		if id := strings.TrimSpace(value); id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func Resolve(ctx context.Context, rt Runtime, req *agentchat.ChatRequest) error {
	if req == nil {
		return nil
	}
	ids := NormalizeCommentIDs(req.CommentIDs)
	if len(ids) == 0 {
		req.CommentIDs, req.ResolvedReviewFeedback = nil, nil
		return nil
	}
	if len(ids) > comments.MaxPendingComments {
		return &comments.Error{
			Code:    comments.ErrorCodeInvalid,
			Message: "invalid review feedback: too many review comments were referenced",
			Details: map[string]any{"maximum": comments.MaxPendingComments, "actual": len(ids)},
		}
	}
	store, err := comments.ForStore(rt.StateRoot)
	if err != nil {
		return err
	}
	items, err := store.GetPendingByIDs(ids)
	if err != nil {
		return err
	}
	resolver := NewTargetResolver(rt.Workspace, rt.StateRoot, rt.BookService, rt.VersionService)
	resolved := make(agentreview.Context, 0, len(items))
	for _, item := range items {
		target := agentreview.Target{
			Kind: item.Target.Kind, Path: item.Target.Path, LoreID: item.Target.LoreID,
			Field: item.Target.Field, SnapshotID: item.Target.SnapshotID, Side: item.Target.Side,
		}
		anchor := item.Anchor
		var status agentreview.AnchorStatus
		if item.Target.Kind == comments.TargetKindFile || item.Target.Kind == comments.TargetKindLore {
			status = agentreview.AnchorStatusHistorical
			if current, rErr := resolver.ResolveTarget(ctx, item.Target); rErr == nil {
				target.Name = current.Name
				if current.ContextSnapshot != nil {
					target.Snapshot = &agentreview.Snapshot{Revision: current.ContextSnapshot.Revision, Content: current.ContextSnapshot.Content}
				}
				var historical bool
				anchor, historical = comments.ProjectAnchor(current.Snapshot.Content, current.Snapshot.Revision, item.Anchor)
				if !historical {
					status = agentreview.AnchorStatusCurrent
				}
			}
		}
		resolved = append(resolved, agentreview.Comment{
			ID: item.ID, Target: target, Body: item.Body, AnchorStatus: status,
			Anchor: agentreview.Anchor{
				Encoding: anchor.Encoding, Kind: anchor.Kind, ContentSHA256: anchor.ContentSHA256,
				StartLine: anchor.StartLine, EndLine: anchor.EndLine, Start: anchor.Start, End: anchor.End,
				Quote: anchor.Quote, Prefix: anchor.Prefix, Suffix: anchor.Suffix, DisplayQuote: anchor.DisplayQuote,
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
	req.CommentIDs, req.ResolvedReviewFeedback = ids, resolved
	return nil
}

func Consume(_ context.Context, rt Runtime, req agentchat.ChatRequest, effectID string) error {
	ids := NormalizeCommentIDs(req.CommentIDs)
	if len(ids) == 0 || req.ResolvedReviewFeedback.Empty() {
		return nil
	}
	store, err := comments.ForStore(rt.StateRoot)
	if err != nil {
		return err
	}
	return store.Consume(ids, effectID)
}

func BindInputCommit(options agentrun.Options, rt Runtime, req agentchat.ChatRequest) agentrun.Options {
	if req.ResolvedReviewFeedback.Empty() {
		return options
	}
	options.InputCommitEffect = agentrun.InputCommitEffectFuncs{
		ApplyFunc: func(ctx context.Context, effect agentrun.InputCommitEffectRequest) error {
			effectID, err := effect.ID()
			if err != nil {
				return err
			}
			return Consume(context.WithoutCancel(ctx), rt, req, effectID)
		},
	}
	return options
}

type targetResolver struct {
	workspace, stateRoot string
	lore                 *lore.Store
	versions             *book.VersionService
}

func NewTargetResolver(workspace, stateRoot string, _ *book.Service, versionService *book.VersionService) comments.SnapshotResolver {
	workspace = strings.TrimSpace(workspace)
	var loreStore *lore.Store
	if workspace != "" {
		loreStore = lore.NewStore(workspace)
	}
	return targetResolver{workspace: workspace, stateRoot: strings.TrimSpace(stateRoot), lore: loreStore, versions: versionService}
}

func (r targetResolver) ResolveTarget(_ context.Context, target comments.Target) (comments.ResolvedTarget, error) {
	norm, err := comments.NormalizeTarget(target)
	if err != nil {
		return comments.ResolvedTarget{}, err
	}
	switch norm.Kind {
	case comments.TargetKindFile:
		var fsSvc *workspacefs.Service
		if r.stateRoot != "" {
			fsSvc, err = workspacefs.ForWorkspaceAt(r.workspace, r.stateRoot)
		} else {
			fsSvc, err = workspacefs.ForWorkspace(r.workspace)
		}
		if err != nil {
			return comments.ResolvedTarget{}, err
		}
		rel, err := fsSvc.VisibleRelPath(norm.Path)
		if err != nil {
			return comments.ResolvedTarget{}, err
		}
		content, rev, err := fsSvc.ReadFile(rel)
		if err != nil {
			return comments.ResolvedTarget{}, err
		}
		norm.Path = rel
		return comments.ResolvedTarget{Target: norm, Name: filepath.Base(filepath.FromSlash(rel)), Snapshot: comments.Snapshot{Content: content, Revision: rev}}, nil
	case comments.TargetKindLore:
		if r.lore == nil {
			return comments.ResolvedTarget{}, fmt.Errorf("resolve lore review target: lore store is nil")
		}
		item, err := r.lore.Get(norm.LoreID)
		if err != nil {
			return comments.ResolvedTarget{}, err
		}
		snap := comments.Snapshot{Content: item.Content, Revision: workspacefs.Revision([]byte(item.Content))}
		res := comments.ResolvedTarget{Target: norm, Name: item.Name, Snapshot: snap}
		if !item.Enabled {
			res.ContextSnapshot = &snap
		}
		return res, nil
	case comments.TargetKindDiff:
		if r.versions == nil {
			return comments.ResolvedTarget{}, errors.New("resolve diff review target: snapshot service is unavailable")
		}
		diff, err := r.versions.Diff(norm.SnapshotID, book.VersionDiffOptions{Path: norm.Path, Comparison: book.VersionDiffComparisonParent})
		if err != nil {
			return comments.ResolvedTarget{}, err
		}
		content, rev := diff.Modified, diff.AfterSHA256
		if norm.Side == comments.SideBefore {
			content, rev = diff.Original, diff.BeforeSHA256
		}
		rev = cmp.Or(rev, workspacefs.Revision([]byte(content)))
		norm.Path = diff.Path
		return comments.ResolvedTarget{Target: norm, Name: filepath.Base(filepath.FromSlash(diff.Path)), Snapshot: comments.Snapshot{Content: content, Revision: rev}}, nil
	default:
		return comments.ResolvedTarget{}, fmt.Errorf("unsupported review target kind %q", norm.Kind)
	}
}
