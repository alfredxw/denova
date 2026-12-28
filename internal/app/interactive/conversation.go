package interactiveapp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"denova/config"
	"denova/internal/agents"
	agentcontext "denova/internal/agents/context"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/prompts"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	novaskills "denova/internal/agents/skills"
	"denova/internal/book/lore"
	"denova/internal/i18n"
	"denova/internal/interactive"
	interactiveteller "denova/internal/interactive/teller"

	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

type Conversation struct {
	store                       *interactive.Store
	novaDir, workspace          string
	cfg                         *config.Config
	storyID, branchID, user     string
	inputVisibility             agentrun.InputVisibility
	replyTargetChars            int
	cycleStoryConfig            *interactive.StoryMeta
	modelContextAppendMu        sync.Mutex
	turnCheckMu                 sync.Mutex
	mu                          sync.Mutex
	lastTurn                    *interactive.TurnEvent
	lastStateReady              bool
	lastSources                 string
	assistantMetadata           session.MessageMetadata
	displayEvents               []interactive.DisplayEvent
	modelContextMessages        []interactive.ModelContextMessage
	modelContextBatchSequence   int
	ruleResolution              *interactive.RuleResolution
	turnDraft                   interactive.TurnDraft
	turnDraftLoaded             bool
	turnProtocol                interactiveTurnProtocol
	baseParentID                *string
	replaceTurnID               string
	pinParentAtExecution        bool
	agentCycleCommit            func(context.Context, agentrun.Outcome) error
	agentCycleIdentity          agentrun.CycleIdentity
	acceptedPlayerInputID       string
	pendingDomainCommit         *interactive.DomainCommitIntent
	lastDomainReceipt           *interactive.DomainCommitReceipt
	agentCompaction             *agentcompaction.CompactionState
	modelHistoryKey             string
	modelHistory                *interactive.StoryModelHistory
	openingStateSchemaDraft     *interactive.ActorStateSchemaBatchDraft
	openingStateSchemaAudit     interactive.ActorStateSchemaBatchAudit
	requireProtagonistSelection bool
	draftCommit                 func(context.Context, interactive.TurnDraft, *agentschema.ToolResult) error
	preloadedStoryCtx           *interactive.StoryContext
	preloadedTeller             *interactiveteller.Definition
	preloadedRuntime            *interactive.StoryDirector
}

var _ novaskills.ExplicitResolver = (*Conversation)(nil)

func NewConversation(store *interactive.Store, novaDir, workspace, storyID, branchID, user string, replyTargetChars int, cfg *config.Config) *Conversation {
	return &Conversation{store: store, novaDir: novaDir, workspace: workspace, cfg: cfg, storyID: storyID, branchID: branchID, user: user, replyTargetChars: replyTargetChars}
}

func (c *Conversation) withLock(fn func()) *Conversation {
	if c != nil {
		c.mu.Lock()
		fn()
		c.mu.Unlock()
	}
	return c
}

func (c *Conversation) WithAgentCycleCommit(commit func(context.Context, agentrun.Outcome) error) *Conversation {
	return c.withLock(func() { c.agentCycleCommit = commit })
}
func (c *Conversation) WithCycleStoryConfig(meta interactive.StoryMeta) *Conversation {
	return c.withLock(func() { c.cycleStoryConfig = &meta })
}
func (c *Conversation) WithInputVisibility(v agentrun.InputVisibility) *Conversation {
	return c.withLock(func() { c.inputVisibility = v })
}
func (c *Conversation) WithRequiredProtagonistSelection(required bool) *Conversation {
	return c.withLock(func() { c.requireProtagonistSelection = required })
}
func (c *Conversation) WithBaseParentID(parentID string) *Conversation {
	p := strings.TrimSpace(parentID)
	return c.withLock(func() { c.baseParentID = &p })
}
func (c *Conversation) WithRegenerateTarget(turnID string) *Conversation {
	return c.withLock(func() { c.replaceTurnID = strings.TrimSpace(turnID) })
}
func (c *Conversation) WithExecutionParentPinning() *Conversation {
	return c.withLock(func() { c.pinParentAtExecution = true })
}
func (c *Conversation) WithPreloadedCycleContext(storyCtx interactive.StoryContext, tl interactiveteller.Definition, storyRuntime interactive.StoryDirector) *Conversation {
	return c.withLock(func() {
		sc := storyCtx
		tDef := tl
		rt := storyRuntime
		c.preloadedStoryCtx = &sc
		c.preloadedTeller = &tDef
		c.preloadedRuntime = &rt
	})
}

func (c *Conversation) ModelContextBudget() agentcontext.Budget {
	if c == nil {
		return agentcontext.DefaultBudget()
	}
	return agentcontext.ContextBudgetForAgent(c.cfg, config.AgentKindInteractiveStory)
}

func (c *Conversation) ResolveExplicitSkills(ctx context.Context, message string) ([]novaskills.Invocation, error) {
	if c == nil {
		return nil, nil
	}
	c.mu.Lock()
	cfg := c.cfg
	c.mu.Unlock()
	return novaskills.ResolveConfiguredInvocations(ctx, cfg, config.AgentKindInteractiveStory, message)
}

func (c *Conversation) ToolArtifactStore() agents.ToolArtifactBackend {
	if c == nil {
		return nil
	}
	store, err := interactive.NewStoryToolArtifactStore(c.workspace, c.storyID, c.branchID)
	if err != nil {
		return nil
	}
	return store
}

func (c *Conversation) BindAgentCycleIdentity(identity agentrun.CycleIdentity) {
	if c == nil {
		return
	}
	c.modelContextAppendMu.Lock()
	defer c.modelContextAppendMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.agentCycleIdentity != identity {
		c.acceptedPlayerInputID, c.turnDraftLoaded = "", false
		c.turnDraft, c.turnProtocol, c.ruleResolution = interactive.TurnDraft{}, interactiveTurnProtocol{}, nil
	}
	c.agentCycleIdentity = identity
	c.modelContextMessages, c.modelContextBatchSequence = nil, 0
	c.pendingDomainCommit, c.lastDomainReceipt = nil, nil
}

func (c *Conversation) AgentCycleIdentitySnapshot() agentrun.CycleIdentity {
	if c == nil {
		return agentrun.CycleIdentity{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.agentCycleIdentity
}

func (c *Conversation) CommitAgentCycle(ctx context.Context, outcome agentrun.Outcome) error {
	return c.CommitAgentCycleStage(ctx, agentrun.DomainCommitOutput, outcome)
}

func (c *Conversation) PendingAgentCycleCommit(stage agentrun.DomainCommitStage) (agentrun.DomainCommitIntent, bool, error) {
	if c == nil {
		return agentrun.DomainCommitIntent{}, false, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if stage != agentrun.DomainCommitOutput || c.pendingDomainCommit == nil {
		return agentrun.DomainCommitIntent{}, false, nil
	}
	return agentrun.DomainCommitIntent{Identity: c.agentCycleIdentity, Stage: stage, Hash: c.pendingDomainCommit.Hash}, true, nil
}

func (c *Conversation) CommitAgentCycleStage(ctx context.Context, stage agentrun.DomainCommitStage, outcome agentrun.Outcome) error {
	if c == nil || stage != agentrun.DomainCommitOutput {
		return nil
	}
	c.mu.Lock()
	pending, commit := c.pendingDomainCommit, c.agentCycleCommit
	if outcome.Status != agentrun.OutcomeCompleted && outcome.Status != agentrun.OutcomePreempted {
		c.pendingDomainCommit, c.lastDomainReceipt = nil, nil
		c.mu.Unlock()
		if commit != nil {
			return commit(ctx, outcome)
		}
		return nil
	}
	c.mu.Unlock()
	if pending != nil {
		receipt, err := c.store.CommitDomainTurn(c.storyID, *pending)
		if err != nil {
			return err
		}
		c.mu.Lock()
		turn := receipt.Turn
		c.pendingDomainCommit, c.lastDomainReceipt, c.lastTurn, c.lastStateReady = nil, &receipt, &turn, turn.StateStatus == "ready"
		c.turnProtocol.markCommitted()
		c.mu.Unlock()
	}
	if commit != nil {
		return commit(ctx, outcome)
	}
	return nil
}

func (c *Conversation) LastAgentCycleCommitReceipt(stage agentrun.DomainCommitStage) (agentrun.DomainCommitReceipt, bool) {
	if c == nil || stage != agentrun.DomainCommitOutput {
		return agentrun.DomainCommitReceipt{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastDomainReceipt == nil {
		return agentrun.DomainCommitReceipt{}, false
	}
	return agentrun.DomainCommitReceipt{Identity: c.agentCycleIdentity, Stage: stage, Hash: c.lastDomainReceipt.Hash, Revision: c.lastDomainReceipt.Revision}, true
}

func (c *Conversation) regenerateTargetSnapshot() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.replaceTurnID
}

func (c *Conversation) resolveBranchID(branchID string) (string, error) {
	if strings.TrimSpace(branchID) != "" {
		return branchID, nil
	}
	sc, err := c.store.StoryContext(c.storyID, "")
	if err != nil {
		return "", err
	}
	return sc.Snapshot.BranchID, nil
}

func (c *Conversation) storyContextForCycle() (interactive.StoryContext, error) {
	if c == nil || c.store == nil {
		return interactive.StoryContext{}, fmt.Errorf("interactive story does not exist")
	}
	var storyCtx interactive.StoryContext
	var err error
	if target := c.regenerateTargetSnapshot(); target != "" {
		storyCtx, err = c.store.StoryContextAtTurnParent(c.storyID, c.branchID, target)
	} else {
		storyCtx, err = c.store.StoryContext(c.storyID, c.branchID)
	}
	if err != nil {
		return interactive.StoryContext{}, err
	}
	c.mu.Lock()
	cycleConfig := c.cycleStoryConfig
	c.mu.Unlock()
	if cycleConfig != nil {
		s, t := *cycleConfig, &storyCtx.Meta
		t.Title, t.TitleSource, t.Origin, t.StoryTellerID, t.NarrativeStyleOverrides = s.Title, s.TitleSource, s.Origin, s.StoryTellerID, s.NarrativeStyleOverrides
		t.PlanningTemplateID, t.StoryDirectorID, t.PlanningMode, t.ModuleRefs = s.PlanningTemplateID, s.StoryDirectorID, s.PlanningMode, s.ModuleRefs
		t.ReplyTargetChars, t.ChoiceCount, t.Opening, t.ImageSettings, t.CheckSettings = s.ReplyTargetChars, s.ChoiceCount, s.Opening, s.ImageSettings, s.CheckSettings
		t.PresentationSettings = interactive.NormalizeStoryPresentationSettings(s.PresentationSettings)
	}
	return storyCtx, nil
}

func waitingOpeningStateSchema(sc interactive.StoryContext) bool {
	return interactive.StoryStateSchemaPolicyUsesOpeningGameAgent(sc.Meta.StateSchemaPolicy) &&
		sc.Meta.StateSchemaInitialization != nil &&
		sc.Meta.StateSchemaInitialization.Status == interactive.StateSchemaInitializationWaitingOpening &&
		SnapshotTurnCount(sc.Snapshot) == 0
}

func (c *Conversation) WithOpeningStateSchema(storyCtx interactive.StoryContext) *Conversation {
	if c == nil || !waitingOpeningStateSchema(storyCtx) || storyCtx.Meta.ActorStateSchema == nil {
		return c
	}
	trpgIDs := make([]string, 0, len(storyCtx.Meta.ActorStateSchema.TRPGSystem.RuleTemplates))
	for _, r := range storyCtx.Meta.ActorStateSchema.TRPGSystem.RuleTemplates {
		if id := strings.TrimSpace(r.ID); id != "" {
			trpgIDs = append(trpgIDs, id)
		}
	}
	c.withLock(func() {
		c.openingStateSchemaDraft = interactive.NewOpeningActorStateSchemaBatchDraft(storyCtx.Meta.ActorStateSchema.System, storyCtx.Meta.ActorStateSchema.TRPGSystem)
		c.openingStateSchemaAudit = interactive.ActorStateSchemaBatchAudit{OpeningSourceIDs: []string{"opening-draft"}, TRPGSourceIDs: trpgIDs, CurrentState: storyCtx.Snapshot.State}
	})
	slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-agent] enabled opening state schema draft story_id=%s branch_id=%s mode=%s base_revision=%d", c.storyID, storyCtx.Snapshot.BranchID, storyCtx.Meta.StateSchemaPolicy.Mode, storyCtx.Meta.ActorStateSchema.Revision))
	return c
}

func (c *Conversation) refreshOpeningStateSchema(storyCtx interactive.StoryContext) {
	if c == nil || waitingOpeningStateSchema(storyCtx) {
		return
	}
	var had bool
	c.withLock(func() {
		had = c.openingStateSchemaDraft != nil
		c.openingStateSchemaDraft, c.openingStateSchemaAudit = nil, interactive.ActorStateSchemaBatchAudit{}
	})
	if had {
		slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-agent] cleared stale opening state schema draft story_id=%s branch_id=%s turns=%d", c.storyID, storyCtx.Snapshot.BranchID, len(storyCtx.Snapshot.Turns)))
	}
}

func (c *Conversation) SubmitOpeningStateSchemaBatch(ctx context.Context, batch interactive.ActorStateSchemaBatch) (interactive.ActorStateSchemaBatchResult, error) {
	if c == nil {
		return interactive.ActorStateSchemaBatchResult{}, fmt.Errorf("interactive story does not exist")
	}
	if err := ctx.Err(); err != nil {
		return interactive.ActorStateSchemaBatchResult{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.openingStateSchemaDraft == nil {
		return interactive.ActorStateSchemaBatchResult{}, fmt.Errorf("story does not require opening Game Agent state schema initialization")
	}
	res := c.openingStateSchemaDraft.SubmitStructureOnly(batch, c.openingStateSchemaAudit)
	slog.InfoContext(ctx, fmt.Sprintf("[interactive-agent] staged opening state schema story_id=%s branch_id=%s accepted=%d rejected=%d blocked=%d finalized=%t draft_items=%d", c.storyID, c.branchID, len(res.Accepted), len(res.Rejected), len(res.Blocked), res.Finalized, res.DraftAcceptedItems))
	return res, nil
}

func (c *Conversation) effectiveTurnState(storyCtx interactive.StoryContext) (interactive.StoryDirectorActorStateSystem, map[string]any, error) {
	actorState, state := c.StoryRuntimeForMeta(storyCtx.Meta).ActorState, storyCtx.Snapshot.State
	if storyCtx.Meta.ActorStateSchema != nil {
		actorState = storyCtx.Meta.ActorStateSchema.System
	}
	c.mu.Lock()
	proposal, hasProposal := c.openingStateSchemaDraft.FinalProposal()
	draftRequired := c.openingStateSchemaDraft != nil
	c.mu.Unlock()
	if draftRequired && !hasProposal {
		return interactive.StoryDirectorActorStateSystem{}, nil, fmt.Errorf("call initialize_story_state_schema and finalize before submitting the opening turn")
	}
	if hasProposal {
		if storyCtx.Meta.ActorStateSchema == nil {
			return interactive.StoryDirectorActorStateSystem{}, nil, fmt.Errorf("story is missing its base opening state schema")
		}
		target, _, err := interactive.ApplyActorStateSchemaAdaptation(storyCtx.Meta.ActorStateSchema.System, storyCtx.Meta.ActorStateSchema.TRPGSystem, proposal.Adaptation)
		if err != nil {
			return interactive.StoryDirectorActorStateSystem{}, nil, err
		}
		initState, err := interactive.BuildActorStateInitialSnapshot(target, storyCtx.Meta.InitialTraitRolls)
		return target, initState, err
	}
	if interactive.StoryStateSchemaPolicyUsesOpeningGameAgent(storyCtx.Meta.StateSchemaPolicy) {
		if rawActors, _ := state["actors"].(map[string]any); len(rawActors) == 0 {
			var err error
			if state, err = interactive.BuildActorStateInitialSnapshot(actorState, storyCtx.Meta.InitialTraitRolls); err != nil {
				return interactive.StoryDirectorActorStateSystem{}, nil, err
			}
		}
	}
	return actorState, state, nil
}

type interactiveModelContextCommitState struct {
	storyContext  interactive.StoryContext
	baseParentID  *string
	sourceSummary string
}

func (c *Conversation) AssembleModelContext(ctx context.Context, _ string, input agentcontext.ModelContextInput) (agentcontext.ModelContextResult, error) {
	if c == nil || c.store == nil {
		return agentcontext.ModelContextResult{}, fmt.Errorf("interactive story does not exist")
	}
	if err := ctx.Err(); err != nil {
		return agentcontext.ModelContextResult{}, err
	}
	var storyCtx interactive.StoryContext
	var preloadedTeller *interactiveteller.Definition
	var preloadedRuntime *interactive.StoryDirector
	c.mu.Lock()
	if c.preloadedStoryCtx != nil {
		storyCtx = *c.preloadedStoryCtx
		c.preloadedStoryCtx = nil
	}
	preloadedTeller = c.preloadedTeller
	preloadedRuntime = c.preloadedRuntime
	pinParent := c.pinParentAtExecution
	c.mu.Unlock()
	if storyCtx.Meta.StoryID == "" {
		var err error
		storyCtx, err = c.storyContextForCycle()
		if err != nil {
			return agentcontext.ModelContextResult{}, err
		}
	}
	branch, ok := storyCtx.Meta.Branches[storyCtx.Snapshot.BranchID]
	if !ok {
		return agentcontext.ModelContextResult{}, fmt.Errorf("interactive story branch metadata missing: %s", storyCtx.Snapshot.BranchID)
	}
	var baseParentID *string
	if pinParent && c.regenerateTargetSnapshot() == "" {
		p := strings.TrimSpace(branch.Head)
		baseParentID = &p
	}
	var teller interactiveteller.Definition
	if preloadedTeller != nil {
		teller = *preloadedTeller
	} else {
		teller = LoadStoryTeller(c.novaDir, storyCtx.Meta)
	}
	var runtime interactive.StoryDirector
	if preloadedRuntime != nil {
		runtime = *preloadedRuntime
	} else {
		runtime = c.StoryRuntimeForMeta(storyCtx.Meta)
	}
	director := storyDirectorForSnapshot(runtime, storyCtx.Meta.ActorStateSchema)
	tellerTurnPrompt := teller.PromptForTargets("turn_context")
	modelHistory, activeCompaction, err := c.modelHistoryForCycle(storyCtx)
	if err != nil {
		return agentcontext.ModelContextResult{}, err
	}
	checkpointSummary := ""
	if activeCompaction != nil {
		checkpointSummary = strings.TrimSpace(activeCompaction.Summary)
	}
	var activeBranchPlan *interactive.BranchPlan
	branchPlan := ""
	if storyCtx.Meta.PlanningMode == interactive.StoryPlanningModeEnabled && storyCtx.Snapshot.BranchPlan != nil {
		activeBranchPlan, branchPlan = storyCtx.Snapshot.BranchPlan, storyCtx.Snapshot.BranchPlan.Markdown
	}
	loreRuntime, err := buildInteractiveStoryLoreContext(c.workspace, activeBranchPlan, input.UserMessage)
	if err != nil {
		return agentcontext.ModelContextResult{}, err
	}
	loreStore := lore.NewStore(c.workspace)
	residentLore, err := loreStore.ProgressiveContextMarkdown()
	if err != nil {
		return agentcontext.ModelContextResult{}, fmt.Errorf("read resident lore: %w", err)
	}
	if len(residentLore) > interactiveResidentLoreMessageMaxBytes {
		return agentcontext.ModelContextResult{}, fmt.Errorf("resident lore context too large: %d > %d bytes", len(residentLore), interactiveResidentLoreMessageMaxBytes)
	}
	loreRev, err := loreStore.Revision()
	if err != nil {
		return agentcontext.ModelContextResult{}, fmt.Errorf("read lore revision: %w", err)
	}
	ruleSummary := interactive.StoryRuleSummary(director, StoryRuntimeContextMaxBytes)
	actorStateRuntime := interactive.ActorStateRuntimeContext(director.ActorState, storyCtx.Snapshot.State, storyCtx.Meta.ChoiceCount)
	runtimeContext := prompts.InteractiveStoryRuntimeContext(prompts.InteractiveStoryPromptInput{
		Title: storyCtx.Meta.Title, Origin: storyCtx.Meta.Origin, StoryTellerID: storyCtx.Meta.StoryTellerID,
		BranchID: storyCtx.Snapshot.BranchID, ReplyTargetChars: c.replyTargetChars, ChoiceCount: storyCtx.Meta.ChoiceCount,
		BranchPlan: branchPlan, PlanningEnabled: storyCtx.Meta.PlanningMode == interactive.StoryPlanningModeEnabled,
		RuleChecksEnabled: !director.ModuleRefs.RuleSystemDisabled && len(director.TRPGSystem.RuleTemplates) > 0,
		StoryRuleCatalog:  ruleSummary, ActorState: actorStateRuntime,
		StateSchemaInitialization: interactive.OpeningGameStateSchemaInstruction(storyCtx.Meta), LoreContext: loreRuntime,
	})
	modelProj, err := BuildModelContextProjection(modelHistory, activeCompaction, storyCtx.Snapshot, c.ToolResultContextPolicy(), c.AgentCycleIdentitySnapshot())
	if err != nil {
		return agentcontext.ModelContextResult{}, err
	}
	fragments := append([]agentcontext.Fragment(nil), input.Fragments...)
	addFrag := func(f agentcontext.Fragment) {
		if strings.TrimSpace(f.Content) != "" {
			fragments = append(fragments, f)
		}
	}
	addFrag(agentcontext.Fragment{
		ID: "interactive_story_protagonist", Source: "story.protagonist", Title: "Story Protagonist Profile",
		Purpose: "provide the immutable story-owned protagonist identity and backstory", Content: interactive.StoryProtagonistContext(storyCtx.Meta.Protagonist),
		Placement: agentcontext.PlacementLeadingMessage, Limit: StoryRuntimeContextMaxBytes, Included: true,
		Stability: agentschema.ContextStablePrefix, Note: "source=StoryMeta.protagonist; lifecycle=immutable after first turn; actor_id=protagonist",
	})
	addFrag(agentcontext.Fragment{
		ID: "interactive_resident_lore", Source: "interactive.resident_lore", Title: "Lore Index",
		Purpose: "provide the Markdown lore guide, always-loaded settings and discovery entries", Content: residentLore,
		Placement: agentcontext.PlacementLeadingMessage, Limit: interactiveResidentLoreMessageMaxBytes, Included: true,
		Stability: agentschema.ContextStablePrefix, Note: "source=setting/lore/items.json index guide and enabled items; lifecycle=replaceable stable prefix; revision=" + strings.TrimSpace(loreRev),
	})
	if strings.TrimSpace(tellerTurnPrompt) != "" {
		addFrag(agentcontext.Fragment{
			ID: "interactive_turn_rules", Source: "interactive.turn_rules", Title: "Storyteller Rules for This Turn",
			Purpose: "apply the selected storyteller rules to this game turn",
			Content: prompts.InteractiveStoryTurnContextRule(tellerTurnPrompt), Placement: agentcontext.PlacementFinalUserPrefix, Limit: StoryRuntimeContextMaxBytes, Included: true,
		})
	}
	locale := ""
	if c.cfg != nil {
		locale = c.cfg.Language
	}
	if strings.TrimSpace(runtimeContext) != "" {
		limit := StoryRuntimeContextMaxBytes
		if input.Budget.MaxFragmentBytes > 0 {
			limit = min(limit, input.Budget.MaxFragmentBytes)
		}
		if len(runtimeContext) > limit {
			slog.ErrorContext(ctx, "[interactive-agent] runtime context exceeds complete state contract budget", "story_id", c.storyID, "branch_id", c.branchID, "bytes", len(runtimeContext), "actor_state_bytes", len(actorStateRuntime), "limit_bytes", limit)
			return agentcontext.ModelContextResult{}, fmt.Errorf("%s", i18n.New(locale).T("interactive.contextTooLarge", "bytes", len(runtimeContext), "limit", limit))
		}
		addFrag(agentcontext.Fragment{
			ID: "interactive_runtime", Source: "interactive.runtime", Title: "Interactive Runtime Context for This Turn",
			Purpose: "provide bounded story state, branch plan, active lore, actor state, and turn policy",
			Content: runtimeContext, Placement: agentcontext.PlacementFinalUserPrefix, Limit: StoryRuntimeContextMaxBytes, Included: true,
		})
	}
	presFrag := agentcontext.Fragment{
		ID: "interactive_presentation", Source: "StageSelection", Title: "Turn Presentation", Purpose: "explain host-owned media selection",
		Content:   "Stage media are selected automatically from the completed prose after submission. Do not select stage media.",
		Placement: agentcontext.PlacementFinalUserPrefix, Limit: presentationContextMaxBytes, Included: true,
	}
	if !c.PresentationSelectedByHost() {
		presFrag = buildPresentationContext(c.workspace, storyCtx.Meta.PresentationSettings, snapshotPresentation(storyCtx.Snapshot, storyCtx.Meta.PresentationSettings), activeBranchPlan, input.UserMessage)
	}
	fragments = append(fragments, presFrag)
	history := append(modelProj.Messages, agentschema.UserMessageWithAttachments(prompts.InteractiveStoryTurnInstruction(input.UserMessage, "", ""), input.Attachments))
	assembled, err := agentcontext.NewAssembler(input.Budget).Assemble(ctx, agentcontext.AssembleRequest{Messages: history, Fragments: fragments})
	if err != nil {
		return agentcontext.ModelContextResult{}, err
	}
	history = assembled.Messages
	sources := make([]agentcontext.Source, 0, len(assembled.Fragments)+8)
	for _, f := range assembled.Fragments {
		if f.Source == "interactive.resident_lore" && f.Truncated {
			slog.ErrorContext(ctx, "[lore] game index context exceeds injection budget", "bytes", len(residentLore), "limit", f.Limit)
			return agentcontext.ModelContextResult{}, fmt.Errorf("%s", i18n.New(locale).T("lore.index.contextTooLarge", "limit", f.Limit))
		}
		sources = append(sources, agentcontext.Source{Source: f.Source, Title: f.Title, Purpose: f.Purpose, Content: f.Content, Placement: f.Placement, Limit: f.Limit, Included: f.Included, Truncated: f.Truncated, Note: f.Note})
	}
	sources = append(sources,
		agentcontext.Source{Source: "InteractiveStory", Title: "Story Title", Content: storyCtx.Meta.Title, Placement: agentcontext.PlacementAuditOnly, Note: "metadata_only"},
		agentcontext.Source{Source: "InteractiveStory", Title: "Opening", Content: storyCtx.Meta.Origin, Placement: agentcontext.PlacementAuditOnly, Note: "metadata_only"},
	)
	for _, slot := range teller.Slots {
		if slot.Enabled && slot.Target == "turn_context" && strings.TrimSpace(slot.Content) != "" {
			sources = append(sources, agentcontext.Source{Source: "StorytellerRule", Title: fmt.Sprintf("%s (%s)", slot.Name, slot.Target), Content: slot.Content, Placement: agentcontext.PlacementAuditOnly, Included: true, Note: "teller=" + teller.ID})
		}
	}
	if strings.TrimSpace(ruleSummary) != "" {
		sources = append(sources, agentcontext.Source{Source: "StoryRuleSystem", Title: "Story Rule Catalog", Content: ruleSummary, Placement: agentcontext.PlacementAuditOnly, Included: true, Limit: StoryRuntimeContextMaxBytes})
	}
	sourceSummary := agentcontext.SourceSummary(sources, agentcontext.DefaultPreviewChars)
	slog.InfoContext(ctx, fmt.Sprintf(
		"[interactive-agent] context composition story_id=%s branch_id=%s story_title=%s origin=%s teller_id=%s planning_template_id=%s teller_turn_context=%s history_checkpoint=%s branch_plan=%s turns=%d model_turns=%d pending_inputs=%d history=%s turn_instruction=%s sources=%s",
		c.storyID, storyCtx.Snapshot.BranchID, PartSummary(storyCtx.Meta.Title), PartSummary(storyCtx.Meta.Origin),
		storyCtx.Meta.StoryTellerID, storyCtx.Meta.PlanningTemplateID, PartSummary(tellerTurnPrompt),
		PartSummary(checkpointSummary), PartSummary(branchPlan), modelHistory.TotalTurns, len(modelHistory.Turns),
		len(modelProj.PendingInputMessages), interactiveMessageListSummary(history), PartSummary(history[len(history)-1].Content), sourceSummary,
	))
	return agentcontext.ModelContextResult{
		Messages: history, Context: assembled,
		CommitState: interactiveModelContextCommitState{storyContext: storyCtx, baseParentID: baseParentID, sourceSummary: sourceSummary},
	}, nil
}

func interruptedPlayerInputModelMessage(input interactive.PlayerInputAcceptedEvent) string {
	return "[Accepted player input from an interrupted turn]\nNo narrative was produced for this input. Treat it as player intent, not as a completed Turn.\n\n" + strings.TrimSpace(input.Text)
}

func (c *Conversation) CommitModelInput(ctx context.Context, _ string, assembled agentcontext.ModelContextResult) error {
	if c == nil {
		return fmt.Errorf("interactive story does not exist")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	st, ok := assembled.CommitState.(interactiveModelContextCommitState)
	if !ok {
		return fmt.Errorf("interactive model context missing commit state")
	}
	if st.baseParentID != nil {
		c.WithBaseParentID(*st.baseParentID)
	}
	c.refreshOpeningStateSchema(st.storyContext)
	c.withLock(func() { c.lastSources = st.sourceSummary })
	return nil
}

func (c *Conversation) MaterializeAgentCanonicalInput(ctx context.Context, message string, attachments []agentschema.Attachment, checkpoint agentcanonical.CanonicalCheckpoint) (interactive.PlayerInputReceipt, error) {
	if c == nil || c.store == nil {
		return interactive.PlayerInputReceipt{}, fmt.Errorf("interactive story does not exist")
	}
	if err := ctx.Err(); err != nil {
		return interactive.PlayerInputReceipt{}, err
	}
	id := c.AgentCycleIdentitySnapshot()
	if !agentrun.ValidCycleIdentity(id) {
		return interactive.PlayerInputReceipt{}, fmt.Errorf("canonical game input requires an exact Agent cycle identity")
	}
	intent, err := interactive.NewPlayerInputIntent(interactive.DomainCommitIdentity{CommandID: string(id.CommandID), OperationID: string(id.OperationID), Cycle: id.Cycle}, c.branchID, message)
	if err != nil {
		return interactive.PlayerInputReceipt{}, err
	}
	if intent, err = intent.WithAttachments(attachments); err != nil {
		return interactive.PlayerInputReceipt{}, err
	}
	c.mu.Lock()
	vis := c.inputVisibility
	c.mu.Unlock()
	if vis == agentrun.InputModelOnly {
		if intent, err = intent.WithContextOnly(); err != nil {
			return interactive.PlayerInputReceipt{}, err
		}
	}
	intent.Checkpoint = checkpoint
	receipt, err := c.store.CommitPlayerInput(c.storyID, intent)
	if err != nil {
		return interactive.PlayerInputReceipt{}, err
	}
	c.withLock(func() { c.acceptedPlayerInputID = receipt.Event.ID })
	return receipt, nil
}

func (c *Conversation) ContextSourceSummary() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastSources
}

func (c *Conversation) RunTraceMetadata() agentrun.TraceMetadata {
	if c == nil {
		return agentrun.TraceMetadata{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	m := agentrun.TraceMetadata{StoryID: c.storyID, BranchID: c.branchID}
	if c.lastTurn != nil {
		m.BranchID, m.TurnID = c.lastTurn.BranchID, c.lastTurn.ID
	}
	return m
}

func (c *Conversation) BindAgentCompaction(state *agentcompaction.CompactionState) error {
	if c == nil {
		return errors.New("interactive Conversation is unavailable")
	}
	var cp *agentcompaction.CompactionState
	if state != nil {
		v := *state
		cp = &v
	}
	c.withLock(func() { c.agentCompaction = cp })
	return nil
}

func ProjectAgentCompaction(state *agentrun.AgentCompactionState, _, branchID string) (*interactive.ContextCompactionProjection, error) {
	if state == nil {
		return nil, nil
	}
	return &interactive.ContextCompactionProjection{
		ID: state.ID, BranchID: branchID,
		CompactionCheckpoint: agentcontext.CompactionCheckpoint{Revision: state.Revision, Summary: state.Summary, SourceMessageCount: state.SourceMessageCount, TokensAfter: state.TokensAfter},
	}, nil
}

func (c *Conversation) boundAgentCompaction() *agentcompaction.CompactionState {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.agentCompaction == nil {
		return nil
	}
	v := *c.agentCompaction
	return &v
}

func (c *Conversation) AgentCompactionProjection(snap interactive.Snapshot) *interactive.ContextCompactionProjection {
	st := c.boundAgentCompaction()
	if st == nil {
		return nil
	}
	return &interactive.ContextCompactionProjection{
		ID: st.ID, BranchID: snap.BranchID,
		CompactionCheckpoint: agentcontext.CompactionCheckpoint{Revision: st.Revision, Summary: st.Summary, SourceMessageCount: st.SourceMessageCount, TokensAfter: st.TokensAfter},
	}
}

func RecentConversationSeed(store *interactive.Store, runtimeCfg *config.Config, excludeStoryID string) (conversationconfig.Config, error) {
	if store != nil {
		recent, ok, err := store.RecentRuntimeConfig(excludeStoryID)
		if err != nil {
			return conversationconfig.Config{}, err
		}
		if ok {
			defaults, err := conversationconfig.DefaultWithCustomAgent(runtimeCfg, config.AgentKindInteractiveStory, recent.CustomAgentID)
			if err == nil {
				native := conversationconfig.LegacyDefault(runtimeCfg, config.AgentKindInteractiveStory)
				recent.Runtime, recent.ProfileID, recent.ThinkingLevel = defaults.Runtime, native.ProfileID, native.ThinkingLevel
				err = conversationconfig.Validate(runtimeCfg, recent, config.AgentKindInteractiveStory)
			}
			if err == nil {
				return recent, nil
			}
			slog.ErrorContext(context.Background(), fmt.Sprintf("[conversation-config] recent Game selection is no longer usable profile_id=%s error=%v; using Settings default", recent.ProfileID, err))
		}
	}
	seed := conversationconfig.Default(runtimeCfg, config.AgentKindInteractiveStory)
	return seed, conversationconfig.ValidateShape(seed, config.AgentKindInteractiveStory)
}

func EnsureConversationConfig(store *interactive.Store, runtimeCfg *config.Config, storyID, branchID string) (conversationconfig.Snapshot, error) {
	if store == nil {
		return conversationconfig.Snapshot{}, errors.New("interactive conversation store is unavailable")
	}
	snap, ok, err := store.BranchRuntimeConfig(storyID, branchID)
	if err != nil || ok {
		return snap, err
	}
	seed := conversationconfig.Default(runtimeCfg, config.AgentKindInteractiveStory)
	if err := conversationconfig.ValidateShape(seed, config.AgentKindInteractiveStory); err != nil {
		return conversationconfig.Snapshot{}, err
	}
	return store.EnsureBranchRuntimeConfig(storyID, branchID, seed)
}

func ApplyConversationConfig(store *interactive.Store, runtimeCfg *config.Config, storyID, branchID string) (conversationconfig.Snapshot, error) {
	snap, err := EnsureConversationConfig(store, runtimeCfg, storyID, branchID)
	if err != nil {
		return conversationconfig.Snapshot{}, err
	}
	if err := conversationconfig.Apply(runtimeCfg, snap.Config); err != nil {
		return conversationconfig.Snapshot{}, fmt.Errorf("apply interactive conversation runtime config: %w", err)
	}
	runtimeCfg.AgentPluginScope = config.AgentPluginScope{StoryID: storyID, BranchID: branchID}
	return snap, nil
}
