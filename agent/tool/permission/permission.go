package permission

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

type PermissionDecisionKind string

const (
	PermissionAllow           PermissionDecisionKind = "allow"
	PermissionAsk             PermissionDecisionKind = "ask"
	PermissionBlock           PermissionDecisionKind = "deny"
	permissionDetailsMaxBytes                        = 16 << 10
)

type (
	PermissionRequest struct {
		Session     agentschema.SessionView
		Run         agentschema.RunView
		CallID      string
		Tool        string
		Arguments   json.RawMessage
		Descriptor  agenttool.ToolDescriptor
		Attachments []agentschema.Attachment
	}
	PermissionDecision struct {
		Kind    PermissionDecisionKind
		Reason  agentinteraction.LocalizedText
		Details PermissionDetails
	}
	PermissionDetails struct {
		Mode               string `json:"mode,omitempty"`
		Command            string `json:"command,omitempty"`
		Details            string `json:"details,omitempty"`
		Cwd                string `json:"cwd,omitempty"`
		Risk               string `json:"risk,omitempty"`
		RuleID             string `json:"rule_id,omitempty"`
		CanRemember        bool   `json:"can_remember,omitempty"`
		RuleMatcherVersion int    `json:"rule_matcher_version,omitempty"`
		RuleMatchKey       string `json:"rule_match_key,omitempty"`
		RuleDisplayPattern string `json:"rule_display_pattern,omitempty"`
	}
	PermissionResolveRequest struct {
		Request    PermissionRequest
		Resolution agentinteraction.InteractionResolution
	}
	PermissionResolvedDecision struct {
		Allowed    bool
		Remembered bool
	}
	PermissionPolicy interface {
		Identity() agentschema.CapabilityIdentity
		Evaluate(context.Context, PermissionRequest) (PermissionDecision, error)
		Resolve(context.Context, PermissionResolveRequest) (PermissionResolvedDecision, error)
	}
	SafeDefaultPermissionPolicy struct{}
	fullAccessPolicy            struct{}
)

func (SafeDefaultPermissionPolicy) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "permission.safe_default", Version: 1}
}

func (SafeDefaultPermissionPolicy) Evaluate(_ context.Context, req PermissionRequest) (PermissionDecision, error) {
	if req.Descriptor.MutationScope == agenttool.ToolMutationNone && req.Descriptor.Source != agenttool.ToolSourceShell ||
		req.Descriptor.MutationScope == agenttool.ToolMutationSession && req.Descriptor.Recovery == agenttool.ToolRecoveryIdempotent {
		return PermissionDecision{Kind: PermissionAllow}, nil
	}
	return PermissionDecision{
		Kind: PermissionAsk,
		Reason: agentinteraction.LocalizedText{
			Chinese: fmt.Sprintf("工具 %s 将访问或修改受保护资源。", req.Tool),
			English: fmt.Sprintf("Tool %s will access or modify protected resources.", req.Tool),
		},
	}, nil
}

func (SafeDefaultPermissionPolicy) Resolve(_ context.Context, req PermissionResolveRequest) (PermissionResolvedDecision, error) {
	switch req.Resolution.Permission {
	case agentinteraction.PermissionAllowOnce:
		return PermissionResolvedDecision{Allowed: true}, nil
	case agentinteraction.PermissionDeny:
		return PermissionResolvedDecision{}, nil
	case agentinteraction.PermissionRemember:
		return PermissionResolvedDecision{}, errors.New("safe default Permission Policy has no durable rule store")
	default:
		return PermissionResolvedDecision{}, errors.New("permission resolution is invalid")
	}
}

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

func EffectivePermissionPolicy(policy PermissionPolicy) PermissionPolicy {
	if policy == nil {
		return SafeDefaultPermissionPolicy{}
	}
	return policy
}

func PermissionPresentation(req PermissionRequest, dec PermissionDecision) agentinteraction.PermissionPresentation {
	d := dec.Details
	if strings.TrimSpace(d.Mode) == "" {
		d.Mode = "custom"
	}
	if strings.TrimSpace(d.Risk) == "" {
		d.Risk = "high"
	}
	if strings.TrimSpace(d.RuleID) == "" {
		d.RuleID = "permission_required"
	}
	if strings.TrimSpace(d.Command) == "" && strings.TrimSpace(d.Details) == "" {
		d.Details = truncatePermissionDetails(string(req.Arguments))
	}
	digest := sha256.Sum256(req.Arguments)
	opts := []agentinteraction.PermissionOption{{
		Value:       string(agentinteraction.PermissionAllowOnce),
		Label:       agentinteraction.LocalizedText{Chinese: "仅允许这一次", English: "Allow once"},
		Description: agentinteraction.LocalizedText{Chinese: "仅执行当前调用，不保存权限规则。", English: "Execute only this call without saving a permission rule."},
	}}
	if d.CanRemember {
		opts = append(opts, agentinteraction.PermissionOption{
			Value:       string(agentinteraction.PermissionRemember),
			Label:       agentinteraction.LocalizedText{Chinese: "在当前工作区始终允许", English: "Always allow here"},
			Description: agentinteraction.LocalizedText{Chinese: "保存当前展示的命令匹配规则。", English: "Save the displayed command matching rule for this workspace."},
		})
	}
	opts = append(opts, agentinteraction.PermissionOption{
		Value:       string(agentinteraction.PermissionDeny),
		Label:       agentinteraction.LocalizedText{Chinese: "拒绝", English: "Deny"},
		Description: agentinteraction.LocalizedText{Chinese: "阻止这次调用，让 Agent 选择其他方案。", English: "Block this call and let the Agent choose another approach."},
	})
	return agentinteraction.PermissionPresentation{
		Tool: req.Tool, CallID: req.CallID, Arguments: append(json.RawMessage(nil), req.Arguments...), Reason: dec.Reason,
		Mode: d.Mode, Command: d.Command, Details: d.Details, Cwd: d.Cwd, Risk: d.Risk, RuleID: d.RuleID,
		ArgsHash: fmt.Sprintf("%x", digest[:]), CanRemember: d.CanRemember,
		RuleMatcherVersion: d.RuleMatcherVersion, RuleMatchKey: d.RuleMatchKey, RuleDisplayPattern: d.RuleDisplayPattern, Options: opts,
	}
}

func truncatePermissionDetails(v string) string {
	v = strings.TrimSpace(strings.ToValidUTF8(v, "\uFFFD"))
	if len(v) <= permissionDetailsMaxBytes {
		return v
	}
	const marker = "\n… [details truncated]"
	v = v[:permissionDetailsMaxBytes-len(marker)]
	for len(v) > 0 && !utf8.ValidString(v) {
		v = v[:len(v)-1]
	}
	return v + marker
}
