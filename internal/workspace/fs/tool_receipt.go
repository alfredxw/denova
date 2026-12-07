package workspacefs

import (
	"encoding/json"
	"strings"
)

// ToolResultSchema preserves compatibility when reading receipts stored inside
// released v0.8.0 session journals.
const ToolResultSchema = "workspace_change.tool_result.v1"

// ToolReceipt records one committed write/edit/delete tool mutation.
// Revisions are retained in the journal details but stripped from model output.
type ToolReceipt struct {
	Schema         string        `json:"schema"`
	Status         string        `json:"status"`
	Workspace      string        `json:"workspace,omitempty"`
	ChangeGroupID  string        `json:"change_group_id,omitempty"`
	ReviewThreadID string        `json:"review_thread_id,omitempty"`
	ChangeSetID    string        `json:"change_set_id,omitempty"`
	RunID          string        `json:"run_id,omitempty"`
	Path           string        `json:"path"`
	BaseRevision   string        `json:"base_revision,omitempty"`
	Revision       string        `json:"revision,omitempty"`
	ReviewStatus   string        `json:"review_status,omitempty"`
	ApplyState     string        `json:"apply_state,omitempty"`
	Edits          []AppliedEdit `json:"edits,omitempty"`
	FileStats      *FileStats    `json:"file_stats,omitempty"`
	Warnings       []string      `json:"warnings,omitempty"`
}

type modelToolReceipt struct {
	Schema        string        `json:"schema"`
	Status        string        `json:"status"`
	ChangeGroupID string        `json:"change_group_id,omitempty"`
	ChangeSetID   string        `json:"change_set_id,omitempty"`
	RunID         string        `json:"run_id,omitempty"`
	Path          string        `json:"path"`
	Edits         []AppliedEdit `json:"edits,omitempty"`
	FileStats     *FileStats    `json:"file_stats,omitempty"`
	Warnings      []string      `json:"warnings,omitempty"`
}

// NewToolReceipt builds a ToolReceipt from a completed MutationResult.
func NewToolReceipt(result MutationResult, warnings ...string) ToolReceipt {
	groupID := strings.TrimSpace(result.RunID)
	if groupID == "" {
		groupID = strings.TrimSpace(result.ToolCallID)
	}
	var stats *FileStats
	if result.FileStats != nil {
		copied := *result.FileStats
		stats = &copied
	}
	return ToolReceipt{
		Schema:        ToolResultSchema,
		Status:        "applied",
		ChangeGroupID: groupID,
		ChangeSetID:   result.ID,
		RunID:         strings.TrimSpace(result.RunID),
		Path:          result.Path,
		BaseRevision:  result.BaseRevision,
		Revision:      result.Revision,
		ApplyState:    "applied",
		Edits:         append([]AppliedEdit(nil), result.Edits...),
		FileStats:     stats,
		Warnings:      append([]string(nil), warnings...),
	}
}

// MarshalToolReceipt serializes one completed mutation receipt as JSON.
func MarshalToolReceipt(result MutationResult, warnings ...string) (string, error) {
	data, err := json.Marshal(NewToolReceipt(result, warnings...))
	return string(data), err
}

// ParseToolReceipt parses a write/edit tool receipt, including released v0.8.0 receipts.
func ParseToolReceipt(toolName, content string) (ToolReceipt, bool) {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "edit", "write":
	default:
		return ToolReceipt{}, false
	}
	content = strings.TrimSpace(content)
	if content == "" || !strings.HasPrefix(content, "{") {
		return ToolReceipt{}, false
	}
	var receipt ToolReceipt
	if err := json.Unmarshal([]byte(content), &receipt); err != nil {
		return ToolReceipt{}, false
	}
	if receipt.Schema != ToolResultSchema || strings.TrimSpace(receipt.Path) == "" {
		return ToolReceipt{}, false
	}
	if receipt.RunID == "" {
		receipt.RunID = strings.TrimSpace(receipt.ChangeGroupID)
	}
	if receipt.ChangeGroupID == "" {
		receipt.ChangeGroupID = receipt.RunID
	}
	return receipt, true
}

// ToolReceiptForModel strips internal SHA-256 revisions before sending a receipt to the model.
func ToolReceiptForModel(toolName, content string) string {
	receipt, ok := ParseToolReceipt(toolName, content)
	if !ok {
		return content
	}
	projected, err := json.Marshal(modelToolReceipt{
		Schema:        receipt.Schema,
		Status:        receipt.Status,
		ChangeGroupID: receipt.ChangeGroupID,
		ChangeSetID:   receipt.ChangeSetID,
		RunID:         receipt.RunID,
		Path:          receipt.Path,
		Edits:         receipt.Edits,
		FileStats:     receipt.FileStats,
		Warnings:      receipt.Warnings,
	})
	if err != nil {
		return content
	}
	return string(projected)
}
