package workspacefs

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

const ToolResultSchema = "workspace_change.tool_result.v1"

// ToolReceipt records one committed write/edit/delete tool mutation.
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

func NewToolReceipt(result MutationResult, warnings ...string) ToolReceipt {
	groupID := cmp.Or(strings.TrimSpace(result.RunID), strings.TrimSpace(result.ToolCallID))
	var stats *FileStats
	if result.FileStats != nil {
		copied := *result.FileStats
		stats = &copied
	}
	return ToolReceipt{
		Schema: ToolResultSchema, Status: "applied", ChangeGroupID: groupID, ChangeSetID: result.ID,
		RunID: strings.TrimSpace(result.RunID), Path: result.Path, BaseRevision: result.BaseRevision,
		Revision: result.Revision, ApplyState: "applied",
		Edits: slices.Clone(result.Edits), FileStats: stats, Warnings: slices.Clone(warnings),
	}
}

func MarshalToolReceipt(result MutationResult, warnings ...string) (string, error) {
	data, err := json.Marshal(NewToolReceipt(result, warnings...))
	return string(data), err
}

func ParseToolReceipt(toolName, content string) (ToolReceipt, bool) {
	if name := strings.ToLower(strings.TrimSpace(toolName)); name != "edit" && name != "write" {
		return ToolReceipt{}, false
	}
	content = strings.TrimSpace(content)
	if !strings.HasPrefix(content, "{") {
		return ToolReceipt{}, false
	}
	var r ToolReceipt
	if err := json.Unmarshal([]byte(content), &r); err != nil || r.Schema != ToolResultSchema || strings.TrimSpace(r.Path) == "" {
		return ToolReceipt{}, false
	}
	if r.RunID == "" {
		r.RunID = strings.TrimSpace(r.ChangeGroupID)
	}
	if r.ChangeGroupID == "" {
		r.ChangeGroupID = r.RunID
	}
	return r, true
}

// ToolReceiptForModel strips internal SHA-256 revisions before sending a receipt to the model.
func ToolReceiptForModel(toolName, content string) string {
	r, ok := ParseToolReceipt(toolName, content)
	if !ok {
		return content
	}
	projected, err := json.Marshal(modelToolReceipt{
		Schema: r.Schema, Status: r.Status, ChangeGroupID: r.ChangeGroupID, ChangeSetID: r.ChangeSetID,
		RunID: r.RunID, Path: r.Path, Edits: r.Edits, FileStats: r.FileStats, Warnings: r.Warnings,
	})
	if err != nil {
		return content
	}
	return string(projected)
}

type plannedSpan struct{ editIndex, start, end int }

type editValidationIssue struct {
	EditIndex int            `json:"edit_index"`
	EditID    string         `json:"edit_id,omitempty"`
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	Details   map[string]any `json:"details,omitempty"`
}

type editValidationIssues struct {
	items []editValidationIssue
	total int
}

func (is *editValidationIssues) add(idx int, id, code, msg string, details map[string]any) {
	is.total++
	if len(is.items) < maxMutationEdits {
		is.items = append(is.items, editValidationIssue{EditIndex: idx, EditID: id, Code: code, Message: msg, Details: details})
	}
}

func (is editValidationIssues) err(path string) *Error {
	if is.total == 0 {
		return nil
	}
	details := map[string]any{"path": path, "issues": is.items, "issue_count": is.total, "workspace_mutated": false}
	if is.total > len(is.items) {
		details["issues_truncated"] = true
	}
	var msg strings.Builder
	fmt.Fprintf(&msg, "%d edit item issue(s) in %q. No changes applied.\n", is.total, path)
	for _, it := range is.items {
		fmt.Fprintf(&msg, "edits[%d]: %s\n", it.EditIndex, it.Message)
	}
	if is.total > len(is.items) {
		fmt.Fprintf(&msg, "%d additional issue(s) omitted.\n", is.total-len(is.items))
	}
	msg.WriteString("Correct the reported items, then resubmit all edits together.")
	return newError(ErrorCodeInvalidEdit, msg.String(), details)
}

func planTextEdits(path, base string, requested []TextEdit) (string, []AppliedEdit, error) {
	if len(requested) == 0 {
		return "", nil, newError(ErrorCodeInvalidEdit, "at least one edit is required", map[string]any{"path": path, "workspace_mutated": false})
	}
	if len(base) > MaxMutationFileBytes {
		return "", nil, newError(ErrorCodeInvalidEdit, "workspace file exceeds the mutation limit", map[string]any{"path": path, "max_bytes": MaxMutationFileBytes, "workspace_mutated": false})
	}
	if len(requested) > maxMutationEdits {
		return "", nil, newError(ErrorCodeInvalidEdit, "too many edits in one mutation", map[string]any{"path": path, "max_edits": maxMutationEdits, "workspace_mutated": false})
	}

	applied := make([]AppliedEdit, len(requested))
	spans := make([]plannedSpan, 0, len(requested))
	seenIDs := make(map[string]int, len(requested))
	var issues editValidationIssues
	scannedBytes := 0

	for i, edit := range requested {
		editID := cmp.Or(strings.TrimSpace(edit.ID), newID("edit"))
		applied[i] = AppliedEdit{ID: editID}
		if other, dup := seenIDs[editID]; dup {
			issues.add(i, editID, "duplicate_id", "duplicate edit id", map[string]any{"other_edit_index": other})
			continue
		}
		seenIDs[editID] = i
		switch {
		case edit.OldString == "":
			issues.add(i, editID, "empty_old_string", "old_string must not be empty", nil)
			continue
		case edit.OldString == edit.NewString:
			issues.add(i, editID, "no_change", "new_string must differ from old_string", nil)
			continue
		case len(edit.OldString) > maxMutationFragmentBytes || len(edit.NewString) > maxMutationFragmentBytes:
			issues.add(i, editID, "fragment_too_large", "edit text exceeds the mutation fragment limit", map[string]any{"max_bytes": maxMutationFragmentBytes})
			continue
		case len(base) > maxMutationScanBytes-scannedBytes:
			issues.add(i, editID, "scan_limit", "combined edit search exceeds the mutation scan limit", map[string]any{"max_scan_bytes": maxMutationScanBytes})
			continue
		}

		scannedBytes += len(base)
		limit := 2
		if edit.ReplaceAll {
			limit = maxMutationReplacements + 1
		}
		matches := literalMatches(base, edit.OldString, limit)
		switch {
		case len(matches) == 0:
			issues.add(i, editID, "not_found", "old_string was not found", map[string]any{
				"match_count": 0, "suggestion": "Read the target file again and copy old_string exactly, including whitespace and blank lines; omit read line-number prefixes.",
			})
			continue
		case len(matches) > 1 && !edit.ReplaceAll:
			issues.add(i, editID, "not_unique", "old_string is not unique", map[string]any{
				"match_count_at_least": len(matches), "matches": editMatchContexts(base, matches),
				"suggestion": "Use the match locations to read surrounding text and expand old_string to identify one occurrence. Set replace_all=true only if every occurrence should change.",
			})
			continue
		case edit.ReplaceAll && len(matches) > maxMutationReplacements:
			issues.add(i, editID, "replacement_limit", "replace_all exceeds the replacement limit", map[string]any{"max_replacements": maxMutationReplacements, "match_count_at_least": len(matches)})
			continue
		}
		if !edit.ReplaceAll {
			matches = matches[:1]
		}
		if len(spans)+len(matches) > maxMutationReplacements {
			issues.add(i, editID, "total_replacement_limit", "mutation exceeds the total replacement limit", map[string]any{
				"max_replacements": maxMutationReplacements, "planned_replacements": len(spans), "requested_replacements": len(matches),
			})
			continue
		}
		applied[i].Replacements = len(matches)
		for _, start := range matches {
			spans = append(spans, plannedSpan{editIndex: i, start: start, end: start + len(edit.OldString)})
		}
	}

	slices.SortStableFunc(spans, func(a, b plannedSpan) int {
		if c := cmp.Compare(a.start, b.start); c != 0 {
			return c
		}
		return cmp.Compare(a.end, b.end)
	})
	if len(spans) > 1 {
		furthest := spans[0]
		for _, sp := range spans[1:] {
			if sp.start < furthest.end {
				issues.add(sp.editIndex, applied[sp.editIndex].ID, "overlap", "edit ranges overlap", map[string]any{
					"other_edit_index": furthest.editIndex, "other_edit_id": applied[furthest.editIndex].ID,
				})
			}
			if sp.end > furthest.end {
				furthest = sp
			}
		}
	}
	if err := issues.err(path); err != nil {
		return "", nil, err
	}

	resultBytes := int64(len(base))
	for _, sp := range spans {
		resultBytes += int64(len(requested[sp.editIndex].NewString) - (sp.end - sp.start))
		if resultBytes < 0 || resultBytes > MaxMutationFileBytes {
			return "", nil, newError(ErrorCodeInvalidEdit, "edited file exceeds the workspace mutation file limit", map[string]any{"path": path, "max_bytes": MaxMutationFileBytes, "workspace_mutated": false})
		}
	}
	var out strings.Builder
	out.Grow(int(resultBytes))
	cursor := 0
	for _, sp := range spans {
		out.WriteString(base[cursor:sp.start])
		out.WriteString(requested[sp.editIndex].NewString)
		cursor = sp.end
	}
	out.WriteString(base[cursor:])
	return out.String(), applied, nil
}

func literalMatches(content, needle string, limit int) []int {
	matches := make([]int, 0, min(limit, 2))
	for offset := 0; offset <= len(content)-len(needle); {
		idx := strings.Index(content[offset:], needle)
		if idx < 0 {
			break
		}
		start := offset + idx
		matches = append(matches, start)
		if len(matches) >= limit {
			break
		}
		offset = start + len(needle)
	}
	return matches
}

type editMatchContext struct {
	Line             int    `json:"line"`
	Column           int    `json:"column"`
	ContextStartLine int    `json:"context_start_line"`
	Context          string `json:"context"`
	ContextTruncated bool   `json:"context_truncated"`
}

func editMatchContexts(base string, matches []int) []editMatchContext {
	const contextBytes = 512
	out := make([]editMatchContext, 0, len(matches))
	for _, off := range matches {
		start, end := max(0, off-contextBytes/2), min(len(base), off+contextBytes/2)
		for start < off && !utf8.RuneStart(base[start]) {
			start++
		}
		for end < len(base) && !utf8.RuneStart(base[end]) {
			end--
		}
		line := 1 + strings.Count(base[:off], "\n")
		lineStart := strings.LastIndexByte(base[:off], '\n') + 1
		out = append(out, editMatchContext{
			Line: line, Column: 1 + utf8.RuneCountInString(base[lineStart:off]),
			ContextStartLine: line - strings.Count(base[start:off], "\n"),
			Context:          base[start:end], ContextTruncated: start > 0 || end < len(base),
		})
	}
	return out
}
