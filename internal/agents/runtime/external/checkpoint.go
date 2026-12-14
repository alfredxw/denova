package external

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"denova/config"
	agentrun "denova/internal/agents/run"
	externaljournal "denova/internal/agents/runtime/external/journal"

	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	historyBudget          = 96 << 10
	historyTokenBudget     = 64 << 10
	checkpointVersion      = 2
	maintenanceChunkBytes  = 72 << 10
	checkpointSummaryBytes = 24 << 10
)

// ErrSummaryUnavailable marks a provider refusal during maintenance; callers
// degrade to unreduced history without publishing checkpoint coverage.
var ErrSummaryUnavailable = errors.New("external context summary unavailable")

type maintenanceHost struct{}

func (maintenanceHost) Emit(agentrun.Event) error { return nil }
func (maintenanceHost) CallTool(context.Context, ToolCall) (ToolResult, error) {
	return ToolResult{Text: "Context maintenance only: summarize the provided source without tools or questions."}, nil
}

func (op *Operation) prepareHistory(ctx context.Context) (Input, error) {
	return op.prepareRuntimeInput(ctx, op.request.Input, op.request.Adapter)
}

func (op *Operation) prepareRuntimeInput(ctx context.Context, source Input, adapter Adapter) (Input, error) {
	return (HistoryPreparation{
		Input: source, Checkpoint: op.request.Checkpoint, LoadHistory: op.request.LoadHistory,
		Adapter: adapter, ProviderInputMaxBytes: op.request.ProviderInputMaxBytes,
		ResolveMedia: op.media().Resolve, AddUsage: op.addUsage,
		SaveCheckpoint: func(cp externaljournal.Checkpoint) error {
			return op.transition(ctx, externaljournal.ContextCheckpoint, cp)
		},
	}).Prepare(ctx)
}

// HistoryPreparation reconstructs a bounded provider input on a cache miss,
// delegating rolling cold-batch summarization to agent/context/compaction.
type HistoryPreparation struct {
	Input                 Input
	Checkpoint            *externaljournal.Checkpoint
	Adapter               Adapter
	ProviderInputMaxBytes int
	Force                 bool
	AddUsage              func(*agentschema.TokenUsage)
	SaveCheckpoint        func(externaljournal.Checkpoint) error
	OnCheckpointSaved     func()
	LoadHistory           func(context.Context) ([]Message, error)
	ResolveMedia          func(context.Context, Input) (Input, error)
}

func (req HistoryPreparation) Prepare(ctx context.Context) (Input, error) {
	input := req.Input
	if input.SessionID == "" && req.LoadHistory != nil {
		var err error
		if input.History, err = req.LoadHistory(ctx); err != nil {
			return Input{}, err
		}
	}
	if input.SessionID == "" && len(input.Plan) != 0 {
		plan, err := json.Marshal(input.Plan)
		if err != nil {
			return Input{}, err
		}
		input.Text = "Previously observed plan (progress context; rebuild your plan if needed):\n" + string(plan) + "\n\n" + input.Text
	}
	raw := input.History
	summary, covered := "", 0
	if cp := req.Checkpoint; cp != nil && cp.Version == checkpointVersion && len(raw) > 0 {
		for covered < len(raw) && raw[covered].Cursor <= cp.SourceEnd {
			covered++
		}
		if covered > 0 && raw[0].Cursor == cp.SourceStart && raw[covered-1].Cursor == cp.SourceEnd && historyHash(raw[:covered]) == cp.SourceHash {
			summary = cp.Summary
		} else {
			covered = 0
		}
	}
	input.History = append([]Message(nil), raw[covered:]...)
	var err error
	if req.ResolveMedia != nil {
		if input, err = req.ResolveMedia(ctx, input); err != nil {
			return Input{}, err
		}
	}
	var estimator agentmodel.InputEstimator
	if p, ok := req.Adapter.(interface {
		InputEstimator(Input) agentmodel.InputEstimator
	}); ok {
		estimator = p.InputEstimator(input)
	}
	costs := make([]agentmodel.InputSize, len(input.History))
	total := agentmodel.InputSize{Bytes: len(summary), Tokens: agentmodel.EstimateTextTokens(summary)}
	for i, msg := range input.History {
		files := append(append([]agentschema.Attachment(nil), msg.Attachments...), msg.ToolImages...)
		cost, err := estimator.Estimate([]*agentschema.Message{agentschema.UserMessageWithAttachments(msg.Text, files)}, nil)
		if err != nil {
			return Input{}, err
		}
		cost.Bytes = len(msg.Role) + len(msg.Text) + 16
		for _, f := range files {
			cost.Bytes += len(f.Path) + len(f.Name) + 256
		}
		costs[i] = cost
		total.Bytes += cost.Bytes
		total.Tokens += cost.Tokens
	}
	textCap := payloadTextCap(req.Adapter, input, req.ProviderInputMaxBytes)
	summaryReserve := len(summary)
	needsTrim := total.Bytes > historyBudget || total.Tokens > historyTokenBudget ||
		(textCap > 0 && len(input.History) > 0 && estimateReplayText(total.Bytes-len(summary), summaryReserve, len(input.Text), len(input.History)) > textCap)

	end := 0
	if needsTrim && len(input.History) > 0 {
		if textCap > 0 {
			summaryReserve = checkpointSummaryBytes
		}
		var retained agentmodel.InputSize
		end = len(input.History)
		for end > 0 {
			cost := costs[end-1]
			if retained.Bytes+cost.Bytes > historyBudget/2 || retained.Tokens+cost.Tokens > historyTokenBudget-checkpointSummaryBytes ||
				(textCap > 0 && estimateReplayText(retained.Bytes+cost.Bytes, summaryReserve, len(input.Text), len(input.History)-(end-1)) > textCap) {
				break
			}
			end--
			retained.Bytes += cost.Bytes
			retained.Tokens += cost.Tokens
		}
		if end == 0 {
			end++
		}
		for end < len(input.History) && input.History[end-1].Cursor == input.History[end].Cursor {
			end++
		}
	} else if req.Force && len(input.History) > 1 {
		lastCursor := input.History[len(input.History)-1].Cursor
		end = len(input.History) - 1
		for end > 0 && input.History[end-1].Cursor == lastCursor {
			end--
		}
	}

	var checkpoint *externaljournal.Checkpoint
	if end > 0 {
		next, sumErr := req.summarize(ctx, input, input.History[:end], summary, estimator)
		if sumErr != nil && !errors.Is(sumErr, ErrSummaryUnavailable) {
			return Input{}, sumErr
		}
		if sumErr != nil {
			slog.WarnContext(ctx, "External context summary unavailable; sending unreduced history", "error", sumErr, "messages", len(input.History), "source_bytes", total.Bytes)
		} else {
			summary, covered = next, covered+end
			checkpoint = &externaljournal.Checkpoint{
				Version: checkpointVersion, Summary: summary,
				SourceStart: raw[0].Cursor, SourceEnd: raw[covered-1].Cursor, SourceHash: historyHash(raw[:covered]),
				SourceBoundary: input.HistoryBoundary, Runtime: input.Selection.Kind, EngineVersion: req.Adapter.Version(),
			}
			input.History = input.History[end:]
		}
	}
	if summary != "" {
		input.History = append([]Message{{Role: "user", Text: "Canonical conversation checkpoint:\n" + summary}}, input.History...)
	}
	if input, err = prepareInput(input, req.ProviderInputMaxBytes); err != nil {
		return Input{}, err
	}
	if err := ctx.Err(); err != nil {
		return Input{}, err
	}
	if checkpoint != nil && req.SaveCheckpoint != nil {
		if err := req.SaveCheckpoint(*checkpoint); err != nil {
			return Input{}, err
		}
		if req.OnCheckpointSaved != nil {
			req.OnCheckpointSaved()
		}
	}
	return input, nil
}

func (req HistoryPreparation) summarize(ctx context.Context, input Input, source []Message, priorSummary string, estimator agentmodel.InputEstimator) (string, error) {
	msgs := make([]*agentschema.Message, 0, len(source)+1)
	if priorSummary != "" {
		msgs = append(msgs, agentschema.AssistantMessage("Previous summary:\n"+priorSummary, nil))
	}
	for i, m := range source {
		files := append(append([]agentschema.Attachment(nil), m.Attachments...), m.ToolImages...)
		for _, f := range NativeImages(files) {
			if _, err := agentschema.ReadAttachmentImage(f); err != nil {
				return "", err
			}
		}
		portable := append([]agentschema.Attachment(nil), files...)
		for j := range portable {
			portable[j].RuntimePath = ""
		}
		content := fmt.Sprintf("Source record %d (cursor %d, %s)\n%s", i+1, m.Cursor, m.Role,
			agentschema.ModelUserContent(&agentschema.Message{Content: m.Text, Attachments: portable}))
		msgs = append(msgs, agentschema.UserMessageWithAttachments(content, files))
	}
	model := &adapterSummaryModel{adapter: req.Adapter, selection: input.Selection, estimator: estimator, addUsage: req.AddUsage}
	summarizer, err := agentcompaction.ModelSummarizer(agentcompaction.ModelSummarizerConfig{
		Model:    model,
		Identity: agentschema.CapabilityIdentity{Kind: "external.compaction", Version: checkpointVersion},
		Prompt:   "Inspect supplied images and preserve relevant visual details with their source references. Distinguish confirmed facts from proposals.",
	})
	if err != nil {
		return "", err
	}
	hardLimit := maintenanceChunkBytes
	if req.ProviderInputMaxBytes > 0 && req.ProviderInputMaxBytes < hardLimit {
		hardLimit = req.ProviderInputMaxBytes
	}
	cp, err := summarizer.Summarize(ctx, agentcompaction.SummaryRequest{
		Messages: msgs, ModelSnapshot: (&agentmodel.ModelCall{Model: model}).Snapshot(),
		SummaryLimitBytes: checkpointSummaryBytes, HardLimitBytes: hardLimit, ContextWindowTokens: historyTokenBudget,
	})
	if err != nil {
		return "", err
	}
	return cp.Summary, nil
}

type adapterSummaryModel struct {
	adapter   Adapter
	selection config.RuntimeSelection
	estimator agentmodel.InputEstimator
	addUsage  func(*agentschema.TokenUsage)
}

func (m *adapterSummaryModel) InputEstimator() agentmodel.InputEstimator { return m.estimator }
func (*adapterSummaryModel) Stream(context.Context, []*agentschema.Message, ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	return nil, errors.New("external compaction model does not support streaming")
}

func (m *adapterSummaryModel) Generate(ctx context.Context, msgs []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
	var instructions string
	history := make([]Message, 0, len(msgs))
	for _, msg := range msgs {
		if msg == nil {
			continue
		}
		if msg.Role == agentschema.System {
			instructions = msg.Content
		} else {
			history = append(history, Message{Role: "user", Text: msg.Content, Attachments: msg.Attachments})
		}
	}
	res, err := m.adapter.Run(WithSteering(ctx, nil), Input{
		Selection: m.selection, Mode: OperationSummarize, Instructions: instructions,
		Text: "Summarize the next ordered canonical source records supplied in history.", History: history,
	}, maintenanceHost{})
	if m.addUsage != nil {
		m.addUsage(res.Usage)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if IsRetryable(err) {
			return nil, fmt.Errorf("maintain external context: %w", err)
		}
		return nil, fmt.Errorf("%w: maintain external context: %w", ErrSummaryUnavailable, err)
	}
	return agentschema.AssistantMessage(res.Text, nil), nil
}

func payloadTextCap(adapter Adapter, input Input, providerMax int) int {
	budgeter, ok := adapter.(PayloadBudgeter)
	if !ok {
		return 0
	}
	hasImages := len(NativeImages(input.Attachments)) > 0
	for i := 0; !hasImages && i < len(input.History); i++ {
		hasImages = len(NativeImages(input.History[i].Attachments, input.History[i].ToolImages)) > 0
	}
	if !hasImages {
		return 0
	}
	payload, reserve, reported := budgeter.PayloadBudget()
	if !reported || payload <= reserve {
		return 0
	}
	if capBytes := payload - reserve; providerMax > 0 && capBytes > providerMax {
		return providerMax
	} else {
		return capBytes
	}
}

func estimateReplayText(historyBytes, summaryBytes, requestBytes, historyMessages int) int {
	text := historyBytes + 15*historyMessages + 260
	if summaryBytes > 0 {
		text += 46 + summaryBytes
	}
	return (text + 22 + requestBytes) * 115 / 100
}

func prepareInput(input Input, limit int) (Input, error) {
	input.History = append([]Message(nil), input.History...)
	input.Text = agentschema.ModelUserContent(&agentschema.Message{Content: input.Text, Attachments: input.Attachments})
	for i := range input.History {
		input.History[i].Text = agentschema.ModelUserContent(&agentschema.Message{Content: input.History[i].Text, Attachments: input.History[i].Attachments})
	}
	if limit > 0 {
		body, err := json.Marshal(input)
		if err != nil {
			return Input{}, err
		}
		if len(body) > limit {
			return Input{}, fmt.Errorf("external provider input exceeds shared semantic byte budget: %d > %d", len(body), limit)
		}
	}
	return input, nil
}

func historyHash(messages []Message) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, m := range messages {
		_ = enc.Encode(m)
	}
	return hex.EncodeToString(h.Sum(nil))
}
