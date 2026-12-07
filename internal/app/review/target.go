package reviewapp

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"denova/internal/book"
	"denova/internal/book/lore"
	"denova/internal/workspace/comments"
	workspacefs "denova/internal/workspace/fs"
)

type targetResolver struct {
	workspace string
	stateRoot string
	book      *book.Service
	lore      *lore.Store
	versions  *book.VersionService
}

// NewTargetResolver resolves canonical text snapshots and SHA-256 revisions for
// file, lore, and snapshot diff comment targets.
func NewTargetResolver(workspace, stateRoot string, bookService *book.Service, versionService *book.VersionService) comments.SnapshotResolver {
	var loreStore *lore.Store
	if strings.TrimSpace(workspace) != "" {
		loreStore = lore.NewStore(workspace)
	}
	return targetResolver{
		workspace: strings.TrimSpace(workspace),
		stateRoot: strings.TrimSpace(stateRoot),
		book:      bookService,
		lore:      loreStore,
		versions:  versionService,
	}
}

func (r targetResolver) ResolveTarget(_ context.Context, target comments.Target) (comments.ResolvedTarget, error) {
	normalized, err := comments.NormalizeTarget(target)
	if err != nil {
		return comments.ResolvedTarget{}, err
	}
	switch normalized.Kind {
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
		rel, err := fsSvc.VisibleRelPath(normalized.Path)
		if err != nil {
			return comments.ResolvedTarget{}, err
		}
		content, rev, err := fsSvc.ReadFile(rel)
		if err != nil {
			return comments.ResolvedTarget{}, err
		}
		normalized.Path = rel
		return comments.ResolvedTarget{
			Target:   normalized,
			Name:     filepath.Base(filepath.FromSlash(rel)),
			Snapshot: comments.Snapshot{Content: content, Revision: rev},
		}, nil

	case comments.TargetKindLore:
		if r.lore == nil {
			return comments.ResolvedTarget{}, fmt.Errorf("resolve lore review target: lore store is nil")
		}
		item, err := r.lore.Get(normalized.LoreID)
		if err != nil {
			return comments.ResolvedTarget{}, err
		}
		rev := workspacefs.Revision([]byte(item.Content))
		resolved := comments.ResolvedTarget{
			Target:   normalized,
			Name:     item.Name,
			Snapshot: comments.Snapshot{Content: item.Content, Revision: rev},
		}
		if !item.Enabled {
			snap := resolved.Snapshot
			resolved.ContextSnapshot = &snap
		}
		return resolved, nil

	case comments.TargetKindDiff:
		if r.versions == nil {
			return comments.ResolvedTarget{}, errors.New("resolve diff review target: snapshot service is unavailable")
		}
		diff, err := r.versions.Diff(normalized.SnapshotID, book.VersionDiffOptions{
			Path:       normalized.Path,
			Comparison: book.VersionDiffComparisonParent,
		})
		if err != nil {
			return comments.ResolvedTarget{}, err
		}
		content := diff.Modified
		rev := diff.AfterSHA256
		if normalized.Side == comments.SideBefore {
			content = diff.Original
			rev = diff.BeforeSHA256
		}
		if rev == "" {
			rev = workspacefs.Revision([]byte(content))
		}
		normalized.Path = diff.Path
		return comments.ResolvedTarget{
			Target:   normalized,
			Name:     filepath.Base(filepath.FromSlash(diff.Path)),
			Snapshot: comments.Snapshot{Content: content, Revision: rev},
		}, nil

	default:
		return comments.ResolvedTarget{}, fmt.Errorf("unsupported review target kind %q", normalized.Kind)
	}
}
