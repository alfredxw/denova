package execution

import (
	"context"
	"errors"
	"strings"
	"testing"

	agentstructural "denova/internal/agents/context/structural"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

func TestStructuralOperationRejectsInvalidPublicRequestBeforeOpeningSession(t *testing.T) {
	t.Parallel()

	rt := NewEphemeralRuntime()
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	for _, spec := range []agentstructural.Spec{
		{Action: agentstructural.Compact},
		{Action: agentstructural.Compact, CommandID: strings.Repeat("x", 4<<10+1)},
		{Action: agentstructural.Action("future-action"), CommandID: "unsupported-structural-action"},
	} {
		if _, err := rt.ExecuteStructuralOperation(context.Background(), Cycle{}, spec); !errors.Is(err, agentschema.ErrInvalidInput) {
			t.Fatalf("ExecuteStructuralOperation(%#v) error = %v, want ErrInvalidInput", spec, err)
		}
	}
}
