package toolresult

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"denova/config"
	workspacefs "denova/internal/workspace/fs"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	retainedToolArgumentsSchema     = "tool_call.arguments.v1"
	retainedContextProjectionBytes  = 256 * 1024
	retainedContextCollectionValues = 64

	ReceiptSchema              = "tool_result.receipt.v2"
	ContextStringMaxBytes      = 4 * 1024
	RedactedValue              = "[redacted from retained tool context]"
	TargetTruncationMarker     = "...[truncated]"
	ProtectedArgumentsMaxBytes = 4 * 1024
	ProtectedOutcomeMaxBytes   = 8 * 1024
)

type Receipt struct {
	Schema          string                          `json:"schema"`
	ToolName        string                          `json:"tool_name"`
	Status          agentschema.ToolResultStatus    `json:"status"`
	SyntheticReason agentschema.ToolSyntheticReason `json:"synthetic_reason,omitempty"`
	Source          agenttool.ToolSource            `json:"source"`
	MutationScope   agenttool.ToolMutationScope     `json:"mutation_scope"`
	Recovery        agenttool.ToolRecoveryClass     `json:"recovery"`
	Target          string                          `json:"target,omitempty"`
	IdempotencyKey  string                          `json:"idempotency_key,omitempty"`
	OriginalBytes   int                             `json:"original_bytes,omitempty"`
	ModelTruncated  bool                            `json:"model_truncated,omitempty"`
	Details         json.RawMessage                 `json:"details,omitempty"`
	Diagnostic      *retainedTextProjection         `json:"diagnostic,omitempty"`
	SourceIDs       []string                        `json:"source_ids,omitempty"`
	Names           []string                        `json:"names,omitempty"`
	Artifacts       []ArtifactReceipt               `json:"artifacts,omitempty"`
	Note            string                          `json:"note"`
}

type ArtifactReceipt struct {
	Purpose         agentschema.ToolArtifactPurpose `json:"purpose,omitempty"`
	ReadablePath    string                          `json:"readable_path"`
	ContentType     string                          `json:"content_type,omitempty"`
	EstimatedBytes  int64                           `json:"estimated_bytes,omitempty"`
	EstimatedTokens int                             `json:"estimated_tokens,omitempty"`
}

type retainedTextProjection struct {
	Preview       string `json:"preview"`
	OriginalBytes int    `json:"original_bytes"`
	Omitted       bool   `json:"omitted"`
}

// ProjectReceipt attaches continuity evidence for protected, mutating, unresolved, or artifact-backed results.
func ProjectReceipt(manifest Manifest, arguments string, result agentschema.ToolResult) agentschema.ToolResult {
	protected := result.ResultRetention == agentschema.ToolResultProtected ||
		result.Status != agentschema.ToolResultSuccess || result.SyntheticReason != "" ||
		manifest.MutationScope != agenttool.ToolMutationNone ||
		result.Metadata.ArtifactPersistence != nil || len(result.Artifacts) > 0
	if !protected {
		result.ProtectedReceipt = nil
		return result
	}
	fieldLimit := firstPositive(manifest.MaxResultBytes)
	receipt := &agentschema.ToolResultProtectedReceipt{
		SanitizedArguments: projectRetainedToolArguments(arguments, min(ProtectedArgumentsMaxBytes, fieldLimit)),
		Outcome:            projectProtectedOutcome(manifest, result, min(ProtectedOutcomeMaxBytes, fieldLimit)),
	}
	if receipt.SanitizedArguments == "" && receipt.Outcome == "" {
		result.ProtectedReceipt = nil
	} else {
		result.ProtectedReceipt = receipt
	}
	return result
}

func projectProtectedOutcome(manifest Manifest, result agentschema.ToolResult, limit int) string {
	isLore := manifest.Capability == config.AgentToolLoreRead || manifest.Capability == config.AgentToolLoreWrite
	artifacts, hasRecoverable := ArtifactReceipts(result.Artifacts), false
	for _, a := range result.Artifacts {
		a = CanonicalArtifact(a)
		if a.Complete && a.ContentType != "" && retainedArtifactPathAllowed(a.ReadablePath) && RecoverableArtifactPurpose(a.Purpose) {
			hasRecoverable = true
			break
		}
	}
	note := "The result body was available in the source turn; this stable receipt preserves the outcome and recovery metadata."
	switch {
	case hasRecoverable:
		note = "The complete tool output is stored in the referenced artifact; retrieve it only if exact evidence is needed."
	case isLore || manifest.Source == agenttool.ToolSourceRead || manifest.Source == agenttool.ToolSourceHistory || manifest.Source == agenttool.ToolSourceWeb:
		note = "The result body was available in the source turn and is omitted across turns; repeat the retained call if exact evidence is needed."
	}
	rec := Receipt{
		Schema: ReceiptSchema, ToolName: manifest.Name, Status: result.Status, SyntheticReason: result.SyntheticReason,
		Source: manifest.Source, MutationScope: manifest.MutationScope, Recovery: manifest.Recovery,
		Target: projectRetainedTarget(result.Metadata.Target), IdempotencyKey: result.Metadata.IdempotencyKey,
		OriginalBytes: result.Metadata.OriginalModelBytes, ModelTruncated: result.Metadata.ModelTruncated,
		Artifacts: artifacts, Note: note,
	}
	if len(result.Details) > 0 {
		rec.Details = compactRetainedJSON(json.RawMessage(workspacefs.ToolReceiptForModel(manifest.Name, string(result.Details))))
	}
	if isLore && result.Status == agentschema.ToolResultSuccess {
		rec.SourceIDs, rec.Names = retainedLoreEvidence(result.ModelContent)
	}
	if result.Status != agentschema.ToolResultSuccess {
		rec.Diagnostic = &retainedTextProjection{OriginalBytes: len(strings.ToValidUTF8(result.ModelContent, "\uFFFD")), Omitted: true}
	}
	if b, err := json.Marshal(rec); err == nil && len(b) <= limit {
		return string(b)
	}
	fallback := map[string]any{
		"schema": ReceiptSchema, "tool_name": manifest.Name, "status": result.Status,
		"source": rec.Source, "mutation_scope": rec.MutationScope, "recovery": rec.Recovery,
		"original_bytes": len(result.ModelContent), "artifacts": rec.Artifacts,
		"note": "Receipt details exceeded the retained-context budget; repeat the call or retrieve its artifact if exact evidence is needed.",
	}
	if rec.Target != "" {
		fallback["target"] = rec.Target
	}
	if b, _ := json.Marshal(fallback); len(b) <= limit {
		return string(b)
	}
	if b, _ := json.Marshal(map[string]any{"schema": ReceiptSchema, "tool_name": manifest.Name, "status": result.Status}); len(b) <= limit {
		return string(b)
	}
	return ""
}

func projectRetainedToolArguments(arguments string, limit int) string {
	trimmed := strings.TrimSpace(strings.ToValidUTF8(arguments, "\uFFFD"))
	if trimmed == "" {
		return "{}"
	}
	var val any
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&val); err != nil {
		return ""
	}
	if b, err := json.Marshal(compactRetainedValue(val, 0)); err == nil && len(b) <= limit {
		return string(b)
	}
	b, _ := json.Marshal(map[string]any{
		"schema": retainedToolArgumentsSchema, "original_bytes": len(trimmed),
		"note": "Large arguments were omitted from cross-turn context. Repeat the call with fresh arguments if needed.",
	})
	if len(b) <= limit {
		return string(b)
	}
	return ""
}

func compactRetainedJSON(raw json.RawMessage) json.RawMessage {
	var val any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&val); err != nil {
		return nil
	}
	b, err := json.Marshal(compactRetainedValue(val, 0))
	if err != nil || len(b) > retainedContextProjectionBytes {
		fb, _ := json.Marshal(map[string]any{"schema": "tool_result.details_omitted.v1", "original_bytes": len(raw)})
		return fb
	}
	return b
}

func compactRetainedValue(val any, depth int) any {
	if depth >= 12 {
		b, _ := json.Marshal(val)
		return fmt.Sprintf("[omitted nested: %d bytes]", len(b))
	}
	switch v := val.(type) {
	case string:
		if agentschema.ContainsSensitiveToolContextMaterial(v) {
			return RedactedValue
		}
		if len(v) <= ContextStringMaxBytes {
			return v
		}
		return fmt.Sprintf("[omitted string: %d bytes]", len(v))
	case []any:
		lim := min(len(v), retainedContextCollectionValues)
		out := make([]any, 0, lim+1)
		for _, item := range v[:lim] {
			out = append(out, compactRetainedValue(item, depth+1))
		}
		if lim < len(v) {
			out = append(out, map[string]any{"_denova_omitted_items": len(v) - lim})
		}
		return out
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		lim := min(len(keys), retainedContextCollectionValues)
		out := make(map[string]any, lim+1)
		for _, k := range keys[:lim] {
			if agentschema.IsSensitiveToolContextKey(k) {
				out[k] = RedactedValue
			} else {
				out[k] = compactRetainedValue(v[k], depth+1)
			}
		}
		if lim < len(keys) {
			out["_denova_omitted_fields"] = len(keys) - lim
		}
		return out
	default:
		return val
	}
}

func projectRetainedTarget(target string) string {
	target = strings.TrimSpace(strings.ToValidUTF8(target, "\uFFFD"))
	if target == "" {
		return ""
	}
	if agentschema.ContainsSensitiveToolContextMaterial(target) {
		return RedactedValue
	}
	if len(target) <= ContextStringMaxBytes {
		return target
	}
	end := ContextStringMaxBytes - len(TargetTruncationMarker)
	for end > 0 && !utf8.RuneStart(target[end]) {
		end--
	}
	return strings.TrimSpace(target[:end]) + TargetTruncationMarker
}

func ArtifactReceipts(artifacts []agentschema.ToolArtifactRef) []ArtifactReceipt {
	out := make([]ArtifactReceipt, 0, len(artifacts))
	for _, a := range artifacts {
		a = CanonicalArtifact(a)
		if a.Complete && retainedArtifactPathAllowed(a.ReadablePath) {
			out = append(out, ArtifactReceipt{
				Purpose: a.Purpose, ReadablePath: a.ReadablePath, ContentType: a.ContentType,
				EstimatedBytes: a.EstimatedBytes, EstimatedTokens: a.EstimatedTokens,
			})
		}
	}
	return out
}

func retainedArtifactPathAllowed(p string) bool {
	p = strings.TrimSpace(strings.ToValidUTF8(p, "\uFFFD"))
	return p != "" && !agentschema.ContainsSensitiveToolContextMaterial(p)
}

func retainedLoreEvidence(content string) (ids, names []string) {
	addUnique := func(dst []string, v string) []string {
		if v = strings.TrimSpace(v); v == "" || len(dst) >= retainedContextCollectionValues || slices.Contains(dst, v) {
			return dst
		}
		return append(dst, v)
	}
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "## "):
			name, _, _ := strings.Cut(strings.TrimSpace(strings.TrimPrefix(line, "## ")), "（")
			names = addUnique(names, name)
		case strings.HasPrefix(line, "ID："):
			ids = addUnique(ids, strings.TrimPrefix(line, "ID："))
		case strings.HasPrefix(line, "ID:"):
			ids = addUnique(ids, strings.TrimPrefix(line, "ID:"))
		}
	}
	return ids, names
}
