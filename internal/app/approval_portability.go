package app

import (
	"strings"

	"denova/config"
	projectdomain "denova/internal/project"
)

// portableApprovalRules projects user-owned approvals onto their final durable
// boundary. Managed Projects use ProjectID; external Projects deliberately keep
// a host path so moving or relinking them requires a new authorization.
func portableApprovalRules(records []projectdomain.Record, rules []config.AgentApprovalRule) ([]config.AgentApprovalRule, bool) {
	rules = config.NormalizeAgentApprovalRules(rules)
	if rules == nil {
		return nil, false
	}
	byID := make(map[string]projectdomain.Record, len(records))
	managed := make([]projectdomain.Record, 0, len(records))
	for _, record := range records {
		byID[strings.TrimSpace(record.ID)] = record
		if record.Location.Kind == projectdomain.LocationManaged {
			managed = append(managed, record)
		}
	}

	result := make([]config.AgentApprovalRule, 0, len(rules))
	changed := false
	for _, rule := range rules {
		original := rule
		if record, found := byID[rule.ProjectID]; found {
			switch record.Location.Kind {
			case projectdomain.LocationManaged:
				rule.Workspace = ""
			case projectdomain.LocationExternal:
				// A project-only rule cannot retain its security boundary after
				// the Project becomes external. Drop it rather than silently
				// authorizing the newly linked host directory.
				if rule.Workspace == "" {
					changed = true
					continue
				}
			}
		} else if rule.ProjectID == "" && rule.Workspace != "" {
			if projectID, found := managedProjectForApprovalPath(managed, rule.Workspace); found {
				rule.ProjectID = projectID
				rule.Workspace = ""
			}
		}
		if rule != original {
			changed = true
		}
		result = append(result, rule)
	}
	return result, changed
}

func managedProjectForApprovalPath(records []projectdomain.Record, workspace string) (string, bool) {
	workspace = strings.TrimSpace(workspace)
	if workspace == "" {
		return "", false
	}
	workspaceSlash := strings.TrimSuffix(strings.ReplaceAll(workspace, `\`, "/"), "/")
	match := ""
	for _, record := range records {
		currentSlash := strings.TrimSuffix(strings.ReplaceAll(record.WorkspacePath, `\`, "/"), "/")
		locationSlash := strings.Trim(strings.ReplaceAll(record.Location.Path, `\`, "/"), "/")
		exact := currentSlash != "" && strings.EqualFold(workspaceSlash, currentSlash)
		movedRoot := locationSlash != "" && strings.HasSuffix(strings.ToLower(workspaceSlash), "/"+strings.ToLower(locationSlash))
		if !exact && !movedRoot {
			continue
		}
		if match != "" && match != record.ID {
			return "", false
		}
		match = record.ID
	}
	return match, match != ""
}

func canonicalApprovalRuleForPersistence(registry *projectdomain.Registry, rule config.AgentApprovalRule) config.AgentApprovalRule {
	if registry == nil || strings.TrimSpace(rule.ProjectID) == "" {
		return rule
	}
	record, err := registry.Get(rule.ProjectID)
	if err == nil && record.Location.Kind == projectdomain.LocationManaged {
		rule.Workspace = ""
	}
	return rule
}
