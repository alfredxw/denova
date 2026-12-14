// Package toolapproval classifies product tool calls before any durable start
// or host side effect. It is deliberately pure: callers own persistence and UI.
package toolapproval

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"denova/config"

	agenttool "github.com/alfredxw/denova/agent/tool"
	agenttools "github.com/alfredxw/denova/agent/tool/builtin"
)

type Action string
type Risk string

const (
	ActionAllow, ActionPrompt, ActionDeny Action = "allow", "prompt", "deny"
	RiskLow, RiskMedium, RiskHigh, RiskCritical Risk = "low", "medium", "high", "critical"
)

type Request struct {
	Mode            config.AgentApprovalMode
	ProjectID       string
	Workspace       string
	ToolName        string
	Arguments       string
	Descriptor      agenttool.ToolDescriptor
	GOOS            string
	Rules           []config.AgentApprovalRule
	AttachmentPaths []string
}

type RuleProposal struct {
	ToolName       string `json:"tool_name"`
	Matcher        string `json:"matcher"`
	MatcherVersion int    `json:"matcher_version"`
	MatchKey       string `json:"match_key"`
	DisplayPattern string `json:"display_pattern"`
}

type Decision struct {
	Action   Action        `json:"action"`
	Risk     Risk          `json:"risk"`
	RuleID   string        `json:"rule_id"`
	Reason   string        `json:"reason"`
	Command  string        `json:"command,omitempty"`
	Details  string        `json:"details,omitempty"`
	Cwd      string        `json:"cwd,omitempty"`
	Remember *RuleProposal `json:"remember,omitempty"`
}

func (d Decision) Validate() error {
	if d.Action != ActionAllow && d.Action != ActionPrompt && d.Action != ActionDeny {
		return fmt.Errorf("unknown approval action %q", d.Action)
	}
	if strings.TrimSpace(d.RuleID) == "" || strings.TrimSpace(d.Reason) == "" {
		return fmt.Errorf("approval decision requires a rule id and reason")
	}
	return nil
}

func decide(action Action, rule string, risk Risk, reason string) Decision {
	return Decision{Action: action, Risk: risk, RuleID: rule, Reason: reason}
}

func Evaluate(req Request) Decision {
	req.Mode = config.NormalizeAgentApprovalMode(req.Mode)
	req.ToolName, req.Workspace = strings.ToLower(strings.TrimSpace(req.ToolName)), strings.TrimSpace(req.Workspace)
	if req.GOOS == "" {
		req.GOOS = runtime.GOOS
	}
	if req.Descriptor.Source == agenttool.ToolSourceShell || req.ToolName == "bash" || req.ToolName == "pwsh" {
		return evaluateShell(req)
	}
	if d, handled := evaluateFilesystemRead(req); handled {
		return d
	}
	if req.ToolName == "browser" {
		return evaluateBrowser(req)
	}
	isNet := req.Descriptor.Source == agenttool.ToolSourceWeb || req.Descriptor.Source == agenttool.ToolSourceImage
	switch req.Descriptor.MutationScope {
	case agenttool.ToolMutationNone, agenttool.ToolMutationWorkspace, agenttool.ToolMutationSession, agenttool.ToolMutationConfig:
		if isNet && req.Mode == config.AgentApprovalAsk {
			return decide(ActionPrompt, "network_access", RiskMedium, "This tool accesses the network; Ask mode requires approval.")
		}
		return decide(ActionAllow, "structured_tool", RiskLow, "Structured tool call is within its enabled capability.")
	case agenttool.ToolMutationExternal:
		if req.Mode == config.AgentApprovalFullAccess {
			return decide(ActionAllow, "external_full_access", RiskHigh, "Full access allows this non-shell external side effect.")
		}
		if req.Mode == config.AgentApprovalWrite && isNet {
			return decide(ActionAllow, "network_write_mode", RiskMedium, "Write mode allows network reads and downloads.")
		}
		return decide(ActionPrompt, "external_mutation", RiskHigh, "This tool may change state outside the workspace and requires approval.")
	default:
		return decide(ActionPrompt, "unknown_scope", RiskHigh, "The tool has no recognized side-effect scope and requires approval.")
	}
}

var dangerousEnvVars = map[string]bool{
	"BASH_ENV": true, "ENV": true, "BASHOPTS": true, "SHELLOPTS": true, "CDPATH": true, "PATH": true,
	"LD_PRELOAD": true, "LD_LIBRARY_PATH": true, "DYLD_INSERT_LIBRARIES": true, "DYLD_LIBRARY_PATH": true,
	"PROMPT_COMMAND": true, "PS4": true, "GIT_EXTERNAL_DIFF": true, "GIT_SSH": true, "GIT_SSH_COMMAND": true,
	"GIT_ASKPASS": true, "SSH_ASKPASS": true, "PAGER": true, "GIT_PAGER": true, "LESSOPEN": true,
	"PERL5OPT": true, "PYTHONPATH": true, "PYTHONSTARTUP": true, "RUBYOPT": true, "NODE_OPTIONS": true,
}

func evaluateShell(req Request) Decision {
	var in struct {
		Command string            `json:"command"`
		Cwd     string            `json:"cwd,omitempty"`
		Env     map[string]string `json:"env,omitempty"`
	}
	if json.Unmarshal([]byte(req.Arguments), &in) != nil {
		return decide(ActionDeny, "invalid_shell_arguments", RiskHigh, "Shell arguments are not valid structured input.")
	}
	if in.Command, in.Cwd = strings.TrimSpace(in.Command), strings.TrimSpace(in.Cwd); in.Command == "" {
		return decide(ActionDeny, "empty_shell_command", RiskHigh, "Shell command is empty.")
	}
	wrap := func(d Decision) Decision { d.Command, d.Cwd = in.Command, in.Cwd; return d }
	for name := range in.Env {
		if norm := strings.ToUpper(strings.TrimSpace(name)); dangerousEnvVars[norm] || strings.HasPrefix(norm, "BASH_FUNC_") {
			return wrap(decide(ActionDeny, "critical_shell_environment_override", RiskCritical, fmt.Sprintf("Overriding %s is blocked.", norm)))
		}
	}
	if crit := matchCriticalCommand(in.Command, req.ToolName, req.GOOS); crit != nil {
		return wrap(*crit)
	}
	if req.Mode == config.AgentApprovalFullAccess {
		return wrap(decide(ActionAllow, "full_access_non_critical", RiskHigh, "Full access allows this non-critical command."))
	}
	if len(in.Env) != 0 {
		return wrap(decide(ActionPrompt, "shell_environment_override", RiskHigh, "The command overrides process environment variables."))
	}
	ws, err := filepath.Abs(req.Workspace)
	if err != nil || ws == "" {
		return wrap(decide(ActionPrompt, "workspace_unavailable", RiskHigh, "The workspace boundary cannot be verified."))
	}
	var d Decision
	if usesPowerShell(req.ToolName, req.GOOS) {
		d = classifyPowerShellWithAllowedFiles(in.Command, ws, in.Cwd, req.Mode, req.AttachmentPaths)
	} else {
		d = classifyBashWithAllowedFiles(in.Command, ws, in.Cwd, req.Mode, req.AttachmentPaths)
	}
	d = wrap(d)
	if d.Action == ActionPrompt {
		if d.Remember = workspaceRuleProposal(req.ToolName, in.Command, ws, in.Cwd); d.Remember != nil {
			if rule := matchingWorkspaceRule(req, *d.Remember); rule != nil {
				return wrap(decide(ActionAllow, rule.ID, d.Risk, "A user-owned workspace rule allows this command family."))
			}
		}
	}
	return d
}

func usesPowerShell(toolName, goos string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "bash", "sh", "zsh", "ksh", "fish":
		return false
	case "pwsh", "powershell":
		return true
	default:
		return strings.EqualFold(strings.TrimSpace(goos), "windows")
	}
}

func evaluateBrowser(req Request) Decision {
	if req.Mode == config.AgentApprovalFullAccess {
		return decide(ActionAllow, "browser_full_access", RiskHigh, "Full access allows this browser action.")
	}
	var in struct {
		Action, Command, URL string
	}
	if json.Unmarshal([]byte(req.Arguments), &in) != nil {
		return decide(ActionPrompt, "browser_arguments_unknown", RiskHigh, "Browser action could not be classified.")
	}
	nav := func() Decision {
		if req.Mode == config.AgentApprovalAsk {
			return decide(ActionPrompt, "browser_network_access", RiskMedium, "Ask mode requires approval for browser navigation.")
		}
		return decide(ActionAllow, "browser_network_read", RiskMedium, "Write mode allows browser navigation.")
	}
	switch strings.ToLower(strings.TrimSpace(in.Action)) {
	case "close":
		return decide(ActionAllow, "browser_session_cleanup", RiskLow, "Closing the local browser session has no remote side effects.")
	case "open":
		if strings.TrimSpace(in.URL) == "" {
			return decide(ActionAllow, "browser_local_open", RiskLow, "Opening an empty tab does not access the network.")
		}
		return nav()
	case "run":
		switch strings.ToLower(strings.TrimSpace(in.Command)) {
		case "observe", "wait", "screenshot":
			return decide(ActionAllow, "browser_passive_read", RiskLow, "This browser action only reads page state.")
		case "goto":
			return nav()
		case "click", "fill", "type", "press", "select", "evaluate":
			return decide(ActionPrompt, "browser_remote_mutation", RiskHigh, "This browser interaction may change remote state.")
		default:
			return decide(ActionPrompt, "browser_command_unknown", RiskHigh, "Browser command has no safe classification.")
		}
	default:
		return decide(ActionPrompt, "browser_action_unknown", RiskHigh, "Browser action has no safe classification.")
	}
}

func evaluateFilesystemRead(req Request) (Decision, bool) {
	if req.Descriptor.Capability != config.AgentToolFilesystemRead {
		return Decision{}, false
	}
	plan, handled, err := agenttools.PlanFilesystemRead(req.Workspace, req.ToolName, req.Arguments)
	if !handled {
		return Decision{}, false
	}
	if err != nil {
		return decide(ActionAllow, "filesystem_read_validation", RiskLow, "Tool validation remains authoritative."), true
	}
	if len(plan.External) == 0 {
		return decide(ActionAllow, "project_filesystem_read", RiskLow, "Filesystem read is contained by the current Project."), true
	}
	if attachmentReadsAllowed(req.AttachmentPaths, plan.External) {
		return decide(ActionAllow, "attached_file_read", RiskLow, "Every external target is an attached file."), true
	}
	if req.Mode == config.AgentApprovalFullAccess {
		return decide(ActionAllow, "external_filesystem_read_full_access", RiskMedium, "Full Access allows external filesystem reads."), true
	}
	if filesystemReadAllowed(req, plan.External) {
		return decide(ActionAllow, "remembered_filesystem_read", RiskMedium, "A saved rule covers every requested external target."), true
	}
	display := make([]string, len(plan.External))
	for i, g := range plan.External {
		v := strings.TrimSpace(g.Path)
		if g.Recursive {
			v = strings.TrimRight(v, "/\\") + "/**"
		}
		display[i] = v
	}
	pattern := strings.Join(display, "\n")
	d := decide(ActionPrompt, "external_filesystem_read", RiskMedium, "This tool reads local files outside the current Project.")
	d.Details = pattern
	if b, err := json.Marshal(plan.External); err == nil {
		d.Remember = &RuleProposal{
			ToolName: config.AgentApprovalFilesystemReadTool, Matcher: config.AgentApprovalMatcherFilesystem,
			MatcherVersion: config.AgentApprovalRuleMatcherVersion, MatchKey: string(b), DisplayPattern: pattern,
		}
	}
	return d, true
}

func attachmentReadsAllowed(paths []string, requested []agenttools.FilesystemReadGrant) bool {
	if len(paths) == 0 || len(requested) == 0 {
		return false
	}
	return !slices.ContainsFunc(requested, func(target agenttools.FilesystemReadGrant) bool {
		return !slices.ContainsFunc(paths, func(p string) bool {
			c, err := filepath.EvalSymlinks(filepath.Clean(filepath.FromSlash(strings.TrimSpace(p))))
			return err == nil && agenttools.FilesystemReadGrantContains(agenttools.FilesystemReadGrant{Path: c}, target)
		})
	})
}

func filesystemReadAllowed(req Request, requested []agenttools.FilesystemReadGrant) bool {
	covered, ws, pid := make([]bool, len(requested)), canonicalWorkspace(req.Workspace), strings.TrimSpace(req.ProjectID)
	for _, r := range req.Rules {
		var granted []agenttools.FilesystemReadGrant
		if !ruleMatchesScope(r, config.AgentApprovalFilesystemReadTool, config.AgentApprovalMatcherFilesystem, config.AgentApprovalRuleMatcherVersion, pid, ws) || json.Unmarshal([]byte(r.MatchKey), &granted) != nil {
			continue
		}
		for i, t := range requested {
			if !covered[i] && slices.ContainsFunc(granted, func(g agenttools.FilesystemReadGrant) bool { return agenttools.FilesystemReadGrantContains(g, t) }) {
				covered[i] = true
			}
		}
	}
	return !slices.Contains(covered, false)
}

func ArgumentsHash(arguments string) string {
	canonical := []byte(strings.TrimSpace(arguments))
	dec := json.NewDecoder(bytes.NewBufferString(arguments))
	dec.UseNumber()
	var val, trailing any
	if dec.Decode(&val) == nil && dec.Decode(&trailing) == io.EOF {
		if b, err := json.Marshal(val); err == nil {
			canonical = b
		}
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

func NewWorkspaceRule(projectID, workspace string, p RuleProposal, argsHash, input, ctxStr, sourceRuleID string, createdAt time.Time) (config.AgentApprovalRule, error) {
	projectID, workspace, toolName := strings.TrimSpace(projectID), canonicalWorkspace(workspace), strings.ToLower(strings.TrimSpace(p.ToolName))
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%d\x00%s", projectID, workspace, toolName, p.Matcher, p.MatcherVersion, p.MatchKey)))
	rule := config.AgentApprovalRule{
		ID: "approval-" + hex.EncodeToString(sum[:16]), Scope: config.AgentApprovalRuleWorkspace,
		ProjectID: projectID, Workspace: workspace, ToolName: toolName, Matcher: p.Matcher, MatcherVersion: p.MatcherVersion,
		MatchKey: p.MatchKey, DisplayPattern: p.DisplayPattern, ApprovedArgsHash: strings.ToLower(strings.TrimSpace(argsHash)),
		ApprovedInput: strings.TrimSpace(input), ApprovedContext: strings.TrimSpace(ctxStr),
		SourceRuleID: strings.TrimSpace(sourceRuleID), CreatedAt: createdAt.UTC(),
	}
	if err := config.ValidateAgentApprovalRules([]config.AgentApprovalRule{rule}); err != nil {
		return config.AgentApprovalRule{}, fmt.Errorf("build workspace approval rule: %w", err)
	}
	return rule, nil
}

func matchingWorkspaceRule(req Request, p RuleProposal) *config.AgentApprovalRule {
	toolName, ws, pid := strings.ToLower(strings.TrimSpace(p.ToolName)), canonicalWorkspace(req.Workspace), strings.TrimSpace(req.ProjectID)
	for i := range req.Rules {
		if ruleMatchesScope(req.Rules[i], toolName, p.Matcher, p.MatcherVersion, pid, ws) && req.Rules[i].MatchKey == p.MatchKey {
			return &req.Rules[i]
		}
	}
	return nil
}

func ruleMatchesScope(r config.AgentApprovalRule, toolName, matcher string, version int, projectID, workspace string) bool {
	rws := canonicalWorkspace(r.Workspace)
	return r.Scope == config.AgentApprovalRuleWorkspace && r.ToolName == toolName && r.Matcher == matcher &&
		r.MatcherVersion == version && (r.ProjectID == "" || r.ProjectID == projectID) && (rws == "" || rws == workspace)
}

func canonicalWorkspace(ws string) string {
	if ws = strings.TrimSpace(ws); ws == "" {
		return ""
	}
	if abs, err := filepath.Abs(ws); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(ws)
}

// --- Workspace path containment ---

type pathBoundary struct {
	workspace, cwd string
	allowedFiles   map[string]struct{}
}

func newPathBoundaryWithAllowedFiles(workspace, cwd string, allowedFiles []string) (pathBoundary, bool) {
	root, err := filepath.Abs(workspace)
	if err != nil {
		return pathBoundary{}, false
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		return pathBoundary{}, false
	}
	cur := root
	if strings.TrimSpace(cwd) != "" {
		if isForeignAbsolutePath(cwd) {
			return pathBoundary{}, false
		}
		cur = filepath.Join(root, filepath.FromSlash(cwd))
	}
	if cur, err = filepath.Abs(cur); err != nil || !withinRoot(root, cur) {
		return pathBoundary{}, false
	}
	allowed := make(map[string]struct{}, len(allowedFiles))
	for _, v := range allowedFiles {
		if v = strings.TrimSpace(v); v == "" {
			continue
		}
		if c, err := filepath.EvalSymlinks(filepath.Clean(filepath.FromSlash(v))); err == nil {
			if info, err := os.Stat(c); err == nil && !info.IsDir() {
				allowed[filepath.Clean(c)] = struct{}{}
			}
		}
	}
	return pathBoundary{root, cur, allowed}, true
}

func (b pathBoundary) changeDirectory(args []string) (pathBoundary, bool) {
	var ops []string
	ended := false
	for _, a := range args {
		if !ended && a == "--" {
			ended = true
			continue
		}
		if !ended && (a == "-L" || a == "-P") {
			continue
		}
		if !ended && strings.HasPrefix(a, "-") {
			return pathBoundary{}, false
		}
		ops = append(ops, a)
	}
	if len(ops) != 1 || strings.TrimSpace(ops[0]) == "" || ops[0] == "-" || isForeignAbsolutePath(ops[0]) {
		return pathBoundary{}, false
	}
	cand := filepath.FromSlash(ops[0])
	if !filepath.IsAbs(cand) {
		cand = filepath.Join(b.cwd, cand)
	}
	c, err := filepath.EvalSymlinks(cand)
	if err != nil || !withinRoot(b.workspace, c) {
		return pathBoundary{}, false
	}
	if info, err := os.Stat(c); err != nil || !info.IsDir() {
		return pathBoundary{}, false
	}
	return pathBoundary{b.workspace, c, b.allowedFiles}, true
}

func (b pathBoundary) resolveCandidate(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if v == "" || strings.HasPrefix(v, "~") || strings.ContainsAny(v, "*?[\x00\r\n") || isForeignAbsolutePath(v) {
		return "", false
	}
	c := filepath.FromSlash(v)
	if !filepath.IsAbs(c) {
		c = filepath.Join(b.cwd, c)
	}
	abs, err := filepath.Abs(c)
	return abs, err == nil
}

func (b pathBoundary) containsLiteral(v string) bool {
	if v = strings.TrimSpace(v); v == "" || v == "-" {
		return true
	}
	cand, ok := b.resolveCandidate(v)
	if !ok {
		return false
	}
	if !withinRoot(b.workspace, cand) {
		c, err := filepath.EvalSymlinks(cand)
		if err != nil {
			return false
		}
		_, allowed := b.allowedFiles[filepath.Clean(c)]
		return allowed
	}
	for existing := cand; ; {
		if _, err := os.Lstat(existing); err == nil {
			c, err := filepath.EvalSymlinks(existing)
			return err == nil && withinRoot(b.workspace, c)
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return false
		}
		existing = parent
	}
}

func (b pathBoundary) isWorkspaceRoot(v string) bool {
	cand, ok := b.resolveCandidate(v)
	if !ok {
		return false
	}
	if c, err := filepath.EvalSymlinks(cand); err == nil {
		cand = c
	}
	return filepath.Clean(cand) == filepath.Clean(b.workspace)
}

func isForeignAbsolutePath(v string) bool {
	v = strings.TrimSpace(v)
	return strings.HasPrefix(v, "/") && !filepath.IsAbs(filepath.FromSlash(v))
}

func withinRoot(root, cand string) bool {
	rel, err := filepath.Rel(root, cand)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func nonFlagArguments(args []string) []string {
	out, ended := make([]string, 0, len(args)), false
	for _, a := range args {
		if !ended && a == "--" {
			ended = true
			continue
		}
		if !ended && strings.HasPrefix(a, "-") && a != "-" {
			continue
		}
		out = append(out, a)
	}
	return out
}

func allPathsInside(b pathBoundary, paths []string) bool {
	return !slices.ContainsFunc(paths, func(p string) bool { return !b.containsLiteral(p) })
}
