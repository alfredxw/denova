package compaction

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

// SummaryRequest is selected semantic source plus the exact active model and
// output limits. Summarizers may use a different model, return structured state,
// or implement an extractive algorithm without implementing planning.
type SummaryRequest struct {
	Session             agentschema.SessionView
	Run                 agentschema.RunView
	Messages            []*agentschema.Message
	ModelSnapshot       *agentmodel.ModelRequestSnapshot
	Current             *CompactionState
	SummaryLimitBytes   int
	HardLimitBytes      int
	ContextWindowTokens int
	// MaxOutputTokens is the configured model output limit, or 0 when the
	// provider/model default applies. It caps the summary allowance.
	MaxOutputTokens int
}

type Summarizer interface {
	Identity() agentschema.CapabilityIdentity
	Summarize(context.Context, SummaryRequest) (CompactionCheckpoint, error)
}

type SummarizerFunc struct {
	Capability agentschema.CapabilityIdentity
	Func       func(context.Context, SummaryRequest) (CompactionCheckpoint, error)
}

func (s SummarizerFunc) Identity() agentschema.CapabilityIdentity { return s.Capability }
func (s SummarizerFunc) Summarize(ctx context.Context, request SummaryRequest) (CompactionCheckpoint, error) {
	if s.Func == nil {
		return CompactionCheckpoint{}, errors.New("Compaction Summarizer function is nil")
	}
	return s.Func(ctx, request)
}

type StandardConfig struct {
	Summarizer Summarizer
	// Prompt adds domain guidance to the built-in summary instruction.
	Prompt       string
	Execution    agentexecution.ExecutionPolicy
	TriggerBytes int
	// KeepRecentBytes is the soft history tail for byte-only policies. With a
	// token window, the projected recovery target determines the retained tail.
	KeepRecentBytes   int
	KeepRecentGroups  int
	HardLimitBytes    int
	SummaryLimitBytes int

	ContextWindowTokens int
	ReservedTokens      int
	TriggerRatio        float64
	RecoveryBand        float64
	MinimumChangeTokens int
	// MaxOutputTokens caps the summary allowance when the model declares one.
	MaxOutputTokens int
}

type standardManager struct {
	config   StandardConfig
	identity agentschema.CapabilityIdentity
}

type standardDefinition struct {
	config StandardConfig
	once   sync.Once
	value  *standardManager
	err    error
}

// Standard declares the built-in Compaction policy. Agent validates and
// resolves it together with the rest of the Definition in agent.New.
func Standard(config StandardConfig) CompactionManager {
	return &standardDefinition{config: config}
}

func newStandard(config StandardConfig) (*standardManager, error) {
	if config.Summarizer == nil {
		if config.ContextWindowTokens <= 0 {
			return nil, errors.New("built-in Compaction requires ContextWindowTokens")
		}
		var err error
		config.Summarizer, err = ModelSummarizer(ModelSummarizerConfig{Prompt: config.Prompt, Execution: config.Execution})
		if err != nil {
			return nil, err
		}
	}
	if err := validateIdentity(config.Summarizer.Identity()); err != nil {
		return nil, fmt.Errorf("Compaction Summarizer: %w", err)
	}
	if config.TriggerBytes <= 0 {
		config.TriggerBytes = 2 << 20
	}
	if config.KeepRecentBytes <= 0 {
		config.KeepRecentBytes = 512 << 10
		if config.ContextWindowTokens > 0 {
			config.KeepRecentBytes = min(config.KeepRecentBytes, max(1, config.ContextWindowTokens*4/5))
		}
	}
	if config.KeepRecentGroups <= 0 {
		config.KeepRecentGroups = 1
	}
	if config.HardLimitBytes <= 0 {
		config.HardLimitBytes = 8 << 20
	}
	if config.SummaryLimitBytes == 0 {
		config.SummaryLimitBytes = min(64<<10, config.HardLimitBytes)
	}
	if config.SummaryLimitBytes < 0 || config.SummaryLimitBytes > config.HardLimitBytes {
		return nil, errors.New("Compaction SummaryLimitBytes must be positive and no larger than HardLimitBytes")
	}
	if config.TriggerBytes >= config.HardLimitBytes || config.ContextWindowTokens == 0 && config.KeepRecentBytes >= config.TriggerBytes {
		return nil, errors.New("Compaction requires TriggerBytes < HardLimitBytes and, for byte-only policies, KeepRecentBytes < TriggerBytes")
	}
	if config.ContextWindowTokens < 0 || config.ReservedTokens < 0 || config.MinimumChangeTokens < 0 || config.MaxOutputTokens < 0 {
		return nil, errors.New("Compaction token limits cannot be negative")
	}
	if config.ContextWindowTokens > 0 {
		if config.TriggerRatio <= 0 || config.TriggerRatio >= 1 {
			config.TriggerRatio = .85
		}
		if config.RecoveryBand <= 0 || config.RecoveryBand > 1 {
			config.RecoveryBand = .80
		}
		if config.MinimumChangeTokens == 0 {
			config.MinimumChangeTokens = max(256, config.ContextWindowTokens/100)
		}
	}
	encoded, _ := json.Marshal(struct {
		Summarizer          agentschema.CapabilityIdentity
		TriggerBytes        int
		KeepRecentBytes     int
		KeepRecentGroups    int
		HardLimitBytes      int
		SummaryLimitBytes   int
		ContextWindowTokens int
		ReservedTokens      int
		TriggerRatio        float64
		RecoveryBand        float64
		MinimumChangeTokens int
		MaxOutputTokens     int
	}{config.Summarizer.Identity(), config.TriggerBytes, config.KeepRecentBytes, config.KeepRecentGroups, config.HardLimitBytes, config.SummaryLimitBytes,
		config.ContextWindowTokens, config.ReservedTokens, config.TriggerRatio, config.RecoveryBand, config.MinimumChangeTokens, config.MaxOutputTokens})
	digest := sha256.Sum256(encoded)
	return &standardManager{config: config, identity: agentschema.CapabilityIdentity{
		Kind: "compaction.standard", Version: 1, ConfigHash: hex.EncodeToString(digest[:]),
	}}, nil
}

func (definition *standardDefinition) InitializeDefinition(context.Context) error {
	if definition == nil {
		return errors.New("standard Compaction Definition is nil")
	}
	definition.once.Do(func() {
		definition.value, definition.err = newStandard(definition.config)
	})
	return definition.err
}

func (definition *standardDefinition) Identity() agentschema.CapabilityIdentity {
	if err := definition.InitializeDefinition(context.Background()); err != nil {
		return agentschema.CapabilityIdentity{}
	}
	return definition.value.Identity()
}

func (definition *standardDefinition) SummaryLimitBytes() int {
	if err := definition.InitializeDefinition(context.Background()); err != nil {
		return 0
	}
	return definition.value.SummaryLimitBytes()
}

func (definition *standardDefinition) Plan(
	ctx context.Context,
	request CompactionPlanRequest,
) (CompactionPlan, error) {
	if err := definition.InitializeDefinition(ctx); err != nil {
		return CompactionPlan{}, err
	}
	return definition.value.Plan(ctx, request)
}

func (definition *standardDefinition) Compact(
	ctx context.Context,
	request CompactionCompactRequest,
) (CompactionCheckpoint, error) {
	if err := definition.InitializeDefinition(ctx); err != nil {
		return CompactionCheckpoint{}, err
	}
	return definition.value.Compact(ctx, request)
}

var _ CompactionManager = (*standardDefinition)(nil)

func (manager *standardManager) Identity() agentschema.CapabilityIdentity { return manager.identity }

func (manager *standardManager) SummaryLimitBytes() int {
	if manager == nil {
		return 0
	}
	return manager.config.SummaryLimitBytes
}

func (manager *standardManager) Plan(ctx context.Context, request CompactionPlanRequest) (CompactionPlan, error) {
	if request.LifecycleReservedTokens < 0 || request.LifecycleReservedTokens > int(^uint(0)>>1)-manager.config.ReservedTokens {
		return CompactionPlan{}, errors.New("Compaction lifecycle token reserve is invalid")
	}
	reservedTokens := manager.config.ReservedTokens + request.LifecycleReservedTokens
	if request.ModelSnapshot != nil {
		if maxTokens := request.ModelSnapshot.ResolvedOptions().MaxTokens; maxTokens != nil {
			reservedTokens = agentmodel.CapacityAwareTokenReserve(
				reservedTokens, *maxTokens, manager.config.ContextWindowTokens, manager.config.TriggerRatio,
			)
		}
	}
	size, err := request.ModelSnapshot.EstimateInput()
	if err != nil {
		return CompactionPlan{}, err
	}
	bytes := size.Bytes
	metrics, err := compactionPlanMetrics(request, size.Tokens)
	if err != nil {
		return CompactionPlan{}, err
	}
	policy := CompactionValidationPolicy{
		ContextWindowTokens: manager.config.ContextWindowTokens,
		ReservedTokens:      reservedTokens,
		Threshold:           manager.config.TriggerRatio,
		RecoveryBand:        manager.config.RecoveryBand,
		MinimumChangeTokens: manager.config.MinimumChangeTokens,
		HardLimitBytes:      manager.config.HardLimitBytes,
	}
	metrics.ReservedTokens = policy.ReservedTokens
	metrics.ContextWindowTokens = policy.ContextWindowTokens
	metrics.Threshold = policy.Threshold
	metrics.RecoveryBand = policy.RecoveryBand
	metrics.ProjectedTokensBefore = metrics.CalibratedTokens(metrics.EstimatedTokensBefore) + policy.ReservedTokens
	triggered := bytes > manager.config.TriggerBytes
	if manager.config.ContextWindowTokens > 0 {
		trigger := int(float64(manager.config.ContextWindowTokens) * manager.config.TriggerRatio)
		triggered = triggered || metrics.ProjectedTokensBefore >= trigger
		if _, builtin := manager.config.Summarizer.(*modelSummarizer); builtin {
			output, safety := summaryReserves(manager.config.ContextWindowTokens, manager.config.SummaryLimitBytes, manager.config.MaxOutputTokens)
			triggered = triggered || metrics.ProjectedTokensBefore+2048+output+safety >= manager.config.ContextWindowTokens
		}
	}
	if !request.Force && !triggered {
		return CompactionPlan{Action: CompactionNone, SkippedReason: "below_trigger", Validation: policy, Metrics: metrics}, nil
	}
	count := max(0, len(request.Groups)-max(0, manager.config.KeepRecentGroups-1))
	if count > 0 && manager.config.ContextWindowTokens > 0 {
		count, err = manager.tokenGroupCount(ctx, request, policy, metrics, count)
		if err != nil {
			return CompactionPlan{}, err
		}
		return CompactionPlan{Action: CompactionCreate, GroupCount: count, Validation: policy, Metrics: metrics}, nil
	}
	kept := request.RetainedBytes
	for count > 0 && kept < manager.config.KeepRecentBytes {
		size := messageBytes(request.Groups[count-1].Messages)
		if kept+size > manager.config.KeepRecentBytes {
			break
		}
		kept += size
		count--
	}
	// A forced command may relax the optional byte tail, but never the
	// runtime-protected newest step or explicitly retained additional groups.
	if count == 0 && request.Force && len(request.Groups) > max(0, manager.config.KeepRecentGroups-1) {
		count = 1
	}
	if count == 0 {
		if bytes > manager.config.HardLimitBytes {
			return CompactionPlan{}, fmt.Errorf("%w: no eligible Compaction groups", agentschema.ErrContextLimit)
		}
		return CompactionPlan{Action: CompactionNone, SkippedReason: "no_new_complete_groups", Validation: policy, Metrics: metrics}, nil
	}
	return CompactionPlan{Action: CompactionCreate, GroupCount: count, Validation: policy, Metrics: metrics}, nil
}

// Select the smallest complete prefix that makes room for a checkpoint and
// reaches the recovery band. Projections use the same middleware/model as the
// final request, so hidden tool bodies, native images and protected active
// inputs cannot be mistaken for reclaimable JSON bytes. A conservative summary
// allowance may leave no predicted fit; the largest eligible prefix still gets
// final validation with its actual (potentially much smaller) checkpoint.
func (manager *standardManager) tokenGroupCount(ctx context.Context, request CompactionPlanRequest, policy CompactionValidationPolicy, metrics CompactionMetrics, maximum int) (int, error) {
	if request.EstimateAfter == nil {
		return 0, errors.New("token-based Compaction requires a runtime request projection")
	}
	summaryTokens, _ := summaryReserves(policy.ContextWindowTokens, manager.config.SummaryLimitBytes, manager.config.MaxOutputTokens)
	summaryBytes := min(manager.config.SummaryLimitBytes, summaryTokens*4)
	target := int(float64(int(float64(policy.ContextWindowTokens)*policy.Threshold)) * policy.RecoveryBand)
	target = min(target, metrics.ProjectedTokensBefore-policy.MinimumChangeTokens)
	best := maximum
	for low, high := 1, maximum; low <= high; {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		middle := low + (high-low)/2
		size, err := request.EstimateAfter(middle)
		if err != nil {
			return 0, fmt.Errorf("estimate Compaction prefix of %d groups: %w", middle, err)
		}
		projected := metrics.CalibratedTokens(size.Tokens+summaryTokens) + policy.ReservedTokens
		if projected <= target && size.Bytes+summaryBytes <= policy.HardLimitBytes {
			best, high = middle, middle-1
		} else {
			low = middle + 1
		}
	}
	return best, nil
}

func compactionPlanMetrics(request CompactionPlanRequest, estimated int) (CompactionMetrics, error) {
	messages := request.ModelSnapshot.Messages()
	observed, observedEstimate, cached := latestPromptUsage(messages, request.ModelSnapshot)
	metrics := CompactionMetrics{
		EstimatedTokensBefore: estimated, ObservedPromptTokens: observed, ObservedEstimateTokens: observedEstimate,
		MessageCountBefore: len(messages), CacheReadTokens: cached,
	}
	metrics.ProjectedTokensBefore = metrics.CalibratedTokens(estimated)
	if request.ModelSnapshot != nil {
		boundary := min(request.ModelSnapshot.StablePrefixMessages(), len(messages))
		prefix, err := request.ModelSnapshot.WithMessages(messages[:boundary]).EstimateInput()
		if err != nil {
			return metrics, err
		}
		metrics.StablePrefixTokens = prefix.Tokens
		metrics.CacheExpectedPrefixTokens = metrics.StablePrefixTokens
	}
	metrics.CandidateFingerprint, metrics.CandidateGeneration = candidateIdentity(messages)
	return metrics, nil
}

func latestPromptUsage(messages []*agentschema.Message, snapshot *agentmodel.ModelRequestSnapshot) (prompt, estimated, cached int) {
	identity := snapshot.ModelIdentity()
	if validateIdentity(identity) != nil {
		return 0, 0, 0
	}
	for index := len(messages) - 1; index >= 0; index-- {
		message := messages[index]
		if message == nil || message.Role != agentschema.Assistant || message.ResponseMeta == nil || message.ResponseMeta.Usage == nil || message.ResponseMeta.Usage.PromptTokens <= 0 {
			continue
		}
		// History and schemas may have changed since this response. Only its
		// original request estimate is comparable to the provider usage. Older
		// journals and other models safely fall back to the current local estimate.
		estimate := message.ResponseMeta.InputEstimate
		if estimate == nil || estimate.Version != agentmodel.InputEstimateVersion || estimate.Tokens <= 0 || estimate.Model != identity {
			return 0, 0, 0
		}
		return message.ResponseMeta.Usage.PromptTokens,
			estimate.Tokens,
			message.ResponseMeta.Usage.PromptTokenDetails.CachedTokens
	}
	return 0, 0, 0
}

func candidateIdentity(messages []*agentschema.Message) (string, uint64) {
	type candidate struct {
		Index  int    `json:"index"`
		CallID string `json:"call_id,omitempty"`
		Tool   string `json:"tool,omitempty"`
		Bytes  int    `json:"bytes"`
	}
	values := make([]candidate, 0)
	for index, message := range messages {
		if message == nil || message.Role != agentschema.ToolRole {
			continue
		}
		values = append(values, candidate{Index: index, CallID: message.ToolCallID, Tool: message.ToolName, Bytes: len(message.Content)})
	}
	encoded, _ := json.Marshal(values)
	digest := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(digest[:]), uint64(len(values))
}

func (manager *standardManager) Compact(ctx context.Context, request CompactionCompactRequest) (CompactionCheckpoint, error) {
	return manager.config.Summarizer.Summarize(ctx, SummaryRequest{
		Session: request.Session, Run: request.Run, Messages: cloneMessages(request.Messages),
		ModelSnapshot: request.ModelSnapshot, Current: request.Current,
		SummaryLimitBytes: manager.config.SummaryLimitBytes, HardLimitBytes: manager.config.HardLimitBytes,
		ContextWindowTokens: manager.config.ContextWindowTokens, MaxOutputTokens: manager.config.MaxOutputTokens,
	})
}

type disabledManager struct {
	hardLimit    int
	summaryLimit int
	identity     agentschema.CapabilityIdentity
}

func Disabled(hardLimitBytes, summaryLimitBytes int) CompactionManager {
	return &disabledManager{hardLimit: hardLimitBytes, summaryLimit: summaryLimitBytes, identity: agentschema.CapabilityIdentity{
		Kind: "compaction.disabled", Version: 1, ConfigHash: fmt.Sprintf("input:%d;summary:%d", hardLimitBytes, summaryLimitBytes),
	}}
}

func (manager *disabledManager) Identity() agentschema.CapabilityIdentity { return manager.identity }

func (manager *disabledManager) SummaryLimitBytes() int {
	if manager == nil {
		return 0
	}
	return manager.summaryLimit
}

func (manager *disabledManager) Plan(_ context.Context, request CompactionPlanRequest) (CompactionPlan, error) {
	bytes := messageBytes(request.ModelSnapshot.Messages())
	if bytes > manager.hardLimit {
		return CompactionPlan{}, fmt.Errorf("%w: %d bytes exceed disabled Compaction limit %d", agentschema.ErrContextLimit, bytes, manager.hardLimit)
	}
	return CompactionPlan{Action: CompactionNone, SkippedReason: "disabled"}, nil
}

func (*disabledManager) Compact(context.Context, CompactionCompactRequest) (CompactionCheckpoint, error) {
	return CompactionCheckpoint{}, agentschema.ErrCapabilityUnsupported
}

func messageBytes(messages []*agentschema.Message) int {
	encoded, _ := json.Marshal(messages)
	return len(encoded)
}

func cloneMessages(messages []*agentschema.Message) []*agentschema.Message {
	result := make([]*agentschema.Message, len(messages))
	for index, message := range messages {
		result[index] = message.Clone()
	}
	return result
}

func validateIdentity(identity agentschema.CapabilityIdentity) error {
	if strings.TrimSpace(identity.Kind) == "" || identity.Version == 0 {
		return errors.New("capability identity is incomplete")
	}
	return nil
}

var _ CompactionManager = (*standardManager)(nil)
var _ CompactionManager = (*disabledManager)(nil)
