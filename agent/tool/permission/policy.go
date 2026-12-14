package permission

import (
	"context"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

type fullAccessPolicy struct{}

// FullAccess permits every tool call without user confirmation.
func FullAccess() PermissionPolicy { return fullAccessPolicy{} }

func (fullAccessPolicy) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "permission.full_access", Version: 1}
}

func (fullAccessPolicy) Evaluate(context.Context, PermissionRequest) (PermissionDecision, error) {
	return PermissionDecision{Kind: PermissionAllow}, nil
}

func (fullAccessPolicy) Resolve(context.Context, PermissionResolveRequest) (PermissionResolvedDecision, error) {
	return PermissionResolvedDecision{Allowed: true}, nil
}
