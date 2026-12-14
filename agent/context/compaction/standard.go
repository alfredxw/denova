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

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	CompactionCapability = agenthistory.CompactionCapability
	CompactionNone       = agenthistory.CompactionNone
	CompactionCreate     = agenthistory.CompactionCreate
)

type (
	CompactionAction           = agenthistory.CompactionAction
	CompactionState            = agenthistory.CompactionState
	CompactionGroup            = agenthistory.CompactionGroup
	CompactionPlan             = agenthistory.CompactionPlan
	CompactionValidationPolicy = agenthistory.CompactionValidationPolicy
	CompactionMetrics          = agenthistory.CompactionMetrics
)

type CompactionRequest struct {
	Force            bool
	IdempotencyKey   string
	ExpectedID       string
	ExpectedRevision uint64
}

type CompactionRemoveRequest struct {
	ID               string
	ExpectedRevision uint64
	IdempotencyKey   string
}

type CompactionPlanRequest struct {
	Session                 agentschema.SessionView
	Run                     agentschema.RunView
	Groups                  []agenthistory.CompactionGroup
	RetainedBytes           int
	EstimateAfter           func(groupCount int) (agentmodel.InputSize, error)
	ModelSnapshot           *agentmodel.ModelRequestSnapshot
	LifecycleReservedTokens int
	Force                   bool
	Current                 *agenthistory.CompactionState
}

type CompactionCompactRequest struct {
	Session       agentschema.SessionView
	Run           agentschema.RunView
	Messages      []*agentschema.Message
	ModelSnapshot *agentmodel.ModelRequestSnapshot
	Current       *agenthistory.CompactionState
}

type CompactionCheckpoint struct {
	Summary     string
	ContextData *agentschema.HostData
}

type CompactionManager interface {
	Identity() agentschema.CapabilityIdentity
	SummaryLimitBytes() int
	Plan(context.Context, CompactionPlanRequest) (agenthistory.CompactionPlan, error)
	Compact(context.Context, CompactionCompactRequest) (CompactionCheckpoint, error)
}

type CompactionResult struct {
	Changed bool
	State   agenthistory.CompactionState
}

type SummaryRequest struct {
	Session             agentschema.SessionView
	Run                 agentschema.RunView
	Messages            []*agentschema.Message
	ModelSnapshot       *agentmodel.ModelRequestSnapshot
	Current             *CompactionState
	SummaryLimitBytes   int
	HardLimitBytes      int
	ContextWindowTokens int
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
func (s SummarizerFunc) Summarize(ctx context.Context, req SummaryRequest) (CompactionCheckpoint, error) {
	if s.Func == nil {
		return CompactionCheckpoint{}, errors.New("Compaction Summarizer function is nil")
	}
	return s.Func(ctx, req)
}

type StandardConfig struct {
	Summarizer          Summarizer
	Prompt              string
	Execution           agentexecution.ExecutionPolicy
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

func Standard(config StandardConfig) CompactionManager { return &standardDefinition{config: config} }

func newStandard(cfg StandardConfig) (*standardManager, error) {
	if cfg.Summarizer == nil {
		if cfg.ContextWindowTokens <= 0 {
			return nil, errors.New("built-in Compaction requires ContextWindowTokens")
		}
		var err error
		if cfg.Summarizer, err = ModelSummarizer(ModelSummarizerConfig{Prompt: cfg.Prompt, Execution: cfg.Execution}); err != nil {
			return nil, err
		}
	}
	if err := validateIdentity(cfg.Summarizer.Identity()); err != nil {
		return nil, fmt.Errorf("Compaction Summarizer: %w", err)
	}
	if cfg.TriggerBytes <= 0 {
		cfg.TriggerBytes = 2 << 20
	}
	if cfg.KeepRecentBytes <= 0 {
		cfg.KeepRecentBytes = 512 << 10
		if cfg.ContextWindowTokens > 0 {
			cfg.KeepRecentBytes = min(cfg.KeepRecentBytes, max(1, cfg.ContextWindowTokens*4/5))
		}
	}
	if cfg.KeepRecentGroups <= 0 {
		cfg.KeepRecentGroups = 1
	}
	if cfg.HardLimitBytes <= 0 {
		cfg.HardLimitBytes = 8 << 20
	}
	if cfg.SummaryLimitBytes == 0 {
		cfg.SummaryLimitBytes = min(64<<10, cfg.HardLimitBytes)
	}
	if cfg.SummaryLimitBytes < 0 || cfg.SummaryLimitBytes > cfg.HardLimitBytes {
		return nil, errors.New("Compaction SummaryLimitBytes must be positive and no larger than HardLimitBytes")
	}
	if cfg.TriggerBytes >= cfg.HardLimitBytes || cfg.ContextWindowTokens == 0 && cfg.KeepRecentBytes >= cfg.TriggerBytes {
		return nil, errors.New("Compaction requires TriggerBytes < HardLimitBytes and, for byte-only policies, KeepRecentBytes < TriggerBytes")
	}
	if cfg.ContextWindowTokens < 0 || cfg.ReservedTokens < 0 || cfg.MinimumChangeTokens < 0 {
		return nil, errors.New("Compaction token limits cannot be negative")
	}
	if cfg.ContextWindowTokens > 0 {
		if cfg.TriggerRatio <= 0 || cfg.TriggerRatio >= 1 {
			cfg.TriggerRatio = .85
		}
		if cfg.RecoveryBand <= 0 || cfg.RecoveryBand > 1 {
			cfg.RecoveryBand = .80
		}
		if cfg.MinimumChangeTokens == 0 {
			cfg.MinimumChangeTokens = max(256, cfg.ContextWindowTokens/100)
		}
	}
	encoded, _ := json.Marshal(struct {
		Summarizer                                                                                 agentschema.CapabilityIdentity
		TriggerBytes, KeepRecentBytes, KeepRecentGroups, HardLimitBytes, SummaryLimitBytes         int
		ContextWindowTokens, ReservedTokens                                                        int
		TriggerRatio, RecoveryBand                                                                 float64
		MinimumChangeTokens                                                                        int
	}{cfg.Summarizer.Identity(), cfg.TriggerBytes, cfg.KeepRecentBytes, cfg.KeepRecentGroups, cfg.HardLimitBytes, cfg.SummaryLimitBytes,
		cfg.ContextWindowTokens, cfg.ReservedTokens, cfg.TriggerRatio, cfg.RecoveryBand, cfg.MinimumChangeTokens})
	sum := sha256.Sum256(encoded)
	return &standardManager{config: cfg, identity: agentschema.CapabilityIdentity{Kind: "compaction.standard", Version: 1, ConfigHash: hex.EncodeToString(sum[:])}}, nil
}

func (d *standardDefinition) InitializeDefinition(context.Context) error {
	if d == nil {
		return errors.New("standard Compaction Definition is nil")
	}
	d.once.Do(func() { d.value, d.err = newStandard(d.config) })
	return d.err
}
func (d *standardDefinition) Identity() agentschema.CapabilityIdentity {
	if d.InitializeDefinition(context.Background()) != nil {
		return agentschema.CapabilityIdentity{}
	}
	return d.value.Identity()
}
func (d *standardDefinition) SummaryLimitBytes() int {
	if d.InitializeDefinition(context.Background()) != nil {
		return 0
	}
	return d.value.SummaryLimitBytes()
}
func (d *standardDefinition) Plan(ctx context.Context, req CompactionPlanRequest) (CompactionPlan, error) {
	if err := d.InitializeDefinition(ctx); err != nil {
		return CompactionPlan{}, err
	}
	return d.value.Plan(ctx, req)
}
func (d *standardDefinition) Compact(ctx context.Context, req CompactionCompactRequest) (CompactionCheckpoint, error) {
	if err := d.InitializeDefinition(ctx); err != nil {
		return CompactionCheckpoint{}, err
	}
	return d.value.Compact(ctx, req)
}

func (m *standardManager) Identity() agentschema.CapabilityIdentity { return m.identity }
func (m *standardManager) SummaryLimitBytes() int {
	if m == nil {
		return 0
	}
	return m.config.SummaryLimitBytes
}

func (m *standardManager) Plan(ctx context.Context, req CompactionPlanRequest) (CompactionPlan, error) {
	if req.LifecycleReservedTokens < 0 || req.LifecycleReservedTokens > int(^uint(0)>>1)-m.config.ReservedTokens {
		return CompactionPlan{}, errors.New("Compaction lifecycle token reserve is invalid")
	}
	reserved := m.config.ReservedTokens + req.LifecycleReservedTokens
	if req.ModelSnapshot != nil {
		if mt := req.ModelSnapshot.ResolvedOptions().MaxTokens; mt != nil {
			reserved = agentmodel.CapacityAwareTokenReserve(reserved, *mt, m.config.ContextWindowTokens, m.config.TriggerRatio)
		}
	}
	size, err := req.ModelSnapshot.EstimateInput()
	if err != nil {
		return CompactionPlan{}, err
	}
	metrics, err := compactionPlanMetrics(req, size.Tokens)
	if err != nil {
		return CompactionPlan{}, err
	}
	policy := CompactionValidationPolicy{
		ContextWindowTokens: m.config.ContextWindowTokens, ReservedTokens: reserved,
		Threshold: m.config.TriggerRatio, RecoveryBand: m.config.RecoveryBand,
		MinimumChangeTokens: m.config.MinimumChangeTokens, HardLimitBytes: m.config.HardLimitBytes,
	}
	metrics.ReservedTokens, metrics.ContextWindowTokens, metrics.Threshold, metrics.RecoveryBand = policy.ReservedTokens, policy.ContextWindowTokens, policy.Threshold, policy.RecoveryBand
	metrics.ProjectedTokensBefore = metrics.CalibratedTokens(metrics.EstimatedTokensBefore) + policy.ReservedTokens
	triggered := size.Bytes > m.config.TriggerBytes
	if m.config.ContextWindowTokens > 0 {
		triggered = triggered || metrics.ProjectedTokensBefore >= int(float64(m.config.ContextWindowTokens)*m.config.TriggerRatio)
		if _, builtin := m.config.Summarizer.(*modelSummarizer); builtin {
			out, safety := summaryReserves(m.config.ContextWindowTokens, m.config.SummaryLimitBytes)
			triggered = triggered || metrics.ProjectedTokensBefore+2048+out+safety >= m.config.ContextWindowTokens
		}
	}
	if !req.Force && !triggered {
		return CompactionPlan{Action: CompactionNone, SkippedReason: "below_trigger", Validation: policy, Metrics: metrics}, nil
	}
	count := max(0, len(req.Groups)-max(0, m.config.KeepRecentGroups-1))
	if count > 0 && m.config.ContextWindowTokens > 0 {
		count, err = m.tokenGroupCount(ctx, req, policy, metrics, count)
		if err != nil {
			return CompactionPlan{}, err
		}
		return CompactionPlan{Action: CompactionCreate, GroupCount: count, Validation: policy, Metrics: metrics}, nil
	}
	kept := req.RetainedBytes
	for count > 0 && kept < m.config.KeepRecentBytes {
		gSize := messageBytes(req.Groups[count-1].Messages)
		if kept+gSize > m.config.KeepRecentBytes {
			break
		}
		kept += gSize
		count--
	}
	if count == 0 && req.Force && len(req.Groups) > max(0, m.config.KeepRecentGroups-1) {
		count = 1
	}
	if count == 0 {
		if size.Bytes > m.config.HardLimitBytes {
			return CompactionPlan{}, fmt.Errorf("%w: no eligible Compaction groups", agentschema.ErrContextLimit)
		}
		return CompactionPlan{Action: CompactionNone, SkippedReason: "no_new_complete_groups", Validation: policy, Metrics: metrics}, nil
	}
	return CompactionPlan{Action: CompactionCreate, GroupCount: count, Validation: policy, Metrics: metrics}, nil
}

func (m *standardManager) tokenGroupCount(ctx context.Context, req CompactionPlanRequest, policy CompactionValidationPolicy, metrics CompactionMetrics, maximum int) (int, error) {
	if req.EstimateAfter == nil {
		return 0, errors.New("token-based Compaction requires a runtime request projection")
	}
	summaryTokens, _ := summaryReserves(policy.ContextWindowTokens, m.config.SummaryLimitBytes)
	summaryBytes := min(m.config.SummaryLimitBytes, summaryTokens*4)
	target := min(int(float64(int(float64(policy.ContextWindowTokens)*policy.Threshold))*policy.RecoveryBand), metrics.ProjectedTokensBefore-policy.MinimumChangeTokens)
	best := maximum
	for low, high := 1, maximum; low <= high; {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		mid := low + (high-low)/2
		sz, err := req.EstimateAfter(mid)
		if err != nil {
			return 0, fmt.Errorf("estimate Compaction prefix of %d groups: %w", mid, err)
		}
		if metrics.CalibratedTokens(sz.Tokens+summaryTokens)+policy.ReservedTokens <= target && sz.Bytes+summaryBytes <= policy.HardLimitBytes {
			best, high = mid, mid-1
		} else {
			low = mid + 1
		}
	}
	return best, nil
}

func compactionPlanMetrics(req CompactionPlanRequest, estimated int) (CompactionMetrics, error) {
	msgs := req.ModelSnapshot.Messages()
	obs, obsEst, cached := agentmodel.LatestPromptUsage(req.ModelSnapshot)
	metrics := CompactionMetrics{
		EstimatedTokensBefore: estimated, ObservedPromptTokens: obs, ObservedEstimateTokens: obsEst,
		MessageCountBefore: len(msgs), CacheReadTokens: cached,
	}
	metrics.ProjectedTokensBefore = metrics.CalibratedTokens(estimated)
	if req.ModelSnapshot != nil {
		boundary := min(req.ModelSnapshot.StablePrefixMessages(), len(msgs))
		prefix, err := req.ModelSnapshot.WithMessages(msgs[:boundary]).EstimateInput()
		if err != nil {
			return metrics, err
		}
		metrics.StablePrefixTokens, metrics.CacheExpectedPrefixTokens = prefix.Tokens, prefix.Tokens
	}
	metrics.CandidateFingerprint, metrics.CandidateGeneration = agenthistory.CompactionCandidateIdentity(msgs)
	return metrics, nil
}

func (m *standardManager) Compact(ctx context.Context, req CompactionCompactRequest) (CompactionCheckpoint, error) {
	return m.config.Summarizer.Summarize(ctx, SummaryRequest{
		Session: req.Session, Run: req.Run, Messages: agentschema.CloneMessages(req.Messages),
		ModelSnapshot: req.ModelSnapshot, Current: req.Current,
		SummaryLimitBytes: m.config.SummaryLimitBytes, HardLimitBytes: m.config.HardLimitBytes,
		ContextWindowTokens: m.config.ContextWindowTokens,
	})
}

type disabledManager struct {
	hardLimit, summaryLimit int
	identity                agentschema.CapabilityIdentity
}

func Disabled(hardLimitBytes, summaryLimitBytes int) CompactionManager {
	return &disabledManager{hardLimit: hardLimitBytes, summaryLimit: summaryLimitBytes, identity: agentschema.CapabilityIdentity{
		Kind: "compaction.disabled", Version: 1, ConfigHash: fmt.Sprintf("input:%d;summary:%d", hardLimitBytes, summaryLimitBytes),
	}}
}
func (m *disabledManager) Identity() agentschema.CapabilityIdentity { return m.identity }
func (m *disabledManager) SummaryLimitBytes() int {
	if m == nil {
		return 0
	}
	return m.summaryLimit
}
func (m *disabledManager) Plan(_ context.Context, req CompactionPlanRequest) (CompactionPlan, error) {
	if bytes := messageBytes(req.ModelSnapshot.Messages()); bytes > m.hardLimit {
		return CompactionPlan{}, fmt.Errorf("%w: %d bytes exceed disabled Compaction limit %d", agentschema.ErrContextLimit, bytes, m.hardLimit)
	}
	return CompactionPlan{Action: CompactionNone, SkippedReason: "disabled"}, nil
}
func (*disabledManager) Compact(context.Context, CompactionCompactRequest) (CompactionCheckpoint, error) {
	return CompactionCheckpoint{}, agentschema.ErrCapabilityUnsupported
}

func messageBytes(msgs []*agentschema.Message) int { enc, _ := json.Marshal(msgs); return len(enc) }

func validateIdentity(id agentschema.CapabilityIdentity) error {
	if strings.TrimSpace(id.Kind) == "" || id.Version == 0 {
		return errors.New("capability identity is incomplete")
	}
	return nil
}

var (
	_ CompactionManager = (*standardDefinition)(nil)
	_ CompactionManager = (*standardManager)(nil)
	_ CompactionManager = (*disabledManager)(nil)
)
