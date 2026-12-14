package agentrun

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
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

type TraceLocation struct {
	Workspace string
	StateRoot string
}

type RunTraceReference struct {
	ID           string `json:"id"`
	SessionID    string `json:"session_id"`
	AgentName    string `json:"agent_name"`
	ParentCallID string `json:"parent_call_id,omitempty"`
}

type RunTraceSummary struct {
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

type RunTrace struct {
	Summary   RunTraceSummary   `json:"summary"`
	Children  []RunTraceSummary `json:"children,omitempty"`
	Records   []RunTraceRecord  `json:"records"`
	Truncated bool              `json:"truncated"`
}

type RunTraceExport struct {
	Filename string
	Data     []byte
}

type RunTraceRecord struct {
	Type      string         `json:"type"`
	RunID     string         `json:"run_id"`
	CreatedAt time.Time      `json:"created_at"`
	Data      map[string]any `json:"data,omitempty"`
}

type RunTraceVisitor func(index int, record RunTraceRecord) error

func ListRunTraces(location TraceLocation, limit int) ([]RunTraceSummary, error) {
	dirs := runTraceDirs(location)
	if len(dirs) == 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = defaultRunTraceLimit
	}
	limit = min(limit, maxRunTraceLimit)

	filesByID := make(map[string]string)
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.IsDir() || filepath.Ext(entry.Name()) != ".jsonl" {
				continue
			}
			id := strings.TrimSuffix(entry.Name(), ".jsonl")
			if _, exists := filesByID[id]; !exists {
				filesByID[id] = filepath.Join(dir, entry.Name())
			}
		}
	}
	files := make([]string, 0, len(filesByID))
	for _, file := range filesByID {
		files = append(files, file)
	}
	sort.Slice(files, func(i, j int) bool {
		left, _ := os.Stat(files[i])
		right, _ := os.Stat(files[j])
		if left == nil || right == nil {
			return files[i] > files[j]
		}
		return left.ModTime().After(right.ModTime())
	})
	if len(files) > limit {
		files = files[:limit]
	}
	result := make([]RunTraceSummary, 0, len(files))
	for _, file := range files {
		if trace, err := readRunTraceFile(file, defaultRunTraceRecordCap); err == nil {
			result = append(result, trace.Summary)
		}
	}
	return result, nil
}

func ReadRunTrace(location TraceLocation, id string) (RunTrace, error) {
	path, err := resolveRunTracePath(location, id)
	if err != nil {
		return RunTrace{}, err
	}
	trace, err := readRunTraceFile(path, defaultRunTraceRecordCap)
	if err != nil {
		return RunTrace{}, err
	}
	for _, child := range trace.Summary.ChildRuns {
		summary, _, childErr := ScanRunTrace(location, child.ID, nil)
		if childErr != nil {
			if !os.IsNotExist(childErr) {
				slog.Warn("[trajectory] child Run trace read failed", "run_id", id, "child_run_id", child.ID, "error", childErr)
			}
			summary = RunTraceSummary{ID: child.ID, AgentName: child.AgentName, SessionID: child.SessionID, Status: "unavailable"}
		}
		summary.Path = ""
		trace.Children = append(trace.Children, summary)
	}
	return trace, nil
}

func ExportRunTrace(location TraceLocation, id string) (RunTraceExport, error) {
	path, err := resolveRunTracePath(location, id)
	if err != nil {
		return RunTraceExport{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return RunTraceExport{}, err
	}
	return RunTraceExport{Filename: filepath.Base(path), Data: data}, nil
}

func ScanRunTrace(location TraceLocation, id string, visit RunTraceVisitor) (RunTraceSummary, int, error) {
	path, err := resolveRunTracePath(location, id)
	if err != nil {
		return RunTraceSummary{}, 0, err
	}
	return scanRunTraceFile(path, visit)
}

func resolveRunTracePath(location TraceLocation, id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" || strings.ContainsAny(id, `/\`) {
		return "", fmt.Errorf("invalid run id")
	}
	dirs := runTraceDirs(location)
	if len(dirs) == 0 {
		return "", fmt.Errorf("run trace directory unavailable")
	}
	var notFound error
	for _, dir := range dirs {
		path := filepath.Join(dir, id+".jsonl")
		info, err := os.Stat(path)
		if err == nil {
			if info.IsDir() {
				return "", fmt.Errorf("run trace path is a directory: %s", path)
			}
			return path, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		if notFound == nil {
			notFound = err
		}
	}
	return "", notFound
}

func scanRunTraceFile(path string, visit RunTraceVisitor) (RunTraceSummary, int, error) {
	file, err := os.Open(path)
	if err != nil {
		return RunTraceSummary{}, 0, err
	}
	defer file.Close()

	var summary RunTraceSummary
	total := 0
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), maxRunTraceRecordBytes)
	for scanner.Scan() {
		var record RunTraceRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			continue
		}
		updateRunTraceSummary(&summary, record, path)
		if visit != nil {
			if err := visit(total, record); err != nil {
				return RunTraceSummary{}, 0, fmt.Errorf("visit run trace record %d: %w", total, err)
			}
		}
		total++
	}
	if err := scanner.Err(); err != nil {
		return RunTraceSummary{}, 0, err
	}
	if summary.ID == "" {
		summary.ID = strings.TrimSuffix(filepath.Base(path), ".jsonl")
	}
	if summary.Path == "" {
		summary.Path = path
	}
	return summary, total, nil
}

func readRunTraceFile(path string, recordCap int) (RunTrace, error) {
	var (
		trace RunTrace
		tail  []RunTraceRecord
	)
	tailCap := 0
	if recordCap > 2 {
		tailCap = recordCap - recordCap/2 - 1
	}
	trimTail := func() {
		if len(tail) > tailCap {
			tail = tail[len(tail)-tailCap:]
		}
	}
	summary, totalRecords, err := scanRunTraceFile(path, func(_ int, record RunTraceRecord) error {
		if recordCap <= 0 {
			trace.Records = append(trace.Records, record)
			return nil
		}
		if trace.Truncated {
			tail = append(tail, record)
			trimTail()
			return nil
		}
		if len(trace.Records) < recordCap {
			trace.Records = append(trace.Records, record)
			return nil
		}
		trace.Truncated = true
		headCap := recordCap / 2
		tail = append(append(tail, trace.Records[headCap:]...), record)
		trace.Records = trace.Records[:headCap]
		trimTail()
		return nil
	})
	if err != nil {
		return RunTrace{}, err
	}
	trace.Summary = summary
	if trace.Truncated {
		omitted := max(0, totalRecords-len(trace.Records)-len(tail))
		trace.Records = append(trace.Records, RunTraceRecord{
			Type: "trace_truncated_gap", RunID: trace.Summary.ID, CreatedAt: trace.Summary.CreatedAt,
			Data: map[string]any{"omitted_records": omitted, "record_cap": recordCap},
		})
		trace.Records = append(trace.Records, tail...)
	}
	return trace, nil
}

func TaskRunTraceReferences(result string) []RunTraceReference {
	var response struct {
		Results []struct {
			Task *publictools.Task    `json:"task"`
			Ref  *publictools.TaskRef `json:"ref"`
		} `json:"results"`
	}
	if json.Unmarshal([]byte(result), &response) != nil {
		return nil
	}
	var references []RunTraceReference
	for _, item := range response.Results {
		ref := item.Ref
		if ref == nil && item.Task != nil {
			ref = &item.Task.Ref
		}
		if ref != nil && ref.Run != "" && ref.Session != "" {
			references = append(references, RunTraceReference{ID: ref.Run, SessionID: ref.Session, AgentName: ref.Agent})
		}
	}
	return references
}

func appendChildRunReference(summary *RunTraceSummary, child RunTraceReference) {
	if child.ID == "" || child.ID == summary.ID {
		return
	}
	for index, existing := range summary.ChildRuns {
		if existing.ID == child.ID {
			if existing.ParentCallID == "" {
				summary.ChildRuns[index].ParentCallID = child.ParentCallID
			}
			return
		}
	}
	summary.ChildRuns = append(summary.ChildRuns, child)
}

func updateRunTraceSummary(summary *RunTraceSummary, record RunTraceRecord, path string) {
	if summary.ID == "" {
		summary.ID = record.RunID
	}
	if summary.CreatedAt.IsZero() || record.CreatedAt.Before(summary.CreatedAt) {
		summary.CreatedAt = record.CreatedAt
	}
	summary.Path = path
	switch record.Type {
	case "parent_run":
		summary.ParentRunID = stringField(record.Data, "id")
	case "child_run":
		appendChildRunReference(summary, RunTraceReference{
			ID: stringField(record.Data, "id"), SessionID: stringField(record.Data, "session_id"),
			AgentName: stringField(record.Data, "agent_name"), ParentCallID: stringField(record.Data, "parent_call_id"),
		})
	case "tool_output":
		if content, _ := record.Data["content"].(map[string]any); content != nil {
			if name := stringField(content, "tool_name"); name == "send" || name == "task" {
				for _, child := range TaskRunTraceReferences(stringField(content, "result")) {
					child.ParentCallID = stringField(content, "execution_id")
					appendChildRunReference(summary, child)
				}
			}
		}
	case "llm_input":
		summary.ContentCaptured = true
	case "run_created":
		summary.ProjectID = stringField(record.Data, "project_id")
		summary.TaskID = stringField(record.Data, "task_id")
		summary.AgentKind = stringField(record.Data, "agent_kind")
		summary.AgentName = stringField(record.Data, "agent_name")
		summary.SessionID = stringField(record.Data, "session_id")
		summary.StoryID = stringField(record.Data, "story_id")
		summary.BranchID = stringField(record.Data, "branch_id")
		summary.TurnID = stringField(record.Data, "turn_id")
		summary.MaintenanceTask = stringField(record.Data, "maintenance_task")
		summary.Phase = "created"
	case "event":
		summary.Events++
	case "context_ledger":
		if parts, ok := record.Data["parts"].([]any); ok {
			summary.ContextParts += len(parts)
		}
		summary.Phase = "context_ready"
	case "context_build":
		summary.Phase = "context_ready"
	case "run_context":
		for dst, key := range map[*string]string{
			&summary.StoryID: "story_id", &summary.BranchID: "branch_id",
			&summary.TurnID: "turn_id", &summary.MaintenanceTask: "maintenance_task",
		} {
			if value := stringField(record.Data, key); value != "" {
				*dst = value
			}
		}
	case "llm_call":
		summary.LLMCalls++
		runTraceAddLLMTokenUsage(summary, record.Data)
		summary.Phase = "model_running"
	case "tool_decision":
		summary.ToolCalls++
		if decision, ok := record.Data["decision"].(map[string]any); ok {
			reason := stringField(decision, "reason")
			if strings.Contains(reason, "参数不是完整 JSON 对象") || strings.Contains(reason, "Tool arguments must be a complete JSON object") {
				summary.InvalidToolArgs++
			}
		}
		summary.Phase = "tool_running"
	case "tool_execution":
		if result, ok := record.Data["result"].(map[string]any); ok {
			switch stringField(result, "status") {
			case "success":
				summary.ToolSuccesses++
			case "blocked":
				summary.ToolBlocked++
			case "error":
				summary.ToolErrors++
			}
			if truncated, _ := result["truncated"].(bool); truncated {
				summary.ToolTruncated++
			}
			switch stringField(result, "domain_status") {
			case "accepted":
				summary.ToolDomainAccepted++
			case "rejected":
				summary.ToolDomainRejected++
			case "pending":
				summary.ToolDomainPending++
			}
			if diagnostics, ok := numericInt64Field(result, "domain_diagnostic_count"); ok {
				summary.ToolDomainDiagnostics += int(diagnostics)
			}
		}
	case "mutations":
		if mutations, ok := record.Data["mutations"].([]any); ok {
			summary.Mutations += len(mutations)
		}
		summary.Phase = "verifying"
	case "post_run_verification":
		if v, ok := record.Data["verification"].(map[string]any); ok {
			summary.VerificationStatus = stringField(v, "status")
		}
		summary.Phase = "verified"
	case "run_finished":
		if status := stringField(record.Data, "status"); status != "" {
			summary.Status = status
		}
		if reason := stringField(record.Data, "reason"); reason != "" {
			summary.Reason = reason
		}
		summary.Phase = "finished"
	case "agent_run":
		if status := stringField(record.Data, "status"); status != "" {
			summary.Status = status
		}
		if duration, ok := numericInt64Field(record.Data, "duration_ms"); ok {
			summary.DurationMS = duration
		}
	}
	if summary.Status == "" {
		summary.Status = "running"
	}
	if summary.Status == "running" {
		summary.Recoverable = true
	}
}

func runTraceAddLLMTokenUsage(summary *RunTraceSummary, data map[string]any) {
	if summary == nil {
		return
	}
	attrs, _ := data["attrs"].(map[string]any)
	read := func(src map[string]any) (int, int, int, bool) {
		p, _ := numericInt64Field(src, "prompt_tokens")
		c, _ := numericInt64Field(src, "cached_prompt_tokens")
		u, hasU := numericInt64Field(src, "uncached_prompt_tokens")
		return int(p), int(c), int(u), hasU
	}
	prompt, cached, uncached, hasUncached := read(attrs)
	if prompt == 0 && cached == 0 && !hasUncached {
		prompt, cached, uncached, hasUncached = read(data)
	}
	if prompt <= 0 && cached <= 0 && uncached <= 0 {
		return
	}
	if !hasUncached && prompt > 0 {
		uncached = uncachedPromptTokens(prompt, cached)
	}
	summary.PromptTokens += prompt
	summary.CachedPromptTokens += cached
	summary.UncachedPromptTokens += uncached
	if summary.PromptTokens > 0 {
		summary.CacheHitRate = roundRatio(float64(summary.CachedPromptTokens) / float64(summary.PromptTokens))
	}
}

func numericInt64Field(data map[string]any, key string) (int64, bool) {
	if data == nil {
		return 0, false
	}
	switch value := data[key].(type) {
	case int:
		return int64(value), true
	case int64:
		return value, true
	case float64:
		return int64(value), true
	default:
		return 0, false
	}
}

func stringField(data map[string]any, key string) string {
	if data == nil {
		return ""
	}
	value, _ := data[key].(string)
	return value
}

func primaryRunTraceDir(location TraceLocation) string {
	if dirs := runTraceDirs(location); len(dirs) > 0 {
		return dirs[0]
	}
	return ""
}

func runTraceDirs(location TraceLocation) []string {
	dirs := make([]string, 0, 2)
	appendDir := func(dir string) {
		dir = filepath.Clean(strings.TrimSpace(dir))
		if dir == "." || dir == "" {
			return
		}
		for _, existing := range dirs {
			if existing == dir {
				return
			}
		}
		dirs = append(dirs, dir)
	}
	if stateRoot := strings.TrimSpace(location.StateRoot); stateRoot != "" {
		appendDir(filepath.Join(stateRoot, "runs"))
	}
	if workspace := strings.TrimSpace(location.Workspace); workspace != "" {
		appendDir(workspacelayout.Path(workspace, "runs"))
	}
	return dirs
}
