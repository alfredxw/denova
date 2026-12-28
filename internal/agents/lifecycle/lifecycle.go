// Package lifecycle adapts Denova's application boundary to the public
// Agent -> Session -> Run lifecycle.
package lifecycle

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	"denova/internal/agents/modelio"
	agentrun "denova/internal/agents/run"
	agenttool "denova/internal/agents/tool"
	"denova/internal/agents/toolapproval"
	agenttoolruntime "denova/internal/agents/toolruntime"

	"github.com/alfredxw/denova/agent"
	publicgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
)

const (
	turnHostDataType          = "denova.turn"
	TurnStart        TurnKind = "start"
	TurnSteer        TurnKind = "steer"
	TurnFollowUp     TurnKind = "follow_up"
	TurnNext         TurnKind = "next_turn"
)

type (
	// Config declares Denova-owned Session storage and optional integrations.
	Config struct {
		Store             agentsession.Store
		RunIDGenerator    agent.RunIDGenerator
		CacheKeyGenerator agentschema.CacheKeyGenerator
	}
	// TurnKind is Denova's product delivery semantic persisted in HostData.
	TurnKind string
	// TurnHostData is the bounded, versioned product input needed to rebuild one cycle after admission.
	TurnHostData struct {
		Kind            TurnKind                 `json:"kind"`
		Caller          agentchat.CallerInput    `json:"caller"`
		InputVisibility agentrun.InputVisibility `json:"input_visibility,omitempty"`
		AutomationID    string                   `json:"automation_id,omitempty"`
		ReviewThreadID  string                   `json:"review_thread_id,omitempty"`
		TurnID          string                   `json:"turn_id,omitempty"`
		MaintenanceTask string                   `json:"maintenance_task,omitempty"`
		Mode            string                   `json:"mode,omitempty"`
		WriteMode       string                   `json:"write_mode,omitempty"`
		WriteScope      string                   `json:"write_scope,omitempty"`
		RestoreData     *agentrun.RestoreData    `json:"restore_data,omitempty"`
	}
	DefinitionRequest struct {
		Binding agentrun.RuntimeBinding
		Agent   agent.PrepareRequest
	}
	DefinitionResolver interface {
		ResolveDefinition(context.Context, DefinitionRequest) (agent.Definition, error)
	}
	CanonicalInputResolver interface {
		ResolveCanonicalInput(context.Context, DefinitionRequest) (agentcanonical.CanonicalAdapter, error)
	}
	denovaSource      struct{ resolver DefinitionResolver }
	denovaGoalManager struct{ publicgoal.GoalManager }
	PermissionConfig  struct {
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
	denovaPermissionPolicy struct {
		cfg   PermissionConfig
		rules *permissionRuleState
	}
	permissionRuleState struct {
		mu    sync.RWMutex
		rules []config.AgentApprovalRule
	}
)

func New(ctx context.Context, source agent.Source, cfg Config) (*agent.Agent, error) {
	if cfg.Store == nil || source == nil {
		return nil, errors.New("Denova Agent lifecycle Store and Source are required")
	}
	if cfg.RunIDGenerator == nil {
		cfg.RunIDGenerator = func(agent.RunIDRequest) (string, error) { return agentrun.NewID("run"), nil }
	}
	opts := []agent.Option{agent.WithSessionStore(cfg.Store), agent.WithRunIDGenerator(cfg.RunIDGenerator)}
	if cfg.CacheKeyGenerator != nil {
		opts = append(opts, agent.WithCacheKeyGenerator(cfg.CacheKeyGenerator))
	}
	return agent.New(ctx, source, opts...)
}

func validTurnKind(k TurnKind) bool {
	return k == TurnStart || k == TurnSteer || k == TurnFollowUp || k == TurnNext
}
func validRestoreData(r *agentrun.RestoreData) bool {
	return r == nil || (strings.TrimSpace(r.Type) != "" && r.Version != 0 && json.Valid(r.Data))
}

// TurnInput converts Denova transport semantics into the public Agent Input.
func TurnInput(kind TurnKind, request agentchat.ChatRequest, opts agentrun.Options) (agent.Input, error) {
	request = agentchat.CaptureChatRequestCallerInput(request)
	caller := agentchat.CallerView(request)
	switch {
	case !validTurnKind(kind):
		return agent.Input{}, fmt.Errorf("Denova Agent turn kind %q is invalid", kind)
	case strings.TrimSpace(caller.Message) == "" && len(request.AttachedFiles) == 0:
		return agent.Input{}, errors.New("Denova Agent turn requires a message or attachments")
	case !validRestoreData(opts.RestoreData):
		return agent.Input{}, errors.New("Denova Agent turn product restore data is invalid")
	}
	encoded, err := json.Marshal(TurnHostData{
		Kind: kind, Caller: caller, InputVisibility: request.InputVisibility,
		AutomationID: strings.TrimSpace(opts.AutomationTaskID), ReviewThreadID: strings.TrimSpace(opts.ReviewThreadID),
		TurnID: strings.TrimSpace(opts.TurnID), MaintenanceTask: strings.TrimSpace(opts.MaintenanceTask),
		Mode: strings.TrimSpace(opts.Mode), WriteMode: strings.TrimSpace(opts.WriteMode),
		WriteScope: strings.TrimSpace(opts.WriteScope), RestoreData: opts.RestoreData,
	})
	if err != nil {
		return agent.Input{}, fmt.Errorf("encode Denova Agent turn HostData: %w", err)
	}
	return agent.Input{
		Text: caller.Message, Attachments: slices.Clone(request.AttachedFiles),
		IdempotencyKey: strings.TrimSpace(caller.CommandID),
		HostData:       &agent.HostData{Type: turnHostDataType, Version: 2, Data: encoded},
	}, nil
}

func DecodeTurnHostData(input agent.Input) (TurnHostData, error) {
	return decodeTurnHostData(input.HostData, input.Text)
}
func DecodeTurnHostDataFromPrepare(req agent.PrepareRequest) (TurnHostData, error) {
	return decodeTurnHostData(cmp.Or(req.Input.HostData, req.HostData), req.Input.Text)
}

func decodeTurnHostData(hd *agent.HostData, inputText string) (TurnHostData, error) {
	if hd == nil || hd.Type != turnHostDataType || hd.Version != 2 {
		return TurnHostData{}, errors.New("Denova Agent turn HostData is unavailable")
	}
	var data TurnHostData
	if err := json.Unmarshal(hd.Data, &data); err != nil {
		return TurnHostData{}, fmt.Errorf("decode Denova Agent turn HostData: %w", err)
	}
	switch {
	case !validTurnKind(data.Kind):
		return TurnHostData{}, errors.New("Denova Agent turn HostData has an invalid turn kind")
	case (strings.TrimSpace(data.Caller.Message) == "" && len(data.Caller.AttachmentIDs) == 0) || (inputText != "" && data.Caller.Message != inputText):
		return TurnHostData{}, errors.New("Denova Agent turn HostData does not match public Input")
	case !validRestoreData(data.RestoreData):
		return TurnHostData{}, errors.New("Denova Agent turn HostData has invalid product restore data")
	}
	if data.RestoreData != nil {
		cloned := *data.RestoreData
		cloned.Type, cloned.Data = strings.TrimSpace(cloned.Type), slices.Clone(cloned.Data)
		data.RestoreData = &cloned
	}
	return data, nil
}

func (data TurnHostData) ChatRequest() agentchat.ChatRequest {
	req := data.Caller.Request()
	req.InputVisibility = data.InputVisibility
	return req
}

func NewSource(resolver DefinitionResolver) (agent.Source, error) {
	if resolver == nil {
		return nil, errors.New("Denova Agent Definition resolver is required")
	}
	return denovaSource{resolver}, nil
}

func (s denovaSource) Prepare(ctx context.Context, req agent.PrepareRequest) (agent.Definition, error) {
	binding, err := agentrun.RuntimeBindingFromAgentSessionKey(req.Session.Key)
	if err != nil {
		if !strings.HasPrefix(req.Session.Key.Namespace, "task.") {
			return agent.Definition{}, fmt.Errorf("resolve Denova Agent Session binding: %w", err)
		}
		binding = agentrun.RuntimeBinding{}
	}
	return s.resolver.ResolveDefinition(ctx, DefinitionRequest{binding, req})
}

func (s denovaSource) CanonicalInput(ctx context.Context, req agent.PrepareRequest) (agentcanonical.CanonicalAdapter, error) {
	if strings.HasPrefix(req.Session.Key.Namespace, "task.") || req.Reason == agent.TurnReasonGoalMutation {
		return nil, nil
	}
	resolver, ok := s.resolver.(CanonicalInputResolver)
	if !ok {
		return nil, errors.New("Denova Agent Definition resolver has no provider-free canonical input boundary")
	}
	binding, err := agentrun.RuntimeBindingFromAgentSessionKey(req.Session.Key)
	if err != nil {
		return nil, fmt.Errorf("resolve Denova Agent Session binding: %w", err)
	}
	return resolver.ResolveCanonicalInput(ctx, DefinitionRequest{binding, req})
}

// NewGoalManager adapts the public revisioned Goal capability to prepare Denova continuation HostData.
func NewGoalManager() publicgoal.GoalManager { return denovaGoalManager{publicgoal.Standard()} }
func (denovaGoalManager) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "denova.goal.standard", Version: 3}
}

func (m denovaGoalManager) AfterRun(ctx context.Context, req publicgoal.GoalAfterRunRequest) (publicgoal.GoalAfterRunDecision, error) {
	decision, err := m.GoalManager.AfterRun(modelio.WithTraceSource(ctx, "goal_evaluation"), req)
	if err != nil || decision.Verdict != publicgoal.GoalVerdictContinue {
		return decision, err
	}
	data, err := DecodeTurnHostData(req.Input)
	if err != nil {
		return decision, fmt.Errorf("prepare Denova Goal continuation: %w", err)
	}
	msg := strings.TrimSpace(decision.Input.Text)
	if msg == "" {
		return decision, errors.New("prepare Denova Goal continuation: message is empty")
	}
	next, err := TurnInput(TurnNext, agentchat.ChatRequest{
		Message: msg, Locale: data.Caller.Locale, InputVisibility: agentrun.InputModelOnly,
	}, agentrun.Options{
		AutomationTaskID: data.AutomationID, TurnID: data.TurnID, MaintenanceTask: data.MaintenanceTask,
		Mode: data.Mode, WriteMode: data.WriteMode, WriteScope: data.WriteScope, RestoreData: data.RestoreData,
	})
	if err != nil {
		return decision, fmt.Errorf("prepare Denova Goal continuation input: %w", err)
	}
	next.IdempotencyKey = ""
	decision.Input = next
	return decision, nil
}

// NewToolEffectApplier adapts Denova's product mutation host to Agent's canonical effect API.
func NewToolEffectApplier(applier agenttoolruntime.ToolMutationApplier, options agentrun.Options, observe func(agentcanonical.EffectRequest, agenttool.Mutation)) (agentcanonical.EffectApplier, error) {
	if applier == nil {
		return nil, errors.New("Denova Tool mutation applier is required")
	}
	options = options.Normalize(options.Workspace)
	binding, err := agentrun.RuntimeBindingForOptions(options)
	if err != nil {
		return nil, fmt.Errorf("resolve Denova Tool effect binding: %w", err)
	}
	key, err := binding.AgentSessionKey()
	if err != nil {
		return nil, err
	}
	// Product identity is stable when DataRoot moves; runtime paths and observers stay out.
	id := agentschema.CapabilityIdentity{Kind: "denova.tool_effects", Version: 1, ConfigHash: fmt.Sprintf("%x", sha256.Sum256([]byte(key.Namespace+"\x00"+key.ID)))}
	origin := agenttoolruntime.ToolMutationOrigin{
		AgentKind: options.AgentKind, ProjectID: options.ProjectID, TaskID: options.TaskID, AutomationTaskID: options.AutomationTaskID,
		SessionID: options.SessionID, ReviewThreadID: options.ReviewThreadID, StoryID: options.StoryID, BranchID: options.BranchID,
		TurnID: options.TurnID, MaintenanceTask: options.MaintenanceTask, Workspace: options.Workspace, Mode: options.Mode,
	}
	return agentcanonical.EffectApplierFuncs{CapabilityIdentity: id, ApplyEffectsFn: func(ctx context.Context, reqs []agentcanonical.EffectRequest) ([]agentcanonical.EffectResult, error) {
		results := make([]agentcanonical.EffectResult, len(reqs))
		for i, req := range reqs {
			results[i] = agentcanonical.EffectResult{ID: req.ID}
			res := &results[i]
			if err := ctx.Err(); err != nil {
				res.Error = err.Error()
			} else if mut, err := agenttoolruntime.DecodeAgentToolMutationEffect(req.Effect); err != nil {
				res.Error = err.Error()
			} else {
				mut.Workspace = cmp.Or(strings.TrimSpace(mut.Workspace), options.Workspace)
				callID := firstTrimmed(mut.ToolCallID, req.CallID)
				if err := applier(ctx, agenttoolruntime.CommittedToolMutation{
					EffectID: agentrun.HostEffectID(req.ID), Binding: binding,
					RuntimeOperation: agentrun.OperationID(req.Identity.RunID), RuntimeCycle: req.Identity.Cycle,
					ToolCallID: callID, Origin: origin, Mutation: mut,
				}); err != nil {
					res.Error = fmt.Sprintf("apply Denova Tool mutation: %v", err)
					slog.ErrorContext(ctx, "failed to admit committed Agent Tool mutation",
						"project_id", options.ProjectID, "run_id", req.Identity.RunID,
						"tool_call_id", callID, "effect_id", req.ID, "target", mut.Target, "error", err)
				} else {
					res.Revision = req.ID
					if observe != nil {
						observe(req, mut)
					}
				}
			}
		}
		return results, nil
	}}, nil
}

// NewPermissionPolicy adapts Denova's shell/network classifier to the public PermissionPolicy.
func NewPermissionPolicy(cfg PermissionConfig) (agentpermission.PermissionPolicy, error) {
	cfg.Mode, cfg.GOOS = config.NormalizeAgentApprovalMode(cfg.Mode), cmp.Or(cfg.GOOS, runtime.GOOS)
	cfg.AgentKind, cfg.ProjectID, cfg.Workspace = strings.TrimSpace(cfg.AgentKind), strings.TrimSpace(cfg.ProjectID), strings.TrimSpace(cfg.Workspace)
	cfg.Rules = config.NormalizeAgentApprovalRules(cfg.Rules)
	if err := config.ValidateAgentApprovalRules(cfg.Rules); err != nil {
		return nil, fmt.Errorf("validate Denova Agent approval rules: %w", err)
	}
	if cfg.clock == nil {
		cfg.clock = time.Now
	}
	return &denovaPermissionPolicy{cfg, &permissionRuleState{rules: slices.Clone(cfg.Rules)}}, nil
}

func BindPermissionRuleStore(policy agentpermission.PermissionPolicy, load func(context.Context) ([]config.AgentApprovalRule, error), persist func(context.Context, config.AgentApprovalRule) error) agentpermission.PermissionPolicy {
	denova, ok := policy.(*denovaPermissionPolicy)
	if !ok || denova == nil {
		return policy
	}
	cloned := *denova
	cloned.cfg.LoadRules, cloned.cfg.PersistRule = load, persist
	return &cloned
}

func (p *denovaPermissionPolicy) Identity() agentschema.CapabilityIdentity {
	encoded, _ := json.Marshal([]any{
		p.cfg.Mode, p.cfg.AgentKind, p.cfg.ProjectID, p.cfg.Workspace, p.cfg.GOOS, p.cfg.NonInteractive,
		fmt.Sprintf("%s.v%d", config.AgentApprovalMatcherShell, config.AgentApprovalRuleMatcherVersion),
		fmt.Sprintf("%s.v%d", config.AgentApprovalMatcherFilesystem, config.AgentApprovalRuleMatcherVersion),
	})
	return agentschema.CapabilityIdentity{Kind: "denova.permission", Version: 3, ConfigHash: fmt.Sprintf("%x", sha256.Sum256(encoded))}
}

func (p *denovaPermissionPolicy) Evaluate(ctx context.Context, req agentpermission.PermissionRequest) (agentpermission.PermissionDecision, error) {
	dec, err := p.evaluateChecked(ctx, req)
	if err != nil {
		return agentpermission.PermissionDecision{}, err
	}
	kind := agentpermission.PermissionBlock
	switch dec.Action {
	case toolapproval.ActionAllow:
		kind = agentpermission.PermissionAllow
	case toolapproval.ActionPrompt:
		if !p.cfg.NonInteractive {
			kind = agentpermission.PermissionAsk
		}
	case toolapproval.ActionDeny:
	default:
		return agentpermission.PermissionDecision{}, fmt.Errorf("unsupported Denova approval action %q", dec.Action)
	}
	details := agentpermission.PermissionDetails{Mode: string(p.cfg.Mode), Command: dec.Command, Cwd: dec.Cwd, Risk: string(dec.Risk), RuleID: dec.RuleID}
	if dec.Details != "" || dec.Command == "" {
		details.Details = strings.TrimSpace(strings.ToValidUTF8(cmp.Or(dec.Details, string(req.Arguments)), "\uFFFD"))
	}
	if dec.Remember != nil && kind == agentpermission.PermissionAsk {
		details.CanRemember, details.RuleMatcherVersion = true, dec.Remember.MatcherVersion
		details.RuleMatchKey, details.RuleDisplayPattern = dec.Remember.MatchKey, dec.Remember.DisplayPattern
	}
	rawReason := strings.TrimSpace(dec.Reason)
	reason := agentinteraction.LocalizedText{Chinese: rawReason, English: rawReason}
	if p.cfg.NonInteractive && dec.Action == toolapproval.ActionPrompt {
		reason = agentinteraction.LocalizedText{
			Chinese: "子 Agent 不能请求用户授权；请将受阻原因返回给父 Agent。",
			English: "Delegated Agents cannot request user approval; return the blocker to the parent Agent.",
		}
	} else if left, right, ok := strings.Cut(rawReason, " / "); ok && strings.TrimSpace(left) != "" && strings.TrimSpace(right) != "" {
		reason = agentinteraction.LocalizedText{Chinese: strings.TrimSpace(left), English: strings.TrimSpace(right)}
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
		dec, err := p.evaluateChecked(ctx, req.Request)
		if err != nil {
			return agentpermission.PermissionResolvedDecision{}, err
		}
		switch {
		case dec.Action == toolapproval.ActionAllow:
			return agentpermission.PermissionResolvedDecision{Allowed: true, Remembered: true}, nil
		case dec.Action != toolapproval.ActionPrompt || dec.Remember == nil:
			return agentpermission.PermissionResolvedDecision{}, errors.New("Denova approval does not permit a remembered workspace rule")
		case p.cfg.PersistRule == nil:
			return agentpermission.PermissionResolvedDecision{}, errors.New("Denova Permission remember requires a rule store")
		}
		rule, err := toolapproval.NewWorkspaceRule(
			p.cfg.ProjectID, p.cfg.Workspace, *dec.Remember, toolapproval.ArgumentsHash(string(req.Request.Arguments)),
			firstTrimmed(dec.Command, dec.Details, string(req.Request.Arguments)), dec.Cwd, dec.RuleID, p.cfg.clock(),
		)
		if err == nil {
			err = p.rules.checkOrAdd(rule, false)
		}
		if err != nil {
			return agentpermission.PermissionResolvedDecision{}, err
		}
		if err := p.cfg.PersistRule(ctx, rule); err != nil {
			return agentpermission.PermissionResolvedDecision{}, fmt.Errorf("persist Denova Agent approval rule: %w", err)
		}
		return agentpermission.PermissionResolvedDecision{Allowed: true, Remembered: true}, p.rules.checkOrAdd(rule, true)
	default:
		return agentpermission.PermissionResolvedDecision{}, errors.New("invalid Denova Permission resolution")
	}
}

func (p *denovaPermissionPolicy) evaluateChecked(ctx context.Context, req agentpermission.PermissionRequest) (toolapproval.Decision, error) {
	rules, err := p.rulesForEvaluation(ctx)
	if err != nil {
		return toolapproval.Decision{}, err
	}
	if strings.TrimSpace(req.Tool) == "read" {
		var raw map[string]json.RawMessage
		if json.Unmarshal(req.Arguments, &raw) == nil {
			ambiguous := false
			for k := range raw {
				if k != "path" && strings.EqualFold(k, "path") {
					ambiguous = true
					break
				}
			}
			var target string
			if !ambiguous && json.Unmarshal(raw["path"], &target) == nil && strings.HasPrefix(strings.ToLower(strings.TrimSpace(target)), "trajectory://") {
				return toolapproval.Decision{Action: toolapproval.ActionAllow, Risk: toolapproval.RiskLow, RuleID: "trajectory_read", Reason: "Trajectory resources are a redacted read-only evidence projection."}, nil
			}
		}
	}
	attPaths := make([]string, 0, len(req.Attachments))
	for _, a := range req.Attachments {
		if path := firstTrimmed(a.RuntimePath, a.Path); path != "" {
			attPaths = append(attPaths, path)
		}
	}
	dec := toolapproval.Evaluate(toolapproval.Request{
		Mode: p.cfg.Mode, ProjectID: p.cfg.ProjectID, Workspace: p.cfg.Workspace,
		ToolName: req.Tool, Arguments: string(req.Arguments), Descriptor: req.Descriptor,
		GOOS: p.cfg.GOOS, Rules: rules, AttachmentPaths: attPaths,
	})
	return dec, dec.Validate()
}

func (p *denovaPermissionPolicy) rulesForEvaluation(ctx context.Context) ([]config.AgentApprovalRule, error) {
	if p.cfg.LoadRules == nil {
		p.rules.mu.RLock()
		defer p.rules.mu.RUnlock()
		return slices.Clone(p.rules.rules), nil
	}
	rules, err := p.cfg.LoadRules(ctx)
	if err != nil {
		return nil, fmt.Errorf("load Denova Agent approval rules: %w", err)
	}
	rules = config.NormalizeAgentApprovalRules(rules)
	if err := config.ValidateAgentApprovalRules(rules); err != nil {
		return nil, fmt.Errorf("validate loaded Denova Agent approval rules: %w", err)
	}
	p.rules.mu.Lock()
	p.rules.rules = slices.Clone(rules)
	p.rules.mu.Unlock()
	return slices.Clone(rules), nil
}

func (s *permissionRuleState) checkOrAdd(rule config.AgentApprovalRule, add bool) error {
	if add {
		s.mu.Lock()
		defer s.mu.Unlock()
	} else {
		s.mu.RLock()
		defer s.mu.RUnlock()
	}
	for _, cur := range s.rules {
		if cur.ID != rule.ID {
			continue
		}
		if cur.Scope != rule.Scope || cur.ProjectID != rule.ProjectID || cur.Workspace != rule.Workspace ||
			cur.ToolName != rule.ToolName || cur.Matcher != rule.Matcher || cur.MatcherVersion != rule.MatcherVersion ||
			cur.MatchKey != rule.MatchKey || cur.DisplayPattern != rule.DisplayPattern {
			return fmt.Errorf("Agent approval rule id %q is already bound to another authorization boundary", rule.ID)
		}
		return nil
	}
	if add {
		s.rules = config.NormalizeAgentApprovalRules(append(s.rules, rule))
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
