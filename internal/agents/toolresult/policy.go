// Package toolresult owns provider-neutral result normalization and recovery metadata.
package toolresult

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"denova/config"
	workspacefs "denova/internal/workspace/fs"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const DefaultMaxBytes = config.DefaultAgentToolResultLimitKB * 1024

var (
	targetKeys       = [...]string{"path", "file_path", "filename", "file", "pattern"}
	partialFieldExpr = func() map[string]*regexp.Regexp {
		m := make(map[string]*regexp.Regexp, len(targetKeys))
		for _, k := range targetKeys {
			m[k] = regexp.MustCompile(`"` + k + `"\s*:\s*("(?:\\.|[^"\\])*")`)
		}
		return m
	}()
)

type Manifest struct {
	Name string `json:"name"`
	agenttool.ToolDescriptor
}

type Filtered struct {
	Result   agentschema.ToolResult `json:"result"`
	Manifest Manifest               `json:"manifest"`
}

func UnknownManifest(name string) Manifest {
	if name = normalizeToolName(name); name == "" {
		name = "unknown_tool"
	}
	return Manifest{
		Name: name,
		ToolDescriptor: agenttool.ToolDescriptor{
			Source: agenttool.ToolSourceOther, Execution: agenttool.ToolExecutionWorkspaceExclusive,
			MutationScope: agenttool.ToolMutationExternal, PostCheck: agenttool.ToolPostCheckNone,
			Recovery: agenttool.ToolRecoveryNonIdempotent, ResultProjection: agentschema.ToolResultBoundedModelContext,
			ResultRetention: agentschema.ToolResultProtected, Steering: agenttool.SteeringFinishCurrent,
			MaxResultBytes: DefaultMaxBytes,
		},
	}
}

func ManifestForDefinition(name string, d agenttool.ToolDescriptor) Manifest {
	return Manifest{normalizeToolName(name), d}
}
func Filter(toolName, args, content string) Filtered {
	return FilterWithLimit(toolName, args, content, 0)
}
func FilterWithLimit(toolName, args, content string, maxBytes int) Filtered {
	return filterWithManifest(UnknownManifest(toolName), args, agentschema.TextToolResult(content), maxBytes)
}
func FilterText(toolName string, d agenttool.ToolDescriptor, args, content string, maxBytes int) Filtered {
	return filterWithManifest(ManifestForDefinition(toolName, d), args, agentschema.TextToolResult(content), maxBytes)
}

func ProjectAudit(toolName string, d agenttool.ToolDescriptor, args string, result agentschema.ToolResult, maxBytes int) Filtered {
	result.Artifacts = append([]agentschema.ToolArtifactRef(nil), result.Artifacts...)
	result.Effects = append([]agentschema.Effect(nil), result.Effects...)
	return filterWithManifest(ManifestForDefinition(toolName, d), args, result, maxBytes)
}

func filterWithManifest(manifest Manifest, args string, result agentschema.ToolResult, maxBytes int) Filtered {
	prepared := PrepareStructured(manifest.Name, manifest.ToolDescriptor, args, result)
	manifest, result = prepared.Manifest, prepared.Result
	manifest.MaxResultBytes = NormalizeLimitBytes(firstPositive(maxBytes, manifest.MaxResultBytes))
	normalized, err := agenttool.NormalizeToolResult(result, manifest.ToolDescriptor)
	if err != nil {
		msg := "Invalid structured tool result: " + err.Error()
		normalized = agenttool.ToolErrorResult(msg, msg)
		prepareToolResultProjectionMetadata(manifest, args, &normalized)
		normalized, _ = agenttool.NormalizeToolResult(normalized, manifest.ToolDescriptor)
	}
	return Filtered{ProjectReceipt(manifest, args, normalized), manifest}
}

func PrepareStructured(toolName string, d agenttool.ToolDescriptor, args string, result agentschema.ToolResult) Filtered {
	manifest := ManifestForDefinition(toolName, d)
	result.ModelContent = workspacefs.ToolReceiptForModel(manifest.Name, result.ModelContent)
	prepareToolResultProjectionMetadata(manifest, args, &result)
	return Filtered{result, manifest}
}

func prepareToolResultProjectionMetadata(manifest Manifest, args string, result *agentschema.ToolResult) {
	if result == nil {
		return
	}
	t := strings.TrimSpace(TargetFromArguments(args))
	if t == "" {
		t = strings.TrimSpace(result.Metadata.Target)
	}
	result.Metadata.Target = filepath.ToSlash(t)
	sum := sha256.Sum256([]byte(strings.TrimSpace(args)))
	result.Metadata.IdempotencyKey = fmt.Sprintf("%s:%s", normalizeToolName(manifest.Name), hex.EncodeToString(sum[:8]))
}

func firstPositive(values ...int) int {
	for _, v := range values {
		if v > 0 {
			return v
		}
	}
	return DefaultMaxBytes
}

func NormalizeLimitBytes(maxBytes int) int { return firstPositive(maxBytes) }

func LimitBytes(cfg *config.Config) int {
	if cfg == nil || cfg.AgentToolResultLimitKB <= 0 {
		return DefaultMaxBytes
	}
	return cfg.AgentToolResultLimitKB * 1024
}

func normalizeToolName(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

// MaxPartialTargetScanBytes bounds regex target probing over incomplete streamed tool JSON.
const MaxPartialTargetScanBytes = 8 * 1024

func TargetFromArguments(arguments string) string {
	if arguments = strings.TrimSpace(arguments); !strings.HasPrefix(arguments, "{") {
		return ""
	}
	if strings.HasSuffix(arguments, "}") {
		var payload map[string]any
		if json.Unmarshal([]byte(arguments), &payload) == nil {
			for _, key := range targetKeys {
				if v, _ := payload[key].(string); strings.TrimSpace(v) != "" {
					return strings.TrimSpace(v)
				}
			}
			return ""
		}
	}
	if len(arguments) > MaxPartialTargetScanBytes {
		arguments = arguments[:MaxPartialTargetScanBytes]
	}
	for _, key := range targetKeys {
		if m := partialFieldExpr[key].FindStringSubmatch(arguments); len(m) == 2 {
			var val string
			if json.Unmarshal([]byte(m[1]), &val) == nil && strings.TrimSpace(val) != "" {
				return strings.TrimSpace(val)
			}
		}
	}
	return ""
}

func RecoverableArtifactPurpose(purpose agentschema.ToolArtifactPurpose) bool {
	return purpose == agentschema.ToolArtifactPurposeCompleteModelOutput || purpose == agentschema.ToolArtifactPurposeCompleteToolOutput
}

func CanonicalArtifact(a agentschema.ToolArtifactRef) agentschema.ToolArtifactRef {
	a.Purpose = agentschema.ToolArtifactPurpose(strings.TrimSpace(string(a.Purpose)))
	a.ReadablePath = strings.TrimSpace(strings.ToValidUTF8(a.ReadablePath, "\uFFFD"))
	a.ContentType = strings.TrimSpace(a.ContentType)
	if a.EstimatedTokens == 0 && a.EstimatedBytes > 0 {
		a.EstimatedTokens = EstimatedTokens(a.EstimatedBytes)
	}
	return a
}

func EstimatedTokens(byteSize int64) int {
	if byteSize <= 0 {
		return 0
	}
	return int(min((byteSize+3)/4, int64(^uint(0)>>1)))
}

type ContextPolicy struct {
	AgentKind      string
	Enabled        bool
	MaxResultBytes int
}

func ResolveContextPolicy(cfg *config.Config, agentKind string) ContextPolicy {
	s := config.ResolveAgentContext(cfg, agentKind)
	return ContextPolicy{strings.TrimSpace(agentKind), s.ToolResultContextEnabled, LimitBytes(cfg)}
}

func (p ContextPolicy) Normalize() ContextPolicy {
	p.MaxResultBytes = NormalizeLimitBytes(p.MaxResultBytes)
	return p
}

func ApplyContextPolicy(messages []*agentschema.Message, policy ContextPolicy) []*agentschema.Message {
	if len(messages) == 0 {
		return messages
	}
	return filterToolContextMessages(CompleteUnknownToolResults(messages), policy.Normalize())
}

type batchCallInfo struct{ calls, results, resultIdx int }

func indexToolBatch(messages []*agentschema.Message, start int) (int, map[string]batchCallInfo) {
	end := start + 1
	for end < len(messages) && (messages[end] == nil || messages[end].Role == agentschema.ToolRole) {
		end++
	}
	info := make(map[string]batchCallInfo, len(messages[start].ToolCalls))
	for _, c := range messages[start].ToolCalls {
		if id := strings.TrimSpace(c.ID); id != "" {
			cur := info[id]
			cur.calls, cur.resultIdx = cur.calls+1, -1
			info[id] = cur
		}
	}
	for j := start + 1; j < end; j++ {
		if messages[j] == nil {
			continue
		}
		if id := strings.TrimSpace(messages[j].ToolCallID); id != "" {
			if cur, ok := info[id]; ok {
				if cur.results++; cur.results == 1 {
					cur.resultIdx = j
				}
				info[id] = cur
			}
		}
	}
	return end, info
}

func CompleteUnknownToolResults(messages []*agentschema.Message) []*agentschema.Message {
	if len(messages) == 0 {
		return messages
	}
	out := make([]*agentschema.Message, 0, len(messages))
	for i := 0; i < len(messages); {
		m := messages[i]
		if m == nil {
			i++
			continue
		}
		out = append(out, m)
		if m.Role != agentschema.Assistant || len(m.ToolCalls) == 0 {
			i++
			continue
		}
		end, info := indexToolBatch(messages, i)
		for _, c := range m.ToolCalls {
			id := strings.TrimSpace(c.ID)
			if _, valid := agenttool.NormalizeToolCallForModelContext(c, nil); valid == nil && info[id].calls == 1 && info[id].results == 0 {
				out = append(out, agentschema.ToolMessage(
					agenttool.SyntheticToolResult(agentschema.ToolResultError, agentschema.ToolSyntheticEffectUnknown, agenttool.UnknownToolEffectResult),
					id, agentschema.WithToolName(c.Function.Name),
				))
			}
		}
		for j := i + 1; j < end; j++ {
			if messages[j] != nil {
				out = append(out, messages[j])
			}
		}
		i = end
	}
	return out
}

func IsUnknownEffectResult(content string) bool {
	return strings.TrimSpace(content) == agenttool.UnknownToolEffectResult
}

func filterToolContextMessages(messages []*agentschema.Message, policy ContextPolicy) []*agentschema.Message {
	out := make([]*agentschema.Message, 0, len(messages))
	for i := 0; i < len(messages); {
		m := messages[i]
		if m == nil {
			i++
			continue
		}
		if m.Role != agentschema.Assistant || len(m.ToolCalls) == 0 {
			if m.Role != agentschema.ToolRole {
				out = append(out, m)
			}
			i++
			continue
		}
		end, info := indexToolBatch(messages, i)
		next, retained := m.Clone(), make(map[int]agentschema.ToolCall, len(m.ToolCalls))
		next.ToolCalls = nil
		for _, c := range m.ToolCalls {
			id := strings.TrimSpace(c.ID)
			p := info[id]
			if p.calls != 1 || p.results != 1 {
				continue
			}
			res := messages[p.resultIdx]
			if res == nil || res.ToolCallID != id || strings.TrimSpace(res.Content) == "" || (!policy.Enabled && !IsUnknownEffectResult(res.Content)) {
				continue
			}
			if norm, err := agenttool.NormalizeToolCallForModelContext(c, res.ToolResult); err == nil {
				next.ToolCalls = append(next.ToolCalls, norm)
				retained[p.resultIdx] = norm
			}
		}
		if len(next.ToolCalls) > 0 || next.Content != "" || next.Name != "" || next.ReasoningContent != "" || len(next.MultiContent) > 0 || len(next.AssistantGenMultiContent) > 0 {
			out = append(out, next)
		}
		for j := i + 1; j < end; j++ {
			if c, ok := retained[j]; ok {
				r := messages[j].Clone()
				r.ToolCalls, r.ToolName = nil, normalizeToolName(c.Function.Name)
				out = append(out, r)
			}
		}
		i = end
	}
	return out
}
