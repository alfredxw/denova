package agentrun

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	workspacelayout "denova/internal/workspace"

	publictools "github.com/alfredxw/denova/agent/tool/builtin"
)

const (
	defaultRunTraceLimit     = 20
	maxRunTraceLimit         = 100
	defaultRunTraceRecordCap = 500
	maxRunTraceRecordBytes   = 64 * 1024 * 1024
)

type (
	TraceLocation     struct{ Workspace, StateRoot string }
	RunTraceReference struct {
		ID           string `json:"id"`
		SessionID    string `json:"session_id"`
		AgentName    string `json:"agent_name"`
		ParentCallID string `json:"parent_call_id,omitempty"`
	}
	RunTraceSummary struct {
		ID                    string              `json:"id"`
		CreatedAt             time.Time           `json:"created_at"`
		Path                  string              `json:"path"`
		Status                string              `json:"status"`
		Reason                string              `json:"reason,omitempty"`
		Events                int                 `json:"events"`
		ContextParts          int                 `json:"context_parts"`
		ProjectID             string              `json:"project_id,omitempty"`
		TaskID                string              `json:"task_id,omitempty"`
		AgentKind             string              `json:"agent_kind,omitempty"`
		AgentName             string              `json:"agent_name,omitempty"`
		ParentRunID           string              `json:"parent_run_id,omitempty"`
		ChildRuns             []RunTraceReference `json:"child_runs,omitempty"`
		SessionID             string              `json:"session_id,omitempty"`
		StoryID               string              `json:"story_id,omitempty"`
		BranchID              string              `json:"branch_id,omitempty"`
		TurnID                string              `json:"turn_id,omitempty"`
		MaintenanceTask       string              `json:"maintenance_task,omitempty"`
		Phase                 string              `json:"phase,omitempty"`
		ToolCalls             int                 `json:"tool_calls,omitempty"`
		ToolSuccesses         int                 `json:"tool_successes,omitempty"`
		ToolBlocked           int                 `json:"tool_blocked,omitempty"`
		ToolErrors            int                 `json:"tool_errors,omitempty"`
		ToolTruncated         int                 `json:"tool_truncated,omitempty"`
		InvalidToolArgs       int                 `json:"invalid_tool_args,omitempty"`
		ToolDomainAccepted    int                 `json:"tool_domain_accepted,omitempty"`
		ToolDomainRejected    int                 `json:"tool_domain_rejected,omitempty"`
		ToolDomainPending     int                 `json:"tool_domain_pending,omitempty"`
		ToolDomainDiagnostics int                 `json:"tool_domain_diagnostics,omitempty"`
		LLMCalls              int                 `json:"llm_calls,omitempty"`
		PromptTokens          int                 `json:"prompt_tokens,omitempty"`
		CachedPromptTokens    int                 `json:"cached_prompt_tokens,omitempty"`
		UncachedPromptTokens  int                 `json:"uncached_prompt_tokens,omitempty"`
		CacheHitRate          float64             `json:"cache_hit_rate,omitempty"`
		DurationMS            int64               `json:"duration_ms,omitempty"`
		Mutations             int                 `json:"mutations,omitempty"`
		VerificationStatus    string              `json:"verification_status,omitempty"`
		Recoverable           bool                `json:"recoverable,omitempty"`
		ContentCaptured       bool                `json:"content_captured,omitempty"`
	}
	RunTrace struct {
		Summary   RunTraceSummary   `json:"summary"`
		Children  []RunTraceSummary `json:"children,omitempty"`
		Records   []RunTraceRecord  `json:"records"`
		Truncated bool              `json:"truncated"`
	}
	RunTraceExport struct {
		Filename string
		Data     []byte
	}
	RunTraceRecord struct {
		Type      string         `json:"type"`
		RunID     string         `json:"run_id"`
		CreatedAt time.Time      `json:"created_at"`
		Data      map[string]any `json:"data,omitempty"`
	}
)

var tracePhaseByRecord = map[string]string{
	"run_created": "created", "context_ledger": "context_ready", "context_build": "context_ready",
	"llm_call": "model_running", "tool_decision": "tool_running",
	"mutations": "verifying", "post_run_verification": "verified", "run_finished": "finished",
}

func ListRunTraces(location TraceLocation, limit int) ([]RunTraceSummary, error) {
	files, err := sortedTraceFiles(runTraceDirs(location))
	if err != nil || len(files) == 0 {
		return nil, err
	}
	if limit <= 0 {
		limit = defaultRunTraceLimit
	}
	files = files[:min(len(files), min(limit, maxRunTraceLimit))]
	result := make([]RunTraceSummary, 0, len(files))
	for _, file := range files {
		if summary, _, err := scanRunTraceFile(file, nil); err == nil {
			result = append(result, summary)
		}
	}
	return result, nil
}
func ReadRunTrace(location TraceLocation, id string) (trace RunTrace, err error) {
	path, err := resolveRunTracePath(location, id)
	if err != nil {
		return
	}
	var tail []RunTraceRecord
	head, tailCap := defaultRunTraceRecordCap/2, defaultRunTraceRecordCap-defaultRunTraceRecordCap/2-1
	summary, total, err := scanRunTraceFile(path, func(_ int, record RunTraceRecord) error {
		if !trace.Truncated && len(trace.Records) < defaultRunTraceRecordCap {
			trace.Records = append(trace.Records, record)
			return nil
		}
		if !trace.Truncated {
			trace.Truncated, tail, trace.Records = true, append(tail, trace.Records[head:]...), trace.Records[:head]
		}
		if tail = append(tail, record); len(tail) > tailCap {
			tail = tail[len(tail)-tailCap:]
		}
		return nil
	})
	if err != nil {
		return RunTrace{}, err
	}
	trace.Summary = summary
	if trace.Truncated {
		trace.Records = append(append(trace.Records, RunTraceRecord{
			Type: "trace_truncated_gap", RunID: summary.ID, CreatedAt: summary.CreatedAt,
			Data: map[string]any{"omitted_records": max(0, total-len(trace.Records)-len(tail)), "record_cap": defaultRunTraceRecordCap},
		}), tail...)
	}
	for _, child := range trace.Summary.ChildRuns {
		s, _, childErr := ScanRunTrace(location, child.ID, nil)
		if childErr != nil {
			if !os.IsNotExist(childErr) {
				slog.Warn("[trajectory] child Run trace read failed", "run_id", id, "child_run_id", child.ID, "error", childErr)
			}
			s = RunTraceSummary{ID: child.ID, AgentName: child.AgentName, SessionID: child.SessionID, Status: "unavailable"}
		}
		s.Path = ""
		trace.Children = append(trace.Children, s)
	}
	return trace, nil
}
func ExportRunTrace(location TraceLocation, id string) (RunTraceExport, error) {
	path, err := resolveRunTracePath(location, id)
	if err != nil {
		return RunTraceExport{}, err
	}
	data, err := os.ReadFile(path)
	return RunTraceExport{Filename: filepath.Base(path), Data: data}, err
}
func ScanRunTrace(location TraceLocation, id string, visit func(int, RunTraceRecord) error) (RunTraceSummary, int, error) {
	path, err := resolveRunTracePath(location, id)
	if err != nil {
		return RunTraceSummary{}, 0, err
	}
	return scanRunTraceFile(path, visit)
}
func resolveRunTracePath(location TraceLocation, id string) (string, error) {
	if id = strings.TrimSpace(id); id == "" || strings.ContainsAny(id, `/\`) {
		return "", fmt.Errorf("invalid run id")
	}
	dirs := runTraceDirs(location)
	if len(dirs) == 0 {
		return "", fmt.Errorf("run trace directory unavailable")
	}
	var notFound error
	for _, dir := range dirs {
		path := filepath.Join(dir, id+".jsonl")
		if info, err := os.Stat(path); err == nil {
			if info.IsDir() {
				return "", fmt.Errorf("run trace path is a directory: %s", path)
			}
			return path, nil
		} else if !os.IsNotExist(err) {
			return "", err
		} else {
			notFound = cmp.Or(notFound, err)
		}
	}
	return "", notFound
}
func scanRunTraceFile(path string, visit func(int, RunTraceRecord) error) (summary RunTraceSummary, total int, err error) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), maxRunTraceRecordBytes)
	for scanner.Scan() {
		var record RunTraceRecord
		if json.Unmarshal(scanner.Bytes(), &record) != nil {
			continue
		}
		updateRunTraceSummary(&summary, record, path)
		if visit != nil {
			if err = visit(total, record); err != nil {
				return RunTraceSummary{}, 0, fmt.Errorf("visit run trace record %d: %w", total, err)
			}
		}
		total++
	}
	summary.ID, summary.Path = cmp.Or(summary.ID, strings.TrimSuffix(filepath.Base(path), ".jsonl")), cmp.Or(summary.Path, path)
	return summary, total, scanner.Err()
}
func TaskRunTraceReferences(result string) (refs []RunTraceReference) {
	var resp struct {
		Results []struct {
			Task *publictools.Task    `json:"task"`
			Ref  *publictools.TaskRef `json:"ref"`
		} `json:"results"`
	}
	if json.Unmarshal([]byte(result), &resp) != nil {
		return nil
	}
	for _, item := range resp.Results {
		ref := item.Ref
		if ref == nil && item.Task != nil {
			ref = &item.Task.Ref
		}
		if ref != nil && ref.Run != "" && ref.Session != "" {
			refs = append(refs, RunTraceReference{ID: ref.Run, SessionID: ref.Session, AgentName: ref.Agent})
		}
	}
	return refs
}
func appendChildRunReference(s *RunTraceSummary, child RunTraceReference) {
	if child.ID == "" || child.ID == s.ID {
		return
	}
	if i := slices.IndexFunc(s.ChildRuns, func(c RunTraceReference) bool { return c.ID == child.ID }); i >= 0 {
		s.ChildRuns[i].ParentCallID = cmp.Or(s.ChildRuns[i].ParentCallID, child.ParentCallID)
	} else {
		s.ChildRuns = append(s.ChildRuns, child)
	}
}
func updateRunTraceSummary(s *RunTraceSummary, rec RunTraceRecord, path string) {
	s.ID, s.Path = cmp.Or(s.ID, rec.RunID), path
	if s.CreatedAt.IsZero() || rec.CreatedAt.Before(s.CreatedAt) {
		s.CreatedAt = rec.CreatedAt
	}
	if phase, ok := tracePhaseByRecord[rec.Type]; ok {
		s.Phase = phase
	}
	d := rec.Data
	switch rec.Type {
	case "parent_run":
		s.ParentRunID = stringField(d, "id")
	case "child_run":
		appendChildRunReference(s, RunTraceReference{stringField(d, "id"), stringField(d, "session_id"), stringField(d, "agent_name"), stringField(d, "parent_call_id")})
	case "tool_output":
		if c, _ := d["content"].(map[string]any); c != nil && (stringField(c, "tool_name") == "send" || stringField(c, "tool_name") == "task") {
			for _, child := range TaskRunTraceReferences(stringField(c, "result")) {
				child.ParentCallID = stringField(c, "execution_id")
				appendChildRunReference(s, child)
			}
		}
	case "llm_input":
		s.ContentCaptured = true
	case "run_created":
		s.ProjectID, s.TaskID, s.AgentKind, s.AgentName, s.SessionID = stringField(d, "project_id"), stringField(d, "task_id"), stringField(d, "agent_kind"), stringField(d, "agent_name"), stringField(d, "session_id")
		fallthrough
	case "run_context":
		s.StoryID, s.BranchID = cmp.Or(stringField(d, "story_id"), s.StoryID), cmp.Or(stringField(d, "branch_id"), s.BranchID)
		s.TurnID, s.MaintenanceTask = cmp.Or(stringField(d, "turn_id"), s.TurnID), cmp.Or(stringField(d, "maintenance_task"), s.MaintenanceTask)
	case "event":
		s.Events++
	case "context_ledger":
		if parts, ok := d["parts"].([]any); ok {
			s.ContextParts += len(parts)
		}
	case "llm_call":
		s.LLMCalls++
		runTraceAddLLMTokenUsage(s, d)
	case "tool_decision":
		s.ToolCalls++
		if dec, _ := d["decision"].(map[string]any); dec != nil {
			if r := stringField(dec, "reason"); strings.Contains(r, "参数不是完整 JSON 对象") || strings.Contains(r, "Tool arguments must be a complete JSON object") {
				s.InvalidToolArgs++
			}
		}
	case "tool_execution":
		if res, _ := d["result"].(map[string]any); res != nil {
			if ptr := map[string]*int{"success": &s.ToolSuccesses, "blocked": &s.ToolBlocked, "error": &s.ToolErrors}[stringField(res, "status")]; ptr != nil {
				*ptr++
			}
			if ptr := map[string]*int{"accepted": &s.ToolDomainAccepted, "rejected": &s.ToolDomainRejected, "pending": &s.ToolDomainPending}[stringField(res, "domain_status")]; ptr != nil {
				*ptr++
			}
			if truncated, _ := res["truncated"].(bool); truncated {
				s.ToolTruncated++
			}
			s.ToolDomainDiagnostics += int(intField(res, "domain_diagnostic_count"))
		}
	case "mutations":
		if mutations, ok := d["mutations"].([]any); ok {
			s.Mutations += len(mutations)
		}
	case "post_run_verification":
		if v, _ := d["verification"].(map[string]any); v != nil {
			s.VerificationStatus = stringField(v, "status")
		}
	case "run_finished":
		s.Status, s.Reason = cmp.Or(stringField(d, "status"), s.Status), cmp.Or(stringField(d, "reason"), s.Reason)
	case "agent_run":
		s.Status, s.DurationMS = cmp.Or(stringField(d, "status"), s.Status), cmp.Or(intField(d, "duration_ms"), s.DurationMS)
	}
	if s.Status = cmp.Or(s.Status, "running"); s.Status == "running" {
		s.Recoverable = true
	}
}
func runTraceAddLLMTokenUsage(s *RunTraceSummary, data map[string]any) {
	m, _ := data["attrs"].(map[string]any)
	if _, hasU := m["uncached_prompt_tokens"].(float64); !hasU && intField(m, "prompt_tokens") == 0 && intField(m, "cached_prompt_tokens") == 0 {
		m = data
	}
	prompt, cached, uncached := int(intField(m, "prompt_tokens")), int(intField(m, "cached_prompt_tokens")), int(intField(m, "uncached_prompt_tokens"))
	if _, hasU := m["uncached_prompt_tokens"].(float64); !hasU && prompt > 0 {
		uncached = UncachedPromptTokens(prompt, cached)
	}
	if prompt <= 0 && cached <= 0 && uncached <= 0 {
		return
	}
	s.PromptTokens, s.CachedPromptTokens, s.UncachedPromptTokens = s.PromptTokens+prompt, s.CachedPromptTokens+cached, s.UncachedPromptTokens+uncached
	if s.PromptTokens > 0 {
		s.CacheHitRate = RoundRatio(float64(s.CachedPromptTokens) / float64(s.PromptTokens))
	}
}
func intField(data map[string]any, key string) int64     { v, _ := data[key].(float64); return int64(v) }
func stringField(data map[string]any, key string) string { v, _ := data[key].(string); return v }
func runTraceDirs(loc TraceLocation) (dirs []string) {
	if sr := strings.TrimSpace(loc.StateRoot); sr != "" {
		dirs = append(dirs, filepath.Clean(filepath.Join(sr, "runs")))
	}
	if ws := strings.TrimSpace(loc.Workspace); ws != "" {
		if dir := filepath.Clean(workspacelayout.Path(ws, "runs")); dir != "." && !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}
