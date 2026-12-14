// Package result provides the reusable lossless result processor for public Agent Definitions.
package result

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

type ToolResultProcessRequest struct {
	ToolName       string
	Arguments      string
	ExecutionID    string
	ProviderCallID string
	BatchSize      int
	Definition     agenttool.ToolDefinitionSnapshot
	Result         agentschema.ToolResult
}

type ToolResultProcessor interface {
	Identity() agentschema.CapabilityIdentity
	Process(context.Context, ToolResultProcessRequest) (agentschema.ToolResult, error)
}

func IdentityOfToolResultProcessor(processor ToolResultProcessor) agentschema.CapabilityIdentity {
	if processor == nil {
		return agentschema.CapabilityIdentity{Kind: "tool_result_processor.none", Version: 1}
	}
	return processor.Identity()
}

const (
	DefaultMaxBytes               = 128 * 1024
	ProtectedArgumentsMaxBytes    = 4 * 1024
	ProtectedOutcomeMaxBytes      = 8 * 1024
	standardReceiptSchema         = "agent.tool_result.receipt.v1"
	toolResultArtifactContentType = "text/plain; charset=utf-8"
	redactedValue                 = "[redacted from retained tool context]"
)

type Policy struct {
	MaxBytes            int
	ContextWindowTokens int
}

type standardProcessor struct {
	policy   Policy
	identity agentschema.CapabilityIdentity
}

func Standard(policy Policy) ToolResultProcessor {
	policy.MaxBytes = normalizeLimit(policy.MaxBytes)
	policy.ContextWindowTokens = max(0, policy.ContextWindowTokens)
	enc, _ := json.Marshal(policy)
	hash := sha256.Sum256(enc)
	return &standardProcessor{
		policy:   policy,
		identity: agentschema.CapabilityIdentity{Kind: "tool_result_processor.standard", Version: 1, ConfigHash: hex.EncodeToString(hash[:])},
	}
}

func (p Policy) BatchTokenLimit() int {
	limit := max(1, normalizeLimit(p.MaxBytes)/3)
	if p.ContextWindowTokens > 0 {
		limit = min(limit, max(1, p.ContextWindowTokens/10))
	}
	return limit
}

func (p *standardProcessor) Identity() agentschema.CapabilityIdentity {
	if p == nil {
		return agentschema.CapabilityIdentity{}
	}
	return p.identity
}

func (p *standardProcessor) Process(ctx context.Context, req ToolResultProcessRequest) (agentschema.ToolResult, error) {
	if p == nil {
		return req.Result, fmt.Errorf("standard ToolResultProcessor is nil")
	}
	desc := req.Definition.Descriptor
	limit := desc.MaxResultBytes
	if limit <= 0 || limit > p.policy.MaxBytes {
		limit = p.policy.MaxBytes
	}
	batch := max(1, req.BatchSize)
	limit = min(limit, max(1, p.policy.MaxBytes/batch))
	env := agentschema.ToolMessage(agentschema.TextToolResult(""), req.ProviderCallID, agentschema.WithToolName(req.ToolName))
	tokenLimit := p.policy.BatchTokenLimit()/batch - agentmodel.EstimateMessageTextTokens(env)
	desc.MaxResultBytes = limit
	res := req.Result
	res.ModelContent = strings.ToValidUTF8(res.ModelContent, "\uFFFD")
	res.DisplayContent = strings.ToValidUTF8(res.DisplayContent, "\uFFFD")
	res.Artifacts = verifiedArtifacts(ctx, req, res.Artifacts)
	visBytes := len(res.ModelContent)
	origBytes := max(visBytes, res.Metadata.OriginalModelBytes)
	res.Metadata.OriginalModelBytes = origBytes

	art := recoverableArtifact(res.Artifacts)
	upstreamLoss := res.Metadata.ModelTruncated && art == nil
	oversized := visBytes > limit || agentmodel.EstimateTextTokens(res.ModelContent) > tokenLimit
	if oversized && art == nil && !upstreamLoss {
		var failure string
		if art, failure = materialize(ctx, req, res.ModelContent); art != nil {
			res.Artifacts = appendArtifact(res.Artifacts, *art)
			res.Metadata.ArtifactPersistence = &agentschema.ToolArtifactPersistence{Attempted: true, Complete: true}
		} else {
			res.Metadata.ArtifactPersistence = &agentschema.ToolArtifactPersistence{Attempted: true, Complete: false, FailureReason: failure}
			res.ModelContent = headTail(res.ModelContent, limit, "complete output unavailable; failure="+failure)
			res.Metadata.ModelTruncated = true
		}
	}
	if art != nil {
		res.Metadata.ArtifactPersistence = &agentschema.ToolArtifactPersistence{Attempted: true, Complete: true}
		applyArtifactRecovery(&res, *art, origBytes, desc.ResultRetention)
		if oversized || origBytes > limit {
			preview, err := boundedPreview(res.ModelContent, limit, tokenLimit, "status="+string(res.Status)+"; complete=true; artifact="+art.ReadablePath)
			if err != nil {
				return res, agenttool.MarkToolControlError(err)
			}
			res.ModelContent, res.Metadata.ModelTruncated = preview, true
		}
	} else {
		applyReplayRecovery(&res, req, origBytes)
	}
	applyProtectedReceipt(&res, req, desc, limit)
	norm, err := agenttool.NormalizeToolResult(res, desc)
	if err != nil {
		return res, fmt.Errorf("normalize processed tool result: %w", err)
	}
	if art == nil && (oversized || norm.Metadata.ModelTruncated) {
		failure := agentschema.ToolArtifactFailureStoreUnavailable
		if pers := norm.Metadata.ArtifactPersistence; pers != nil && pers.FailureReason != "" {
			failure = pers.FailureReason
		} else {
			norm.Metadata.ArtifactPersistence = &agentschema.ToolArtifactPersistence{Attempted: true, Complete: false, FailureReason: failure}
		}
		applyProtectedReceipt(&norm, req, desc, limit)
		if failed, nErr := agenttool.NormalizeToolResult(norm, desc); nErr == nil {
			norm = failed
		}
		return norm, agenttool.MarkToolControlError(fmt.Errorf("persist complete tool result: %s", failure))
	}
	return norm, nil
}

func verifiedArtifacts(ctx context.Context, req ToolResultProcessRequest, artifacts []agentschema.ToolArtifactRef) []agentschema.ToolArtifactRef {
	if len(artifacts) == 0 {
		return nil
	}
	verifier, callID := agenttool.ToolArtifactVerifierFromContext(ctx), effectiveCallID(req)
	out := make([]agentschema.ToolArtifactRef, len(artifacts))
	for i, a := range artifacts {
		a = canonicalArtifact(a)
		if recoverablePurpose(a.Purpose) {
			if verifier == nil || verifier.VerifyToolArtifact(ctx, a, agenttool.ToolArtifactRequest{ToolName: req.ToolName, ToolCallID: callID, Purpose: a.Purpose}) != nil {
				a.Purpose = agentschema.ToolArtifactPurposeAttachment
			}
		}
		out[i] = a
	}
	return out
}

func materialize(ctx context.Context, req ToolResultProcessRequest, content string) (*agentschema.ToolArtifactRef, string) {
	store := agenttool.ToolArtifactStoreFromContext(ctx)
	if store == nil {
		return nil, agentschema.ToolArtifactFailureStoreUnavailable
	}
	w, err := store.BeginToolArtifact(ctx, agenttool.ToolArtifactRequest{
		ToolName: req.ToolName, ToolCallID: effectiveCallID(req), Purpose: agentschema.ToolArtifactPurposeCompleteModelOutput,
		MIMEType: toolResultArtifactContentType, Extension: "log", Description: "Complete model-visible output from one tool call",
	})
	if err != nil {
		return nil, agentschema.ToolArtifactFailureBegin
	}
	if _, err := w.Write([]byte(content)); err != nil {
		_ = w.Abort()
		return nil, agentschema.ToolArtifactFailureWrite
	}
	ref, err := w.Commit()
	if err != nil {
		_ = w.Abort()
		return nil, agentschema.ToolArtifactFailureCommit
	}
	ref = canonicalArtifact(ref)
	if ref.Purpose != agentschema.ToolArtifactPurposeCompleteModelOutput || !ref.Complete || ref.ID == "" || ref.ReadablePath == "" || ref.ContentType == "" {
		return nil, agentschema.ToolArtifactFailureCommit
	}
	return &ref, ""
}

func effectiveCallID(req ToolResultProcessRequest) string {
	if v := strings.TrimSpace(req.ExecutionID); v != "" {
		return v
	}
	return strings.TrimSpace(req.ProviderCallID)
}

func canonicalArtifact(a agentschema.ToolArtifactRef) agentschema.ToolArtifactRef {
	a.ID = strings.TrimSpace(a.ID)
	a.Purpose = agentschema.ToolArtifactPurpose(strings.TrimSpace(string(a.Purpose)))
	a.ReadablePath = strings.TrimSpace(strings.ToValidUTF8(a.ReadablePath, "\uFFFD"))
	a.ContentType = strings.TrimSpace(a.ContentType)
	if a.EstimatedTokens == 0 && a.EstimatedBytes > 0 && !agentschema.IsNativeImageMediaType(a.ContentType) {
		a.EstimatedTokens = int((a.EstimatedBytes + 3) / 4)
	}
	return a
}

func recoverablePurpose(p agentschema.ToolArtifactPurpose) bool {
	return p == agentschema.ToolArtifactPurposeCompleteModelOutput || p == agentschema.ToolArtifactPurposeCompleteToolOutput
}

func recoverableArtifact(artifacts []agentschema.ToolArtifactRef) *agentschema.ToolArtifactRef {
	for _, a := range artifacts {
		a = canonicalArtifact(a)
		if a.Complete && a.ReadablePath != "" && a.ContentType != "" && recoverablePurpose(a.Purpose) {
			return &a
		}
	}
	return nil
}

func appendArtifact(artifacts []agentschema.ToolArtifactRef, a agentschema.ToolArtifactRef) []agentschema.ToolArtifactRef {
	for i := range artifacts {
		if artifacts[i].ID == a.ID || canonicalArtifact(artifacts[i]).ReadablePath == a.ReadablePath {
			artifacts[i] = a
			return artifacts
		}
	}
	return append(artifacts, a)
}

func applyArtifactRecovery(res *agentschema.ToolResult, a agentschema.ToolArtifactRef, origBytes int, retention agentschema.ToolResultRetentionMode) {
	if res.ContextHints == nil {
		res.ContextHints = &agentschema.ToolResultContextHints{}
	}
	res.ContextHints.Recovery = agentschema.ToolResultRecoveryHint{
		Kind: agentschema.ToolResultRecoveryArtifact, ArtifactPath: a.ReadablePath,
		EstimatedBytes: max(a.EstimatedBytes, int64(origBytes)), EstimatedTokens: max(a.EstimatedTokens, int((int64(origBytes)+3)/4)),
	}
	if res.ContextHints.ContextValue == "" {
		res.ContextHints.ContextValue = agentschema.ToolResultContextNormal
		if retention == agentschema.ToolResultEagerCandidate {
			res.ContextHints.ContextValue = agentschema.ToolResultContextDiscardable
		}
	}
}

func applyReplayRecovery(res *agentschema.ToolResult, req ToolResultProcessRequest, origBytes int) {
	if res.Status != agentschema.ToolResultSuccess {
		return
	}
	if res.ContextHints == nil {
		res.ContextHints = &agentschema.ToolResultContextHints{}
	}
	h := res.ContextHints
	if h.Recovery.Kind == "" && req.Definition.Descriptor.ResultRecoveryKind != "" {
		if ref := boundedArguments(req.Arguments); len(ref) > 0 {
			h.Recovery = agentschema.ToolResultRecoveryHint{
				Kind: req.Definition.Descriptor.ResultRecoveryKind, Reference: ref,
				EstimatedBytes: int64(origBytes), EstimatedTokens: int((int64(origBytes) + 3) / 4),
			}
		}
	}
	if h.ContextValue == "" {
		h.ContextValue = agentschema.ToolResultContextNormal
		if req.Definition.Descriptor.ResultRetention == agentschema.ToolResultEagerCandidate {
			h.ContextValue = agentschema.ToolResultContextDiscardable
		}
	}
	if h.SupersessionKey == "" && h.Recovery.Kind != "" {
		hash := sha256.Sum256([]byte(strings.TrimSpace(req.Arguments)))
		h.SupersessionKey = strings.ToLower(strings.TrimSpace(req.ToolName)) + ":" + hex.EncodeToString(hash[:8])
	}
	if h.Recovery.Kind == "" && h.SupersessionKey == "" && h.ContextValue == agentschema.ToolResultContextNormal {
		res.ContextHints = nil
	}
}

func applyProtectedReceipt(res *agentschema.ToolResult, req ToolResultProcessRequest, desc agenttool.ToolDescriptor, limit int) {
	if desc.ResultRetention != agentschema.ToolResultProtected && res.Status == agentschema.ToolResultSuccess &&
		res.SyntheticReason == "" && desc.MutationScope == agenttool.ToolMutationNone &&
		res.Metadata.ArtifactPersistence == nil && len(res.Artifacts) == 0 {
		res.ProtectedReceipt = nil
		return
	}
	args := sanitizedArguments(req.Arguments, min(ProtectedArgumentsMaxBytes, limit))
	outcome := protectedOutcome(req, *res, min(ProtectedOutcomeMaxBytes, limit))
	if args == "" && outcome == "" {
		res.ProtectedReceipt = nil
		return
	}
	res.ProtectedReceipt = &agentschema.ToolResultProtectedReceipt{SanitizedArguments: args, Outcome: outcome}
}

func protectedOutcome(req ToolResultProcessRequest, res agentschema.ToolResult, limit int) string {
	type artReceipt struct {
		Purpose     agentschema.ToolArtifactPurpose `json:"purpose,omitempty"`
		Path        string                          `json:"path"`
		ContentType string                          `json:"content_type,omitempty"`
		Bytes       int64                           `json:"bytes,omitempty"`
	}
	arts := make([]artReceipt, 0, len(res.Artifacts))
	for _, a := range res.Artifacts {
		if a = canonicalArtifact(a); a.Complete && a.ReadablePath != "" && !agentschema.ContainsSensitiveToolContextMaterial(a.ReadablePath) {
			arts = append(arts, artReceipt{a.Purpose, a.ReadablePath, a.ContentType, a.EstimatedBytes})
		}
	}
	receipt := struct {
		Schema        string                          `json:"schema"`
		Tool          string                          `json:"tool"`
		Status        agentschema.ToolResultStatus    `json:"status"`
		Synthetic     agentschema.ToolSyntheticReason `json:"synthetic_reason,omitempty"`
		Source        agenttool.ToolSource            `json:"source"`
		Mutation      agenttool.ToolMutationScope     `json:"mutation_scope"`
		Recovery      agenttool.ToolRecoveryClass     `json:"recovery"`
		Target        string                          `json:"target,omitempty"`
		OriginalBytes int                             `json:"original_bytes,omitempty"`
		Truncated     bool                            `json:"truncated,omitempty"`
		Artifacts     []artReceipt                    `json:"artifacts,omitempty"`
		Note          string                          `json:"note"`
	}{
		standardReceiptSchema, strings.TrimSpace(req.ToolName), res.Status, res.SyntheticReason,
		req.Definition.Descriptor.Source, req.Definition.Descriptor.MutationScope, req.Definition.Descriptor.Recovery,
		safeTarget(req.Arguments), res.Metadata.OriginalModelBytes, res.Metadata.ModelTruncated, arts,
		"The rich result existed in the source turn; use the recovery reference or repeat the call if exact evidence is needed.",
	}
	if enc, err := json.Marshal(receipt); err == nil && len(enc) <= limit {
		return string(enc)
	}
	if fb, _ := json.Marshal(map[string]any{"schema": standardReceiptSchema, "tool": receipt.Tool, "status": receipt.Status, "original_bytes": receipt.OriginalBytes}); len(fb) <= limit {
		return string(fb)
	}
	return ""
}

func sanitizedArguments(args string, limit int) string {
	var val any
	dec := json.NewDecoder(strings.NewReader(strings.TrimSpace(strings.ToValidUTF8(args, "\uFFFD"))))
	dec.UseNumber()
	if dec.Decode(&val) != nil {
		return ""
	}
	if enc, err := json.Marshal(sanitizeValue(val, 0)); err == nil && len(enc) <= limit {
		return string(enc)
	}
	if fb, _ := json.Marshal(map[string]any{"schema": "agent.tool_call.arguments_omitted.v1", "original_bytes": len(args)}); len(fb) <= limit {
		return string(fb)
	}
	return ""
}

func sanitizeValue(val any, depth int) any {
	if depth >= 10 {
		return "[nested value omitted]"
	}
	switch t := val.(type) {
	case string:
		if agentschema.ContainsSensitiveToolContextMaterial(t) {
			return redactedValue
		}
		if len(t) > 4096 {
			return fmt.Sprintf("[string omitted: %d bytes]", len(t))
		}
		return t
	case []any:
		n := min(len(t), 64)
		out := make([]any, 0, n+1)
		for _, item := range t[:n] {
			out = append(out, sanitizeValue(item, depth+1))
		}
		if n < len(t) {
			out = append(out, map[string]any{"_omitted_items": len(t) - n})
		}
		return out
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		keys = keys[:min(len(keys), 64)]
		out := make(map[string]any, len(keys))
		for _, k := range keys {
			if agentschema.IsSensitiveToolContextKey(k) {
				out[k] = redactedValue
			} else {
				out[k] = sanitizeValue(t[k], depth+1)
			}
		}
		return out
	default:
		return val
	}
}

func boundedArguments(args string) map[string]any {
	if args = strings.TrimSpace(args); args == "" || len(args) > 32*1024 {
		return nil
	}
	var out map[string]any
	if json.Unmarshal([]byte(args), &out) != nil {
		return nil
	}
	return out
}

func safeTarget(args string) string {
	vals := boundedArguments(args)
	for _, k := range []string{"path", "file_path", "filename", "file", "pattern"} {
		v, _ := vals[k].(string)
		if v = strings.TrimSpace(strings.ToValidUTF8(v, "\uFFFD")); v == "" {
			continue
		}
		if agentschema.ContainsSensitiveToolContextMaterial(v) {
			return redactedValue
		}
		if len(v) > 4096 {
			return utf8Prefix(v, 4080) + "...[truncated]"
		}
		return v
	}
	return ""
}

func normalizeLimit(limit int) int {
	if limit <= 0 {
		return DefaultMaxBytes
	}
	return limit
}

func boundedPreview(content string, byteLimit, tokenLimit int, status string) (string, error) {
	notice := fmt.Sprintf("[tool result preview: original_bytes=%d; %s]\n", len(content), status)
	if len(notice) > byteLimit || agentmodel.EstimateTextTokens(notice) > tokenLimit {
		return "", fmt.Errorf("%w: tool batch cannot fit its complete-output references (%d bytes, %d tokens per result)", agentschema.ErrContextLimit, byteLimit, tokenLimit)
	}
	avail := byteLimit - len(notice)
	for {
		excerpt := content
		if len(excerpt) > avail {
			const sep = "\n...[middle omitted]...\n"
			if avail <= len(sep) {
				excerpt = ""
			} else {
				body := avail - len(sep)
				head := utf8Prefix(content, body/2)
				excerpt = head + sep + utf8Suffix(content, body-len(head))
			}
		}
		preview := notice + excerpt
		tokens := agentmodel.EstimateTextTokens(preview)
		if tokens <= tokenLimit {
			return preview, nil
		}
		avail = max(0, min(avail-1, avail*tokenLimit/tokens))
	}
}

func headTail(content string, limit int, status string) string {
	if limit <= 0 || len(content) <= limit {
		return content
	}
	note := fmt.Sprintf("\n[tool result truncated]\n[tool result preview: original_bytes=%d; %s]", len(content), strings.TrimSpace(status))
	const sep = "\n...[middle omitted]...\n"
	avail := limit - len(note) - len(sep)
	if avail <= 0 {
		return utf8Prefix(note, limit)
	}
	head := utf8Prefix(content, avail/2)
	return head + sep + utf8Suffix(content, avail-len(head)) + note
}

func utf8Prefix(s string, limit int) string {
	if limit >= len(s) {
		return s
	}
	limit = max(0, limit)
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

func utf8Suffix(s string, limit int) string {
	if limit >= len(s) {
		return s
	}
	start := len(s) - max(0, limit)
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

var _ ToolResultProcessor = (*standardProcessor)(nil)
