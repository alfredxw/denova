package interactiveapp

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"denova/config"
	"denova/internal/agents"
	agentinteractive "denova/internal/agents/interactive"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	"denova/internal/agents/toolresult"
	"denova/internal/interactive"

	agentcontext "github.com/alfredxw/denova/agent/context"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

func (c *Conversation) PrepareInteractiveTurn(ctx context.Context, request interactive.TurnCheckRequest) (interactive.RuleResolution, error) {
	if c == nil || c.store == nil {
		return interactive.RuleResolution{}, fmt.Errorf("互动故事不存在")
	}
	c.turnCheckMu.Lock()
	defer c.turnCheckMu.Unlock()
	if err := c.loadTurnDraft(); err != nil {
		return interactive.RuleResolution{}, err
	}
	c.mu.Lock()
	if c.ruleResolution != nil {
		resolution := *c.ruleResolution
		c.mu.Unlock()
		slog.WarnContext(ctx, fmt.Sprintf("[interactive-agent] reused locked turn check story_id=%s branch_id=%s rule_resolution_id=%s", c.storyID, c.branchID, resolution.ID))
		return resolution, nil
	}
	c.mu.Unlock()
	storyCtx, err := c.storyContextForCycle()
	if err != nil {
		return interactive.RuleResolution{}, err
	}
	select {
	case <-ctx.Done():
		return interactive.RuleResolution{}, ctx.Err()
	default:
	}
	actorState, currentState, err := c.effectiveTurnState(storyCtx)
	if err != nil {
		return interactive.RuleResolution{}, err
	}
	storyDirector := storyDirectorForSnapshot(c.StoryRuntimeForMeta(storyCtx.Meta), storyCtx.Meta.ActorStateSchema)
	storyDirector.ActorState = actorState
	resolution, err := interactive.ResolveTurnRulesWithStorySettings(c.storyID, storyCtx.Snapshot.BranchID, currentState, storyDirector, storyCtx.Meta.CheckSettings, request)
	if err != nil {
		return interactive.RuleResolution{}, err
	}
	c.mu.Lock()
	draft := c.turnDraft
	c.mu.Unlock()
	draft.RuleResolution = &resolution
	result, err := ruleResolutionToolResult(resolution)
	if err != nil {
		return interactive.RuleResolution{}, err
	}
	if err := c.commitTurnDraft(ctx, draft, result); err != nil {
		return interactive.RuleResolution{}, err
	}
	c.mu.Lock()
	c.ruleResolution, c.turnDraft = &resolution, draft
	c.mu.Unlock()
	return resolution, nil
}

// SubmitTurnResult durably accepts valid modules without publishing Actor
// State or the final story Turn. Failed modules remain available for repair.
func (c *Conversation) SubmitTurnResult(ctx context.Context, input interactive.TurnSubmissionInput) (interactive.TurnSubmissionReceipt, error) {
	if c == nil || c.store == nil {
		return interactive.TurnSubmissionReceipt{}, fmt.Errorf("互动故事不存在")
	}
	c.turnCheckMu.Lock()
	defer c.turnCheckMu.Unlock()
	if err := c.loadTurnDraft(); err != nil {
		return interactive.TurnSubmissionReceipt{}, err
	}
	select {
	case <-ctx.Done():
		return interactive.TurnSubmissionReceipt{}, ctx.Err()
	default:
	}
	if c.InteractiveNarrativeReady() {
		slog.WarnContext(ctx, fmt.Sprintf("[interactive-agent] ignored duplicate turn result before validation story_id=%s branch_id=%s", c.storyID, c.branchID))
		return interactiveTurnResultAlreadyAcceptedReceipt(), nil
	}
	storyCtx, err := c.storyContextForCycle()
	if err != nil {
		return interactive.TurnSubmissionReceipt{}, err
	}
	c.mu.Lock()
	requireProtagonistSelection := c.requireProtagonistSelection
	c.mu.Unlock()
	if requireProtagonistSelection && storyCtx.Meta.Protagonist.Mode == interactive.StoryProtagonistModeDefault {
		return interactive.TurnSubmissionReceipt{}, fmt.Errorf("select_story_protagonist must succeed before submitting the opening turn")
	}
	actorState, currentState, err := c.effectiveTurnState(storyCtx)
	if err != nil {
		return interactive.TurnSubmissionReceipt{}, err
	}
	director := c.StoryRuntimeForMeta(storyCtx.Meta)
	c.mu.Lock()
	current := c.turnProtocol.draft()
	c.mu.Unlock()
	basePresentation := snapshotPresentation(storyCtx.Snapshot, storyCtx.Meta.PresentationSettings)
	if current != nil && current.TurnResult().Presentation != nil {
		basePresentation = current.TurnResult().Presentation
	}
	if c.PresentationSelectedByHost() {
		input.Presentation = nil
	}
	presentation, presentationReceipt := interactive.ResolvePresentationPatch(c.workspace, basePresentation, input.Presentation, storyCtx.Meta.PresentationSettings)
	if presentationReceipt != nil && presentationReceipt.Ignored > 0 {
		slog.WarnContext(ctx, "[interactive-presentation] ignored visual changes", "story_id", c.storyID, "branch_id", c.branchID, "applied", presentationReceipt.Applied, "ignored", presentationReceipt.Ignored, "reasons", presentationReceipt.Reasons)
	}
	c.mu.Lock()
	prepared, receipt := interactive.PrepareTurnSubmission(interactive.TurnSubmissionContext{
		Presentation:                presentation,
		PresentationReceipt:         presentationReceipt,
		ActorState:                  actorState,
		CurrentState:                currentState,
		ChoiceCount:                 storyCtx.Meta.ChoiceCount,
		RuleResolution:              c.ruleResolution,
		RuleStateConsumptionMode:    director.Strategy.RuleStateConsumptionMode,
		RequireCompleteInitialState: c.openingStateSchemaDraft != nil && SnapshotTurnCount(storyCtx.Snapshot) == 0,
		PlanningMode:                storyCtx.Meta.PlanningMode,
		CurrentPlan:                 storyCtx.Snapshot.BranchPlan,
	}, current, input)
	draft := c.turnDraft
	c.mu.Unlock()
	if receipt.Ready && c.PresentationSelectedByHost() {
		if strings.TrimSpace(draft.Narrative) == "" {
			return interactive.TurnSubmissionReceipt{}, fmt.Errorf("completed prose is required before stage selection")
		}
		selected, mediaReceipt, selectionErr := c.selectTurnPresentation(ctx, draft.Narrative, prepared.TurnResult(), currentState, basePresentation, storyCtx.Meta.PresentationSettings, storyCtx.Snapshot.BranchPlan)
		if ctx.Err() != nil {
			return interactive.TurnSubmissionReceipt{}, ctx.Err()
		}
		if selectionErr != nil {
			slog.WarnContext(ctx, "Stage selection degraded", "story_id", c.storyID, "error", selectionErr)
		}
		progress := prepared.Progress()
		progress.Result.Presentation = selected
		prepared = progress.Prepared()
		receipt.Presentation = mediaReceipt
	}
	draft.Submission = prepared.Progress()
	result, err := turnSubmissionToolResult(receipt)
	if err != nil {
		return interactive.TurnSubmissionReceipt{}, err
	}
	if err := c.commitTurnDraft(ctx, draft, result); err != nil {
		return interactive.TurnSubmissionReceipt{}, err
	}
	c.mu.Lock()
	staged := c.turnProtocol.update(prepared)
	c.turnDraft = draft
	c.mu.Unlock()
	if !staged {
		receipt = interactiveTurnResultAlreadyAcceptedReceipt()
		slog.WarnContext(ctx, fmt.Sprintf("[interactive-agent] ignored turn result update after protocol lock story_id=%s branch_id=%s", c.storyID, c.branchID))
		return receipt, nil
	}
	stagedResult := prepared.TurnResult()
	slog.InfoContext(ctx, fmt.Sprintf("[interactive-agent] updated turn result draft story_id=%s branch_id=%s ready=%t state_updates=%d choices=%d state_changes_status=%s choices_status=%s plan_update_status=%s diagnostics=%q", c.storyID, c.branchID, receipt.Ready, len(stagedResult.StateUpdates), len(stagedResult.Choices), receipt.ModuleStatus.StateChanges, receipt.ModuleStatus.Choices, receipt.ModuleStatus.PlanUpdate, interactiveTurnSubmissionDiagnosticSummary(receipt.Diagnostics)))
	return receipt, nil
}

func (c *Conversation) InteractiveNarrativeReady() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.turnProtocol.narrativeReady()
}

func interactiveContextMessageFromSchema(msg *agents.Message) (interactive.ModelContextMessage, bool) {
	if msg == nil {
		return interactive.ModelContextMessage{}, false
	}
	cloned := msg.Clone()
	continuation := providers.ContinuationExtra(cloned.Extra)
	if cloned.Extra != nil {
		delete(cloned.Extra, providers.ExtraKeyContinuation)
		if len(cloned.Extra) == 0 {
			cloned.Extra = nil
		}
	}
	switch cloned.Role {
	case agents.RoleAssistant:
		return interactive.ModelContextMessageFromAgent(cloned, continuation), true
	case agents.RoleTool:
		if strings.TrimSpace(cloned.ToolCallID) == "" && strings.TrimSpace(cloned.ToolName) == "" {
			return interactive.ModelContextMessage{}, false
		}
		return interactive.ModelContextMessageFromAgent(cloned, continuation), true
	case agents.RoleUser:
		if cloned.TaskCompletion == nil && !agentcontext.IsContextStateMessage(cloned) && !agentschema.IsAgentContinuationMessage(cloned) {
			return interactive.ModelContextMessage{}, false
		}
		return interactive.ModelContextMessageFromAgent(cloned, continuation), true
	default:
		return interactive.ModelContextMessage{}, false
	}
}

func schemaMessagesFromInteractiveContext(messages []interactive.ModelContextMessage) []*agents.Message {
	return interactive.AgentMessagesFromModelContext(messages)
}

func (c *Conversation) AppendAssistant(content string) error {
	return c.AppendAssistantWithThinking(content, "")
}

func (c *Conversation) AppendContextMessage(msg *agents.Message) error {
	return c.AppendContextMessages(msg)
}

func (c *Conversation) AppendContextMessages(messages ...*agents.Message) error {
	if c == nil || len(messages) == 0 {
		return nil
	}
	converted := make([]interactive.ModelContextMessage, 0, len(messages))
	for _, message := range messages {
		if next, ok := interactiveContextMessageFromSchema(message); ok {
			converted = append(converted, next)
		}
	}
	if len(converted) == 0 {
		return nil
	}
	c.modelContextAppendMu.Lock()
	defer c.modelContextAppendMu.Unlock()

	c.mu.Lock()
	identity := c.agentCycleIdentity
	sequence := c.modelContextBatchSequence
	store := c.store
	storyID := c.storyID
	branchID := c.branchID
	c.mu.Unlock()
	commandID := strings.TrimSpace(string(identity.CommandID))
	operationID := strings.TrimSpace(string(identity.OperationID))
	hasIdentity := commandID != "" || operationID != "" || identity.Cycle != 0
	if hasIdentity && (commandID == "" || operationID == "" || identity.Cycle <= 0) {
		return fmt.Errorf("model context batch requires a complete durable cycle identity")
	}
	if !hasIdentity || store == nil {
		// Legacy/non-runtime callers have no durable cycle to attach to. Keep the
		// historical in-memory behavior for those isolated paths only.
		c.mu.Lock()
		c.modelContextMessages = append(c.modelContextMessages, interactive.CloneModelContextMessages(converted)...)
		c.mu.Unlock()
		return nil
	}
	if strings.TrimSpace(branchID) == "" {
		storyContext, err := store.StoryContext(storyID, "")
		if err != nil {
			return err
		}
		branchID = storyContext.Snapshot.BranchID
	}
	intents, err := interactive.NewModelContextBatchIntents(interactive.DomainCommitIdentity{
		CommandID: commandID, OperationID: operationID, Cycle: identity.Cycle,
	}, branchID, sequence, converted)
	if err != nil {
		return err
	}
	for _, intent := range intents {
		receipt, err := store.AppendModelContextBatch(storyID, intent)
		if err != nil {
			return err
		}
		c.mu.Lock()
		c.modelContextBatchSequence = receipt.Event.Sequence + 1
		c.mu.Unlock()
	}
	return nil
}

// CommitAgentCanonicalContext persists an exact Agent-owned hidden batch in
// the Story journal. The batch remains side evidence until the final Turn
// absorbs it; memory tracks only the next sequence and never duplicates the
// journal's canonical message payload.
func (c *Conversation) CommitAgentCanonicalContext(ctx context.Context, request agentcanonical.ContextCommitRequest) (string, error) {
	if c == nil || c.store == nil {
		return "", fmt.Errorf("game conversation is unavailable")
	}
	c.turnCheckMu.Lock()
	defer c.turnCheckMu.Unlock()
	if err := c.loadTurnDraft(); err != nil {
		return "", err
	}
	converted := make([]interactive.ModelContextMessage, 0, len(request.Messages))
	for index := range request.Messages {
		message := request.Messages[index].Clone()
		stored, ok := interactiveContextMessageFromSchema(message)
		if !ok {
			return "", fmt.Errorf("Agent context message %d cannot be stored by Game", index)
		}
		converted = append(converted, stored)
	}
	c.modelContextAppendMu.Lock()
	defer c.modelContextAppendMu.Unlock()
	c.mu.Lock()
	identity := c.agentCycleIdentity
	branchID := c.branchID
	currentSequence := c.modelContextBatchSequence
	c.mu.Unlock()
	if request.Identity.CommandID != string(identity.CommandID) || request.Identity.RunID != string(identity.OperationID) ||
		request.Identity.Cycle != identity.Cycle {
		return "", fmt.Errorf("Agent context batch does not match the active Game cycle")
	}
	if strings.TrimSpace(branchID) == "" {
		storyContext, err := c.store.StoryContext(c.storyID, "")
		if err != nil {
			return "", err
		}
		branchID = storyContext.Snapshot.BranchID
	}
	intent, err := interactive.NewAgentContextBatchIntent(
		interactive.DomainCommitIdentity{
			CommandID: request.Identity.CommandID, OperationID: request.Identity.RunID, Cycle: request.Identity.Cycle,
		},
		branchID, request.Sequence, converted,
	)
	if err != nil {
		return "", err
	}
	intent.Checkpoint = request.Checkpoint
	c.mu.Lock()
	draft := c.turnDraft
	c.mu.Unlock()
	if draft.Narrative == "" && len(request.Messages) > 0 && agentinteractive.OutputContainsNarrativeCandidate(&request.Messages[0]) {
		draft.Narrative, draft.NarrativeSource = request.Messages[0].Content, "canonical_model_message"
		intent.Draft = &draft
	}
	receipt, err := c.store.AppendModelContextBatch(c.storyID, intent)
	if err != nil {
		return "", err
	}
	if intent.Draft != nil {
		c.mu.Lock()
		c.turnDraft = draft
		c.mu.Unlock()
	}
	if request.Sequence >= currentSequence {
		c.mu.Lock()
		c.modelContextBatchSequence = request.Sequence + 1
		c.mu.Unlock()
	}
	return receipt.Revision, nil
}

func (c *Conversation) ToolResultContextPolicy() toolresult.ContextPolicy {
	return toolresult.ResolveContextPolicy(c.cfg, config.AgentKindInteractiveStory)
}

func (c *Conversation) AppendAssistantWithThinking(content, thinking string) error {
	return c.AppendAssistantWithMetadata(content, thinking, session.MessageMetadata{})
}

type outputSettlementMode uint8

const (
	outputSettledAssistant outputSettlementMode = iota
	outputSettledToolBoundary
)

func (c *Conversation) AppendAssistantWithMetadata(content, thinking string, metadata session.MessageMetadata) error {
	return c.stageAssistantOutput(content, thinking, metadata, outputSettledAssistant, false)
}

func (c *Conversation) stageAssistantOutput(
	content, thinking string,
	metadata session.MessageMetadata,
	settlement outputSettlementMode,
	includePlainFinal bool,
) error {
	if c == nil || c.store == nil {
		return fmt.Errorf("互动故事不存在")
	}
	rawContent := content
	retained, err := c.LoadNarrativeCandidate(context.Background())
	if err != nil {
		return err
	}
	if retained != "" {
		content = retained
	}
	if strings.TrimSpace(metadata.RunID) != "" || len(metadata.ProviderContinuation) != 0 {
		c.mu.Lock()
		c.assistantMetadata = metadata
		c.mu.Unlock()
	}
	slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-agent] parse assistant output content story_id=%s branch_id=%s content=%q", c.storyID, c.branchID, content))
	narrative, parseErr := ParseAssistantOutput(content)
	if parseErr != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-agent] parse assistant output failed story_id=%s branch_id=%s err=%v content=%q", c.storyID, c.branchID, parseErr, content))
		return parseErr
	}
	slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-agent] parse assistant output result story_id=%s branch_id=%s narrative=%q", c.storyID, c.branchID, narrative))
	assistantMetadata := c.assistantMetadataSnapshot()
	cycleIdentity := c.AgentCycleIdentitySnapshot()
	turnResult := c.turnResultSnapshot()
	if turnResult == nil {
		return fmt.Errorf("互动回合的 state_changes 或 choices 尚未完整提交，已拒绝写入不完整状态")
	}
	if strings.TrimSpace(string(cycleIdentity.CommandID)) == "" || strings.TrimSpace(string(cycleIdentity.OperationID)) == "" || cycleIdentity.Cycle <= 0 {
		return fmt.Errorf("互动回合输出缺少 durable cycle identity，已拒绝绕过 Agent 提交屏障")
	}
	var finalAssistant *interactive.ModelContextMessage
	if settlement == outputSettledAssistant {
		var continuation map[string]any
		// Retain opaque provider continuation only when the committed text is
		// identical to the raw model response that produced it.
		if retained == "" && narrative == rawContent {
			continuation = providers.ContinuationExtra(assistantMetadata.ProviderContinuation)
		}
		if includePlainFinal || len(continuation) != 0 {
			stored := interactive.ModelContextMessageFromAgent(agentschema.AssistantMessage(narrative, nil), continuation)
			finalAssistant = &stored
		}
	}
	request := interactive.AppendTurnWithStateRequest{
		BranchID:             c.branchID,
		ExpectedParentID:     c.baseParentIDSnapshot(),
		ReplaceTurnID:        c.regenerateTargetSnapshot(),
		User:                 c.user,
		Narrative:            narrative,
		Thinking:             thinking,
		RunID:                assistantMetadata.RunID,
		AgentKind:            assistantMetadata.AgentKind,
		AgentCommandID:       string(cycleIdentity.CommandID),
		AgentOperationID:     string(cycleIdentity.OperationID),
		AgentCycle:           cycleIdentity.Cycle,
		FinalAssistant:       finalAssistant,
		DisplayEvents:        withInteractiveNarrativeAnchor(c.DisplayEventsSnapshot()),
		ModelContextMessages: c.modelContextMessagesSnapshot(),
		RuleResolution:       c.ruleResolutionSnapshot(),
		TurnResult:           turnResult,
		TerminalOutcome:      c.terminalOutcomeSnapshot(narrative),
		StateSchemaProposal:  c.openingStateSchemaProposalSnapshot(),
	}
	intent, err := interactive.NewDomainCommitIntent(request)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pendingDomainCommit != nil && c.pendingDomainCommit.Hash != intent.Hash {
		return fmt.Errorf("互动回合同一 Agent cycle 生成了不同的提交内容")
	}
	c.pendingDomainCommit = &intent
	// The structured protocol is now immutable, but the story branch does not
	// advance until the durable actor authorizes the output stage.
	c.turnProtocol.markCommitted()
	return nil
}

// CommitAgentCanonicalOutput publishes the exact public Agent output through
// the existing atomic game-turn transaction and preserves Denova's post-commit
// Director/version callbacks.
func (c *Conversation) CommitAgentCanonicalOutput(
	ctx context.Context,
	message *agents.Message,
	metadata session.MessageMetadata,
	checkpoint agentcanonical.CanonicalCheckpoint,
) (interactive.DomainCommitReceipt, error) {
	return c.commitAgentCanonicalOutput(ctx, message, metadata, checkpoint, outputSettledAssistant, false)
}

func (c *Conversation) commitAgentCanonicalOutput(
	ctx context.Context,
	message *agents.Message,
	metadata session.MessageMetadata,
	checkpoint agentcanonical.CanonicalCheckpoint,
	settlement outputSettlementMode,
	includePlainFinal bool,
) (interactive.DomainCommitReceipt, error) {
	if message == nil || message.Role != agentschema.Assistant || len(message.ToolCalls) != 0 {
		return interactive.DomainCommitReceipt{}, fmt.Errorf("canonical game output requires a final assistant message")
	}
	if settlement == outputSettledAssistant {
		metadata.ProviderContinuation = providers.ContinuationExtra(message.Extra)
	} else {
		metadata.ProviderContinuation = nil
	}
	if err := c.stageAssistantOutput(message.Content, message.ReasoningContent, metadata, settlement, includePlainFinal); err != nil {
		return interactive.DomainCommitReceipt{}, err
	}
	c.mu.Lock()
	if c.pendingDomainCommit != nil {
		c.pendingDomainCommit.Request.Checkpoint = checkpoint
	}
	c.mu.Unlock()
	if err := c.CommitAgentCycleStage(ctx, agentrun.DomainCommitOutput, agentrun.Outcome{Status: agentrun.OutcomeCompleted}); err != nil {
		return interactive.DomainCommitReceipt{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastDomainReceipt == nil {
		return interactive.DomainCommitReceipt{}, fmt.Errorf("canonical game output returned no domain receipt")
	}
	return *c.lastDomainReceipt, nil
}

func (c *Conversation) assistantMetadataSnapshot() session.MessageMetadata {
	c.mu.Lock()
	defer c.mu.Unlock()
	metadata := c.assistantMetadata
	metadata.RunPath = append([]string(nil), metadata.RunPath...)
	return metadata
}

func (c *Conversation) modelContextMessagesSnapshot() []interactive.ModelContextMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.modelContextMessages) == 0 {
		return nil
	}
	return interactive.CloneModelContextMessages(c.modelContextMessages)
}

func (c *Conversation) ruleResolutionSnapshot() *interactive.RuleResolution {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ruleResolution == nil {
		return nil
	}
	resolution := *c.ruleResolution
	return &resolution
}

func (c *Conversation) turnResultSnapshot() *interactive.TurnResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.turnProtocol.turnResult()
}

func interactiveTurnSubmissionDiagnosticSummary(diagnostics []interactive.TurnSubmissionDiagnostic) string {
	parts := make([]string, 0, len(diagnostics))
	for _, diagnostic := range diagnostics {
		parts = append(parts, strings.Join([]string{diagnostic.Module, diagnostic.Code, diagnostic.Path, diagnostic.Message}, ":"))
	}
	return strings.Join(parts, "; ")
}

func interactiveTurnResultAlreadyAcceptedReceipt() interactive.TurnSubmissionReceipt {
	return interactive.TurnSubmissionReceipt{
		Ready: true,
		ModuleStatus: interactive.TurnSubmissionModuleStatus{
			StateChanges: interactive.TurnSubmissionModuleAccepted,
			Choices:      interactive.TurnSubmissionModuleAccepted,
			PlanUpdate:   interactive.TurnSubmissionModuleAccepted,
		},
		Diagnostics: []interactive.TurnSubmissionDiagnostic{{
			Module:    "submission",
			Code:      "turn_result_already_accepted",
			Severity:  "warning",
			Retryable: false,
			Message:   "This turn already has a complete TurnResult; the first accepted modules were retained.",
		}},
	}
}

func (c *Conversation) baseParentIDSnapshot() *string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.baseParentID == nil {
		return nil
	}
	value := *c.baseParentID
	return &value
}

func (c *Conversation) terminalOutcomeSnapshot(narrative string) *interactive.TerminalOutcome {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ruleResolution == nil || c.ruleResolution.TerminalCandidate == nil {
		return nil
	}
	candidate := c.ruleResolution.TerminalCandidate
	return &interactive.TerminalOutcome{
		Terminal:              true,
		Type:                  candidate.Type,
		Reason:                candidate.Reason,
		FinalNarrativeSummary: strings.TrimSpace(narrative),
		RuleResolutionID:      c.ruleResolution.ID,
	}
}

func (c *Conversation) LastTurnForState() (interactive.TurnEvent, bool, bool) {
	if c == nil {
		return interactive.TurnEvent{}, false, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastTurn == nil {
		return interactive.TurnEvent{}, false, false
	}
	return *c.lastTurn, c.lastStateReady, true
}
