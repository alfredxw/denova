// Package agenttool owns product-level tool execution, mutation receipts, and post-run verification types.
package agenttool

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"denova/internal/agents/toolresult"
	"denova/internal/book"
	"denova/internal/book/lore"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

type (
	ToolSource          = agenttool.ToolSource
	ToolExecutionClass  = agenttool.ToolExecutionClass
	ToolMutationScope   = agenttool.ToolMutationScope
	ToolPostCheckPolicy = agenttool.ToolPostCheckPolicy
	ToolRecoveryClass   = agenttool.ToolRecoveryClass
)

const (
	ToolSourceOther   = agenttool.ToolSourceOther
	ToolSourceRead    = agenttool.ToolSourceRead
	ToolSourceWrite   = agenttool.ToolSourceWrite
	ToolSourceShell   = agenttool.ToolSourceShell
	ToolSourceLore    = agenttool.ToolSource("denova.lore")
	ToolSourceHistory = agenttool.ToolSourceHistory
	ToolSourceWeb     = agenttool.ToolSourceWeb
	ToolSourceImage   = agenttool.ToolSourceImage

	ToolExecutionParallelRead       = agenttool.ToolExecutionParallelRead
	ToolExecutionWorkspaceExclusive = agenttool.ToolExecutionWorkspaceExclusive
	ToolExecutionSessionExclusive   = agenttool.ToolExecutionSessionExclusive
	ToolExecutionConfigExclusive    = agenttool.ToolExecutionConfigExclusive
	ToolExecutionInteractiveWait    = agenttool.ToolExecutionInteractiveWait
	ToolExecutionChild              = agenttool.ToolExecutionChild

	ToolMutationNone      = agenttool.ToolMutationNone
	ToolMutationWorkspace = agenttool.ToolMutationWorkspace
	ToolMutationSession   = agenttool.ToolMutationSession
	ToolMutationConfig    = agenttool.ToolMutationConfig
	ToolMutationExternal  = agenttool.ToolMutationExternal

	ToolPostCheckNone            = agenttool.ToolPostCheckNone
	ToolPostCheckWorkspaceChange = agenttool.ToolPostCheckWorkspaceChange
	ToolPostCheckSessionState    = agenttool.ToolPostCheckSessionState
	ToolPostCheckConfigRevision  = agenttool.ToolPostCheckConfigRevision
	ToolPostCheckExternalReceipt = agenttool.ToolPostCheckExternalReceipt

	ToolRecoveryReadOnly      = agenttool.ToolRecoveryReadOnly
	ToolRecoveryIdempotent    = agenttool.ToolRecoveryIdempotent
	ToolRecoveryReconcilable  = agenttool.ToolRecoveryReconcilable
	ToolRecoveryNonIdempotent = agenttool.ToolRecoveryNonIdempotent

	ToolResultBoundedModelContext = agentschema.ToolResultBoundedModelContext

	MutationReceiptWorkspaceChange = "workspace_change.tool_result.v1"
	MutationReceiptLoreWrite       = "lore.write.v1"
	MutationReceiptGeneratedImage  = "generated_image.workspace.v1"
)

func NormalizeName(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

type Mutation struct {
	ToolName           string              `json:"tool_name"`
	ToolCallID         string              `json:"tool_call_id,omitempty"`
	Workspace          string              `json:"workspace,omitempty"`
	Target             string              `json:"target,omitempty"`
	Source             ToolSource          `json:"source"`
	MutationScope      ToolMutationScope   `json:"mutation_scope"`
	PostCheck          ToolPostCheckPolicy `json:"post_check"`
	IdempotencyKey     string              `json:"idempotency_key,omitempty"`
	LoreItemIDs        []string            `json:"lore_item_ids,omitempty"`
	DeletedLoreItemIDs []string            `json:"deleted_lore_item_ids,omitempty"`
	ChangeGroupID      string              `json:"change_group_id,omitempty"`
	ReviewThreadID     string              `json:"review_thread_id,omitempty"`
	ChangeSetID        string              `json:"change_set_id,omitempty"`
	BaseRevision       string              `json:"base_revision,omitempty"`
	Revision           string              `json:"revision,omitempty"`
	ReviewStatus       string              `json:"review_status,omitempty"`
	ApplyState         string              `json:"apply_state,omitempty"`
}

type Decision struct {
	ToolName          string                   `json:"tool_name"`
	ProviderCallID    string                   `json:"provider_call_id,omitempty"`
	ExecutionID       string                   `json:"execution_id,omitempty"`
	ParentCallID      string                   `json:"parent_call_id,omitempty"`
	Source            ToolSource               `json:"source"`
	Capability        string                   `json:"capability,omitempty"`
	Action            string                   `json:"action"`
	Reason            string                   `json:"reason,omitempty"`
	MutationScope     ToolMutationScope        `json:"mutation_scope"`
	PostCheck         ToolPostCheckPolicy      `json:"post_check"`
	Target            string                   `json:"target,omitempty"`
	ArgsBytes         int                      `json:"args_bytes,omitempty"`
	ArgsComplete      *bool                    `json:"args_complete,omitempty"`
	ModelFinishReason string                   `json:"model_finish_reason,omitempty"`
	Descriptor        agenttool.ToolDescriptor `json:"descriptor"`
}

type ExecutionRecord struct {
	ToolName              string                   `json:"tool_name"`
	ProviderCallID        string                   `json:"provider_call_id,omitempty"`
	ExecutionID           string                   `json:"execution_id,omitempty"`
	ParentCallID          string                   `json:"parent_call_id,omitempty"`
	Workspace             string                   `json:"workspace,omitempty"`
	Status                string                   `json:"status"`
	SyntheticReason       string                   `json:"synthetic_reason,omitempty"`
	Result                string                   `json:"result,omitempty"`
	DomainStatus          string                   `json:"domain_status,omitempty"`
	DomainDiagnosticCount int                      `json:"domain_diagnostic_count,omitempty"`
	RetryModules          []string                 `json:"retry_modules,omitempty"`
	Capability            string                   `json:"capability,omitempty"`
	OriginalBytes         int                      `json:"original_bytes,omitempty"`
	ReturnedBytes         int                      `json:"returned_bytes,omitempty"`
	Truncated             bool                     `json:"truncated,omitempty"`
	Target                string                   `json:"target,omitempty"`
	IdempotencyKey        string                   `json:"idempotency_key,omitempty"`
	Error                 string                   `json:"error,omitempty"`
	ArgsBytes             int                      `json:"args_bytes,omitempty"`
	ArgsComplete          *bool                    `json:"args_complete,omitempty"`
	ModelFinishReason     string                   `json:"model_finish_reason,omitempty"`
	ChangeGroupID         string                   `json:"change_group_id,omitempty"`
	ReviewThreadID        string                   `json:"review_thread_id,omitempty"`
	ChangeSetID           string                   `json:"change_set_id,omitempty"`
	BaseRevision          string                   `json:"base_revision,omitempty"`
	Revision              string                   `json:"revision,omitempty"`
	ReviewStatus          string                   `json:"review_status,omitempty"`
	ApplyState            string                   `json:"apply_state,omitempty"`
	LoreItemIDs           []string                 `json:"lore_item_ids,omitempty"`
	DeletedLoreItemIDs    []string                 `json:"deleted_lore_item_ids,omitempty"`
	MutationReceiptSchema string                   `json:"mutation_receipt_schema,omitempty"`
	Descriptor            agenttool.ToolDescriptor `json:"descriptor"`
}

type MutationResolution struct {
	Mutation  Mutation
	Committed bool
	Warning   string
}

func ResolveMutation(record ExecutionRecord) MutationResolution {
	manifest := toolresult.ManifestForDefinition(record.ToolName, record.Descriptor)
	status := strings.ToLower(strings.TrimSpace(record.Status))
	if manifest.MutationScope != ToolMutationWorkspace || strings.TrimSpace(record.SyntheticReason) != "" || (status != "success" && status != "error") {
		return MutationResolution{}
	}
	m := Mutation{
		ToolName: manifest.Name, ToolCallID: strings.TrimSpace(record.ExecutionID),
		Workspace: strings.TrimSpace(record.Workspace), Target: filepath.ToSlash(strings.TrimSpace(record.Target)),
		Source: manifest.Source, MutationScope: manifest.MutationScope, PostCheck: manifest.PostCheck,
		IdempotencyKey: strings.TrimSpace(record.IdempotencyKey), ChangeGroupID: strings.TrimSpace(record.ChangeGroupID),
		ReviewThreadID: strings.TrimSpace(record.ReviewThreadID), ChangeSetID: strings.TrimSpace(record.ChangeSetID),
		BaseRevision: strings.TrimSpace(record.BaseRevision), Revision: strings.TrimSpace(record.Revision),
		ReviewStatus: strings.TrimSpace(record.ReviewStatus), ApplyState: strings.TrimSpace(record.ApplyState),
		LoreItemIDs: NormalizeIDs(record.LoreItemIDs), DeletedLoreItemIDs: NormalizeIDs(record.DeletedLoreItemIDs),
	}
	var valid bool
	switch strings.TrimSpace(record.MutationReceiptSchema) {
	case MutationReceiptWorkspaceChange:
		valid = m.Target != "" && m.ChangeGroupID != "" && m.ChangeSetID != ""
	case MutationReceiptLoreWrite:
		valid = len(m.LoreItemIDs) > 0 || len(m.DeletedLoreItemIDs) > 0
	case MutationReceiptGeneratedImage:
		valid = m.Target != ""
	}
	if valid {
		return MutationResolution{Mutation: m, Committed: true}
	}
	return MutationResolution{Warning: fmt.Sprintf("workspace mutation tool %q completed with status %q without a valid mutation receipt (execution_id=%s)", manifest.Name, status, strings.TrimSpace(record.ExecutionID))}
}

func MutationFromExecutionRecord(record ExecutionRecord) (Mutation, bool) {
	res := ResolveMutation(record)
	return res.Mutation, res.Committed
}

func NormalizeIDs(values []string) []string {
	seen, out := make(map[string]struct{}, len(values)), make([]string, 0, len(values))
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			if _, dup := seen[v]; !dup {
				seen[v] = struct{}{}
				out = append(out, v)
			}
		}
	}
	return out
}

type Verification struct {
	Status    string              `json:"status"`
	Checks    []VerificationCheck `json:"checks"`
	Warnings  []string            `json:"warnings,omitempty"`
	Mutations int                 `json:"mutations"`
}

type VerificationCheck struct {
	Type    string `json:"type"`
	Target  string `json:"target,omitempty"`
	Status  string `json:"status"`
	Message string `json:"message,omitempty"`
}

func VerifyPostRunMutations(bookService *book.Service, mutations []Mutation) Verification {
	result := Verification{Status: "skipped", Mutations: len(mutations)}
	if len(mutations) == 0 {
		result.Checks = []VerificationCheck{{Type: "mutation_scan", Status: "skipped", Message: "no workspace mutations observed"}}
		return result
	}
	if bookService == nil || strings.TrimSpace(bookService.Workspace()) == "" {
		return Verification{Status: "warning", Mutations: len(mutations), Warnings: []string{"workspace unavailable"}, Checks: []VerificationCheck{{Type: "workspace", Status: "warning", Message: "workspace unavailable"}}}
	}
	for _, m := range mutations {
		if m.PostCheck == ToolPostCheckWorkspaceChange {
			result.Checks = append(result.Checks, verifyMutation(bookService.Workspace(), m)...)
		}
	}
	if len(result.Checks) == 0 {
		result.Checks = []VerificationCheck{{Type: "mutation_scan", Status: "skipped", Message: "no workspace mutation requested post-check verification"}}
		return result
	}
	result.Status = "ok"
	for _, c := range result.Checks {
		if c.Status == "warning" || c.Status == "error" {
			result.Status = "warning"
			if c.Message != "" {
				result.Warnings = append(result.Warnings, c.Message)
			}
		}
	}
	return result
}

func verifyMutation(workspace string, m Mutation) []VerificationCheck {
	if m.Source == ToolSourceLore || m.ToolName == "write_lore_items" {
		return verifyLoreMutation(workspace, m)
	}
	target := strings.TrimSpace(filepath.ToSlash(m.Target))
	if target == "" {
		return []VerificationCheck{{Type: "target", Status: "warning", Message: fmt.Sprintf("%s did not expose a target path", m.ToolName)}}
	}
	abs, rel, err := resolveVerifiedMutationTarget(workspace, target)
	if err != nil {
		return []VerificationCheck{{Type: "path", Target: target, Status: "warning", Message: err.Error()}}
	}
	info, statErr := os.Stat(abs)
	name := NormalizeName(m.ToolName)
	deletion := strings.TrimSpace(m.Revision) == "missing" || strings.Contains(name, "delete") || strings.Contains(name, "remove")
	var checks []VerificationCheck
	switch {
	case deletion && errors.Is(statErr, os.ErrNotExist):
		checks = append(checks, VerificationCheck{Type: "path_exists", Target: target, Status: "ok", Message: "deleted target is absent"})
	case deletion && statErr == nil:
		checks = append(checks, VerificationCheck{Type: "path_exists", Target: target, Status: "warning", Message: "delete-like tool returned but target still exists"})
	case statErr != nil:
		checks = append(checks, VerificationCheck{Type: "path_exists", Target: target, Status: "warning", Message: statErr.Error()})
	default:
		kind := "file"
		if info.IsDir() {
			kind = "directory"
		}
		checks = append(checks, VerificationCheck{Type: "path_exists", Target: target, Status: "ok", Message: kind + " exists"})
	}
	if ext := strings.ToLower(filepath.Ext(rel)); strings.HasPrefix(rel, "chapters/") && ext != ".md" && ext != ".txt" {
		checks = append(checks, VerificationCheck{Type: "chapter_path", Target: target, Status: "warning", Message: "chapter writes should use .md or .txt files under chapters/"})
	}
	if rel == "setting/character-states.md" || rel == "progress.md" {
		checks = append(checks, VerificationCheck{Type: "state_sync", Target: target, Status: "ok", Message: "tracked writing-state file"})
	}
	return checks
}

func resolveVerifiedMutationTarget(workspace, target string) (string, string, error) {
	workspace, target = strings.TrimSpace(workspace), strings.TrimSpace(target)
	if !filepath.IsAbs(target) {
		abs, err := book.SafePath(workspace, target)
		return abs, filepath.ToSlash(filepath.Clean(target)), err
	}
	absWS, err := filepath.Abs(workspace)
	if err != nil {
		return "", "", fmt.Errorf("resolve workspace path: %w", err)
	}
	rel, err := filepath.Rel(filepath.Clean(absWS), filepath.Clean(target))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", "", errors.New("path is outside workspace")
	}
	abs, err := book.SafePath(absWS, filepath.ToSlash(rel))
	return abs, filepath.ToSlash(rel), err
}

func verifyLoreMutation(workspace string, m Mutation) []VerificationCheck {
	items, err := lore.NewStore(workspace).List()
	if err != nil {
		return []VerificationCheck{{Type: "lore_store", Status: "warning", Message: err.Error()}}
	}
	byID := make(map[string]lore.Item, len(items))
	for _, it := range items {
		byID[it.ID] = it
	}
	var checks []VerificationCheck
	for _, id := range m.LoreItemIDs {
		it, ok := byID[id]
		switch {
		case !ok:
			checks = append(checks, VerificationCheck{Type: "lore_item", Target: id, Status: "warning", Message: "changed lore item not found after write"})
		case strings.TrimSpace(it.BriefDescription) == "":
			checks = append(checks, VerificationCheck{Type: "lore_brief", Target: id, Status: "warning", Message: "lore item is missing brief_description"})
		default:
			checks = append(checks, VerificationCheck{Type: "lore_brief", Target: id, Status: "ok", Message: "brief_description present"})
		}
	}
	for _, id := range m.DeletedLoreItemIDs {
		status, msg := "ok", "deleted lore item is absent"
		if _, ok := byID[id]; ok {
			status, msg = "warning", "deleted lore item still exists"
		}
		checks = append(checks, VerificationCheck{Type: "lore_delete", Target: id, Status: status, Message: msg})
	}
	if len(checks) == 0 {
		checks = append(checks, VerificationCheck{Type: "lore_write", Status: "ok", Message: "lore write completed"})
	}
	return checks
}
