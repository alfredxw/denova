package automationapp

import (
	"strings"

	"denova/config"
	agentrun "denova/internal/agents/run"
	"denova/internal/automation"
	projectdomain "denova/internal/project"
)

func runtimeConfigForTask(snap *automationWorkspaceSnapshot, task automation.Task) config.Config {
	runtimeCfg := snap.cfg
	if profileID := strings.TrimSpace(task.ModelProfileID); profileID != "" {
		switch projectAgentKind(snap) {
		case agentrun.AgentKindIDE:
			runtimeCfg.AgentModels.IDE.ProfileID = profileID
		case agentrun.AgentKindGeneral:
			runtimeCfg.AgentModels.General.ProfileID = profileID
		}
	}
	return runtimeCfg
}

func projectAgentKind(snap *automationWorkspaceSnapshot) string {
	if snap == nil {
		return ""
	}
	switch snap.projectType {
	case projectdomain.TypeBook:
		return agentrun.AgentKindIDE
	case projectdomain.TypeGeneral, projectdomain.TypeAgents:
		return agentrun.AgentKindGeneral
	default:
		return ""
	}
}

func normalizeAutomationTrigger(trigger string) string {
	switch strings.TrimSpace(trigger) {
	case automation.TriggerSchedule, automation.TriggerChapterBatch, automation.TriggerSemantic:
		return strings.TrimSpace(trigger)
	default:
		return automation.TriggerManual
	}
}

func boundedRunTriggerEvidence(evidence []automation.TriggerEvidence) []automation.TriggerEvidence {
	const maxItems = 12
	if len(evidence) == 0 {
		return nil
	}
	limit := min(len(evidence), maxItems)
	out := make([]automation.TriggerEvidence, 0, limit)
	for i := 0; i < limit; i++ {
		item := evidence[i]
		item.Source = trimForTriggerSnippet(strings.TrimSpace(item.Source), 80)
		item.Title = trimForTriggerSnippet(strings.TrimSpace(item.Title), 160)
		item.Ref = trimForTriggerSnippet(strings.TrimSpace(item.Ref), 240)
		item.Snippet = trimForTriggerSnippet(strings.TrimSpace(item.Snippet), 600)
		out = append(out, item)
	}
	return out
}
