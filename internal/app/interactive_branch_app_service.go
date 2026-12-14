package app

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"denova/config"
	"denova/internal/agents/conversationconfig"
	appsettings "denova/internal/app/settings"
	"denova/internal/interactive"
)

func (s *InteractiveAppService) withBranchWriteFence(
	storyID, branchID string,
	resolveBranch bool,
	fn func(store *interactive.Store, fence interactiveStructuralFence, resolvedBranch string) error,
) error {
	s.admission.Lock()
	defer s.admission.Unlock()
	store := s.store()
	if store == nil {
		return ErrNoWorkspace
	}
	targetBranch := branchID
	if resolveBranch {
		storyCtx, err := store.StoryContext(storyID, branchID)
		if err != nil {
			return err
		}
		targetBranch = storyCtx.Snapshot.BranchID
	}
	fence, err := s.drainInteractiveBinding(context.Background(), storyID, targetBranch)
	if err != nil {
		return err
	}
	a := s.app
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := fence.validateLocked(a); err != nil {
		return err
	}
	return fn(store, fence, targetBranch)
}

func (a *App) CreateInteractiveBranch(storyID string, req interactive.CreateBranchRequest) (interactive.BranchSummary, error) {
	return a.interactiveService().CreateInteractiveBranch(storyID, req)
}

func (s *InteractiveAppService) CreateInteractiveBranch(storyID string, req interactive.CreateBranchRequest) (interactive.BranchSummary, error) {
	var created interactive.BranchSummary
	err := s.withBranchWriteFence(storyID, "", false, func(store *interactive.Store, _ interactiveStructuralFence, _ string) error {
		if req.CustomAgentID != nil {
			a := s.app
			if a.cfg == nil || strings.TrimSpace(a.workspace) == "" {
				return ErrNoWorkspace
			}
			runtimeCfg, err := appsettings.RefreshProject(*a.cfg, a.workspace, a.cfg.ProjectStoreDir)
			if err != nil {
				return err
			}
			seed, err := conversationconfig.DefaultWithCustomAgent(&runtimeCfg, config.AgentKindInteractiveStory, *req.CustomAgentID)
			if err != nil {
				return err
			}
			req.RuntimeConfig = &seed
		}
		var err error
		created, err = store.CreateBranch(storyID, req)
		return err
	})
	return created, err
}

func (a *App) SwitchInteractiveBranch(storyID, branchID string) error {
	return a.interactiveService().SwitchInteractiveBranch(storyID, branchID)
}

func (s *InteractiveAppService) SwitchInteractiveBranch(storyID, branchID string) error {
	return s.withBranchWriteFence(storyID, "", false, func(store *interactive.Store, _ interactiveStructuralFence, _ string) error {
		return store.SwitchBranch(storyID, branchID)
	})
}

func (a *App) SwitchInteractiveTurnVersion(storyID string, req interactive.SwitchTurnVersionRequest) error {
	return a.interactiveService().SwitchInteractiveTurnVersion(storyID, req)
}

func (s *InteractiveAppService) SwitchInteractiveTurnVersion(storyID string, req interactive.SwitchTurnVersionRequest) error {
	return s.withBranchWriteFence(storyID, req.BranchID, true, func(store *interactive.Store, _ interactiveStructuralFence, _ string) error {
		return store.SwitchTurnVersion(storyID, req)
	})
}

func (a *App) UpdateInteractiveTurnNarrative(storyID string, req interactive.UpdateTurnNarrativeRequest) (interactive.UpdateTurnNarrativeResult, error) {
	return a.interactiveService().UpdateInteractiveTurnNarrative(storyID, req)
}

func (s *InteractiveAppService) UpdateInteractiveTurnNarrative(storyID string, req interactive.UpdateTurnNarrativeRequest) (interactive.UpdateTurnNarrativeResult, error) {
	var result interactive.UpdateTurnNarrativeResult
	err := s.withBranchWriteFence(storyID, req.BranchID, true, func(store *interactive.Store, _ interactiveStructuralFence, _ string) error {
		var err error
		result, err = store.UpdateTurnNarrative(storyID, req)
		return err
	})
	if err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-turn-edit] update failed story_id=%s branch_id=%s turn_id=%s err=%v", storyID, req.BranchID, req.TurnID, err))
		return interactive.UpdateTurnNarrativeResult{}, err
	}
	slog.WarnContext(context.Background(), fmt.Sprintf(
		"[interactive-turn-edit] narrative updated story_id=%s branch_id=%s turn_id=%s narrative_bytes=%d",
		storyID, result.Turn.BranchID, result.Turn.ID, len([]byte(result.Turn.Narrative)),
	))
	return result, nil
}

func (a *App) UpdateInteractiveTurnPresentation(storyID string, req interactive.UpdateTurnPresentationRequest) error {
	return a.interactiveService().UpdateInteractiveTurnPresentation(storyID, req)
}

func (s *InteractiveAppService) UpdateInteractiveTurnPresentation(storyID string, req interactive.UpdateTurnPresentationRequest) error {
	err := s.withBranchWriteFence(storyID, req.BranchID, true, func(store *interactive.Store, _ interactiveStructuralFence, _ string) error {
		return store.UpdateTurnPresentation(storyID, req)
	})
	if err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-turn-edit] update failed story_id=%s branch_id=%s turn_id=%s err=%v", storyID, req.BranchID, req.TurnID, err))
		return err
	}
	slog.InfoContext(context.Background(), "[interactive-presentation] current presentation updated", "story_id", storyID, "branch_id", req.BranchID, "turn_id", req.TurnID)
	return nil
}

func (a *App) UpdateInteractiveBranchPlan(storyID string, req interactive.UpdateBranchPlanRequest) (interactive.UpdateBranchPlanResult, error) {
	return a.interactiveService().UpdateInteractiveBranchPlan(storyID, req)
}

func (s *InteractiveAppService) UpdateInteractiveBranchPlan(storyID string, req interactive.UpdateBranchPlanRequest) (interactive.UpdateBranchPlanResult, error) {
	var (
		result         interactive.UpdateBranchPlanResult
		resolvedBranch string
	)
	err := s.withBranchWriteFence(storyID, req.BranchID, true, func(store *interactive.Store, _ interactiveStructuralFence, branch string) error {
		resolvedBranch = branch
		var err error
		result, err = store.UpdateBranchPlan(storyID, req)
		return err
	})
	if err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-branch-plan-edit] update failed story_id=%s branch_id=%s err=%v", storyID, req.BranchID, err))
		return interactive.UpdateBranchPlanResult{}, err
	}
	slog.InfoContext(context.Background(), fmt.Sprintf(
		"[interactive-branch-plan-edit] plan updated story_id=%s branch_id=%s revision=%s markdown_bytes=%d",
		storyID, resolvedBranch, result.BranchPlan.Revision, len([]byte(result.BranchPlan.Markdown)),
	))
	return result, nil
}

func (a *App) DeleteInteractiveBranch(storyID, branchID string) error {
	return a.interactiveService().DeleteInteractiveBranch(storyID, branchID)
}

func (s *InteractiveAppService) DeleteInteractiveBranch(storyID, branchID string) error {
	return s.withBranchWriteFence(storyID, branchID, false, func(store *interactive.Store, fence interactiveStructuralFence, _ string) error {
		if fence.chat == nil {
			return ErrNoWorkspace
		}
		if err := fence.chat.DeleteStoryBindings(context.Background(), fence.projectID, storyID, branchID); err != nil {
			return err
		}
		return store.DeleteBranch(storyID, branchID)
	})
}

func (a *App) InteractiveBranches(storyID string) ([]interactive.BranchSummary, error) {
	return a.interactiveService().InteractiveBranches(storyID)
}

func (s *InteractiveAppService) InteractiveBranches(storyID string) ([]interactive.BranchSummary, error) {
	store := s.store()
	if store == nil {
		return nil, ErrNoWorkspace
	}
	return store.Branches(storyID)
}

func (a *App) AppendInteractiveTurn(storyID, branchID, user, narrative string) (interactive.TurnEvent, error) {
	return a.interactiveService().AppendInteractiveTurn(storyID, branchID, user, narrative)
}

func (s *InteractiveAppService) AppendInteractiveTurn(storyID, branchID, user, narrative string) (interactive.TurnEvent, error) {
	var event interactive.TurnEvent
	err := s.withBranchWriteFence(storyID, branchID, true, func(store *interactive.Store, _ interactiveStructuralFence, _ string) error {
		var err error
		event, err = store.AppendTurn(storyID, interactive.AppendTurnRequest{
			BranchID: branchID, User: user, Narrative: narrative,
		})
		return err
	})
	return event, err
}
