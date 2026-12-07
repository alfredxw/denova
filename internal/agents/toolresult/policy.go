package toolresult

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"denova/config"
	workspacefs "denova/internal/workspace/fs"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

// Manifest is the durable, bounded projection of a registered definition.
// It deliberately excludes the concrete implementation and result payload.
type Manifest struct {
	Name string `json:"name"`
	agenttool.ToolDescriptor
}

// UnknownManifest returns the conservative lifecycle policy used when a
// definition cannot be resolved. Unknown tools are never treated as harmless.
func UnknownManifest(name string) Manifest {
	normalized := normalizeToolName(name)
	if normalized == "" {
		normalized = "unknown_tool"
	}
	return Manifest{
		Name: normalized,
		ToolDescriptor: agenttool.ToolDescriptor{
			Source: agenttool.ToolSourceOther, Execution: agenttool.ToolExecutionWorkspaceExclusive,
			MutationScope: agenttool.ToolMutationExternal, PostCheck: agenttool.ToolPostCheckNone,
			Recovery: agenttool.ToolRecoveryNonIdempotent, ResultProjection: agentschema.ToolResultBoundedModelContext,
			ResultRetention: agentschema.ToolResultProtected,
			Steering:        agenttool.SteeringFinishCurrent, MaxResultBytes: DefaultMaxBytes,
		},
	}
}

func ManifestForDefinition(name string, descriptor agenttool.ToolDescriptor) Manifest {
	return Manifest{Name: normalizeToolName(name), ToolDescriptor: descriptor}
}

// Filtered carries the normalized result together with the immutable tool
// manifest that governed it.
type Filtered struct {
	Result   agentschema.ToolResult `json:"result"`
	Manifest Manifest               `json:"manifest"`
}

// DefaultMaxBytes is the ordinary model-visible result budget.
const DefaultMaxBytes = config.DefaultAgentToolResultLimitKB * 1024

func Filter(toolName, args, content string) Filtered {
	return FilterWithLimit(toolName, args, content, 0)
}

func FilterWithLimit(toolName, args, content string, maxBytes int) Filtered {
	return filterWithManifest(
		UnknownManifest(toolName), args, agentschema.TextToolResult(content), maxBytes,
	)
}

func FilterText(toolName string, descriptor agenttool.ToolDescriptor, args, content string, maxBytes int) Filtered {
	return FilterStructured(toolName, descriptor, args, agentschema.TextToolResult(content), maxBytes)
}

func FilterStructured(toolName string, descriptor agenttool.ToolDescriptor, args string, result agentschema.ToolResult, maxBytes int) Filtered {
	return filterWithManifest(ManifestForDefinition(toolName, descriptor), args, result, maxBytes)
}

// ProjectAudit creates a separately bounded ledger projection without
// mutating the lossless result that continues to the public ResultProcessor.
func ProjectAudit(toolName string, descriptor agenttool.ToolDescriptor, args string, result agentschema.ToolResult, maxBytes int) Filtered {
	result.Artifacts = append([]agentschema.ToolArtifactRef(nil), result.Artifacts...)
	result.Effects = append([]agentschema.Effect(nil), result.Effects...)
	return filterWithManifest(ManifestForDefinition(toolName, descriptor), args, result, maxBytes)
}

func filterWithManifest(manifest Manifest, args string, result agentschema.ToolResult, maxBytes int) Filtered {
	prepared := PrepareStructured(manifest.Name, manifest.ToolDescriptor, args, result)
	manifest = prepared.Manifest
	result = prepared.Result
	manifest.MaxResultBytes = NormalizeLimitBytes(firstPositive(maxBytes, manifest.MaxResultBytes))

	normalized, err := agenttool.NormalizeToolResult(result, manifest.ToolDescriptor)
	if err != nil {
		normalized = agenttool.ToolErrorResult("Invalid structured tool result: "+err.Error(), "Invalid structured tool result: "+err.Error())
		prepareToolResultProjectionMetadata(manifest, args, &normalized)
		normalized, _ = agenttool.NormalizeToolResult(normalized, manifest.ToolDescriptor)
	}
	normalized = ProjectReceipt(manifest, args, normalized)
	return Filtered{Result: normalized, Manifest: manifest}
}

// PrepareStructured applies Denova's semantic model projection and stable
// audit metadata without bounding or normalizing the result. The public
// Agent ResultProcessor must receive this lossless value; callers that need a
// bounded ledger copy must create one independently through ProjectAudit.
func PrepareStructured(toolName string, descriptor agenttool.ToolDescriptor, args string, result agentschema.ToolResult) Filtered {
	manifest := ManifestForDefinition(toolName, descriptor)
	result.ModelContent = workspacefs.ToolReceiptForModel(manifest.Name, result.ModelContent)
	prepareToolResultProjectionMetadata(manifest, args, &result)
	return Filtered{Result: result, Manifest: manifest}
}

func prepareToolResultProjectionMetadata(manifest Manifest, args string, result *agentschema.ToolResult) {
	if result == nil {
		return
	}
	if argumentTarget := strings.TrimSpace(TargetFromArguments(args)); argumentTarget != "" {
		result.Metadata.Target = filepath.ToSlash(argumentTarget)
	} else {
		result.Metadata.Target = filepath.ToSlash(strings.TrimSpace(result.Metadata.Target))
	}
	result.Metadata.IdempotencyKey = toolIdempotencyKey(manifest.Name, args)
}

func firstPositive(values ...int) int {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return DefaultMaxBytes
}

// NormalizeLimitBytes applies the product default to an absent result budget.
func NormalizeLimitBytes(maxBytes int) int {
	if maxBytes <= 0 {
		return DefaultMaxBytes
	}
	return maxBytes
}

// LimitBytes resolves the configured inline model-result budget.
func LimitBytes(cfg *config.Config) int {
	if cfg == nil || cfg.AgentToolResultLimitKB <= 0 {
		return config.DefaultAgentToolResultLimitKB * 1024
	}
	return cfg.AgentToolResultLimitKB * 1024
}

func normalizeToolName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func truncateUTF8Bytes(content string, limit int) (string, bool) {
	if limit <= 0 || len(content) <= limit {
		return content, false
	}
	const suffix = "\n[tool result truncated]"
	bodyLimit := limit - len(suffix)
	if bodyLimit <= 0 {
		bodyLimit = limit
		for bodyLimit > 0 && !utf8.RuneStart(content[bodyLimit]) {
			bodyLimit--
		}
		return content[:bodyLimit], true
	}
	for bodyLimit > 0 && !utf8.RuneStart(content[bodyLimit]) {
		bodyLimit--
	}
	return strings.TrimRight(content[:bodyLimit], "\n") + suffix, true
}

func toolIdempotencyKey(toolName, args string) string {
	hash := sha256.Sum256([]byte(strings.TrimSpace(args)))
	return fmt.Sprintf("%s:%s", normalizeToolName(toolName), hex.EncodeToString(hash[:8]))
}
