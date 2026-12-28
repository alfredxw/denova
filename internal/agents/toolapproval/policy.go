// Package toolapproval classifies product tool calls before any durable start
// or host side effect. It is deliberately pure: callers own persistence and UI.
package toolapproval

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"

	"denova/config"

	agenttool "github.com/alfredxw/denova/agent/tool"
	agenttools "github.com/alfredxw/denova/agent/tool/builtin"
	"mvdan.cc/sh/v3/syntax"
)

type (
	Action string
	Risk   string
)

const (
	ActionAllow, ActionPrompt, ActionDeny       Action = "allow", "prompt", "deny"
	RiskLow, RiskMedium, RiskHigh, RiskCritical Risk   = "low", "medium", "high", "critical"
)

type (
	Request struct {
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
	RuleProposal struct {
		ToolName       string `json:"tool_name"`
		Matcher        string `json:"matcher"`
		MatcherVersion int    `json:"matcher_version"`
		MatchKey       string `json:"match_key"`
		DisplayPattern string `json:"display_pattern"`
	}
	Decision struct {
		Action   Action        `json:"action"`
		Risk     Risk          `json:"risk"`
		RuleID   string        `json:"rule_id"`
		Reason   string        `json:"reason"`
		Command  string        `json:"command,omitempty"`
		Details  string        `json:"details,omitempty"`
		Cwd      string        `json:"cwd,omitempty"`
		Remember *RuleProposal `json:"remember,omitempty"`
	}
	pathBoundary struct {
		workspace, cwd string
		allowedFiles   map[string]bool
	}
	commandClass   uint8
	bashStaticCall struct {
		words    []string
		boundary pathBoundary
	}
	bashStaticFlow     struct{ guaranteedSuccess, changesState bool }
	bashStaticAnalyzer struct {
		boundary  pathBoundary
		variables map[string]string
		calls     []bashStaticCall
	}
)

const (
	commandUnknown commandClass = iota
	commandRead
	commandWrite
	commandNetworkRead
)

var dangerousEnvVars = strings.Fields(
	"BASH_ENV ENV BASHOPTS SHELLOPTS CDPATH PATH LD_PRELOAD LD_LIBRARY_PATH DYLD_INSERT_LIBRARIES DYLD_LIBRARY_PATH " +
		"PROMPT_COMMAND PS4 GIT_EXTERNAL_DIFF GIT_SSH GIT_SSH_COMMAND GIT_ASKPASS SSH_ASKPASS PAGER GIT_PAGER LESSOPEN " +
		"PERL5OPT PYTHONPATH PYTHONSTARTUP RUBYOPT NODE_OPTIONS",
)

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
	req.Mode, req.GOOS = config.NormalizeAgentApprovalMode(req.Mode), cmp.Or(req.GOOS, runtime.GOOS)
	req.ToolName, req.Workspace = strings.ToLower(strings.TrimSpace(req.ToolName)), strings.TrimSpace(req.Workspace)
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

func evaluateShell(req Request) (d Decision) {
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
	defer func() { d.Command, d.Cwd = in.Command, in.Cwd }()
	for name := range in.Env {
		if norm := strings.ToUpper(strings.TrimSpace(name)); slices.Contains(dangerousEnvVars, norm) || strings.HasPrefix(norm, "BASH_FUNC_") {
			return decide(ActionDeny, "critical_shell_environment_override", RiskCritical, fmt.Sprintf("Overriding %s is blocked.", norm))
		}
	}
	if crit := matchCriticalCommand(in.Command, req.ToolName, req.GOOS); crit != nil {
		return *crit
	}
	if req.Mode == config.AgentApprovalFullAccess {
		return decide(ActionAllow, "full_access_non_critical", RiskHigh, "Full access allows this non-critical command.")
	}
	if len(in.Env) != 0 {
		return decide(ActionPrompt, "shell_environment_override", RiskHigh, "The command overrides process environment variables.")
	}
	ws, err := filepath.Abs(req.Workspace)
	if err != nil || ws == "" {
		return decide(ActionPrompt, "workspace_unavailable", RiskHigh, "The workspace boundary cannot be verified.")
	}
	d = classifyShellCommand(req.ToolName, req.GOOS, in.Command, ws, in.Cwd, req.Mode, req.AttachmentPaths)
	if d.Action == ActionPrompt {
		if d.Remember = workspaceRuleProposal(req.ToolName, in.Command, ws, in.Cwd); d.Remember != nil {
			if rule := matchingWorkspaceRule(req, *d.Remember); rule != nil {
				return decide(ActionAllow, rule.ID, d.Risk, "A user-owned workspace rule allows this command family.")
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
	var in struct{ Action, Command, URL string }
	if json.Unmarshal([]byte(req.Arguments), &in) != nil {
		return decide(ActionPrompt, "browser_arguments_unknown", RiskHigh, "Browser action could not be classified.")
	}
	action, cmd := strings.ToLower(strings.TrimSpace(in.Action)), strings.ToLower(strings.TrimSpace(in.Command))
	switch {
	case action == "close":
		return decide(ActionAllow, "browser_session_cleanup", RiskLow, "Closing the local browser session has no remote side effects.")
	case action == "open" && strings.TrimSpace(in.URL) == "":
		return decide(ActionAllow, "browser_local_open", RiskLow, "Opening an empty tab does not access the network.")
	case action == "run" && oneOf(cmd, "observe", "wait", "screenshot"):
		return decide(ActionAllow, "browser_passive_read", RiskLow, "This browser action only reads page state.")
	case action == "open" || (action == "run" && cmd == "goto"):
		if req.Mode == config.AgentApprovalAsk {
			return decide(ActionPrompt, "browser_network_access", RiskMedium, "Ask mode requires approval for browser navigation.")
		}
		return decide(ActionAllow, "browser_network_read", RiskMedium, "Write mode allows browser navigation.")
	case action == "run" && oneOf(cmd, "click", "fill", "type", "press", "select", "evaluate"):
		return decide(ActionPrompt, "browser_remote_mutation", RiskHigh, "This browser interaction may change remote state.")
	case action == "run":
		return decide(ActionPrompt, "browser_command_unknown", RiskHigh, "Browser command has no safe classification.")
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
	switch {
	case err != nil:
		return decide(ActionDeny, "invalid_filesystem_read_arguments", RiskHigh, "Filesystem read arguments or workspace boundary could not be verified."), true
	case len(plan.External) == 0:
		return decide(ActionAllow, "project_filesystem_read", RiskLow, "Filesystem read is contained by the current Project."), true
	case len(req.AttachmentPaths) > 0 && !slices.ContainsFunc(plan.External, func(target agenttools.FilesystemReadGrant) bool {
		return !slices.ContainsFunc(req.AttachmentPaths, func(p string) bool {
			c, ok := evalSymlinksClean(p)
			return ok && agenttools.FilesystemReadGrantContains(agenttools.FilesystemReadGrant{Path: c}, target)
		})
	}):
		return decide(ActionAllow, "attached_file_read", RiskLow, "Every external target is an attached file."), true
	case req.Mode == config.AgentApprovalFullAccess:
		return decide(ActionAllow, "external_filesystem_read_full_access", RiskMedium, "Full Access allows external filesystem reads."), true
	case filesystemReadAllowed(req, plan.External):
		return decide(ActionAllow, "remembered_filesystem_read", RiskMedium, "A saved rule covers every requested external target."), true
	}
	display := make([]string, len(plan.External))
	for i, g := range plan.External {
		if display[i] = strings.TrimSpace(g.Path); g.Recursive {
			display[i] = strings.TrimRight(display[i], "/\\") + "/**"
		}
	}
	pattern, d := strings.Join(display, "\n"), decide(ActionPrompt, "external_filesystem_read", RiskMedium, "This tool reads local files outside the current Project.")
	d.Details = pattern
	if b, err := json.Marshal(plan.External); err == nil {
		d.Remember = &RuleProposal{config.AgentApprovalFilesystemReadTool, config.AgentApprovalMatcherFilesystem, config.AgentApprovalRuleMatcherVersion, string(b), pattern}
	}
	return d, true
}

func filesystemReadAllowed(req Request, requested []agenttools.FilesystemReadGrant) bool {
	ws, pid := canonicalWorkspace(req.Workspace), strings.TrimSpace(req.ProjectID)
	var granted []agenttools.FilesystemReadGrant
	for _, r := range req.Rules {
		var ruleGrants []agenttools.FilesystemReadGrant
		if ruleMatchesScope(r, config.AgentApprovalFilesystemReadTool, config.AgentApprovalMatcherFilesystem, config.AgentApprovalRuleMatcherVersion, pid, ws) && json.Unmarshal([]byte(r.MatchKey), &ruleGrants) == nil {
			granted = append(granted, ruleGrants...)
		}
	}
	return !slices.ContainsFunc(requested, func(t agenttools.FilesystemReadGrant) bool {
		return !slices.ContainsFunc(granted, func(g agenttools.FilesystemReadGrant) bool { return agenttools.FilesystemReadGrantContains(g, t) })
	})
}

func ArgumentsHash(arguments string) string {
	canonical, dec := []byte(strings.TrimSpace(arguments)), json.NewDecoder(bytes.NewBufferString(arguments))
	dec.UseNumber()
	var val, trailing any
	if dec.Decode(&val) == nil && dec.Decode(&trailing) == io.EOF {
		if b, err := json.Marshal(val); err == nil {
			canonical = b
		}
	}
	return fmt.Sprintf("%x", sha256.Sum256(canonical))
}

func NewWorkspaceRule(projectID, workspace string, p RuleProposal, argsHash, input, ctxStr, sourceRuleID string, createdAt time.Time) (config.AgentApprovalRule, error) {
	projectID, workspace, toolName := strings.TrimSpace(projectID), canonicalWorkspace(workspace), strings.ToLower(strings.TrimSpace(p.ToolName))
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%d\x00%s", projectID, workspace, toolName, p.Matcher, p.MatcherVersion, p.MatchKey)))
	rule := config.AgentApprovalRule{
		ID: fmt.Sprintf("approval-%x", sum[:16]), Scope: config.AgentApprovalRuleWorkspace,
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

func evalSymlinksClean(p string) (string, bool) {
	if p = strings.TrimSpace(p); p == "" {
		return "", false
	}
	c, err := filepath.EvalSymlinks(filepath.Clean(filepath.FromSlash(p)))
	return filepath.Clean(c), err == nil
}

func newPathBoundary(workspace, cwd string, allowedFiles []string) (pathBoundary, bool) {
	root, err := filepath.Abs(workspace)
	if err == nil {
		root, err = filepath.EvalSymlinks(root)
	}
	if err != nil {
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
	allowed := make(map[string]bool, len(allowedFiles))
	for _, v := range allowedFiles {
		if c, ok := evalSymlinksClean(v); ok {
			if info, err := os.Stat(c); err == nil && !info.IsDir() {
				allowed[c] = true
			}
		}
	}
	return pathBoundary{root, cur, allowed}, true
}

func (b pathBoundary) joinCwd(v string) string {
	c := filepath.FromSlash(v)
	if filepath.IsAbs(c) {
		return c
	}
	return filepath.Join(b.cwd, c)
}

func (b pathBoundary) changeDirectory(args []string) (pathBoundary, bool) {
	ops, ok := scanFlags(args, false, func(a string, _ *int) bool { return a == "-L" || a == "-P" })
	if !ok || len(ops) != 1 || strings.TrimSpace(ops[0]) == "" || ops[0] == "-" || isForeignAbsolutePath(ops[0]) {
		return pathBoundary{}, false
	}
	if c, err := filepath.EvalSymlinks(b.joinCwd(ops[0])); err == nil && withinRoot(b.workspace, c) {
		if info, err := os.Stat(c); err == nil && info.IsDir() {
			return pathBoundary{b.workspace, c, b.allowedFiles}, true
		}
	}
	return pathBoundary{}, false
}

func (b pathBoundary) resolveCandidate(v string) (string, bool) {
	if v = strings.TrimSpace(v); v == "" || strings.HasPrefix(v, "~") || strings.ContainsAny(v, "*?[\x00\r\n") || isForeignAbsolutePath(v) {
		return "", false
	}
	abs, err := filepath.Abs(b.joinCwd(v))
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
		c, ok := evalSymlinksClean(cand)
		return ok && b.allowedFiles[c]
	}
	for existing := cand; ; existing = filepath.Dir(existing) {
		if _, err := os.Lstat(existing); err == nil {
			c, err := filepath.EvalSymlinks(existing)
			return err == nil && withinRoot(b.workspace, c)
		}
		if filepath.Dir(existing) == existing {
			return false
		}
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

func scanFlags(args []string, stopAtFirstOp bool, onFlag func(arg string, i *int) bool) ([]string, bool) {
	var ops []string
	ended := false
	for i := 0; i < len(args); i++ {
		if a := args[i]; !ended && a == "--" {
			ended = true
		} else if !ended && strings.HasPrefix(a, "-") && a != "-" {
			if onFlag != nil && !onFlag(a, &i) {
				return nil, false
			}
		} else if stopAtFirstOp {
			return args[i:], true
		} else {
			ops = append(ops, a)
		}
	}
	return ops, true
}

func nonFlagArguments(args []string) []string {
	ops, _ := scanFlags(args, false, nil)
	return ops
}

func allPathsInside(b pathBoundary, paths []string) bool {
	return !slices.ContainsFunc(paths, func(p string) bool { return !b.containsLiteral(p) })
}

func parseBash(command string) (*syntax.File, error) {
	return syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
}

func parseStaticShellCalls(isPS bool, command string, boundary pathBoundary) (calls []bashStaticCall, changed bool, errRule, errReason string) {
	if isPS {
		if strings.ContainsAny(command, "$`{}()><") || strings.Contains(command, "&&") || strings.Contains(command, "||") {
			return nil, false, "pwsh_dynamic_syntax", "PowerShell command uses dynamic expressions or redirects."
		}
		for _, seg := range strings.Split(command, "|") {
			words, ok := splitSimplePowerShellWords(seg)
			if !ok || len(words) == 0 {
				return nil, false, "pwsh_parse_failed", "PowerShell command could not be parsed reliably."
			}
			calls = append(calls, bashStaticCall{words, boundary})
		}
		return calls, false, "", ""
	}
	file, err := parseBash(command)
	if err != nil {
		return nil, false, "bash_parse_failed", "Bash command could not be parsed reliably."
	}
	a := bashStaticAnalyzer{boundary: boundary, variables: map[string]string{}}
	for _, stmt := range file.Stmts {
		flow, ok := a.analyzeStmt(stmt, false)
		if !ok {
			return nil, false, "bash_dynamic_syntax", "Command uses redirects, substitutions, or dynamic syntax."
		}
		changed = changed || flow.changesState
	}
	if len(a.calls) == 0 {
		return nil, false, "bash_dynamic_syntax", "Command uses redirects, substitutions, or dynamic syntax."
	}
	return a.calls, changed, "", ""
}

func classifyShellCommand(toolName, goos, command, workspace, cwd string, mode config.AgentApprovalMode, allowedFiles []string) Decision {
	boundary, ok := newPathBoundary(workspace, cwd, allowedFiles)
	if !ok {
		return decide(ActionPrompt, "invalid_workspace_boundary", RiskHigh, "Command working directory cannot be verified.")
	}
	isPS := usesPowerShell(toolName, goos)
	shell, classify := "bash", classifyLiteralCommand
	if isPS {
		shell, classify = "pwsh", classifyPowerShellCall
	}
	calls, _, errRule, errReason := parseStaticShellCalls(isPS, command, boundary)
	if errRule != "" {
		return decide(ActionPrompt, errRule, RiskHigh, errReason)
	}
	highest := commandRead
	for _, call := range calls {
		c := classify(call.words, call.boundary, mode)
		if c == commandUnknown {
			return decide(ActionPrompt, shell+"_unlisted_command", RiskHigh, "Command is not in this mode's automatic allowlist.")
		}
		highest = max(highest, c)
	}
	switch highest {
	case commandRead:
		return decide(ActionAllow, shell+"_safe_read", RiskLow, "Command contains only allowlisted workspace reads.")
	case commandNetworkRead:
		return decide(ActionAllow, shell+"_network_read", RiskMedium, "Write mode allows this network read command.")
	default:
		return decide(ActionAllow, shell+"_workspace_write", RiskMedium, "Write mode allows this workspace command.")
	}
}

func (a *bashStaticAnalyzer) analyzeStmt(stmt *syntax.Stmt, inPipe bool) (bashStaticFlow, bool) {
	if stmt == nil || stmt.Background || stmt.Coprocess || stmt.Disown || stmt.Negated || len(stmt.Redirs) != 0 {
		return bashStaticFlow{}, false
	}
	switch cmd := stmt.Cmd.(type) {
	case *syntax.CallExpr:
		return a.analyzeCall(cmd, inPipe)
	case *syntax.BinaryCmd:
		switch cmd.Op {
		case syntax.AndStmt:
			if l, ok := a.analyzeStmt(cmd.X, inPipe); ok {
				if r, ok := a.analyzeStmt(cmd.Y, inPipe); ok && (l.guaranteedSuccess || !r.changesState) {
					return bashStaticFlow{l.guaranteedSuccess && r.guaranteedSuccess, l.changesState || r.changesState}, true
				}
			}
		case syntax.OrStmt, syntax.Pipe, syntax.PipeAll:
			pipe := cmd.Op != syntax.OrStmt
			l, r := bashStaticAnalyzer{boundary: a.boundary, variables: maps.Clone(a.variables)}, bashStaticAnalyzer{boundary: a.boundary, variables: maps.Clone(a.variables)}
			lf, lok := l.analyzeStmt(cmd.X, pipe)
			rf, rok := r.analyzeStmt(cmd.Y, pipe)
			if lok && rok && !lf.changesState && !rf.changesState {
				a.calls = append(append(a.calls, l.calls...), r.calls...)
				return bashStaticFlow{guaranteedSuccess: !pipe && (lf.guaranteedSuccess || rf.guaranteedSuccess)}, true
			}
		}
	}
	return bashStaticFlow{}, false
}

func (a *bashStaticAnalyzer) analyzeCall(call *syntax.CallExpr, inPipe bool) (bashStaticFlow, bool) {
	if call == nil {
		return bashStaticFlow{}, false
	}
	if len(call.Args) == 0 {
		if inPipe || len(call.Assigns) == 0 {
			return bashStaticFlow{}, false
		}
		for _, as := range call.Assigns {
			if as == nil || as.Append || as.Naked || as.Name == nil || as.Index != nil || as.Array != nil || !safeLocalVarName(as.Name.Value) {
				return bashStaticFlow{}, false
			}
			val, ok := "", true
			if as.Value != nil {
				val, ok = resolveBashWord(as.Value, a.variables, false, true)
			}
			if !ok {
				return bashStaticFlow{}, false
			}
			a.variables[as.Name.Value] = val
		}
		return bashStaticFlow{true, true}, true
	}
	if len(call.Assigns) != 0 {
		return bashStaticFlow{}, false
	}
	words, ok := resolveBashWords(call.Args, a.variables, false)
	if !ok || strings.TrimSpace(words[0]) == "" {
		return bashStaticFlow{}, false
	}
	a.calls = append(a.calls, bashStaticCall{words, a.boundary})
	name := strings.ToLower(words[0])
	if name == "cd" {
		next, ok := a.boundary.changeDirectory(words[1:])
		if inPipe || !ok {
			return bashStaticFlow{}, false
		}
		a.boundary = next
		return bashStaticFlow{true, true}, true
	}
	return bashStaticFlow{guaranteedSuccess: oneOf(name, ":", "true", "echo", "printf", "pwd")}, true
}

func resolveBashWords(args []*syntax.Word, vars map[string]string, allowGlob bool) ([]string, bool) {
	words := make([]string, 0, len(args))
	for _, w := range args {
		v, ok := resolveBashWord(w, vars, allowGlob, false)
		if !ok {
			return nil, false
		}
		words = append(words, v)
	}
	return words, true
}

func resolveBashWord(word *syntax.Word, vars map[string]string, allowGlob, assignment bool) (string, bool) {
	if word == nil {
		return "", false
	}
	var out strings.Builder
	var walk func([]syntax.WordPart, bool) bool
	walk = func(parts []syntax.WordPart, quoted bool) bool {
		for _, p := range parts {
			switch v := p.(type) {
			case *syntax.Lit:
				if !quoted && !assignment && !allowGlob && strings.ContainsAny(v.Value, "*?[]{}") {
					return false
				}
				out.WriteString(v.Value)
			case *syntax.SglQuoted:
				if v.Dollar {
					return false
				}
				out.WriteString(v.Value)
			case *syntax.DblQuoted:
				if v.Dollar || !walk(v.Parts, true) {
					return false
				}
			case *syntax.ParamExp:
				if vars == nil || (!quoted && !assignment) || v.Param == nil || v.Flags != nil || v.NestedParam != nil || v.Index != nil ||
					len(v.Modifiers) != 0 || v.Slice != nil || v.Repl != nil || v.Names != 0 || v.Exp != nil || v.Excl || v.Length || v.Width || v.IsSet {
					return false
				}
				resolved, ok := vars[v.Param.Value]
				if !ok {
					return false
				}
				out.WriteString(resolved)
			default:
				return false
			}
		}
		return true
	}
	ok := walk(word.Parts, assignment)
	return out.String(), ok
}

func safeLocalVarName(name string) bool {
	return name != "" && name[0] >= 'a' && name[0] <= 'z' &&
		strings.IndexFunc(name[1:], func(r rune) bool { return r != '_' && (r < 'a' || r > 'z') && (r < '0' || r > '9') }) == -1
}

func splitSimplePowerShellWords(input string) ([]string, bool) {
	var words []string
	var cur strings.Builder
	var quote rune
	flush := func() {
		if cur.Len() > 0 {
			words = append(words, cur.String())
			cur.Reset()
		}
	}
	for _, ch := range strings.TrimSpace(input) {
		switch {
		case ch == '`' || (quote == 0 && (ch == ';' || ch == '&')):
			return nil, false
		case quote != 0 && ch == quote:
			quote = 0
		case quote != 0:
			cur.WriteRune(ch)
		case ch == '\'' || ch == '"':
			quote = ch
		case unicode.IsSpace(ch):
			flush()
		default:
			cur.WriteRune(ch)
		}
	}
	if quote != 0 {
		return nil, false
	}
	flush()
	return words, true
}

func workspaceRuleProposal(toolName, command, workspace, cwd string) *RuleProposal {
	boundary, ok := newPathBoundary(workspace, cwd, nil)
	if !ok {
		return nil
	}
	isPS := strings.EqualFold(strings.TrimSpace(toolName), "pwsh")
	if isPS && strings.Contains(command, "|") {
		return nil
	}
	calls, changed, errRule, _ := parseStaticShellCalls(isPS, command, boundary)
	if errRule != "" || changed || len(calls) != 1 {
		return nil
	}
	words, classify := calls[0].words, classifyLiteralCommand
	if isPS {
		classify = classifyPowerShellCall
	}
	if class := classify(words, boundary, config.AgentApprovalWrite); class != commandWrite && class != commandNetworkRead && !rememberableGitPush(words) {
		return nil
	}
	id, pat := reusableCommandIdentity(words)
	b, err := json.Marshal(id)
	if len(id) == 0 || pat == "" || err != nil {
		return nil
	}
	return &RuleProposal{strings.ToLower(strings.TrimSpace(toolName)), config.AgentApprovalMatcherShell, config.AgentApprovalRuleMatcherVersion, string(b), pat}
}

func reusableCommandIdentity(words []string) ([]string, string) {
	if len(words) == 0 {
		return nil, ""
	}
	name, args := strings.ToLower(strings.TrimSpace(words[0])), words[1:]
	if oneOf(name, "mkdir", "touch", "cp", "mv", "rm", "rmdir", "tee", "new-item", "set-content", "add-content", "copy-item", "move-item", "remove-item") {
		return []string{name}, name + " ..."
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return nil, ""
	}
	verb, id := strings.ToLower(args[0]), []string(nil)
	switch name {
	case "go", "cargo":
		id = []string{name, verb}
		if name == "go" && verb == "mod" && len(args) > 1 {
			if strings.HasPrefix(args[1], "-") {
				return nil, ""
			}
			id = append(id, strings.ToLower(args[1]))
		}
	case "git":
		if verb == "add" || verb == "commit" {
			id = []string{name, verb}
		} else if verb == "push" && rememberableGitPush(words) {
			remote := "<default>"
			if i := slices.IndexFunc(args[1:], func(a string) bool { return !strings.HasPrefix(a, "-") }); i >= 0 {
				remote = args[1+i]
			}
			if remote == "<default>" {
				return []string{name, verb, remote}, "git push ..."
			}
			id = []string{name, verb, remote}
		}
	case "npx", "bunx":
		id = []string{name, args[0]}
	case "npm", "pnpm", "yarn", "bun":
		id = []string{name, verb}
		if oneOf(verb, "run", "run-script", "exec", "dlx", "x") {
			if len(args) < 2 || strings.HasPrefix(args[1], "-") {
				return nil, ""
			}
			id = append(id, args[1])
		}
	}
	if len(id) == 0 {
		return nil, ""
	}
	return id, strings.Join(id, " ") + " ..."
}

func rememberableGitPush(words []string) bool {
	if len(words) < 2 || !strings.EqualFold(words[0], "git") || !strings.EqualFold(words[1], "push") {
		return false
	}
	var pos []string
	for _, a := range words[2:] {
		if strings.HasPrefix(a, "-") {
			if a != "-u" && !strings.EqualFold(a, "--set-upstream") {
				return false
			}
		} else {
			pos = append(pos, a)
		}
	}
	return (len(pos) == 0 || !strings.HasPrefix(strings.ToLower(pos[0]), "ext::")) &&
		!slices.ContainsFunc(pos[min(1, len(pos)):], func(ref string) bool { return strings.HasPrefix(ref, "+") || strings.HasPrefix(ref, ":") })
}
