package automation

import (
	"fmt"
	"strings"
)

// BuildRunUserMessage assembles the user prompt injected into an automation run.
func BuildRunUserMessage(task Task, run RunRecord) string {
	var sb strings.Builder
	sb.WriteString("Execute this Denova automation task.\n\n")
	sb.WriteString(fmt.Sprintf("Task name: %s\n", task.Name))
	sb.WriteString(fmt.Sprintf("Trigger source: %s\n", run.Trigger))
	if len(run.TriggerEvidence) > 0 {
		sb.WriteString("\nTrigger scope (bounded evidence; prioritize this new material):\n")
		for _, item := range run.TriggerEvidence {
			sb.WriteString(FormatTriggerEvidenceLine(item))
		}
	}
	sb.WriteString("\nUser prompt:\n")
	if task.Prompt != "" {
		sb.WriteString(task.Prompt)
	} else {
		sb.WriteString(GenericTaskPrompt)
	}
	sb.WriteString("\n\nUse available tools to read the workspace files, lore, and state required by the task. Locate the relevant scope before reading or writing.")
	return sb.String()
}

func FormatTriggerEvidenceLine(item TriggerEvidence) string {
	source := strings.TrimSpace(item.Source)
	if source == "" {
		source = "unknown"
	}
	title := strings.TrimSpace(item.Title)
	if title == "" {
		title = "(untitled)"
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("- [%s] %s", source, title))
	if ref := strings.TrimSpace(item.Ref); ref != "" {
		sb.WriteString(fmt.Sprintf(" — %s", ref))
	}
	sb.WriteString("\n")
	if snippet := strings.TrimSpace(item.Snippet); snippet != "" {
		sb.WriteString(fmt.Sprintf("  %s\n", snippet))
	}
	return sb.String()
}
