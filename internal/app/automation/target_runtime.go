package automationapp

import (
	"context"
	"fmt"
	"strings"

	"denova/internal/automation"
)

func (s *Service) acquireTargetRuntime(ctx context.Context, target automation.ExecutionTarget) (*automationWorkspaceSnapshot, Operation, error) {
	if s == nil || s.host == nil {
		return nil, nil, fmt.Errorf("automation app is unavailable")
	}
	resolved, err := s.resolveAutomationProjectTarget(target)
	if err != nil {
		return nil, nil, err
	}
	projectID := strings.TrimSpace(resolved.ProjectID)
	if projectID == "" {
		return nil, nil, fmt.Errorf("automation tasks must target a registered Project")
	}
	operation, err := s.host.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return nil, nil, err
	}
	runtime, err := s.host.RuntimeForTarget(operation.Context(), resolved)
	if err != nil {
		operation.Release()
		return nil, nil, err
	}
	return snapshotFromRuntime(runtime), operation, nil
}

func (s *Service) resolveAutomationProjectTarget(target automation.ExecutionTarget) (automation.ExecutionTarget, error) {
	if s == nil || s.host == nil {
		return automation.ExecutionTarget{}, fmt.Errorf("automation app is unavailable")
	}
	resolved, err := s.host.ResolveTarget(target)
	if err != nil {
		return automation.ExecutionTarget{}, fmt.Errorf("resolve automation project: %w", err)
	}
	return resolved, nil
}
