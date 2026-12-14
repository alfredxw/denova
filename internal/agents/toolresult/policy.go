// Package toolresult owns provider-neutral result normalization and recovery
// metadata shared by execution and model-context maintenance.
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

// DefaultMaxBytes is the ordinary model-visible result budget.
const DefaultMaxBytes = config.DefaultAgentToolResultLimitKB * 1024

var (
	targetKeys       = [...]string{"path", "file_path", "filename", "file", "pattern"}
	partialFieldExpr = map[string]*regexp.Regexp{
		"path":      regexp.MustCompile(`"path"\s*:\s*("(?:\\.|[^"\\])*")`),
		"file_path": regexp.MustCompile(`"file_path"\s*:\s*("(?:\\.|[^"\\])*")`),
		"filename":  regexp.MustCompile(`"filename"\s*:\s*("(?:\\.|[^"\\])*")`),
		"file":      regexp.MustCompile(`"file"\s*:\s*("(?:\\.|[^"\\])*")`),
		"pattern":   regexp.MustCompile(`"pattern"\s*:\s*("(?:\\.|[^"\\])*")`),
	}
)

// Manifest is the durable, bounded projection of a registered tool definition.
type Manifest struct {
	Name string `json:"name"`
	agenttool.ToolDescriptor
}

// Filtered carries the normalized result together with its governing manifest.
type Filtered struct {
	Result   agentschema.ToolResult `json:"result"`
	Manifest Manifest               `json:"manifest"`
}

// UnknownManifest returns the conservative policy used when a definition cannot be resolved.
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

func ManifestForDefinition(name string, d agenttool.ToolDescriptor) Manifest { return Manifest{normalizeToolName(name), d} }
func Filter(toolName, args, content string) Filtered                         { return FilterWithLimit(toolName, args, content, 0) }
func FilterWithLimit(toolName, args, content string, maxBytes int) Filtered  { return filterWithManifest(UnknownManifest(toolName), args, agentschema.TextToolResult(content), maxBytes) }
func FilterText(toolName string, d agenttool.ToolDescriptor, args, content string, maxBytes int) Filtered {
	return filterWithManifest(ManifestForDefinition(toolName, d), args, agentschema.TextToolResult(content), maxBytes)
}
func FilterStructured(toolName string, d agenttool.ToolDescriptor, args string, result agentschema.ToolResult, maxBytes int) Filtered {
	return filterWithManifest(ManifestForDefinition(toolName, d), args, result, maxBytes)
}

// ProjectAudit creates a separately bounded ledger copy without mutating the lossless result.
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
		normalized = agenttool.ToolErrorResult("Invalid structured tool result: "+err.Error(), "Invalid structured tool result: "+err.Error())
		prepareToolResultProjectionMetadata(manifest, args, &normalized)
		normalized, _ = agenttool.NormalizeToolResult(normalized, manifest.ToolDescriptor)
	}
	return Filtered{ProjectReceipt(manifest, args, normalized), manifest}
}

// PrepareStructured applies Denova's semantic model projection and stable audit metadata without bounding.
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
	if t := strings.TrimSpace(TargetFromArguments(args)); t != "" {
		result.Metadata.Target = filepath.ToSlash(t)
	} else {
		result.Metadata.Target = filepath.ToSlash(strings.TrimSpace(result.Metadata.Target))
	}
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

// TargetFromArguments extracts the stable file-like target, tolerating partially streamed JSON.
func TargetFromArguments(arguments string) string {
	if arguments = strings.TrimSpace(arguments); !strings.HasPrefix(arguments, "{") {
		return ""
	}
	var payload map[string]any
	if json.Unmarshal([]byte(arguments), &payload) == nil {
		for _, key := range targetKeys {
			if v, _ := payload[key].(string); strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	if len(arguments) > 8*1024 {
		arguments = arguments[:8*1024]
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

// RecoverableArtifactPurpose reports whether an artifact holds complete recoverable output.
func RecoverableArtifactPurpose(purpose agentschema.ToolArtifactPurpose) bool {
	return purpose == agentschema.ToolArtifactPurposeCompleteModelOutput || purpose == agentschema.ToolArtifactPurposeCompleteToolOutput
}

// CanonicalArtifact normalizes one recovery identity before verification, persistence, or cleanup.
func CanonicalArtifact(a agentschema.ToolArtifactRef) agentschema.ToolArtifactRef {
	a.Purpose = agentschema.ToolArtifactPurpose(strings.TrimSpace(string(a.Purpose)))
	a.ReadablePath = strings.TrimSpace(strings.ToValidUTF8(a.ReadablePath, "\uFFFD"))
	a.ContentType = strings.TrimSpace(a.ContentType)
	if a.EstimatedTokens == 0 && a.EstimatedBytes > 0 {
		a.EstimatedTokens = EstimatedTokens(a.EstimatedBytes)
	}
	return a
}

// EstimatedTokens converts a byte count to a conservative token estimate.
func EstimatedTokens(byteSize int64) int {
	if byteSize <= 0 {
		return 0
	}
	return int(min((byteSize+3)/4, int64(^uint(0)>>1)))
}
