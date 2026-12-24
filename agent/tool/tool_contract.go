package tool

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

type Tool interface {
	Info(context.Context) (*agentschema.ToolInfo, error)
	Run(context.Context, string, ...ToolOption) (agentschema.ToolResult, error)
}

type (
	ToolSource           string
	ToolExecutionClass   string
	ToolMutationScope    string
	ToolPostCheckPolicy  string
	ToolRecoveryClass    string
	SteeringPolicy       string
	ToolPresentationKind string
)

const (
	ToolSourceOther   ToolSource = "other"
	ToolSourceRead    ToolSource = "read"
	ToolSourceWrite   ToolSource = "write"
	ToolSourceShell   ToolSource = "shell"
	ToolSourceHistory ToolSource = "history"
	ToolSourceWeb     ToolSource = "web"
	ToolSourceImage   ToolSource = "image"

	ToolExecutionParallelRead       ToolExecutionClass = "parallel_read"
	ToolExecutionWorkspaceExclusive ToolExecutionClass = "workspace_exclusive"
	ToolExecutionSessionExclusive   ToolExecutionClass = "session_exclusive"
	ToolExecutionConfigExclusive    ToolExecutionClass = "config_exclusive"
	ToolExecutionInteractiveWait    ToolExecutionClass = "interactive_wait"
	ToolExecutionChild              ToolExecutionClass = "child"

	ToolMutationNone      ToolMutationScope = "none"
	ToolMutationWorkspace ToolMutationScope = "workspace"
	ToolMutationSession   ToolMutationScope = "session"
	ToolMutationConfig    ToolMutationScope = "config"
	ToolMutationExternal  ToolMutationScope = "external"

	ToolPostCheckNone            ToolPostCheckPolicy = "none"
	ToolPostCheckWorkspaceChange ToolPostCheckPolicy = "workspace_change"
	ToolPostCheckSessionState    ToolPostCheckPolicy = "session_state"
	ToolPostCheckConfigRevision  ToolPostCheckPolicy = "config_revision"
	ToolPostCheckExternalReceipt ToolPostCheckPolicy = "external_receipt"

	ToolRecoveryReadOnly      ToolRecoveryClass = "read_only"
	ToolRecoveryIdempotent    ToolRecoveryClass = "idempotent"
	ToolRecoveryReconcilable  ToolRecoveryClass = "reconcilable"
	ToolRecoveryNonIdempotent ToolRecoveryClass = "non_idempotent"

	SteeringFinishCurrent     SteeringPolicy = "finish_current"
	SteeringInterruptibleWait SteeringPolicy = "interruptible_wait"

	ToolPresentationGeneric          ToolPresentationKind = "generic"
	ToolPresentationFile             ToolPresentationKind = "file"
	ToolPresentationSearch           ToolPresentationKind = "search"
	ToolPresentationTerminal         ToolPresentationKind = "terminal"
	ToolPresentationWeb              ToolPresentationKind = "web"
	ToolPresentationBrowser          ToolPresentationKind = "browser"
	ToolPresentationImage            ToolPresentationKind = "image"
	ToolPresentationInteractiveMedia ToolPresentationKind = "interactive_media"
	ToolPresentationTodo             ToolPresentationKind = "todo"
	ToolPresentationInteraction      ToolPresentationKind = "interaction"
	ToolPresentationDelegation       ToolPresentationKind = "delegation"
	ToolPresentationScript           ToolPresentationKind = "script"
)

var validPresentations = []ToolPresentationKind{
	ToolPresentationGeneric, ToolPresentationFile, ToolPresentationSearch, ToolPresentationTerminal,
	ToolPresentationWeb, ToolPresentationBrowser, ToolPresentationImage, ToolPresentationInteractiveMedia,
	ToolPresentationTodo, ToolPresentationInteraction, ToolPresentationDelegation, ToolPresentationScript,
}

type ToolPresentation struct {
	Call   ToolPresentationKind `json:"call"`
	Result ToolPresentationKind `json:"result"`
}

func UniformToolPresentation(kind ToolPresentationKind) ToolPresentation {
	return ToolPresentation{Call: kind, Result: kind}
}

func (p ToolPresentation) Normalize() (ToolPresentation, error) {
	if p.Call == "" {
		p.Call = ToolPresentationGeneric
	}
	if p.Result == "" {
		p.Result = p.Call
	}
	if !slices.Contains(validPresentations, p.Call) {
		return ToolPresentation{}, fmt.Errorf("invalid tool call presentation %q", p.Call)
	}
	if !slices.Contains(validPresentations, p.Result) {
		return ToolPresentation{}, fmt.Errorf("invalid tool result presentation %q", p.Result)
	}
	return p, nil
}

type ToolDescriptor struct {
	Source             ToolSource                          `json:"source"`
	Capability         string                              `json:"capability,omitempty"`
	Execution          ToolExecutionClass                  `json:"execution"`
	MutationScope      ToolMutationScope                   `json:"mutation_scope"`
	PostCheck          ToolPostCheckPolicy                 `json:"post_check"`
	Recovery           ToolRecoveryClass                   `json:"recovery"`
	ResultRecoveryKind agentschema.ToolResultRecoveryKind  `json:"result_recovery_kind,omitempty"`
	ResultProjection   agentschema.ToolResultProjection    `json:"result_projection"`
	ResultRetention    agentschema.ToolResultRetentionMode `json:"result_retention"`
	Steering           SteeringPolicy                      `json:"steering"`
	MaxResultBytes     int                                 `json:"max_result_bytes"`
	Presentation       ToolPresentation                    `json:"-"`
}

var (
	validMutation = []ToolMutationScope{
		ToolMutationNone, ToolMutationWorkspace, ToolMutationSession, ToolMutationConfig, ToolMutationExternal,
	}
	validPostCheck = []ToolPostCheckPolicy{
		ToolPostCheckNone, ToolPostCheckWorkspaceChange, ToolPostCheckSessionState, ToolPostCheckConfigRevision, ToolPostCheckExternalReceipt,
	}
	validRecovery = []ToolRecoveryClass{
		ToolRecoveryReadOnly, ToolRecoveryIdempotent, ToolRecoveryReconcilable, ToolRecoveryNonIdempotent,
	}
	validRetention = []agentschema.ToolResultRetentionMode{
		agentschema.ToolResultDeferred, agentschema.ToolResultEagerCandidate, agentschema.ToolResultProtected,
	}
	mutationPostCheck = map[ToolMutationScope]ToolPostCheckPolicy{
		ToolMutationNone:      ToolPostCheckNone,
		ToolMutationWorkspace: ToolPostCheckWorkspaceChange,
		ToolMutationSession:   ToolPostCheckSessionState,
		ToolMutationConfig:    ToolPostCheckConfigRevision,
		ToolMutationExternal:  ToolPostCheckExternalReceipt,
	}
	executionMutationAllowed = map[ToolExecutionClass][]ToolMutationScope{
		ToolExecutionParallelRead:       {ToolMutationNone},
		ToolExecutionChild:              {ToolMutationNone},
		ToolExecutionWorkspaceExclusive: {ToolMutationWorkspace, ToolMutationExternal},
		ToolExecutionSessionExclusive:   {ToolMutationSession, ToolMutationExternal},
		ToolExecutionConfigExclusive:    {ToolMutationConfig},
		ToolExecutionInteractiveWait:    {ToolMutationNone, ToolMutationSession},
	}
)

func (d ToolDescriptor) Validate() error {
	if _, err := d.Presentation.Normalize(); err != nil {
		return err
	}
	if !validToolSource(d.Source) {
		return fmt.Errorf("invalid tool source %q", d.Source)
	}
	allowedMutations, ok := executionMutationAllowed[d.Execution]
	if !ok {
		return fmt.Errorf("invalid tool execution class %q", d.Execution)
	}
	if !slices.Contains(validMutation, d.MutationScope) {
		return fmt.Errorf("invalid tool mutation scope %q", d.MutationScope)
	}
	if !slices.Contains(validPostCheck, d.PostCheck) {
		return fmt.Errorf("invalid tool post-check policy %q", d.PostCheck)
	}
	if !slices.Contains(validRecovery, d.Recovery) {
		return fmt.Errorf("invalid tool recovery class %q", d.Recovery)
	}
	if d.ResultRecoveryKind == agentschema.ToolResultRecoveryArtifact {
		return errors.New("artifact result recovery is runtime output metadata, not a descriptor capability")
	}
	if !slices.Contains([]agentschema.ToolResultRecoveryKind{"", agentschema.ToolResultRecoveryRead, agentschema.ToolResultRecoveryRefetch, agentschema.ToolResultRecoveryRerun}, d.ResultRecoveryKind) {
		return fmt.Errorf("invalid tool result recovery kind %q", d.ResultRecoveryKind)
	}
	if d.ResultProjection != agentschema.ToolResultBoundedModelContext {
		return fmt.Errorf("invalid tool result projection %q", d.ResultProjection)
	}
	if !slices.Contains(validRetention, d.ResultRetention) {
		return fmt.Errorf("invalid tool result retention %q", d.ResultRetention)
	}
	if d.ResultRetention == agentschema.ToolResultEagerCandidate && d.ResultRecoveryKind == "" {
		return errors.New("eager tool result requires an explicit result recovery kind")
	}
	if d.Steering != SteeringFinishCurrent && d.Steering != SteeringInterruptibleWait {
		return fmt.Errorf("invalid tool steering policy %q", d.Steering)
	}
	if d.MaxResultBytes <= 0 {
		return errors.New("tool result limit must be positive")
	}
	if d.Source == ToolSourceWrite && d.MutationScope == ToolMutationNone {
		return errors.New("write-source tool must declare a mutation scope")
	}
	if !slices.Contains(allowedMutations, d.MutationScope) {
		return fmt.Errorf("execution class %q does not allow mutation scope %q", d.Execution, d.MutationScope)
	}
	if d.PostCheck != ToolPostCheckNone && d.PostCheck != mutationPostCheck[d.MutationScope] {
		return fmt.Errorf("post-check policy %q does not match mutation scope %q", d.PostCheck, d.MutationScope)
	}
	if d.Steering == SteeringInterruptibleWait && (d.MutationScope != ToolMutationNone || d.Recovery != ToolRecoveryReadOnly) {
		return errors.New("interruptible wait must be read-only and non-mutating")
	}
	return nil
}

func validToolSource(source ToolSource) bool {
	s := string(source)
	if s == "" || len(s) > 128 || s != strings.TrimSpace(s) {
		return false
	}
	for i, c := range []byte(s) {
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || (i > 0 && (c == '.' || c == '_' || c == '-'))) {
			return false
		}
	}
	return true
}

type ToolDefinition struct {
	Tool                   Tool
	Descriptor             ToolDescriptor
	ImplementationIdentity agentschema.CapabilityIdentity
}

type ToolDefinitionSnapshot struct {
	Info       *agentschema.ToolInfo `json:"info"`
	Descriptor ToolDescriptor        `json:"descriptor"`
}

func (d ToolDefinition) Validate(ctx context.Context) error { _, err := d.snapshot(ctx); return err }

func (d ToolDefinition) snapshot(ctx context.Context) (ToolDefinitionSnapshot, error) {
	if d.Tool == nil {
		return ToolDefinitionSnapshot{}, errors.New("tool definition has nil Tool")
	}
	if err := d.Descriptor.Validate(); err != nil {
		return ToolDefinitionSnapshot{}, fmt.Errorf("tool descriptor: %w", err)
	}
	if d.ImplementationIdentity != (agentschema.CapabilityIdentity{}) {
		if err := d.ImplementationIdentity.Validate("tool implementation"); err != nil {
			return ToolDefinitionSnapshot{}, err
		}
	}
	info, err := d.Tool.Info(ctx)
	if err != nil {
		return ToolDefinitionSnapshot{}, fmt.Errorf("read tool info: %w", err)
	}
	if info == nil || strings.TrimSpace(info.Name) == "" {
		return ToolDefinitionSnapshot{}, errors.New("tool definition has no stable name")
	}
	if info.Name != strings.TrimSpace(info.Name) {
		return ToolDefinitionSnapshot{}, fmt.Errorf("tool %q has leading or trailing whitespace", info.Name)
	}
	schema, err := info.ToJSONSchema()
	if err != nil {
		return ToolDefinitionSnapshot{}, fmt.Errorf("tool %q schema: %w", info.Name, err)
	}
	if err := validateToolSchema(schema); err != nil {
		return ToolDefinitionSnapshot{}, fmt.Errorf("tool %q schema: %w", info.Name, err)
	}
	desc := d.Descriptor
	if desc.Presentation, err = desc.Presentation.Normalize(); err != nil {
		return ToolDefinitionSnapshot{}, fmt.Errorf("tool %q presentation: %w", info.Name, err)
	}
	return ToolDefinitionSnapshot{Info: agentschema.CloneToolInfo(info), Descriptor: desc}, nil
}

func ToolErrorResult(modelContent, displayContent string) agentschema.ToolResult {
	if displayContent == "" {
		displayContent = modelContent
	}
	return agentschema.ToolResult{ModelContent: modelContent, DisplayContent: displayContent, Status: agentschema.ToolResultError}
}

func SyntheticToolResult(status agentschema.ToolResultStatus, reason agentschema.ToolSyntheticReason, content string) agentschema.ToolResult {
	return agentschema.ToolResult{ModelContent: content, DisplayContent: content, Status: status, SyntheticReason: reason}
}

var (
	validResultStatus = []agentschema.ToolResultStatus{
		agentschema.ToolResultSuccess, agentschema.ToolResultError, agentschema.ToolResultBlocked, agentschema.ToolResultSkipped,
	}
	validSyntheticReason = []agentschema.ToolSyntheticReason{
		"", agentschema.ToolSyntheticUnknownTool, agentschema.ToolSyntheticInvalidCall, agentschema.ToolSyntheticInvalidArguments,
		agentschema.ToolSyntheticModelIncomplete, agentschema.ToolSyntheticPolicyBlocked, agentschema.ToolSyntheticSteeringBeforeStart,
		agentschema.ToolSyntheticSteeringInterrupted, agentschema.ToolSyntheticEffectUnknown,
	}
	validArtifactPurpose = []agentschema.ToolArtifactPurpose{
		"", agentschema.ToolArtifactPurposeCompleteModelOutput, agentschema.ToolArtifactPurposeCompleteToolOutput, agentschema.ToolArtifactPurposeAttachment,
	}
)

func NormalizeToolResult(res agentschema.ToolResult, desc ToolDescriptor) (agentschema.ToolResult, error) {
	if err := desc.Validate(); err != nil {
		return agentschema.ToolResult{}, err
	}
	if !slices.Contains(validResultStatus, res.Status) {
		return agentschema.ToolResult{}, fmt.Errorf("invalid tool result status %q", res.Status)
	}
	if !slices.Contains(validSyntheticReason, res.SyntheticReason) {
		return agentschema.ToolResult{}, fmt.Errorf("invalid tool synthetic reason %q", res.SyntheticReason)
	}
	if res.Status == agentschema.ToolResultSuccess && res.SyntheticReason != "" {
		return agentschema.ToolResult{}, errors.New("successful tool result cannot be synthetic")
	}
	res.ResultRetention = desc.ResultRetention
	if err := agentschema.ValidateToolAttachments(res.Attachments); err != nil {
		return agentschema.ToolResult{}, err
	}
	res.Attachments = agentschema.CloneAttachments(res.Attachments)
	var err error
	if res.ContextHints, err = agentschema.NormalizeToolResultContextHints(res.ContextHints); err != nil {
		return agentschema.ToolResult{}, err
	}
	if res.ProtectedReceipt != nil {
		r := *res.ProtectedReceipt
		r.SanitizedArguments = strings.TrimSpace(strings.ToValidUTF8(r.SanitizedArguments, "\uFFFD"))
		r.Outcome = strings.TrimSpace(strings.ToValidUTF8(r.Outcome, "\uFFFD"))
		if len(r.SanitizedArguments) > desc.MaxResultBytes || len(r.Outcome) > desc.MaxResultBytes {
			return agentschema.ToolResult{}, fmt.Errorf("protected tool receipt exceeds %d bytes", desc.MaxResultBytes)
		}
		if (r.SanitizedArguments != "" && !json.Valid([]byte(r.SanitizedArguments))) || (r.Outcome != "" && !json.Valid([]byte(r.Outcome))) {
			return agentschema.ToolResult{}, errors.New("protected tool receipt must contain valid JSON")
		}
		if r.SanitizedArguments == "" && r.Outcome == "" {
			res.ProtectedReceipt = nil
		} else {
			res.ProtectedReceipt = &r
		}
	}
	if len(res.Artifacts) > agentschema.MaxToolResultArtifacts {
		return agentschema.ToolResult{}, fmt.Errorf("tool result has %d artifacts; maximum is %d", len(res.Artifacts), agentschema.MaxToolResultArtifacts)
	}
	res.Artifacts = append([]agentschema.ToolArtifactRef(nil), res.Artifacts...)
	for i := range res.Artifacts {
		a := &res.Artifacts[i]
		a.ID, a.Purpose = strings.TrimSpace(a.ID), agentschema.ToolArtifactPurpose(strings.TrimSpace(string(a.Purpose)))
		if !slices.Contains(validArtifactPurpose, a.Purpose) {
			return agentschema.ToolResult{}, fmt.Errorf("tool artifact %d has invalid purpose %q", i, a.Purpose)
		}
		a.ReadablePath = strings.TrimSpace(strings.ToValidUTF8(a.ReadablePath, "\uFFFD"))
		a.ContentType, a.SHA256 = strings.TrimSpace(a.ContentType), strings.ToLower(strings.TrimSpace(a.SHA256))
		if a.EstimatedTokens == 0 && a.EstimatedBytes > 0 && !agentschema.IsNativeImageMediaType(a.ContentType) {
			a.EstimatedTokens = agentschema.EstimateToolResultTokens(a.EstimatedBytes)
		}
		if a.ID == "" || a.ReadablePath == "" || a.ContentType == "" || a.EstimatedBytes < 0 || a.EstimatedTokens < 0 || strings.ContainsRune(a.ReadablePath, '\x00') {
			return agentschema.ToolResult{}, fmt.Errorf("tool artifact %d is invalid", i)
		}
		if a.SHA256 != "" {
			if dec, err := hex.DecodeString(a.SHA256); err != nil || len(dec) != sha256.Size {
				return agentschema.ToolResult{}, fmt.Errorf("tool artifact %d has an invalid SHA-256", i)
			}
		}
	}
	metaLimit := max(desc.MaxResultBytes, agentschema.MaxToolResultArtifactMetadataBytes)
	if enc, err := json.Marshal(res.Artifacts); err != nil {
		return agentschema.ToolResult{}, fmt.Errorf("encode tool artifacts: %w", err)
	} else if len(enc) > metaLimit {
		return agentschema.ToolResult{}, fmt.Errorf("tool artifact metadata exceeds %d bytes", metaLimit)
	}
	if len(res.Effects) > 64 {
		return agentschema.ToolResult{}, fmt.Errorf("tool result has %d effects; maximum is 64", len(res.Effects))
	}
	res.Effects = append([]agentschema.Effect(nil), res.Effects...)
	for i := range res.Effects {
		res.Effects[i].Kind = strings.TrimSpace(res.Effects[i].Kind)
		res.Effects[i].Data = append(json.RawMessage(nil), res.Effects[i].Data...)
		if res.Effects[i].Kind == "" || len(res.Effects[i].Kind) > 4096 || !json.Valid(res.Effects[i].Data) {
			return agentschema.ToolResult{}, fmt.Errorf("tool result effect %d is invalid", i)
		}
	}
	if res.Metadata.ArtifactPersistence != nil {
		p := *res.Metadata.ArtifactPersistence
		if err := agentschema.ValidateToolArtifactPersistence(p); err != nil {
			return agentschema.ToolResult{}, err
		}
		res.Metadata.ArtifactPersistence = &p
	}
	if len(res.Details) != 0 {
		if !json.Valid(res.Details) {
			return agentschema.ToolResult{}, errors.New("tool result details must be valid JSON")
		}
		if len(res.Details) > desc.MaxResultBytes {
			return agentschema.ToolResult{}, fmt.Errorf("tool result details exceed %d bytes", desc.MaxResultBytes)
		}
		res.Details = append(json.RawMessage(nil), res.Details...)
	}
	res.ModelContent = strings.ToValidUTF8(res.ModelContent, "\uFFFD")
	res.DisplayContent = strings.ToValidUTF8(res.DisplayContent, "\uFFFD")
	if res.DisplayContent == "" {
		res.DisplayContent = res.ModelContent
	}
	res.Metadata.OriginalModelBytes = max(len(res.ModelContent), res.Metadata.OriginalModelBytes)
	res.Metadata.OriginalDisplayBytes = max(len(res.DisplayContent), res.Metadata.OriginalDisplayBytes)
	mc, mt := truncateToolResult(res.ModelContent, desc.MaxResultBytes)
	dc, dt := truncateToolResult(res.DisplayContent, desc.MaxResultBytes)
	res.ModelContent, res.DisplayContent = mc, dc
	res.Metadata.ModelTruncated = res.Metadata.ModelTruncated || mt
	res.Metadata.DisplayTruncated = res.Metadata.DisplayTruncated || dt
	res.Metadata.ReturnedModelBytes, res.Metadata.ReturnedDisplayBytes = len(mc), len(dc)
	return res, nil
}

func truncateToolResult(content string, limit int) (string, bool) {
	if limit <= 0 || len(content) <= limit {
		return content, false
	}
	const suffix = "\n[tool result truncated]"
	end := limit - len(suffix)
	addSuffix := end > 0
	if !addSuffix {
		end = limit
	}
	for end > 0 && !utf8.RuneStart(content[end]) {
		end--
	}
	if !addSuffix {
		return content[:end], true
	}
	return strings.TrimRight(content[:end], "\n") + suffix, true
}

// --- Progress, steering, and artifact context services ---

type (
	toolProgressSink       func(string)
	toolProgressContextKey struct{}
	toolSteeringSignal     struct {
		done    <-chan struct{}
		pending func() bool
	}
	toolSteeringContextKey struct{}
	toolArtifactContextKey struct{}
	toolArtifactContext    struct {
		store    ToolArtifactStore
		verifier ToolArtifactVerifier
	}
)

func nonNilContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func ContextWithToolProgress(ctx context.Context, sink toolProgressSink) context.Context {
	return context.WithValue(nonNilContext(ctx), toolProgressContextKey{}, sink)
}

func EmitToolProgress(ctx context.Context, delta string) bool {
	if ctx == nil || delta == "" {
		return false
	}
	if sink, _ := ctx.Value(toolProgressContextKey{}).(toolProgressSink); sink != nil {
		sink(delta)
		return true
	}
	return false
}

func ContextWithToolSteering(ctx context.Context, done <-chan struct{}, pending func() bool) context.Context {
	return context.WithValue(nonNilContext(ctx), toolSteeringContextKey{}, toolSteeringSignal{done: done, pending: pending})
}

func ToolSteeringPending(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	sig, _ := ctx.Value(toolSteeringContextKey{}).(toolSteeringSignal)
	return sig.pending != nil && sig.pending()
}

func ToolSteeringDone(ctx context.Context) <-chan struct{} {
	if ctx == nil {
		return nil
	}
	sig, _ := ctx.Value(toolSteeringContextKey{}).(toolSteeringSignal)
	return sig.done
}

type (
	ToolArtifactRequest struct {
		ToolName    string
		Purpose     agentschema.ToolArtifactPurpose
		ToolCallID  string
		MIMEType    string
		Extension   string
		Description string
	}
	ToolArtifactWriter interface {
		io.Writer
		Commit() (agentschema.ToolArtifactRef, error)
		Abort() error
	}
	ToolArtifactStore interface {
		BeginToolArtifact(context.Context, ToolArtifactRequest) (ToolArtifactWriter, error)
	}
	ToolArtifactVerifier interface {
		VerifyToolArtifact(context.Context, agentschema.ToolArtifactRef, ToolArtifactRequest) error
	}
	ToolArtifactPathResolver interface {
		ResolveToolArtifactPath(context.Context, string) (string, error)
	}
	ToolArtifactBackend interface {
		ToolArtifactStore
		ToolArtifactVerifier
	}
	ToolArtifactStorage interface {
		ToolArtifactBackend
		Identity() agentschema.CapabilityIdentity
	}
	identifiedToolArtifactStorage struct {
		ToolArtifactBackend
		identity agentschema.CapabilityIdentity
	}
)

func (s identifiedToolArtifactStorage) Identity() agentschema.CapabilityIdentity { return s.identity }
func (s identifiedToolArtifactStorage) ResolveToolArtifactPath(ctx context.Context, path string) (string, error) {
	if r, ok := s.ToolArtifactBackend.(ToolArtifactPathResolver); ok {
		return r.ResolveToolArtifactPath(ctx, path)
	}
	return path, nil
}

func IdentifyToolArtifactStorage(store ToolArtifactBackend, identity agentschema.CapabilityIdentity) (ToolArtifactStorage, error) {
	if store == nil {
		return nil, errors.New("ToolArtifactStorage store is nil")
	}
	if err := identity.Validate("ToolArtifactStorage"); err != nil {
		return nil, err
	}
	return identifiedToolArtifactStorage{ToolArtifactBackend: store, identity: identity}, nil
}

func IdentityOfToolArtifactStorage(storage ToolArtifactStorage) agentschema.CapabilityIdentity {
	if storage == nil {
		return agentschema.CapabilityIdentity{Kind: "tool_artifact_storage.none", Version: 1}
	}
	return storage.Identity()
}

func toolArtifactsFromContext(ctx context.Context) toolArtifactContext {
	if ctx == nil {
		return toolArtifactContext{}
	}
	access, _ := ctx.Value(toolArtifactContextKey{}).(toolArtifactContext)
	return access
}

func ContextWithToolArtifactStore(ctx context.Context, store ToolArtifactStore) context.Context {
	ctx = nonNilContext(ctx)
	access := toolArtifactsFromContext(ctx)
	access.store = store
	return context.WithValue(ctx, toolArtifactContextKey{}, access)
}

func ContextWithToolArtifactBackend(ctx context.Context, backend ToolArtifactBackend) context.Context {
	return context.WithValue(nonNilContext(ctx), toolArtifactContextKey{}, toolArtifactContext{store: backend, verifier: backend})
}

func ContextWithDefinitionToolArtifactStorage(ctx context.Context, storage ToolArtifactStorage) context.Context {
	return ContextWithToolArtifactBackend(ctx, storage)
}

func ToolArtifactStoreFromContext(ctx context.Context) ToolArtifactStore {
	return toolArtifactsFromContext(ctx).store
}

func ToolArtifactVerifierFromContext(ctx context.Context) ToolArtifactVerifier {
	return toolArtifactsFromContext(ctx).verifier
}
