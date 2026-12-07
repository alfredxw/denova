package chat

import (
	agentcontext "denova/internal/agents/context"
	"denova/internal/agents/session"

	agenttool "github.com/alfredxw/denova/agent/tool"
)

// Conversation is the stable orchestration boundary used by chat and execution.
// Concrete storage-backed implementations belong to the conversation package.
type Conversation interface {
	agentcontext.ModelContextAssembler
	AppendAssistant(content string) error
	MarkInterrupted(userMessage, assistantContent, reason string) error
	PendingInterruption() *session.Interruption
	ResolveInterruption(id string) error
}

// ToolArtifactStoreProvider lets the public lifecycle bind Denova's scoped
// store as Definition.Artifacts. Product middleware must not inject a second
// process-local storage authority.
type ToolArtifactStoreProvider interface {
	ToolArtifactStore() agenttool.ToolArtifactBackend
}
