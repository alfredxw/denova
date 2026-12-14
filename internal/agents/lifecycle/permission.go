package lifecycle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"time"

	"denova/config"
	"denova/internal/agents/toolapproval"

	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
)

type PermissionConfig struct {
	Mode           config.AgentApprovalMode
	AgentKind      string
	ProjectID      string
	Workspace      string
	NonInteractive bool
	Rules          []config.AgentApprovalRule
	LoadRules      func(context.Context) ([]config.AgentApprovalRule, error)
	PersistRule    func(context.Context, config.AgentApprovalRule) error
	GOOS           string
	clock          func() time.Time
}

type denovaPermissionPolicy struct {
	config PermissionConfig
	rules  *permissionRuleState
}

type permissionRuleState struct {
	mu    sync.RWMutex
	rules []config.AgentApprovalRule
}

// NewPermissionPolicy adapts Denova's shell/network classifier to the public PermissionPolicy.
func NewPermissionPolicy(cfg PermissionConfig) (agentpermission.PermissionPolicy, error) {
	cfg.Mode = config.NormalizeAgentApprovalMode(cfg.Mode)
	cfg.AgentKind = strings.TrimSpace(cfg.AgentKind)
	cfg.ProjectID = strings.TrimSpace(cfg.ProjectID)
	cfg.Workspace = strings.TrimSpace(cfg.Workspace)
	cfg.Rules = config.NormalizeAgentApprovalRules(cfg.Rules)
	if err := config.ValidateAgentApprovalRules(cfg.Rules); err != nil {
		return nil, fmt.Errorf("validate Denova Agent approval rules: %w", err)
	}
	if cfg.GOOS == "" {
		cfg.GOOS = runtime.GOOS
	}
	if cfg.clock == nil {
		cfg.clock = time.Now
	}
	return &denovaPermissionPolicy{
		config: cfg,
		rules:  &permissionRuleState{rules: append([]config.AgentApprovalRule(nil), cfg.Rules...)},
	}, nil
}

func BindPermissionRuleStore(
	policy agentpermission.PermissionPolicy,
	load func(context.Context) ([]config.AgentApprovalRule, error),
	persist func(context.Context, config.AgentApprovalRule) error,
) agentpermission.PermissionPolicy {
	denova, ok := policy.(*denovaPermissionPolicy)
	if !ok || denova == nil {
		return policy
	}
	cloned := *denova
	cloned.config.LoadRules, cloned.config.PersistRule = load, persist
	return &cloned
}

func (p *denovaPermissionPolicy) Identity() agentschema.CapabilityIdentity {
	encoded, _ := json.Marshal(struct {
		Mode                                       config.AgentApprovalMode
		AgentKind, ProjectID, Workspace, GOOS      string
		NonInteractive                             bool
		Matchers                                   []string
	}{
		p.config.Mode, p.config.AgentKind, p.config.ProjectID, p.config.Workspace, p.config.GOOS, p.config.NonInteractive,
		[]string{
			fmt.Sprintf("%s.v%d", config.AgentApprovalMatcherShell, config.AgentApprovalRuleMatcherVersion),
			fmt.Sprintf("%s.v%d", config.AgentApprovalMatcherFilesystem, config.AgentApprovalRuleMatcherVersion),
		},
	})
	digest := sha256.Sum256(encoded)
	return agentschema.CapabilityIdentity{Kind: "denova.permission", Version: 3, ConfigHash: hex.EncodeToString(digest[:])}
}

func (p *denovaPermissionPolicy) Evaluate(ctx context.Context, req agentpermission.PermissionRequest) (agentpermission.PermissionDecision, error) {
	rules, err := p.rulesForEvaluation(ctx)
	if err != nil {
		return agentpermission.PermissionDecision{}, err
	}
	dec := p.evaluate(req, rules)
	if err := dec.Validate(); err != nil {
		return agentpermission.PermissionDecision{}, err
	}
	var kind agentpermission.PermissionDecisionKind
	switch dec.Action {
	case toolapproval.ActionAllow:
		kind = agentpermission.PermissionAllow
	case toolapproval.ActionPrompt:
		if p.config.NonInteractive {
			kind = agentpermission.PermissionBlock
		} else {
			kind = agentpermission.PermissionAsk
		}
	case toolapproval.ActionDeny:
		kind = agentpermission.PermissionBlock
	default:
		return agentpermission.PermissionDecision{}, fmt.Errorf("unsupported Denova approval action %q", dec.Action)
	}
	details := agentpermission.PermissionDetails{
		Mode: string(p.config.Mode), Command: dec.Command, Cwd: dec.Cwd, Risk: string(dec.Risk), RuleID: dec.RuleID,
	}
	if dec.Details != "" {
		details.Details = strings.TrimSpace(strings.ToValidUTF8(dec.Details, "\uFFFD"))
	} else if dec.Command == "" {
		details.Details = strings.TrimSpace(strings.ToValidUTF8(string(req.Arguments), "\uFFFD"))
	}
	if dec.Remember != nil && kind == agentpermission.PermissionAsk {
		details.CanRemember = true
		details.RuleMatcherVersion = dec.Remember.MatcherVersion
		details.RuleMatchKey = dec.Remember.MatchKey
		details.RuleDisplayPattern = dec.Remember.DisplayPattern
	}
	reason := localizedApprovalReason(dec.Reason)
	if p.config.NonInteractive && dec.Action == toolapproval.ActionPrompt {
		reason = agentinteraction.LocalizedText{
			Chinese: "子 Agent 不能请求用户授权；请将受阻原因返回给父 Agent。",
			English: "Delegated Agents cannot request user approval; return the blocker to the parent Agent.",
		}
	}
	return agentpermission.PermissionDecision{Kind: kind, Reason: reason, Details: details}, nil
}

func (p *denovaPermissionPolicy) Resolve(ctx context.Context, req agentpermission.PermissionResolveRequest) (agentpermission.PermissionResolvedDecision, error) {
	switch req.Resolution.Permission {
	case agentinteraction.PermissionAllowOnce:
		return agentpermission.PermissionResolvedDecision{Allowed: true}, nil
	case agentinteraction.PermissionDeny:
		return agentpermission.PermissionResolvedDecision{}, nil
	case agentinteraction.PermissionRemember:
		rules, err := p.rulesForEvaluation(ctx)
		if err != nil {
			return agentpermission.PermissionResolvedDecision{}, err
		}
		dec := p.evaluate(req.Request, rules)
		if err := dec.Validate(); err != nil {
			return agentpermission.PermissionResolvedDecision{}, err
		}
		if dec.Action == toolapproval.ActionAllow {
			return agentpermission.PermissionResolvedDecision{Allowed: true, Remembered: true}, nil
		}
		if dec.Action != toolapproval.ActionPrompt || dec.Remember == nil {
			return agentpermission.PermissionResolvedDecision{}, errors.New("Denova approval does not permit a remembered workspace rule")
		}
		if p.config.PersistRule == nil {
			return agentpermission.PermissionResolvedDecision{}, errors.New("Denova Permission remember requires a rule store")
		}
		approvedInput := firstTrimmed(dec.Command, dec.Details, string(req.Request.Arguments))
		rule, err := toolapproval.NewWorkspaceRule(
			p.config.ProjectID, p.config.Workspace, *dec.Remember,
			toolapproval.ArgumentsHash(string(req.Request.Arguments)), approvedInput, dec.Cwd, dec.RuleID, p.config.clock(),
		)
		if err != nil {
			return agentpermission.PermissionResolvedDecision{}, err
		}
		if err := p.rules.canRemember(rule); err != nil {
			return agentpermission.PermissionResolvedDecision{}, err
		}
		if err := p.config.PersistRule(ctx, rule); err != nil {
			return agentpermission.PermissionResolvedDecision{}, fmt.Errorf("persist Denova Agent approval rule: %w", err)
		}
		if err := p.rules.remember(rule); err != nil {
			return agentpermission.PermissionResolvedDecision{}, err
		}
		return agentpermission.PermissionResolvedDecision{Allowed: true, Remembered: true}, nil
	default:
		return agentpermission.PermissionResolvedDecision{}, errors.New("invalid Denova Permission resolution")
	}
}

func (p *denovaPermissionPolicy) rulesForEvaluation(ctx context.Context) ([]config.AgentApprovalRule, error) {
	if p.config.LoadRules == nil {
		p.rules.mu.RLock()
		defer p.rules.mu.RUnlock()
		return append([]config.AgentApprovalRule(nil), p.rules.rules...), nil
	}
	rules, err := p.config.LoadRules(ctx)
	if err != nil {
		return nil, fmt.Errorf("load Denova Agent approval rules: %w", err)
	}
	rules = config.NormalizeAgentApprovalRules(rules)
	if err := config.ValidateAgentApprovalRules(rules); err != nil {
		return nil, fmt.Errorf("validate loaded Denova Agent approval rules: %w", err)
	}
	p.rules.mu.Lock()
	p.rules.rules = append([]config.AgentApprovalRule(nil), rules...)
	p.rules.mu.Unlock()
	return append([]config.AgentApprovalRule(nil), rules...), nil
}

func (p *denovaPermissionPolicy) evaluate(req agentpermission.PermissionRequest, rules []config.AgentApprovalRule) toolapproval.Decision {
	if strings.TrimSpace(req.Tool) == "read" {
		var in struct{ Path string `json:"path"` }
		if json.Unmarshal(req.Arguments, &in) == nil && strings.HasPrefix(strings.ToLower(strings.TrimSpace(in.Path)), "trajectory://") {
			return toolapproval.Decision{
				Action: toolapproval.ActionAllow, Risk: toolapproval.RiskLow,
				RuleID: "trajectory_read", Reason: "Trajectory resources are a redacted read-only evidence projection.",
			}
		}
	}
	attPaths := make([]string, 0, len(req.Attachments))
	for _, a := range req.Attachments {
		if path := firstTrimmed(a.RuntimePath, a.Path); path != "" {
			attPaths = append(attPaths, path)
		}
	}
	return toolapproval.Evaluate(toolapproval.Request{
		Mode: p.config.Mode, ProjectID: p.config.ProjectID, Workspace: p.config.Workspace,
		ToolName: req.Tool, Arguments: string(req.Arguments), Descriptor: req.Descriptor,
		GOOS: p.config.GOOS, Rules: rules, AttachmentPaths: attPaths,
	})
}

func (s *permissionRuleState) remember(rule config.AgentApprovalRule) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := checkPermissionRuleConflict(s.rules, rule); err != nil {
		return err
	}
	for _, cur := range s.rules {
		if cur.ID == rule.ID {
			return nil
		}
	}
	s.rules = config.NormalizeAgentApprovalRules(append(s.rules, rule))
	return nil
}

func (s *permissionRuleState) canRemember(rule config.AgentApprovalRule) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return checkPermissionRuleConflict(s.rules, rule)
}

func checkPermissionRuleConflict(rules []config.AgentApprovalRule, rule config.AgentApprovalRule) error {
	for _, cur := range rules {
		if cur.ID == rule.ID && (cur.Scope != rule.Scope || cur.ProjectID != rule.ProjectID ||
			cur.Workspace != rule.Workspace || cur.ToolName != rule.ToolName || cur.Matcher != rule.Matcher ||
			cur.MatcherVersion != rule.MatcherVersion || cur.MatchKey != rule.MatchKey || cur.DisplayPattern != rule.DisplayPattern) {
			return fmt.Errorf("Agent approval rule id %q is already bound to another authorization boundary", rule.ID)
		}
	}
	return nil
}

func firstTrimmed(values ...string) string {
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func localizedApprovalReason(reason string) agentinteraction.LocalizedText {
	reason = strings.TrimSpace(reason)
	if left, right, ok := strings.Cut(reason, " / "); ok && strings.TrimSpace(left) != "" && strings.TrimSpace(right) != "" {
		return agentinteraction.LocalizedText{Chinese: strings.TrimSpace(left), English: strings.TrimSpace(right)}
	}
	return agentinteraction.LocalizedText{Chinese: reason, English: reason}
}

var _ agentpermission.PermissionPolicy = (*denovaPermissionPolicy)(nil)
