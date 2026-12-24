// Package structural defines Denova's product-facing command vocabulary for manual Agent context mutations.
package structural

import (
	"crypto/sha256"
	"fmt"
	"strings"

	"denova/internal/agents/context/compaction"
	agentrun "denova/internal/agents/run"
)

type Action string

const (
	Compact Action = "compact_context"
	Remove  Action = "remove_compaction"
)

type Result struct {
	Compaction compaction.Result
	Removed    bool
}

type Spec struct {
	CommandID string
	Action    Action
	Ref       agentrun.ContextCompactionRef
}

// CommandID derives a deterministic caller-owned idempotency key from its semantic scope.
func CommandID(prefix string, parts ...string) string {
	h := sha256.New()
	prefix = strings.TrimSpace(prefix)
	_, _ = h.Write([]byte(prefix))
	for _, part := range parts {
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(strings.TrimSpace(part)))
	}
	return fmt.Sprintf("%s-%x", prefix, h.Sum(nil))
}
