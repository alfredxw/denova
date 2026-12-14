package config

import (
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"denova/internal/hostruntime"
)

type AgentApprovalMode string

const (
	AgentApprovalAsk        AgentApprovalMode = "ask"
	AgentApprovalWrite      AgentApprovalMode = "write"
	AgentApprovalFullAccess AgentApprovalMode = "full_access"

	AgentApprovalRuleWorkspace      = "workspace"
	AgentApprovalRuleMatcherVersion = 1
	AgentApprovalMatcherShell       = "shell_command"
	AgentApprovalMatcherFilesystem  = "filesystem_read_root"
	AgentApprovalFilesystemReadTool = "filesystem_read"
	MaxAgentApprovalCommandBytes    = 16 * 1024
	MaxAgentApprovalRuleKeyBytes    = 2 * 1024
)

type AgentApprovalRule struct {
	ID               string    `toml:"id" json:"id"`
	Scope            string    `toml:"scope" json:"scope"`
	ProjectID        string    `toml:"project_id,omitempty" json:"project_id,omitempty"`
	Workspace        string    `toml:"workspace,omitempty" json:"workspace,omitempty"`
	ToolName         string    `toml:"tool_name" json:"tool_name"`
	Matcher          string    `toml:"matcher" json:"matcher"`
	MatcherVersion   int       `toml:"matcher_version" json:"matcher_version"`
	MatchKey         string    `toml:"match_key" json:"match_key"`
	DisplayPattern   string    `toml:"display_pattern" json:"display_pattern"`
	ApprovedArgsHash string    `toml:"approved_args_hash" json:"approved_args_hash"`
	ApprovedInput    string    `toml:"approved_input" json:"approved_input"`
	ApprovedContext  string    `toml:"approved_context,omitempty" json:"approved_context,omitempty"`
	SourceRuleID     string    `toml:"source_rule_id,omitempty" json:"source_rule_id,omitempty"`
	CreatedAt        time.Time `toml:"created_at" json:"created_at"`
}

func NormalizeAgentApprovalRules(rules []AgentApprovalRule) []AgentApprovalRule {
	if rules == nil {
		return nil
	}
	out := make([]AgentApprovalRule, len(rules))
	for i, r := range rules {
		for _, p := range []*string{&r.ID, &r.ProjectID, &r.Workspace, &r.MatchKey, &r.DisplayPattern, &r.ApprovedInput, &r.ApprovedContext, &r.SourceRuleID} {
			*p = strings.TrimSpace(*p)
		}
		for _, p := range []*string{&r.Scope, &r.ToolName, &r.Matcher, &r.ApprovedArgsHash} {
			*p = strings.ToLower(strings.TrimSpace(*p))
		}
		out[i] = r
	}
	return out
}

func ValidateAgentApprovalRules(rules []AgentApprovalRule) error {
	seen := make(map[string]struct{}, len(rules))
	for i, r := range NormalizeAgentApprovalRules(rules) {
		p := fmt.Sprintf("agent_approval_rules[%d]", i)
		if r.ID == "" || len(r.ID) > 96 {
			return fmt.Errorf("%s.id must contain 1-96 characters", p)
		}
		if hasKey(seen, r.ID) {
			return fmt.Errorf("%s.id %q is duplicated", p, r.ID)
		}
		seen[r.ID] = struct{}{}
		if r.Scope != AgentApprovalRuleWorkspace {
			return fmt.Errorf("%s.scope must be %q", p, AgentApprovalRuleWorkspace)
		}
		if r.ProjectID == "" && r.Workspace == "" {
			return fmt.Errorf("%s.project_id or workspace is required", p)
		}
		switch r.Matcher {
		case AgentApprovalMatcherShell:
			if r.ToolName != "bash" && r.ToolName != "pwsh" {
				return fmt.Errorf("%s.tool_name must be bash or pwsh for matcher %q", p, r.Matcher)
			}
		case AgentApprovalMatcherFilesystem:
			if r.ToolName != AgentApprovalFilesystemReadTool {
				return fmt.Errorf("%s.tool_name must be %q for matcher %q", p, AgentApprovalFilesystemReadTool, r.Matcher)
			}
		default:
			return fmt.Errorf("%s.matcher must be %q or %q", p, AgentApprovalMatcherShell, AgentApprovalMatcherFilesystem)
		}
		if r.MatcherVersion != AgentApprovalRuleMatcherVersion {
			return fmt.Errorf("%s.matcher_version must be %d", p, AgentApprovalRuleMatcherVersion)
		}
		for _, f := range []struct {
			name, val string
			max       int
		}{
			{"match_key", r.MatchKey, MaxAgentApprovalRuleKeyBytes},
			{"display_pattern", r.DisplayPattern, MaxAgentApprovalCommandBytes},
			{"approved_input", r.ApprovedInput, MaxAgentApprovalCommandBytes},
		} {
			if f.val == "" || len(f.val) > f.max {
				return fmt.Errorf("%s.%s must contain 1-%d bytes", p, f.name, f.max)
			}
		}
		if decoded, err := hex.DecodeString(r.ApprovedArgsHash); err != nil || len(decoded) != 32 {
			return fmt.Errorf("%s.approved_args_hash must be a SHA-256 digest", p)
		}
		if r.CreatedAt.IsZero() {
			return fmt.Errorf("%s.created_at is required", p)
		}
	}
	return nil
}

func NormalizeAgentApprovalMode(value AgentApprovalMode) AgentApprovalMode {
	if mode, err := ParseAgentApprovalMode(string(value)); err == nil {
		return mode
	}
	return AgentApprovalAsk
}

func ParseAgentApprovalMode(value string) (AgentApprovalMode, error) {
	switch mode := AgentApprovalMode(strings.ToLower(strings.TrimSpace(value))); mode {
	case AgentApprovalAsk, AgentApprovalWrite, AgentApprovalFullAccess:
		return mode, nil
	default:
		return "", fmt.Errorf("agent approval mode must be %q, %q, or %q", AgentApprovalAsk, AgentApprovalWrite, AgentApprovalFullAccess)
	}
}

type ShellEnvironmentMode = hostruntime.EnvironmentMode

const (
	ShellEnvironmentAuto    = hostruntime.EnvironmentAuto
	ShellEnvironmentProcess = hostruntime.EnvironmentProcess
)

func normalizeShellEnvironmentMode(value ShellEnvironmentMode) ShellEnvironmentMode {
	if ShellEnvironmentMode(strings.ToLower(strings.TrimSpace(string(value)))) == ShellEnvironmentProcess {
		return ShellEnvironmentProcess
	}
	return ShellEnvironmentAuto
}
