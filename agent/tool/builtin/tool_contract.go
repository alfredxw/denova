// Package builtin provides reusable built-in tools for Native Agent
// Definitions: read, glob, grep, write, edit, bash/pwsh, script, todo, ask, and
// task delegation.
package builtin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/alfredxw/denova/agent"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
	"github.com/invopop/jsonschema"
)

const (
	defaultReadLines         = 2000
	defaultDirectoryDepth    = 1
	defaultDirectoryItems    = 200
	defaultMaxDirectoryDepth = 64
	defaultResultBytes       = 128 * 1024
	defaultResultEntries     = 10_000
	maxConfiguredResultBytes = 64 * 1024 * 1024
	maxConfiguredEntries     = 100_000
	maxFilesystemScanEntries = 100_000
	maxMutationFileBytes     = 16 * 1024 * 1024
	maxMutationEdits         = 256
	resultTruncatedMarker    = "[filesystem result truncated at the configured safety limit; use pagination or narrow the path or pattern]"
	processTruncatedMarker   = "[process output truncated; inspect a narrower command]"
)

type DefinitionOption func(*agenttool.ToolDescriptor)

func WithCapability(capability string) DefinitionOption {
	return func(d *agenttool.ToolDescriptor) { d.Capability = capability }
}
func WithMaxResultBytes(limit int) DefinitionOption {
	return func(d *agenttool.ToolDescriptor) { d.MaxResultBytes = limit }
}
func WithPresentation(presentation agenttool.ToolPresentationKind) DefinitionOption {
	return func(d *agenttool.ToolDescriptor) { d.Presentation = agenttool.UniformToolPresentation(presentation) }
}

func applyDefinitionOptions(d agenttool.ToolDescriptor, opts []DefinitionOption) agenttool.ToolDescriptor {
	for _, opt := range opts {
		if opt != nil {
			opt(&d)
		}
	}
	return d
}

func readDescriptor(options ...DefinitionOption) agenttool.ToolDescriptor {
	return applyDefinitionOptions(agenttool.ToolDescriptor{
		Source: agenttool.ToolSourceRead, Execution: agenttool.ToolExecutionParallelRead,
		MutationScope: agenttool.ToolMutationNone, PostCheck: agenttool.ToolPostCheckNone,
		Recovery: agenttool.ToolRecoveryReadOnly, ResultRecoveryKind: agentschema.ToolResultRecoveryRead,
		ResultProjection: agentschema.ToolResultBoundedModelContext, ResultRetention: agentschema.ToolResultDeferred,
		Steering: agenttool.SteeringFinishCurrent, MaxResultBytes: defaultResultBytes,
	}, options)
}

func writeDescriptor(options ...DefinitionOption) agenttool.ToolDescriptor {
	return applyDefinitionOptions(agenttool.ToolDescriptor{
		Source: agenttool.ToolSourceWrite, Execution: agenttool.ToolExecutionWorkspaceExclusive,
		MutationScope: agenttool.ToolMutationWorkspace, PostCheck: agenttool.ToolPostCheckWorkspaceChange,
		Recovery: agenttool.ToolRecoveryReconcilable, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultProtected, Steering: agenttool.SteeringFinishCurrent,
		MaxResultBytes: defaultResultBytes, Presentation: agenttool.UniformToolPresentation(agenttool.ToolPresentationFile),
	}, options)
}

func shellDescriptor(options ...DefinitionOption) agenttool.ToolDescriptor {
	return applyDefinitionOptions(agenttool.ToolDescriptor{
		Source: agenttool.ToolSourceShell, Execution: agenttool.ToolExecutionWorkspaceExclusive,
		MutationScope: agenttool.ToolMutationExternal, PostCheck: agenttool.ToolPostCheckExternalReceipt,
		Recovery: agenttool.ToolRecoveryNonIdempotent, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultProtected, Steering: agenttool.SteeringFinishCurrent,
		MaxResultBytes: defaultResultBytes, Presentation: agenttool.UniformToolPresentation(agenttool.ToolPresentationTerminal),
	}, options)
}

func normalizeAndDecode[T any](arguments string) (T, error) {
	var input T
	info, err := agenttool.GoStruct2ToolInfo[T]("arguments", "")
	if err != nil {
		return input, err
	}
	normalized, err := agenttool.NormalizeToolArguments(info, arguments)
	if err != nil {
		return input, err
	}
	return input, json.Unmarshal([]byte(normalized), &input)
}

func JSONResult(value any) (agentschema.ToolResult, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return agentschema.ToolResult{}, fmt.Errorf("encode tool result: %w", err)
	}
	return agentschema.TextToolResult(string(encoded)), nil
}

// fitToolResultBudget finds the largest count in [0, total] whose built ToolResult
// fits both ModelContent and Details within maxResultBytes.
func fitToolResultBudget(total, maxResultBytes int, build func(int) (agentschema.ToolResult, error)) (agentschema.ToolResult, int, error) {
	full, err := build(total)
	if err != nil || (len(full.ModelContent) <= maxResultBytes && len(full.Details) <= maxResultBytes) {
		return full, total, err
	}
	low, high, bestCount := 0, total-1, -1
	var best agentschema.ToolResult
	for low <= high {
		mid := low + (high-low)/2
		cand, err := build(mid)
		if err != nil {
			return agentschema.ToolResult{}, -1, err
		}
		if len(cand.ModelContent) <= maxResultBytes && len(cand.Details) <= maxResultBytes {
			best, bestCount, low = cand, mid, mid+1
		} else {
			high = mid - 1
		}
	}
	return best, bestCount, nil
}

func lineNumbers(content string, start int) string {
	if content == "" {
		return ""
	}
	lines := strings.Split(content, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	var b strings.Builder
	for i, line := range lines {
		fmt.Fprintf(&b, "%d\t%s", start+i, line)
		if i < len(lines)-1 || strings.HasSuffix(content, "\n") {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func boundedString(content string, limit int) string {
	if len(content) <= limit {
		return content
	}
	out, _ := truncateUTF8WithMarker(content, "\n"+resultTruncatedMarker, limit)
	return out
}

func truncateUTF8(content string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(content) <= limit {
		return content
	}
	end := limit
	for end > 0 && !utf8.RuneStart(content[end]) {
		end--
	}
	return content[:end]
}

func truncateUTF8WithMarker(content, marker string, limit int) (string, bool) {
	if len(content) <= limit {
		return content, false
	}
	if limit <= 0 {
		return "", true
	}
	if len(marker) >= limit {
		return truncateUTF8(marker, limit), true
	}
	return truncateUTF8(content, limit-len(marker)) + marker, true
}

func contextError(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	return ctx.Err()
}

// --- Lazy toolset definition & schema helpers ---

type definitionToolset struct {
	build   func(context.Context) (agenttool.Toolset, error)
	once    sync.Once
	toolset agenttool.Toolset
	err     error
}

func defineToolset(build func(context.Context) (agenttool.Toolset, error)) agenttool.Toolset {
	return &definitionToolset{build: build}
}

func (d *definitionToolset) InitializeDefinition(ctx context.Context) error {
	if d == nil {
		return errors.New("toolset Definition is nil")
	}
	d.once.Do(func() {
		if d.build == nil {
			d.err = errors.New("toolset Definition builder is nil")
			return
		}
		if d.toolset, d.err = d.build(ctx); d.err == nil && d.toolset == nil {
			d.err = errors.New("toolset Definition returned nil")
		}
	})
	return d.err
}

func (d *definitionToolset) Identity() agentschema.CapabilityIdentity {
	if err := d.InitializeDefinition(context.Background()); err != nil {
		return agentschema.CapabilityIdentity{}
	}
	return d.toolset.Identity()
}

func (d *definitionToolset) PrepareTools(ctx context.Context, req agenttool.ToolRequest) ([]agenttool.ToolDefinition, error) {
	if err := d.InitializeDefinition(ctx); err != nil {
		return nil, err
	}
	return d.toolset.PrepareTools(ctx, req)
}

var (
	_ agent.DefinitionInitializer = (*definitionToolset)(nil)
	_ agenttool.Toolset           = (*definitionToolset)(nil)
)

func validateAdapterIdentity(name string, id agentschema.CapabilityIdentity) error {
	if strings.TrimSpace(id.Kind) == "" || id.Version == 0 {
		return fmt.Errorf("%s requires a stable Identity", name)
	}
	return nil
}

func toolsetIdentity(kind string, cfg any) agentschema.CapabilityIdentity {
	enc, err := json.Marshal(cfg)
	if err != nil {
		return agentschema.CapabilityIdentity{}
	}
	h := sha256.Sum256(enc)
	return agentschema.CapabilityIdentity{Kind: kind, Version: 1, ConfigHash: hex.EncodeToString(h[:])}
}

func (ws *LocalWorkspace) Identity() agentschema.CapabilityIdentity {
	if ws == nil {
		return agentschema.CapabilityIdentity{}
	}
	return toolsetIdentity("tools.workspace.local", struct {
		Contract          int
		Root              string
		RipgrepExecutable string
		Limits            WorkspaceLimits
	}{2, ws.Root(), ws.ripgrepExecutable, ws.Limits()})
}

func reflectedToolSchema[T any]() (*jsonschema.Schema, error) {
	p, err := agenttool.GoStruct2ParamsOneOf[T]()
	if err != nil {
		return nil, err
	}
	return p.ToJSONSchema()
}

func newSchemaTool[T, D any](name, desc string, schema *jsonschema.Schema, invoke agenttool.InvokeFunc[T, D]) (agenttool.Tool, error) {
	if schema == nil {
		return nil, fmt.Errorf("build %s tool: schema is nil", name)
	}
	return agenttool.NewTool(&agentschema.ToolInfo{Name: name, Desc: desc, ParamsOneOf: agentschema.NewParamsOneOfByJSONSchema(schema)}, invoke), nil
}

func batchToolSchema[T any](field string) (*jsonschema.Schema, error) {
	s, err := reflectedToolSchema[T]()
	if err != nil {
		return nil, err
	}
	arr, ok := s.Properties.Get(field)
	if !ok || arr.Items == nil {
		return nil, fmt.Errorf("batch field %q has no item schema", field)
	}
	arr.Items.Comments = "agent:independent-batch-item"
	return s, nil
}
