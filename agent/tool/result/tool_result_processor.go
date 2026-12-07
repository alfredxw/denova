package result

import (
	"context"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

// ToolResultProcessRequest is the immutable post-execution view supplied by
// modelToolLoop. Processors may project, materialize, and attach recovery metadata, but
// cannot change the already-approved tool arguments or execute the tool again.
type ToolResultProcessRequest struct {
	ToolName       string
	Arguments      string
	ExecutionID    string
	ProviderCallID string
	// BatchSize includes every call in the owning assistant response. A
	// processor can divide a batch budget deterministically even when calls
	// finish in parallel. Zero means a direct, single-result invocation.
	BatchSize  int
	Definition agenttool.ToolDefinitionSnapshot
	Result     agentschema.ToolResult
}

// ToolResultProcessor is the fixed post-tool result seam. It runs after the
// approved endpoint and all execution middleware, and before normalization,
// event publication, transcript persistence, cleanup, and compaction.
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
