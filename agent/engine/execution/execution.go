// Package execution defines execution policy and invocation-scoped host services.
// Runtime state is supplied through narrow callbacks, not lifecycle handles.
package execution

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

const TodoCapability = "agent.todo"

// ErrCapabilityStateConflict reports that a cycle-local capability decision was
// derived from a Session value that changed before the decision committed.
var ErrCapabilityStateConflict = errors.New("Agent Session capability state changed")

type ExecutionPolicy struct {
	Retry                          *agentmodel.RetryConfig
	ModelMaxAttempts               int // includes initial call and retries/repairs; 0 means 1
	RetryIdentity                  agentschema.CapabilityIdentity
	ToolParallelism                int
	MaxIterations                  int
	IdleTimeout                    time.Duration // continuous inactivity limit; 0 means unlimited
	MaxAutomaticCompactionFailures int
}

type (
	inspectionContextKey      struct{}
	capabilityStateContextKey struct{}
	completionRequestKey      struct{}
	toolCallContextKey        struct{}
	invocationScopeKey        struct{}
	invocationIdentityKey     struct{}
	ModelResponseSeedKey      struct{}
)

// IsInspection reports whether Agent is preparing a read-only Session preview.
func IsInspection(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	inspecting, _ := ctx.Value(inspectionContextKey{}).(bool)
	return inspecting
}

func ContextWithInspection(ctx context.Context) context.Context {
	return context.WithValue(nonNilContext(ctx), inspectionContextKey{}, true)
}

const maxIdempotencyKeyBytes = 4 << 10

// ValidateIdempotencyKey enforces the Agent command-identity boundary.
func ValidateIdempotencyKey(key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return fmt.Errorf("%w: idempotency key is required for stable retry", agentschema.ErrInvalidInput)
	}
	if len(key) > maxIdempotencyKeyBytes {
		return fmt.Errorf("%w: idempotency key exceeds %d bytes", agentschema.ErrInvalidInput, maxIdempotencyKeyBytes)
	}
	return nil
}

// sessionStateAccess is the tool-facing capability transaction boundary.
type sessionStateAccess interface {
	LoadState(string, any) (bool, error)
	UpdateState(string, func(json.RawMessage, bool) (json.RawMessage, bool, error)) error
}

func ContextWithCapabilityState(ctx context.Context, state sessionStateAccess) context.Context {
	return context.WithValue(ctx, capabilityStateContextKey{}, state)
}

func LoadSessionState(ctx context.Context, capability string, target any) (bool, error) {
	state, _ := nonNilContext(ctx).Value(capabilityStateContextKey{}).(sessionStateAccess)
	if state == nil {
		return false, agentschema.ErrCapabilityUnsupported
	}
	return state.LoadState(capability, target)
}

func UpdateSessionState(ctx context.Context, capability string, update func(json.RawMessage, bool) (json.RawMessage, bool, error)) error {
	state, _ := nonNilContext(ctx).Value(capabilityStateContextKey{}).(sessionStateAccess)
	if state == nil {
		return agentschema.ErrCapabilityUnsupported
	}
	return state.UpdateState(capability, update)
}

func ContextWithCompletionRequest(ctx context.Context, request func() bool) context.Context {
	return context.WithValue(ctx, completionRequestKey{}, request)
}

// RequestCompletionAfterTools asks the current root Agent to finish at the
// next completed tool batch, after all accepted effects are checkpointed.
func RequestCompletionAfterTools(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	request, _ := ctx.Value(completionRequestKey{}).(func() bool)
	return request != nil && request()
}

type toolCallContext struct {
	providerCallID string
	executionID    string
	name           string
}

func ContextWithToolCall(ctx context.Context, callID, name string) context.Context {
	return context.WithValue(nonNilContext(ctx), toolCallContextKey{}, toolCallContext{providerCallID: callID, name: name})
}

func ContextWithToolExecution(ctx context.Context, executionID, providerCallID, name string) context.Context {
	return context.WithValue(nonNilContext(ctx), toolCallContextKey{}, toolCallContext{
		executionID: executionID, providerCallID: providerCallID, name: name,
	})
}

func ToolCallID(ctx context.Context) string {
	metadata, _ := toolCallMetadata(ctx)
	return metadata.providerCallID
}

func ToolName(ctx context.Context) string {
	metadata, _ := toolCallMetadata(ctx)
	return metadata.name
}

func CurrentToolExecutionID(ctx context.Context) string {
	metadata, _ := toolCallMetadata(ctx)
	return metadata.executionID
}

func toolCallMetadata(ctx context.Context) (toolCallContext, bool) {
	if ctx == nil {
		return toolCallContext{}, false
	}
	metadata, ok := ctx.Value(toolCallContextKey{}).(toolCallContext)
	return metadata, ok
}

// InvocationScope identifies one root or delegated Agent invocation.
type InvocationScope struct {
	ID            string
	Depth         int
	RunPath       []string
	ToolNamespace string
	OperationID   string
	Cycle         int
}

// InvocationIdentity is the caller-owned stable identity of one root model cycle.
type InvocationIdentity struct {
	Scope       string
	OperationID string
	Cycle       int
	RunID       string
}

type invocationContextValue struct {
	scope InvocationScope
	state *invocationResourceState
}

type invocationResource struct {
	value   any
	cleanup func(context.Context) error
}

type invocationResourceState struct {
	mu        sync.Mutex
	resources map[string]invocationResource
	order     []string
	closed    bool
	children  uint64
	responses uint64
}

var invocationSequence atomic.Uint64

// BeginChildInvocation derives an isolated child scope from the current task tool call.
func BeginChildInvocation(ctx context.Context, childName string) (context.Context, func() error, error) {
	ctx = nonNilContext(ctx)
	childName = strings.TrimSpace(childName)
	if childName == "" {
		return nil, nil, errors.New("child invocation requires an Agent name")
	}
	depth, runPath, parentNamespace, operationID, cycle, childOrdinal := 1, []string{childName}, "", "", 0, uint64(1)
	if parent, ok := invocationValueFromContext(ctx); ok {
		depth = parent.scope.Depth + 1
		runPath = append(append([]string(nil), parent.scope.RunPath...), childName)
		parentNamespace, operationID, cycle = parent.scope.ToolNamespace, parent.scope.OperationID, parent.scope.Cycle
		parent.state.mu.Lock()
		parent.state.children++
		childOrdinal = parent.state.children
		parent.state.mu.Unlock()
	}
	delegationID := strings.TrimSpace(CurrentToolExecutionID(ctx))
	if delegationID == "" {
		delegationID = ToolExecutionID(ctx, ToolCallID(ctx))
	}
	ns := HashedExecutionID("inv", strings.TrimSpace(parentNamespace), strings.TrimSpace(delegationID), childName, fmt.Sprintf("child:%d", childOrdinal))
	return beginInvocation(ctx, InvocationScope{
		ID: nextInvocationID(), Depth: depth, RunPath: runPath,
		ToolNamespace: ns, OperationID: operationID, Cycle: cycle,
	})
}

func BeginRootInvocation(ctx context.Context, agentName string) (context.Context, func() error, error) {
	ctx = nonNilContext(ctx)
	if _, ok := invocationValueFromContext(ctx); ok {
		return ctx, func() error { return nil }, nil
	}
	if agentName = strings.TrimSpace(agentName); agentName == "" {
		agentName = "agent"
	}
	identity, _ := InvocationIdentityFromContext(ctx)
	ns := RootToolNamespace(identity, agentName)
	return beginInvocation(ctx, InvocationScope{
		ID: ns, Depth: 0, RunPath: []string{agentName},
		ToolNamespace: ns, OperationID: identity.OperationID, Cycle: identity.Cycle,
	})
}

func beginInvocation(ctx context.Context, scope InvocationScope) (context.Context, func() error, error) {
	state := &invocationResourceState{resources: make(map[string]invocationResource)}
	if scope.Depth == 0 {
		if ordinal, ok := ctx.Value(ModelResponseSeedKey{}).(int); ok && ordinal > 0 {
			state.responses = uint64(ordinal)
		}
	}
	value := invocationContextValue{scope: cloneInvocationScope(scope), state: state}
	invocationCtx, cancel := context.WithCancel(context.WithValue(ctx, invocationScopeKey{}, value))
	var once sync.Once
	var closeErr error
	return invocationCtx, func() error {
		once.Do(func() {
			cancel()
			closeErr = state.close(context.Background())
		})
		return closeErr
	}, nil
}

func InvocationScopeFromContext(ctx context.Context) (InvocationScope, bool) {
	value, ok := invocationValueFromContext(ctx)
	if !ok {
		return InvocationScope{}, false
	}
	return cloneInvocationScope(value.scope), true
}

func IsRootInvocation(ctx context.Context) bool {
	scope, ok := InvocationScopeFromContext(ctx)
	return !ok || scope.Depth == 0
}

func ContextWithInvocationIdentity(ctx context.Context, identity InvocationIdentity) context.Context {
	identity.Scope = strings.TrimSpace(identity.Scope)
	identity.OperationID = strings.TrimSpace(identity.OperationID)
	identity.RunID = strings.TrimSpace(identity.RunID)
	identity.Cycle = max(0, identity.Cycle)
	return context.WithValue(nonNilContext(ctx), invocationIdentityKey{}, identity)
}

func InvocationIdentityFromContext(ctx context.Context) (InvocationIdentity, bool) {
	if ctx == nil {
		return InvocationIdentity{}, false
	}
	identity, ok := ctx.Value(invocationIdentityKey{}).(InvocationIdentity)
	if !ok {
		return InvocationIdentity{}, false
	}
	return identity, identity.Scope != "" || identity.OperationID != "" || identity.RunID != ""
}

func ToolExecutionID(ctx context.Context, providerCallID string) string {
	providerCallID = strings.TrimSpace(providerCallID)
	if metadata, ok := toolCallMetadata(ctx); ok && metadata.executionID != "" {
		if providerCallID == "" || metadata.providerCallID == "" || providerCallID == metadata.providerCallID {
			return metadata.executionID
		}
	}
	if providerCallID == "" {
		return ""
	}
	scope, ok := InvocationScopeFromContext(ctx)
	if !ok || strings.TrimSpace(scope.ToolNamespace) == "" {
		return providerCallID
	}
	return HashedExecutionID("direct", scope.ToolNamespace, providerCallID)
}

func ToolExecutionIDForOrdinal(ctx context.Context, modelResponseOrdinal, toolOrdinal int) string {
	scope, ok := InvocationScopeFromContext(ctx)
	if !ok || strings.TrimSpace(scope.ToolNamespace) == "" || modelResponseOrdinal <= 0 || toolOrdinal < 0 {
		return ""
	}
	return ExecutionIDForNamespace(scope.ToolNamespace, modelResponseOrdinal, toolOrdinal)
}

func NextModelResponseOrdinal(ctx context.Context) int {
	value, ok := invocationValueFromContext(ctx)
	if !ok || value.state == nil {
		return 0
	}
	value.state.mu.Lock()
	defer value.state.mu.Unlock()
	value.state.responses++
	return int(value.state.responses)
}

// InvocationResource returns one serialized resource per invocation and key;
// cleanup runs once in LIFO order when the invocation finishes.
func InvocationResource[T any](ctx context.Context, key string, create func(context.Context) (T, func(context.Context) error, error)) (T, error) {
	var zero T
	if key = strings.TrimSpace(key); key == "" {
		return zero, errors.New("invocation resource key is required")
	}
	if create == nil {
		return zero, errors.New("invocation resource factory is required")
	}
	value, ok := invocationValueFromContext(ctx)
	if !ok || value.state == nil {
		return zero, errors.New("invocation resource requires an active Agent invocation")
	}
	value.state.mu.Lock()
	defer value.state.mu.Unlock()
	if value.state.closed {
		return zero, errors.New("Agent invocation is already closed")
	}
	if existing, exists := value.state.resources[key]; exists {
		resource, valid := existing.value.(T)
		if !valid {
			return zero, fmt.Errorf("invocation resource %q has an incompatible type", key)
		}
		return resource, nil
	}
	resource, cleanup, err := create(ctx)
	if err != nil {
		return zero, err
	}
	value.state.resources[key] = invocationResource{value: resource, cleanup: cleanup}
	value.state.order = append(value.state.order, key)
	return resource, nil
}

func (state *invocationResourceState) close(ctx context.Context) error {
	if state == nil {
		return nil
	}
	state.mu.Lock()
	if state.closed {
		state.mu.Unlock()
		return nil
	}
	state.closed = true
	resources, order := state.resources, append([]string(nil), state.order...)
	state.resources, state.order = nil, nil
	state.mu.Unlock()
	var closeErrors []error
	for i := len(order) - 1; i >= 0; i-- {
		if cleanup := resources[order[i]].cleanup; cleanup != nil {
			if err := cleanup(ctx); err != nil {
				closeErrors = append(closeErrors, fmt.Errorf("close invocation resource %q: %w", order[i], err))
			}
		}
	}
	return errors.Join(closeErrors...)
}

func invocationValueFromContext(ctx context.Context) (invocationContextValue, bool) {
	if ctx == nil {
		return invocationContextValue{}, false
	}
	value, ok := ctx.Value(invocationScopeKey{}).(invocationContextValue)
	return value, ok && value.state != nil
}

func nextInvocationID() string { return fmt.Sprintf("inv-%016x", invocationSequence.Add(1)) }

func RootToolNamespace(identity InvocationIdentity, agentName string) string {
	if opID := strings.TrimSpace(identity.OperationID); opID != "" && identity.Cycle > 0 {
		return HashedExecutionID("inv", identity.Scope, opID, fmt.Sprintf("cycle:%d", identity.Cycle), agentName)
	}
	if runID := strings.TrimSpace(identity.RunID); runID != "" {
		return HashedExecutionID("inv", identity.Scope, "run:"+runID, agentName)
	}
	return HashedExecutionID("inv", "standalone", nextInvocationID(), agentName)
}

func ExecutionIDForNamespace(namespace string, modelResponseOrdinal, toolOrdinal int) string {
	return HashedExecutionID("tool", strings.TrimSpace(namespace),
		fmt.Sprintf("response:%d", modelResponseOrdinal), fmt.Sprintf("tool:%d", toolOrdinal))
}

func HashedExecutionID(prefix string, parts ...string) string {
	digest := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return prefix + "-" + hex.EncodeToString(digest[:16])
}

func cloneInvocationScope(scope InvocationScope) InvocationScope {
	scope.RunPath = append([]string(nil), scope.RunPath...)
	return scope
}

func nonNilContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
