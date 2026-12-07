package chat

import (
	"strings"

	agentrun "denova/internal/agents/run"
	producttools "denova/internal/agents/tools"
	workspacefs "denova/internal/workspace/fs"

	agenttool "github.com/alfredxw/denova/agent/tool"
)

// ProjectToolResult derives product display data and change notifications from
// a confirmed tool receipt. Runtime adapters own execution and persistence;
// this projection only enriches display data, never model context.
func ProjectToolResult(
	projectID string,
	toolName, payload string,
	data map[string]any,
	emit func(agentrun.Event),
) []error {
	var warnings []error
	if itemIDs, deletedIDs := parseWriteLoreItemsToolResult(toolName, payload); len(itemIDs) > 0 || len(deletedIDs) > 0 {
		data["item_ids"] = itemIDs
		data["deleted_ids"] = deletedIDs
	}
	if illustration, err := producttools.ParseChapterIllustrationResult(toolName, payload); err != nil {
		warnings = append(warnings, err)
	} else if illustration != nil {
		data["illustration"] = illustration
		data["target"] = illustration.MetaPath
	} else if image, err := producttools.ParseInteractiveImageResult(toolName, payload); err != nil {
		warnings = append(warnings, err)
	} else if image != nil {
		data["interactive_image"] = image
		data["target"] = image.MetaPath
		// The generate_image tool has a general image descriptor, while this
		// particular result is interactive media. Preserve the call renderer and
		// refine only the result renderer so reconnect/replay never invents a
		// second call card.
		presentation := agenttool.UniformToolPresentation(agenttool.ToolPresentationImage)
		if projected := eventDataToolPresentation(data); projected != nil {
			presentation = *projected
		}
		presentation.Result = agenttool.ToolPresentationInteractiveMedia
		data["tool_presentation"] = presentation
	} else if target := producttools.ParseGeneratedImageTarget(toolName, payload); target != "" {
		data["target"] = target
	}
	if receipt, ok := workspacefs.ParseToolReceipt(toolName, payload); ok {
		data["workspace_change"] = receipt
		if emit != nil {
			emit(agentrun.Event{Type: "workspace_change", Data: map[string]any{
				"id":               receipt.ChangeSetID,
				"project_id":       projectID,
				"run_id":           receipt.RunID,
				"change_group_id":  receipt.ChangeGroupID,
				"review_thread_id": receipt.ReviewThreadID,
				"path":             receipt.Path,
				"affected_paths":   []string{receipt.Path},
				"base_revision":    receipt.BaseRevision,
				"revision":         receipt.Revision,
				"review_status":    receipt.ReviewStatus,
				"apply_state":      receipt.ApplyState,
				"workspace_change": receipt,
			}})
		}
	}
	return warnings
}

func isWorkspaceArtifactRead(toolName, target string) bool {
	if strings.TrimSpace(toolName) != "read" {
		return false
	}
	path := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(target), "\\", "/"))
	return strings.HasPrefix(path, ".denova/artifacts/") || strings.HasPrefix(path, ".nova/artifacts/") ||
		strings.Contains(path, "/.denova/artifacts/") || strings.Contains(path, "/.nova/artifacts/") ||
		strings.Contains(path, ".jsonl.artifacts/") || strings.Contains(path, "/artifacts/game/")
}
