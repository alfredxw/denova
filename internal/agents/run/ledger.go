package agentrun

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	agenttool "denova/internal/agents/tool"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	defaultRunLedgerDir = ".denova/runs"
	traceContentSource  = "agent model boundary"
	traceToolSource     = "agent tool boundary"
	traceContentPurpose = "developer trajectory inspection"
)

type Ledger struct {
	mu       sync.Mutex
	id, path string
	file     *os.File
}

var (
	runMetaKeys = strings.Fields(`project_id task_id agent_kind agent_name session_id review_thread_id story_id branch_id turn_id
		maintenance_task mode source references lore_references style_scenes selections plan_mode writing_skill message_bytes message_chars`)
	ledgerDirectAllowlists = map[string][]string{
		"run_created": runMetaKeys, "run_started": runMetaKeys, "run_context": runMetaKeys,
		"parent_run": {"id"}, "child_run": {"id", "session_id", "agent_name", "parent_call_id"},
		"event": {"event_type", "index"},
	}
	traceAttrAllowlist = strings.Fields(`project_id agent_kind source mode model call_id provider_request_id finish_reason ttft_ms attempt message_count
		tool_count history_messages context_parts message_chars agent_message_chars plan_mode writing_skill prompt_tokens
		cached_prompt_tokens uncached_prompt_tokens completion_tokens reasoning_tokens total_tokens generated_bytes
		tool_name execution_id provider_call_id capability action mutation_scope post_check args_bytes args_complete
		model_finish_reason original_bytes returned_bytes truncated domain_status domain_diagnostic_count retry_modules
		recorded_at status context_window_tokens input_tokens output_tokens cache_read_tokens cache_write_tokens
		cache_write_tokens_known cache_identity_status cache_usage_status cache_miss_reason reason_class phase epoch
		estimated_tokens_before observed_prompt_tokens observed_estimate_tokens tokens_before projected_tokens_before
		reserved_completion_tokens reserved_tool_result_tokens tokens_after projected_tokens_after threshold target_ratio
		recovery_band recovery_target_tokens recovery_band_met degraded source_message_count message_count_before
		message_count_after execution_mode compaction_input_tokens compaction_prompt_tokens checkpoint_output_reserve
		safety_margin_tokens cache_expected_prefix_tokens cache_hit_ratio layer_count consecutive_failures failure_fuse_open`)
	errorClassRules = []struct {
		class   string
		needles []string
	}{
		{"invalid_arguments", []string{"complete json", "invalid argument", "参数不是完整", "schema", "parse"}},
		{"canceled", []string{"cancel", "aborted", "中止"}},
		{"timeout", []string{"deadline", "timeout", "超时"}},
		{"permission_denied", []string{"permission", "denied", "unauthorized", "forbidden"}},
		{"not_found", []string{"not found", "no such", "不存在"}},
		{"conflict", []string{"conflict"}},
		{"panic", []string{"panic"}},
	}
)

func NewLedger(workspace string, policy LedgerPolicy) (*Ledger, error) {
	return NewLedgerForRun(workspace, policy, Options{}, "")
}

func NewLedgerForRun(workspace string, policy LedgerPolicy, options Options, runID string) (*Ledger, error) {
	if !policy.Enabled || traceCaptureOff.Load() || strings.TrimSpace(workspace) == "" {
		return nil, nil
	}
	options, policy.Directory = options.Normalize(workspace), cmp.Or(policy.Directory, defaultRunLedgerDir)
	id := cmp.Or(strings.TrimSpace(runID), NewID("run"))
	if id == "." || id == ".." || strings.ContainsAny(id, `/\\`) {
		return nil, fmt.Errorf("invalid run ledger id")
	}
	dir := filepath.Join(workspace, filepath.FromSlash(policy.Directory))
	if policy.Directory == defaultRunLedgerDir {
		dir = runTraceDirs(TraceLocation{Workspace: workspace, StateRoot: options.StateRoot})[0]
	}
	if err := cmp.Or(os.MkdirAll(dir, 0o700), os.Chmod(dir, 0o700)); err != nil {
		return nil, fmt.Errorf("prepare run ledger dir: %w", err)
	}
	path := filepath.Join(dir, id+".jsonl")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open run ledger: %w", err)
	}
	ledger := &Ledger{id: id, path: path, file: file}
	if err := cmp.Or(file.Chmod(0o600), ledger.Record("run_created", map[string]any{
		"project_id": options.ProjectID, "task_id": options.TaskID, "agent_kind": options.AgentKind,
		"agent_name": options.RootAgentName, "session_id": options.SessionID, "review_thread_id": options.ReviewThreadID,
		"story_id": options.StoryID, "branch_id": options.BranchID, "turn_id": options.TurnID,
		"maintenance_task": options.MaintenanceTask, "mode": options.Mode,
	})); err != nil {
		_ = file.Close()
		return nil, err
	}
	retention := cmp.Or(int(traceRetentionRuns.Load()), defaultTraceRetentionRuns)
	if paths, err := sortedTraceFiles([]string{dir}); err == nil && len(paths) > retention {
		keep := filepath.Clean(path)
		for _, p := range paths[retention:] {
			if filepath.Clean(p) != keep {
				_ = os.Remove(p)
			}
		}
	}
	return ledger, nil
}

func (l *Ledger) ID() string {
	if l != nil {
		return l.id
	}
	return ""
}
func (l *Ledger) Path() string {
	if l != nil {
		return l.path
	}
	return ""
}
func (l *Ledger) RecordToolDecision(d agenttool.Decision) error {
	return l.writeRecord("tool_decision", map[string]any{"decision": toolDecisionAttrs(d)})
}
func (l *Ledger) RecordToolExecution(r agenttool.ExecutionRecord) error {
	return l.writeRecord("tool_execution", map[string]any{"result": toolExecutionAttrs(r)})
}
func (l *Ledger) RecordTraceSpan(span TraceSpanRecord) error {
	span.Name = cmp.Or(strings.TrimSpace(span.Name), "trace_span")
	attrs := selectLedgerFields(span.Attrs, traceAttrAllowlist...)
	if class := cmp.Or(errorClass(stringField(span.Attrs, "error")), errorClass(stringField(span.Attrs, "reason"))); class != "" {
		attrs["error_class"] = class
	}
	return l.writeRecord(span.Name, map[string]any{
		"trace_id": strings.TrimSpace(span.TraceID), "span_id": strings.TrimSpace(span.SpanID),
		"parent_span_id": strings.TrimSpace(span.ParentSpanID), "name": span.Name, "status": strings.TrimSpace(span.Status),
		"started_at": span.StartedAt, "ended_at": span.EndedAt, "duration_ms": span.DurationMS,
		"attrs": attrs, "error_class": errorClass(span.Error),
	})
}
func (l *Ledger) recordTraceContent(typ, traceID, spanID, callID string, payload map[string]any) error {
	return l.writeRecord(typ, map[string]any{"trace_id": strings.TrimSpace(traceID), "span_id": strings.TrimSpace(spanID), "call_id": strings.TrimSpace(callID), "content": payload})
}
func (l *Ledger) RecordFinish(status, reason string, generatedBytes int) error {
	return l.writeRecord("run_finished", map[string]any{"status": strings.TrimSpace(status), "generated_bytes": generatedBytes, "reason_class": errorClass(reason)})
}
func (l *Ledger) Record(recordType string, data map[string]any) error {
	keys := ledgerDirectAllowlists[strings.TrimSpace(recordType)]
	if len(keys) == 0 {
		keys = []string{"status", "phase", "count", "duration_ms"}
	}
	return l.writeRecord(recordType, selectLedgerFields(data, keys...))
}
func (l *Ledger) writeRecord(recordType string, data map[string]any) error {
	if l == nil || l.file == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	encoded, err := json.Marshal(RunTraceRecord{Type: recordType, RunID: l.id, CreatedAt: time.Now().UTC(), Data: compactLedgerMap(data)})
	if err == nil {
		_, err = l.file.Write(append(encoded, '\n'))
	}
	return err
}
func (l *Ledger) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.file.Close()
	l.file = nil
	return err
}

func toolDecisionAttrs(d agenttool.Decision) map[string]any {
	rc, reason := errorClass(d.Reason), ""
	if rc == "invalid_arguments" {
		reason = "Tool arguments must be a complete JSON object"
	}
	return compactLedgerMap(map[string]any{
		"tool_name": d.ToolName, "provider_call_id": d.ProviderCallID, "execution_id": d.ExecutionID,
		"source": d.Source, "capability": d.Capability, "action": d.Action,
		"mutation_scope": d.MutationScope, "post_check": d.PostCheck, "args_bytes": d.ArgsBytes,
		"args_complete": d.ArgsComplete, "model_finish_reason": d.ModelFinishReason, "reason_class": rc, "reason": reason,
	})
}
func toolExecutionAttrs(r agenttool.ExecutionRecord) map[string]any {
	return compactLedgerMap(map[string]any{
		"tool_name": r.ToolName, "provider_call_id": r.ProviderCallID, "execution_id": r.ExecutionID,
		"status": r.Status, "synthetic_reason": r.SyntheticReason, "domain_status": r.DomainStatus,
		"domain_diagnostic_count": r.DomainDiagnosticCount, "retry_modules": r.RetryModules,
		"capability": r.Capability, "original_bytes": r.OriginalBytes, "returned_bytes": r.ReturnedBytes,
		"truncated": r.Truncated, "args_bytes": r.ArgsBytes, "args_complete": r.ArgsComplete,
		"model_finish_reason": r.ModelFinishReason, "review_status": r.ReviewStatus, "apply_state": r.ApplyState,
		"mutation_receipt_schema": r.MutationReceiptSchema, "lore_item_count": len(r.LoreItemIDs),
		"deleted_lore_item_count": len(r.DeletedLoreItemIDs), "error_class": errorClass(r.Error),
	})
}
func selectLedgerFields(data map[string]any, keys ...string) map[string]any {
	out := make(map[string]any, len(keys))
	for _, key := range keys {
		switch x := data[key].(type) {
		case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, json.Number:
			out[key] = x
		case string:
			if len(x) <= 512 {
				out[key] = x
			}
		case *bool:
			if x != nil {
				out[key] = x
			}
		case []string:
			if len(x) <= 64 && !slices.ContainsFunc(x, func(s string) bool { return len(s) > 128 }) {
				out[key] = x
			}
		}
	}
	return compactLedgerMap(out)
}
func compactLedgerMap(data map[string]any) map[string]any {
	maps.DeleteFunc(data, func(_ string, v any) bool {
		switch x := v.(type) {
		case nil:
			return true
		case string:
			return strings.TrimSpace(x) == ""
		case int:
			return x == 0
		case []string:
			return len(x) == 0
		default:
			return false
		}
	})
	return data
}
func errorClass(value string) string {
	if value = strings.ToLower(strings.TrimSpace(value)); value == "" {
		return ""
	}
	for _, rule := range errorClassRules {
		if slices.ContainsFunc(rule.needles, func(n string) bool { return strings.Contains(value, n) }) {
			return rule.class
		}
	}
	return "failure"
}
func sortedTraceFiles(dirs []string) ([]string, error) {
	type traceFile struct {
		path    string
		modTime time.Time
	}
	seen, files := map[string]bool{}, []traceFile{}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		for _, e := range entries {
			if id, ok := strings.CutSuffix(e.Name(), ".jsonl"); ok && !e.IsDir() && !seen[id] {
				seen[id] = true
				var mod time.Time
				if info, err := e.Info(); err == nil {
					mod = info.ModTime()
				}
				files = append(files, traceFile{filepath.Join(dir, e.Name()), mod})
			}
		}
	}
	slices.SortFunc(files, func(a, b traceFile) int {
		if a.modTime.IsZero() || b.modTime.IsZero() {
			return strings.Compare(b.path, a.path)
		}
		return b.modTime.Compare(a.modTime)
	})
	paths := make([]string, len(files))
	for i, tf := range files {
		paths[i] = tf.path
	}
	return paths, nil
}
func emitTraceContent(span *Span, recordType, callID string, payload map[string]any) {
	if span != nil && span.ledger != nil && traceContentCapture.Load() {
		if err := span.ledger.recordTraceContent(recordType, span.span.TraceID, span.span.SpanID, callID, payload); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-trace] developer content write failed record_type=%s call_id=%s error_class=%s", recordType, strings.TrimSpace(callID), errorClass(err.Error())))
		}
	}
}
func ToolNamesFromCalls(calls []agentschema.ToolCall) (names []string) {
	for _, c := range calls {
		if name := strings.TrimSpace(c.Function.Name); name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}
func UncachedPromptTokens(prompt, cached int) int { return max(0, prompt-max(0, cached)) }
func RoundRatio(v float64) float64 {
	if v <= 0 {
		return 0
	}
	return math.Round(v*10000) / 10000
}
