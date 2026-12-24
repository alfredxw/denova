package canonical

import (
	"context"
	"errors"
	"fmt"
	"strings"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

var ErrInvalidCanonicalMessages = errors.New("agent canonical history is invalid")

type CanonicalHistoryHead struct {
	Identity string `json:"identity"`
	Revision string `json:"revision"`
}

type CanonicalHistorySource interface {
	CanonicalHistoryHead(context.Context) (CanonicalHistoryHead, error)
	CanonicalMessages(context.Context) ([]*agentschema.Message, error)
}

type CanonicalHistoryVisitor interface {
	VisitCanonicalMessages(context.Context, func(*agentschema.Message) error) error
}

type CanonicalHistoryWindow interface {
	ReadCanonicalWindow(context.Context, int, *agenthistory.HistoryArchive) ([]*agentschema.Message, error)
}

type CommitStage string

const (
	CommitInput   CommitStage = "input"
	CommitContext CommitStage = "context"
	CommitOutput  CommitStage = "output"
)

type CommitIdentity struct {
	Session   agentsession.Key
	CommandID string
	RunID     string
	Cycle     int
	Stage     CommitStage
}

type InputCommitRequest struct {
	Identity   CommitIdentity
	Hash       string
	Input      agentschema.Input
	Checkpoint CanonicalCheckpoint
}

type OutputCommitRequest struct {
	Identity        CommitIdentity
	Hash            string
	Message         agentschema.Message
	CompletedByTool bool
	ContextMessages []*agentschema.Message
	ActiveUserIndex int
	Checkpoint      CanonicalCheckpoint
}

type ContextCommitRequest struct {
	Identity   CommitIdentity
	Sequence   int
	Messages   []agentschema.Message
	Checkpoint CanonicalCheckpoint
}

type CanonicalCheckpoint func(CommitReceipt) (JournalCheckpoint, error)

type JournalCheckpoint struct {
	Session          agentsession.Key
	ExpectedRevision agentsession.Revision
	Records          []agentsession.Record
}

type CommitReceipt struct{ Revision string }

type OutputProjection struct {
	Content         string
	Thinking        string
	ContextMessages []*agentschema.Message
}

type OutputCommitReceipt struct {
	Revision   string
	Transcript *OutputProjection
}

type CanonicalPreparedOutput interface {
	PendingOutput(context.Context, CommitIdentity) (*agentschema.Message, error)
}

type EffectRequest struct {
	ID       string
	Identity CommitIdentity
	CallID   string
	Index    int
	Effect   agentschema.Effect
}

type EffectResult struct {
	ID       string
	Revision string
	Error    string
}

type CanonicalAdapter interface {
	Identity() agentschema.CapabilityIdentity
	MaterializeInput(context.Context, InputCommitRequest) (CommitReceipt, error)
	CommitOutput(context.Context, OutputCommitRequest) (OutputCommitReceipt, error)
}

type CanonicalContextAdapter interface {
	CommitContext(context.Context, ContextCommitRequest) (CommitReceipt, error)
}

type CanonicalAdapterFuncs struct {
	CapabilityIdentity agentschema.CapabilityIdentity
	MaterializeInputFn func(context.Context, InputCommitRequest) (CommitReceipt, error)
	CommitOutputFn     func(context.Context, OutputCommitRequest) (OutputCommitReceipt, error)
}

func (a CanonicalAdapterFuncs) Identity() agentschema.CapabilityIdentity { return a.CapabilityIdentity }
func (a CanonicalAdapterFuncs) MaterializeInput(ctx context.Context, req InputCommitRequest) (CommitReceipt, error) {
	if a.MaterializeInputFn == nil {
		return CommitReceipt{}, agentschema.ErrCapabilityUnsupported
	}
	return a.MaterializeInputFn(ctx, req)
}
func (a CanonicalAdapterFuncs) CommitOutput(ctx context.Context, req OutputCommitRequest) (OutputCommitReceipt, error) {
	if a.CommitOutputFn == nil {
		return OutputCommitReceipt{}, agentschema.ErrCapabilityUnsupported
	}
	return a.CommitOutputFn(ctx, req)
}

type EffectApplier interface {
	Identity() agentschema.CapabilityIdentity
	ApplyEffects(context.Context, []EffectRequest) ([]EffectResult, error)
}

type EffectApplierFuncs struct {
	CapabilityIdentity agentschema.CapabilityIdentity
	ApplyEffectsFn     func(context.Context, []EffectRequest) ([]EffectResult, error)
}

func (a EffectApplierFuncs) Identity() agentschema.CapabilityIdentity { return a.CapabilityIdentity }
func (a EffectApplierFuncs) ApplyEffects(ctx context.Context, reqs []EffectRequest) ([]EffectResult, error) {
	if a.ApplyEffectsFn == nil {
		return nil, agentschema.ErrCapabilityUnsupported
	}
	return a.ApplyEffectsFn(ctx, reqs)
}

type ProductAcceptor interface {
	CommitProductAcceptance(context.Context, *agentschema.ToolResult, func(CanonicalCheckpoint) error) error
}

type productAcceptorContextKey struct{}

func ContextWithProductAcceptor(ctx context.Context, accept ProductAcceptor) context.Context {
	return context.WithValue(ctx, productAcceptorContextKey{}, accept)
}

func CommitProductAcceptance(ctx context.Context, result *agentschema.ToolResult, commit func(CanonicalCheckpoint) error) error {
	host, _ := ctx.Value(productAcceptorContextKey{}).(ProductAcceptor)
	if host == nil {
		return commit(nil)
	}
	return host.CommitProductAcceptance(ctx, result, commit)
}

func CanonicalContextStateOrder(messages []*agentschema.Message) []*agentschema.Message {
	in := agentschema.CloneMessages(messages)
	out := make([]*agentschema.Message, 0, len(in))
	for i := 0; i < len(in); {
		m := in[i]
		if m == nil || m.Role != agentschema.User || agenthistory.IsContextStateMessage(m) || agentschema.IsAgentContinuationMessage(m) {
			out = append(out, m)
			i++
			continue
		}
		end := i + 1
		for end < len(in) && agenthistory.IsContextStateMessage(in[end]) {
			end++
		}
		out = append(out, in[i+1:end]...)
		out = append(out, m)
		i = end
	}
	return out
}

func ValidateImportedTranscript(messages []*agentschema.Message) error {
	pending := make(map[string]struct{})
	for i, m := range messages {
		if m == nil {
			return fmt.Errorf("Agent transcript message %d is nil", i)
		}
		if len(pending) > 0 && m.Role != agentschema.ToolRole {
			return fmt.Errorf("Agent transcript message %d splits an incomplete tool-result batch", i)
		}
		switch m.Role {
		case agentschema.User:
			if len(m.ToolCalls) != 0 || strings.TrimSpace(m.ToolCallID) != "" {
				return fmt.Errorf("Agent transcript user message %d contains tool protocol fields", i)
			}
		case agentschema.Assistant:
			if strings.TrimSpace(m.ToolCallID) != "" {
				return fmt.Errorf("Agent transcript assistant message %d contains a tool result ID", i)
			}
			for _, c := range m.ToolCalls {
				id := strings.TrimSpace(c.ID)
				if id == "" || strings.TrimSpace(c.Function.Name) == "" {
					return fmt.Errorf("Agent transcript assistant message %d has an invalid tool call", i)
				}
				if _, dup := pending[id]; dup {
					return fmt.Errorf("Agent transcript assistant message %d repeats tool call %q", i, id)
				}
				pending[id] = struct{}{}
			}
		case agentschema.ToolRole:
			if len(m.ToolCalls) != 0 {
				return fmt.Errorf("Agent transcript tool message %d contains nested tool calls", i)
			}
			id := strings.TrimSpace(m.ToolCallID)
			if _, ok := pending[id]; !ok || id == "" {
				return fmt.Errorf("Agent transcript tool message %d has no matching pending call", i)
			}
			delete(pending, id)
		case agentschema.System:
			return fmt.Errorf("Agent transcript message %d is system-owned and cannot be product-imported", i)
		default:
			return fmt.Errorf("Agent transcript message %d has unsupported role %q", i, m.Role)
		}
	}
	if len(pending) > 0 {
		return errors.New("Agent transcript ends with an incomplete tool-result batch")
	}
	return nil
}

func ValidateContextCommitMessages(messages []*agentschema.Message) error {
	if len(messages) == 0 || messages[0] == nil {
		return errors.New("canonical context commit requires messages")
	}
	first := messages[0]
	switch {
	case first.Role == agentschema.Assistant && len(first.ToolCalls) > 0:
		if len(messages) < 2 {
			return errors.New("canonical tool batch requires one assistant call message and its results")
		}
		pending, err := ValidateCanonicalToolCallMessage(first)
		if err != nil {
			return err
		}
		if len(messages) != len(first.ToolCalls)+1 {
			return errors.New("canonical tool batch must contain exactly one result per tool call")
		}
		for i, m := range messages[1:] {
			if m == nil || m.Role != agentschema.ToolRole || len(m.ToolCalls) != 0 || m.TaskCompletion != nil {
				return fmt.Errorf("canonical tool result %d is invalid", i)
			}
			id := strings.TrimSpace(m.ToolCallID)
			if _, ok := pending[id]; !ok || id == "" {
				return fmt.Errorf("canonical tool result %d has no matching call", i)
			}
			delete(pending, id)
		}
		if len(pending) != 0 {
			return errors.New("canonical tool batch is missing tool results")
		}
		return nil
	case first.Role == agentschema.Assistant:
		if len(messages) < 2 || first.ToolCallID != "" || first.TaskCompletion != nil {
			return errors.New("canonical continuation requires an assistant response and user feedback")
		}
		for i, m := range messages[1:] {
			if !agentschema.IsAgentContinuationMessage(m) || len(m.ToolCalls) != 0 || m.ToolCallID != "" || m.TaskCompletion != nil || agenthistory.IsContextStateMessage(m) {
				return fmt.Errorf("canonical continuation message %d is invalid", i)
			}
		}
		return nil
	case first.Role == agentschema.User && agenthistory.IsContextStateMessage(first):
		for i, m := range messages {
			if m == nil || m.Role != agentschema.User || !agenthistory.IsContextStateMessage(m) || m.TaskCompletion != nil ||
				len(m.ToolCalls) != 0 || strings.TrimSpace(m.ToolCallID) != "" {
				return fmt.Errorf("canonical context state message %d is invalid", i)
			}
		}
		if _, err := agenthistory.RebuildContextStateSnapshot(messages); err != nil {
			return fmt.Errorf("validate canonical context state: %w", err)
		}
		return nil
	case first.Role == agentschema.User && first.TaskCompletion != nil:
		for i, m := range messages {
			if m == nil || m.Role != agentschema.User || m.TaskCompletion == nil ||
				strings.TrimSpace(m.TaskCompletion.CompletionID) == "" || strings.TrimSpace(m.TaskCompletion.Author) == "" ||
				strings.TrimSpace(m.TaskCompletion.Recipient) == "" || len(m.ToolCalls) != 0 ||
				strings.TrimSpace(m.ToolCallID) != "" || agenthistory.IsContextStateMessage(m) {
				return fmt.Errorf("canonical task completion message %d is invalid", i)
			}
		}
		return nil
	default:
		return errors.New("canonical context messages do not form a supported batch")
	}
}

func ValidateCanonicalToolCallMessage(m *agentschema.Message) (map[string]struct{}, error) {
	if m == nil || m.Role != agentschema.Assistant || len(m.ToolCalls) == 0 ||
		strings.TrimSpace(m.ToolCallID) != "" || m.TaskCompletion != nil {
		return nil, errors.New("canonical tool batch requires an assistant tool-call message")
	}
	pending := make(map[string]struct{}, len(m.ToolCalls))
	for _, c := range m.ToolCalls {
		id := strings.TrimSpace(c.ID)
		if id == "" || strings.TrimSpace(c.Function.Name) == "" {
			return nil, errors.New("canonical tool batch contains an invalid tool call")
		}
		if err := agenttool.ValidateToolArgumentsJSON(c.Function.Arguments); err != nil {
			return nil, fmt.Errorf("canonical tool call %q arguments: %w", id, err)
		}
		if _, dup := pending[id]; dup {
			return nil, fmt.Errorf("canonical tool batch repeats tool call %q", id)
		}
		pending[id] = struct{}{}
	}
	return pending, nil
}

func ValidateContextCommit(req ContextCommitRequest) error {
	if req.Identity.Stage != CommitContext {
		return errors.New("canonical context commit has a non-context identity")
	}
	if req.Sequence < 0 {
		return errors.New("canonical context commit requires a non-negative sequence")
	}
	msgs := make([]*agentschema.Message, len(req.Messages))
	for i := range req.Messages {
		msgs[i] = req.Messages[i].Clone()
	}
	return ValidateContextCommitMessages(msgs)
}
