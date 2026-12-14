package interactiveapp

import (
	"context"
	"encoding/json"
	"errors"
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

type interactiveTurnPhase uint8

const (
	interactiveTurnCollecting interactiveTurnPhase = iota
	interactiveTurnSubmitted
	interactiveTurnCommitted
)

type interactiveTurnProtocol struct {
	phase      interactiveTurnPhase
	submission *interactive.PreparedTurnSubmission
}

func (p *interactiveTurnProtocol) update(sub *interactive.PreparedTurnSubmission) bool {
	if p == nil || sub == nil || p.phase != interactiveTurnCollecting {
		return false
	}
	p.submission = sub
	if sub.Ready() {
		p.phase = interactiveTurnSubmitted
	}
	return true
}

func (p *interactiveTurnProtocol) draft() *interactive.PreparedTurnSubmission {
	if p == nil || p.phase != interactiveTurnCollecting {
		return nil
	}
	return p.submission
}

func (p *interactiveTurnProtocol) narrativeReady() bool {
	return p != nil && p.submission != nil && (p.phase == interactiveTurnSubmitted || p.phase == interactiveTurnCommitted)
}

func (p *interactiveTurnProtocol) turnResult() *interactive.TurnResult {
	if !p.narrativeReady() {
		return nil
	}
	r := p.submission.TurnResult()
	return &r
}

func (p *interactiveTurnProtocol) markCommitted() {
	if p != nil && p.phase == interactiveTurnSubmitted {
		p.phase = interactiveTurnCommitted
	}
}

func ParseAssistantOutput(content string) (string, error) {
	s := content
	for {
		open := strings.Index(strings.ToLower(s), "<think>")
		if open < 0 {
			break
		}
		if closeIdx := strings.Index(strings.ToLower(s[open:]), "</think>"); closeIdx < 0 {
			s = s[:open]
			break
		} else {
			s = s[:open] + s[open+closeIdx+len("</think>"):]
		}
	}
	if closeIdx := strings.Index(strings.ToLower(s), "</think>"); closeIdx >= 0 {
		s = s[closeIdx+len("</think>"):]
	}
	if s = strings.TrimSpace(s); s == "" {
		return "", fmt.Errorf("interactive narrative content is empty")
	}
	return s, nil
}

func (c *Conversation) turnDraftIdentity() interactive.DomainCommitIdentity {
	id := c.agentCycleIdentity
	return interactive.DomainCommitIdentity{CommandID: string(id.CommandID), OperationID: string(id.OperationID), Cycle: id.Cycle}
}

func (c *Conversation) loadTurnDraft() error {
	c.mu.Lock()
	if c.turnDraftLoaded {
		c.mu.Unlock()
		return nil
	}
	id, branchID := c.turnDraftIdentity(), c.branchID
	c.mu.Unlock()
	if branchID == "" {
		sc, err := c.store.StoryContext(c.storyID, "")
		if err != nil {
			return err
		}
		branchID = sc.Snapshot.BranchID
	}
	draft, found, err := c.store.LoadTurnDraft(c.storyID, branchID, id)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.turnDraftLoaded, c.branchID = true, branchID
	if !found {
		c.turnDraft = interactive.TurnDraft{Identity: id}
		return nil
	}
	c.turnDraft, c.ruleResolution = draft, draft.RuleResolution
	for _, ev := range draft.DisplayEvents {
		c.displayEvents = appendOrReplaceDisplayEvent(c.displayEvents, ev)
	}
	if draft.Submission != nil {
		c.turnProtocol.update(draft.Submission.Prepared())
	}
	return nil
}

func (c *Conversation) persistDraftDisplay(ev interactive.DisplayEvent) error {
	c.turnCheckMu.Lock()
	defer c.turnCheckMu.Unlock()
	if err := c.loadTurnDraft(); err != nil {
		return err
	}
	c.mu.Lock()
	draft := c.turnDraft
	c.mu.Unlock()
	draft.DisplayEvents = appendOrReplaceDisplayEvent(draft.DisplayEvents, ev)
	if err := c.commitTurnDraft(context.Background(), draft, nil); err != nil {
		return err
	}
	c.mu.Lock()
	c.turnDraft = draft
	c.mu.Unlock()
	return nil
}

func (c *Conversation) LoadNarrativeCandidate(ctx context.Context) (string, error) {
	cand, err := c.LoadAgentNarrativeCandidate(ctx)
	return cand.Content, err
}

func (c *Conversation) LoadAgentNarrativeCandidate(ctx context.Context) (agentinteractive.NarrativeCandidate, error) {
	c.turnCheckMu.Lock()
	defer c.turnCheckMu.Unlock()
	if err := c.loadTurnDraft(); err != nil {
		return agentinteractive.NarrativeCandidate{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return agentinteractive.NarrativeCandidate{Content: c.turnDraft.Narrative, HistoryAccepted: c.turnDraft.NarrativeSource == "canonical_model_message"}, nil
}

func (c *Conversation) AcceptNarrativeCandidate(ctx context.Context, narrative string) error {
	if strings.TrimSpace(narrative) == "" {
		return nil
	}
	c.turnCheckMu.Lock()
	defer c.turnCheckMu.Unlock()
	if err := c.loadTurnDraft(); err != nil {
		return err
	}
	c.mu.Lock()
	draft := c.turnDraft
	c.mu.Unlock()
	if draft.Narrative != "" {
		return nil
	}
	draft.Narrative, draft.NarrativeSource = narrative, "complete_model_response"
	if err := c.commitTurnDraft(ctx, draft, nil); err != nil {
		return err
	}
	c.mu.Lock()
	c.turnDraft = draft
	c.mu.Unlock()
	return nil
}

func (c *Conversation) PendingOutput(ctx context.Context, identity agentcanonical.CommitIdentity) (*agentschema.Message, error) {
	narrative, err := c.LoadNarrativeCandidate(ctx)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.turnDraft.Identity != (interactive.DomainCommitIdentity{CommandID: identity.CommandID, OperationID: identity.RunID, Cycle: identity.Cycle}) {
		return nil, errors.New("Game prepared output belongs to a different Agent cycle")
	}
	if !c.turnProtocol.narrativeReady() || narrative == "" {
		return nil, nil
	}
	return agentschema.AssistantMessage(narrative, nil), nil
}

func (c *Conversation) commitTurnDraft(ctx context.Context, draft interactive.TurnDraft, res *agentschema.ToolResult) error {
	if draft.Identity.CommandID == "" {
		return errors.New("Game draft acceptance requires a bound Agent cycle")
	}
	if c.draftCommit != nil {
		return c.draftCommit(ctx, draft, res)
	}
	return agentcanonical.CommitProductAcceptance(ctx, res, func(cp agentcanonical.CanonicalCheckpoint) error {
		return c.store.SaveTurnDraft(c.storyID, c.branchID, draft, cp)
	})
}

func (c *Conversation) PrepareInteractiveTurn(ctx context.Context, request interactive.TurnCheckRequest) (interactive.RuleResolution, error) {
	if c == nil || c.store == nil {
		return interactive.RuleResolution{}, fmt.Errorf("interactive story does not exist")
	}
	c.turnCheckMu.Lock()
	defer c.turnCheckMu.Unlock()
	if err := c.loadTurnDraft(); err != nil {
		return interactive.RuleResolution{}, err
	}
	c.mu.Lock()
	if c.ruleResolution != nil {
		res := *c.ruleResolution
		c.mu.Unlock()
		slog.WarnContext(ctx, fmt.Sprintf("[interactive-agent] reused locked turn check story_id=%s branch_id=%s rule_resolution_id=%s", c.storyID, c.branchID, res.ID))
		return res, nil
	}
	c.mu.Unlock()
	storyCtx, err := c.storyContextForCycle()
	if err != nil {
		return interactive.RuleResolution{}, err
	}
	if err := ctx.Err(); err != nil {
		return interactive.RuleResolution{}, err
	}
	actorState, curState, err := c.effectiveTurnState(storyCtx)
	if err != nil {
		return interactive.RuleResolution{}, err
	}
	director := storyDirectorForSnapshot(c.StoryRuntimeForMeta(storyCtx.Meta), storyCtx.Meta.ActorStateSchema)
	director.ActorState = actorState
	res, err := interactive.ResolveTurnRulesWithStorySettings(c.storyID, storyCtx.Snapshot.BranchID, curState, director, storyCtx.Meta.CheckSettings, request)
	if err != nil {
		return interactive.RuleResolution{}, err
	}
	modelJSON, err := json.MarshalIndent(res.ModelToolOutput(), "", "  ")
	if err != nil {
		return interactive.RuleResolution{}, err
	}
	displayJSON, err := json.MarshalIndent(res.ToolOutput(), "", "  ")
	if err != nil {
		return interactive.RuleResolution{}, err
	}
	c.mu.Lock()
	draft := c.turnDraft
	c.mu.Unlock()
	draft.RuleResolution = &res
	if err := c.commitTurnDraft(ctx, draft, &agentschema.ToolResult{ModelContent: string(modelJSON), DisplayContent: string(displayJSON), Details: displayJSON, Status: agentschema.ToolResultSuccess}); err != nil {
		return interactive.RuleResolution{}, err
	}
	c.mu.Lock()
	c.ruleResolution, c.turnDraft = &res, draft
	c.mu.Unlock()
	return res, nil
}

func (c *Conversation) SubmitTurnResult(ctx context.Context, input interactive.TurnSubmissionInput) (interactive.TurnSubmissionReceipt, error) {
	if c == nil || c.store == nil {
		return interactive.TurnSubmissionReceipt{}, fmt.Errorf("interactive story does not exist")
	}
	c.turnCheckMu.Lock()
	defer c.turnCheckMu.Unlock()
	if err := c.loadTurnDraft(); err != nil {
		return interactive.TurnSubmissionReceipt{}, err
	}
	if err := ctx.Err(); err != nil {
		return interactive.TurnSubmissionReceipt{}, err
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
	reqProtag, current := c.requireProtagonistSelection, c.turnProtocol.draft()
	c.mu.Unlock()
	if reqProtag && storyCtx.Meta.Protagonist.Mode == interactive.StoryProtagonistModeDefault {
		return interactive.TurnSubmissionReceipt{}, fmt.Errorf("select_story_protagonist must succeed before submitting the opening turn")
	}
	actorState, curState, err := c.effectiveTurnState(storyCtx)
	if err != nil {
		return interactive.TurnSubmissionReceipt{}, err
	}
	director := c.StoryRuntimeForMeta(storyCtx.Meta)
	basePres := snapshotPresentation(storyCtx.Snapshot, storyCtx.Meta.PresentationSettings)
	if current != nil && current.TurnResult().Presentation != nil {
		basePres = current.TurnResult().Presentation
	}
	if c.PresentationSelectedByHost() {
		input.Presentation = nil
	}
	pres, presReceipt := interactive.ResolvePresentationPatch(c.workspace, basePres, input.Presentation, storyCtx.Meta.PresentationSettings)
	if presReceipt != nil && presReceipt.Ignored > 0 {
		slog.WarnContext(ctx, "[interactive-presentation] ignored visual changes", "story_id", c.storyID, "branch_id", c.branchID, "applied", presReceipt.Applied, "ignored", presReceipt.Ignored, "reasons", presReceipt.Reasons)
	}
	c.mu.Lock()
	prepared, receipt := interactive.PrepareTurnSubmission(interactive.TurnSubmissionContext{
		Presentation: pres, PresentationReceipt: presReceipt, ActorState: actorState, CurrentState: curState,
		ChoiceCount: storyCtx.Meta.ChoiceCount, RuleResolution: c.ruleResolution, RuleStateConsumptionMode: director.Strategy.RuleStateConsumptionMode,
		RequireCompleteInitialState: c.openingStateSchemaDraft != nil && SnapshotTurnCount(storyCtx.Snapshot) == 0,
		PlanningMode: storyCtx.Meta.PlanningMode, CurrentPlan: storyCtx.Snapshot.BranchPlan,
	}, current, input)
	draft := c.turnDraft
	c.mu.Unlock()
	if receipt.Ready && c.PresentationSelectedByHost() {
		if strings.TrimSpace(draft.Narrative) == "" {
			return interactive.TurnSubmissionReceipt{}, fmt.Errorf("completed prose is required before stage selection")
		}
		sel, mediaReceipt, selErr := c.selectTurnPresentation(ctx, draft.Narrative, prepared.TurnResult(), curState, basePres, storyCtx.Meta.PresentationSettings, storyCtx.Snapshot.BranchPlan)
		if ctx.Err() != nil {
			return interactive.TurnSubmissionReceipt{}, ctx.Err()
		}
		if selErr != nil {
			slog.WarnContext(ctx, "Stage selection degraded", "story_id", c.storyID, "error", selErr)
		}
		prog := prepared.Progress()
		prog.Result.Presentation = sel
		prepared, receipt.Presentation = prog.Prepared(), mediaReceipt
	}
	draft.Submission = prepared.Progress()
	data, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		return interactive.TurnSubmissionReceipt{}, err
	}
	tr := agentschema.TextToolResult(string(data))
	tr.Details = data
	if err := c.commitTurnDraft(ctx, draft, &tr); err != nil {
		return interactive.TurnSubmissionReceipt{}, err
	}
	c.mu.Lock()
	staged := c.turnProtocol.update(prepared)
	c.turnDraft = draft
	c.mu.Unlock()
	if !staged {
		slog.WarnContext(ctx, fmt.Sprintf("[interactive-agent] ignored turn result update after protocol lock story_id=%s branch_id=%s", c.storyID, c.branchID))
		return interactiveTurnResultAlreadyAcceptedReceipt(), nil
	}
	sr := prepared.TurnResult()
	slog.InfoContext(ctx, fmt.Sprintf("[interactive-agent] updated turn result draft story_id=%s branch_id=%s ready=%t state_updates=%d choices=%d state_changes_status=%s choices_status=%s plan_update_status=%s diagnostics=%q", c.storyID, c.branchID, receipt.Ready, len(sr.StateUpdates), len(sr.Choices), receipt.ModuleStatus.StateChanges, receipt.ModuleStatus.Choices, receipt.ModuleStatus.PlanUpdate, interactiveTurnSubmissionDiagnosticSummary(receipt.Diagnostics)))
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
	cont := providers.ContinuationExtra(cloned.Extra)
	if cloned.Extra != nil {
		delete(cloned.Extra, providers.ExtraKeyContinuation)
		if len(cloned.Extra) == 0 {
			cloned.Extra = nil
		}
	}
	switch cloned.Role {
	case agents.RoleAssistant:
		return interactive.ModelContextMessageFromAgent(cloned, cont), true
	case agents.RoleTool:
		if strings.TrimSpace(cloned.ToolCallID) == "" && strings.TrimSpace(cloned.ToolName) == "" {
			return interactive.ModelContextMessage{}, false
		}
		return interactive.ModelContextMessageFromAgent(cloned, cont), true
	case agents.RoleUser:
		if cloned.TaskCompletion == nil && !agentcontext.IsContextStateMessage(cloned) && !agentschema.IsAgentContinuationMessage(cloned) {
			return interactive.ModelContextMessage{}, false
		}
		return interactive.ModelContextMessageFromAgent(cloned, cont), true
	}
	return interactive.ModelContextMessage{}, false
}

func schemaMessagesFromInteractiveContext(messages []interactive.ModelContextMessage) []*agents.Message {
	return interactive.AgentMessagesFromModelContext(messages)
}

func (c *Conversation) AppendAssistant(content string) error        { return c.AppendAssistantWithThinking(content, "") }
func (c *Conversation) AppendContextMessage(msg *agents.Message) error { return c.AppendContextMessages(msg) }
func (c *Conversation) AppendAssistantWithThinking(content, thinking string) error {
	return c.AppendAssistantWithMetadata(content, thinking, session.MessageMetadata{})
}
func (c *Conversation) ToolResultContextPolicy() toolresult.ContextPolicy {
	return toolresult.ResolveContextPolicy(c.cfg, config.AgentKindInteractiveStory)
}

func (c *Conversation) AppendContextMessages(messages ...*agents.Message) error {
	if c == nil || len(messages) == 0 {
		return nil
	}
	converted := make([]interactive.ModelContextMessage, 0, len(messages))
	for _, m := range messages {
		if next, ok := interactiveContextMessageFromSchema(m); ok {
			converted = append(converted, next)
		}
	}
	if len(converted) == 0 {
		return nil
	}
	c.modelContextAppendMu.Lock()
	defer c.modelContextAppendMu.Unlock()
	c.mu.Lock()
	id, seq, store, storyID, branchID := c.agentCycleIdentity, c.modelContextBatchSequence, c.store, c.storyID, c.branchID
	c.mu.Unlock()
	cmdID, opID := strings.TrimSpace(string(id.CommandID)), strings.TrimSpace(string(id.OperationID))
	hasID := cmdID != "" || opID != "" || id.Cycle != 0
	if hasID && (cmdID == "" || opID == "" || id.Cycle <= 0) {
		return fmt.Errorf("model context batch requires a complete durable cycle identity")
	}
	if !hasID || store == nil {
		c.mu.Lock()
		c.modelContextMessages = append(c.modelContextMessages, interactive.CloneModelContextMessages(converted)...)
		c.mu.Unlock()
		return nil
	}
	if strings.TrimSpace(branchID) == "" {
		sc, err := store.StoryContext(storyID, "")
		if err != nil {
			return err
		}
		branchID = sc.Snapshot.BranchID
	}
	intents, err := interactive.NewModelContextBatchIntents(interactive.DomainCommitIdentity{CommandID: cmdID, OperationID: opID, Cycle: id.Cycle}, branchID, seq, converted)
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

func (c *Conversation) CommitAgentCanonicalContext(ctx context.Context, req agentcanonical.ContextCommitRequest) (string, error) {
	if c == nil || c.store == nil {
		return "", fmt.Errorf("game conversation is unavailable")
	}
	c.turnCheckMu.Lock()
	defer c.turnCheckMu.Unlock()
	if err := c.loadTurnDraft(); err != nil {
		return "", err
	}
	converted := make([]interactive.ModelContextMessage, 0, len(req.Messages))
	for i := range req.Messages {
		stored, ok := interactiveContextMessageFromSchema(req.Messages[i].Clone())
		if !ok {
			return "", fmt.Errorf("Agent context message %d cannot be stored by Game", i)
		}
		converted = append(converted, stored)
	}
	c.modelContextAppendMu.Lock()
	defer c.modelContextAppendMu.Unlock()
	c.mu.Lock()
	id, branchID, curSeq, draft := c.agentCycleIdentity, c.branchID, c.modelContextBatchSequence, c.turnDraft
	c.mu.Unlock()
	if req.Identity.CommandID != string(id.CommandID) || req.Identity.RunID != string(id.OperationID) || req.Identity.Cycle != id.Cycle {
		return "", fmt.Errorf("Agent context batch does not match the active Game cycle")
	}
	if strings.TrimSpace(branchID) == "" {
		sc, err := c.store.StoryContext(c.storyID, "")
		if err != nil {
			return "", err
		}
		branchID = sc.Snapshot.BranchID
	}
	intent, err := interactive.NewAgentContextBatchIntent(interactive.DomainCommitIdentity{CommandID: req.Identity.CommandID, OperationID: req.Identity.RunID, Cycle: req.Identity.Cycle}, branchID, req.Sequence, converted)
	if err != nil {
		return "", err
	}
	intent.Checkpoint = req.Checkpoint
	if draft.Narrative == "" && len(req.Messages) > 0 && agentinteractive.OutputContainsNarrativeCandidate(&req.Messages[0]) {
		draft.Narrative, draft.NarrativeSource = req.Messages[0].Content, "canonical_model_message"
		intent.Draft = &draft
	}
	receipt, err := c.store.AppendModelContextBatch(c.storyID, intent)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	if intent.Draft != nil {
		c.turnDraft = draft
	}
	if req.Sequence >= curSeq {
		c.modelContextBatchSequence = req.Sequence + 1
	}
	c.mu.Unlock()
	return receipt.Revision, nil
}

type outputSettlementMode uint8

const (
	outputSettledAssistant outputSettlementMode = iota
	outputSettledToolBoundary
)

func (c *Conversation) AppendAssistantWithMetadata(content, thinking string, metadata session.MessageMetadata) error {
	return c.stageAssistantOutput(content, thinking, metadata, outputSettledAssistant, false)
}

func (c *Conversation) stageAssistantOutput(content, thinking string, metadata session.MessageMetadata, settlement outputSettlementMode, includePlainFinal bool) error {
	if c == nil || c.store == nil {
		return fmt.Errorf("interactive story does not exist")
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
	narrative, err := ParseAssistantOutput(content)
	if err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-agent] parse assistant output failed story_id=%s branch_id=%s err=%v content=%q", c.storyID, c.branchID, err, content))
		return err
	}
	slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-agent] parse assistant output result story_id=%s branch_id=%s narrative=%q", c.storyID, c.branchID, narrative))
	c.mu.Lock()
	am := c.assistantMetadata
	am.RunPath = append([]string(nil), am.RunPath...)
	id, tr, replaceID := c.agentCycleIdentity, c.turnProtocol.turnResult(), c.replaceTurnID
	var baseParent *string
	if c.baseParentID != nil {
		v := *c.baseParentID
		baseParent = &v
	}
	var mcm []interactive.ModelContextMessage
	if len(c.modelContextMessages) > 0 {
		mcm = interactive.CloneModelContextMessages(c.modelContextMessages)
	}
	var rr *interactive.RuleResolution
	var termOut *interactive.TerminalOutcome
	if c.ruleResolution != nil {
		v := *c.ruleResolution
		rr = &v
		if cand := v.TerminalCandidate; cand != nil {
			termOut = &interactive.TerminalOutcome{Terminal: true, Type: cand.Type, Reason: cand.Reason, FinalNarrativeSummary: strings.TrimSpace(narrative), RuleResolutionID: v.ID}
		}
	}
	var proposal *interactive.ActorStateSchemaProposal
	if p, ok := c.openingStateSchemaDraft.FinalProposal(); ok {
		proposal = &p
	}
	disp := make([]interactive.DisplayEvent, len(c.displayEvents))
	copy(disp, c.displayEvents)
	c.mu.Unlock()
	if tr == nil {
		return fmt.Errorf("interactive turn state_changes or choices not completely submitted")
	}
	if strings.TrimSpace(string(id.CommandID)) == "" || strings.TrimSpace(string(id.OperationID)) == "" || id.Cycle <= 0 {
		return fmt.Errorf("interactive turn output missing durable cycle identity")
	}
	var finalAsst *interactive.ModelContextMessage
	if settlement == outputSettledAssistant {
		var cont map[string]any
		if retained == "" && narrative == rawContent {
			cont = providers.ContinuationExtra(am.ProviderContinuation)
		}
		if includePlainFinal || len(cont) != 0 {
			stored := interactive.ModelContextMessageFromAgent(agentschema.AssistantMessage(narrative, nil), cont)
			finalAsst = &stored
		}
	}
	intent, err := interactive.NewDomainCommitIntent(interactive.AppendTurnWithStateRequest{
		BranchID: c.branchID, ExpectedParentID: baseParent, ReplaceTurnID: replaceID, User: c.user, Narrative: narrative, Thinking: thinking,
		RunID: am.RunID, AgentKind: am.AgentKind, AgentCommandID: string(id.CommandID), AgentOperationID: string(id.OperationID), AgentCycle: id.Cycle,
		FinalAssistant: finalAsst, DisplayEvents: withInteractiveNarrativeAnchor(disp), ModelContextMessages: mcm,
		RuleResolution: rr, TurnResult: tr, TerminalOutcome: termOut, StateSchemaProposal: proposal,
	})
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pendingDomainCommit != nil && c.pendingDomainCommit.Hash != intent.Hash {
		return fmt.Errorf("same Agent cycle produced conflicting turn commit payloads")
	}
	c.pendingDomainCommit = &intent
	c.turnProtocol.markCommitted()
	return nil
}

func (c *Conversation) CommitAgentCanonicalOutput(ctx context.Context, message *agents.Message, metadata session.MessageMetadata, checkpoint agentcanonical.CanonicalCheckpoint) (interactive.DomainCommitReceipt, error) {
	return c.commitAgentCanonicalOutput(ctx, message, metadata, checkpoint, outputSettledAssistant, false)
}

func (c *Conversation) commitAgentCanonicalOutput(ctx context.Context, message *agents.Message, metadata session.MessageMetadata, checkpoint agentcanonical.CanonicalCheckpoint, settlement outputSettlementMode, includePlainFinal bool) (interactive.DomainCommitReceipt, error) {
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

func interactiveTurnSubmissionDiagnosticSummary(diags []interactive.TurnSubmissionDiagnostic) string {
	parts := make([]string, 0, len(diags))
	for _, d := range diags {
		parts = append(parts, strings.Join([]string{d.Module, d.Code, d.Path, d.Message}, ":"))
	}
	return strings.Join(parts, "; ")
}

func interactiveTurnResultAlreadyAcceptedReceipt() interactive.TurnSubmissionReceipt {
	return interactive.TurnSubmissionReceipt{
		Ready: true,
		ModuleStatus: interactive.TurnSubmissionModuleStatus{
			StateChanges: interactive.TurnSubmissionModuleAccepted, Choices: interactive.TurnSubmissionModuleAccepted, PlanUpdate: interactive.TurnSubmissionModuleAccepted,
		},
		Diagnostics: []interactive.TurnSubmissionDiagnostic{{
			Module: "submission", Code: "turn_result_already_accepted", Severity: "warning",
			Message: "This turn already has a complete TurnResult; the first accepted modules were retained.",
		}},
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
