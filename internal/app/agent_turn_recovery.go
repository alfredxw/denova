package app

import (
	"context"
	"fmt"
	"strings"

	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"

	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

func (a *App) prepareInteractiveProfileCycle(
	ctx context.Context,
	request agentexecution.CycleRestoreRequest,
	binding agentrun.RuntimeBinding,
) (agentexecution.Cycle, error) {
	var target interactiveAgentCommandTarget
	if strings.TrimSpace(request.Options.TaskID) != "" {
		var err error
		target, err = a.interactiveService().activeAgentCommandTarget(binding.StoryID, binding.BranchID)
		if err != nil {
			return agentexecution.Cycle{}, err
		}
		if target.task.ID() != strings.TrimSpace(request.Options.TaskID) {
			return agentexecution.Cycle{}, ErrAgentContextChanged
		}
	}
	cycle, err := a.interactiveService().prepareInteractiveAgentCycle(ctx, interactiveAgentCycleRequest{
		CommandID: string(request.CommandID),
		StoryID:   binding.StoryID, BranchID: binding.BranchID,
		Message: request.Request.Message, StyleScenes: request.Request.StyleScenes,
		Locale: request.Request.Locale, InputVisibility: request.Request.InputVisibility,
	})
	if err != nil {
		return agentexecution.Cycle{}, err
	}
	if cycle.externalAssembly != nil || cycle.runtimeCfg.ProjectID != binding.ProjectID || cycle.storyID != binding.StoryID || cycle.branchID != binding.BranchID {
		return agentexecution.Cycle{}, fmt.Errorf(
			"%w: prepared game runtime does not match durable binding",
			agentexecution.ErrCyclePreparationUnavailable,
		)
	}
	if target.task != nil {
		if cycle.executionRuntime != target.executionRuntime {
			return agentexecution.Cycle{}, ErrAgentContextChanged
		}
		if err := a.interactiveService().confirmActiveAgentCommandTarget(target); err != nil {
			return agentexecution.Cycle{}, err
		}
	}
	cycle.bindCommit(request.Emit)
	return agentexecution.Cycle{
		Definition: cycle.definition, Conversation: cycle.conversation,
		BookService: cycle.bookService, Request: cycle.request,
		Options: cycle.options(request.Options.TaskID),
	}, nil
}

type queuedExecutionProfile struct {
	id        agentexecution.ProfileID
	prepare   func(context.Context, agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error)
	canonical func(context.Context, agentexecution.CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error)
}

func (profile queuedExecutionProfile) ID() agentexecution.ProfileID {
	return profile.id
}

func (profile queuedExecutionProfile) PrepareCycle(
	ctx context.Context,
	request agentexecution.CycleRestoreRequest,
) (agentexecution.Cycle, error) {
	if profile.prepare == nil {
		return agentexecution.Cycle{}, fmt.Errorf("%w: profile %q cannot prepare a cycle", agentexecution.ErrProfileInvalid, profile.ID())
	}
	return profile.prepare(ctx, request)
}

func (profile queuedExecutionProfile) CanonicalInput(
	ctx context.Context,
	request agentexecution.CanonicalInputRequest,
) (agentcanonical.CanonicalAdapter, error) {
	if profile.canonical == nil {
		return nil, fmt.Errorf("%w: profile %q has no canonical input boundary", agentexecution.ErrProfileInvalid, profile.ID())
	}
	return profile.canonical(ctx, request)
}

func (app *App) executionProfiles() []agentexecution.Profile {
	profile := func(
		id agentexecution.ProfileID,
		prepare func(context.Context, agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error),
		canonical func(context.Context, agentexecution.CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error),
	) queuedExecutionProfile {
		return queuedExecutionProfile{id: id, prepare: prepare, canonical: canonical}
	}
	return []agentexecution.Profile{
		profile(agentexecution.ProfileWriting, func(ctx context.Context, request agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error) {
			return app.AgentChat().PrepareCycle(ctx, request, request.Binding)
		}, app.sessionCanonicalInput),
		profile(agentexecution.ProfileAgentChat, func(ctx context.Context, request agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error) {
			return app.AgentChat().PrepareCycle(ctx, request, request.Binding)
		}, app.sessionCanonicalInput),
		profile(agentexecution.ProfileGame, func(ctx context.Context, request agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error) {
			return app.prepareInteractiveProfileCycle(ctx, request, request.Binding)
		}, app.gameCanonicalInput),
		profile(agentexecution.ProfileImage, func(ctx context.Context, request agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error) {
			return app.Images().PrepareCycle(ctx, request, request.Binding)
		}, app.sessionCanonicalInput),
	}
}
