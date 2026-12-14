// Package chat implements transport-independent request/context projection,
// model middlewares, context diagnostics, and display transcript projection.
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	agentattachment "denova/internal/agents/attachment"
	agentcontext "denova/internal/agents/context"
	"denova/internal/agents/prompts"
	agentreview "denova/internal/agents/review"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	novaskills "denova/internal/agents/skills"
	"denova/internal/book"
	"denova/internal/book/lore"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

// ReferenceFileByteLimit bounds one caller-selected workspace reference in the
// model-visible turn context and its durable command metadata.
const ReferenceFileByteLimit = 256 * 1024

var ErrInterruptionNotPending = errors.New("requested interruption is no longer pending")

// Conversation is the stable orchestration boundary used by chat and execution.
type Conversation interface {
	agentcontext.ModelContextAssembler
	AppendAssistant(content string) error
	MarkInterrupted(userMessage, assistantContent, reason string) error
	PendingInterruption() *session.Interruption
	ResolveInterruption(id string) error
}

// ToolArtifactStoreProvider lets the public lifecycle bind Denova's scoped store as Definition.Artifacts.
type ToolArtifactStoreProvider interface {
	ToolArtifactStore() agenttool.ToolArtifactBackend
}

// ChatRequest holds transport-independent parameters for one chat turn.
type ChatRequest struct {
	CommandID              string                   `json:"command_id"`
	Message                string                   `json:"message"`
	ResumeInterruptionID   string                   `json:"resume_interruption_id,omitempty"`
	DisplayMessage         string                   `json:"display_message,omitempty"`
	AttachmentUploads      []agentattachment.Upload `json:"attachments,omitempty"`
	AttachmentIDs          []string                 `json:"attachment_ids,omitempty"`
	References             []string                 `json:"references"`
	LoreReferences         []string                 `json:"lore_references"`
	StyleScenes            []string                 `json:"style_scenes"`
	Selections             []TextSelectionRef       `json:"selections"`
	PageContext            *PageContext             `json:"page_context,omitempty"`
	PageInstructions       string                   `json:"-"`
	IDEContext             prompts.IDEContextRef    `json:"ide_context,omitempty"`
	CommentIDs             []string                 `json:"comment_ids,omitempty"`
	PlanMode               bool                     `json:"plan_mode"`
	WritingSkill           string                   `json:"writing_skill"`
	ImagePresetID          string                   `json:"image_preset_id"`
	TellerID               string                   `json:"teller_id"`
	Locale                 string                   `json:"-"`
	InputVisibility        agentrun.InputVisibility `json:"-"`
	AttachedFiles          []agentschema.Attachment `json:"-"`
	StyleRules             []prompts.StyleRule      `json:"-"`
	ImagePreset            ImagePresetContext       `json:"-"`
	ResolvedReviewFeedback agentreview.Context      `json:"-"`
	callerInput            *CallerInput
}

// CallerInput is the immutable, caller-controlled command identity used by durable execution.
type CallerInput struct {
	CommandID            string                `json:"command_id"`
	Message              string                `json:"message"`
	ResumeInterruptionID string                `json:"resume_interruption_id,omitempty"`
	DisplayMessage       string                `json:"display_message,omitempty"`
	AttachmentIDs        []string              `json:"attachment_ids,omitempty"`
	References           []string              `json:"references,omitempty"`
	LoreReferences       []string              `json:"lore_references,omitempty"`
	StyleScenes          []string              `json:"style_scenes,omitempty"`
	Selections           []TextSelectionRef    `json:"selections,omitempty"`
	PageContext          *PageContext          `json:"page_context,omitempty"`
	IDEContext           prompts.IDEContextRef `json:"ide_context,omitempty"`
	CommentIDs           []string              `json:"comment_ids,omitempty"`
	PlanMode             bool                  `json:"plan_mode"`
	WritingSkill         string                `json:"writing_skill,omitempty"`
	ImagePresetID        string                `json:"image_preset_id,omitempty"`
	TellerID             string                `json:"teller_id,omitempty"`
	Locale               string                `json:"locale,omitempty"`
}

// CaptureChatRequestCallerInput freezes a deep copy of caller-controlled request fields once.
func CaptureChatRequestCallerInput(req ChatRequest) ChatRequest {
	if req.callerInput != nil {
		return req
	}
	req.callerInput = &CallerInput{
		CommandID: req.CommandID, Message: req.Message, DisplayMessage: req.DisplayMessage,
		ResumeInterruptionID: req.ResumeInterruptionID, AttachmentIDs: append([]string(nil), req.AttachmentIDs...),
		References: append([]string(nil), req.References...), LoreReferences: append([]string(nil), req.LoreReferences...),
		StyleScenes: append([]string(nil), req.StyleScenes...), Selections: append([]TextSelectionRef(nil), req.Selections...),
		PageContext: clonePageContext(req.PageContext),
		IDEContext:  prompts.IDEContextRef{CurrentFile: req.IDEContext.CurrentFile, OpenFiles: append([]string(nil), req.IDEContext.OpenFiles...)},
		CommentIDs:  append([]string(nil), req.CommentIDs...), PlanMode: req.PlanMode,
		WritingSkill: req.WritingSkill, ImagePresetID: req.ImagePresetID, TellerID: req.TellerID, Locale: req.Locale,
	}
	return req
}

// CallerView returns the immutable caller-controlled identity for req.
func CallerView(req ChatRequest) CallerInput {
	if req.callerInput != nil {
		return *req.callerInput
	}
	return *CaptureChatRequestCallerInput(req).callerInput
}

// Request restores editable caller input without carrying a previous admission identity.
func (input CallerInput) Request() ChatRequest {
	return ChatRequest{
		CommandID: input.CommandID, Message: input.Message, DisplayMessage: input.DisplayMessage,
		ResumeInterruptionID: input.ResumeInterruptionID, AttachmentIDs: append([]string(nil), input.AttachmentIDs...),
		References: append([]string(nil), input.References...), LoreReferences: append([]string(nil), input.LoreReferences...),
		StyleScenes: append([]string(nil), input.StyleScenes...), Selections: append([]TextSelectionRef(nil), input.Selections...),
		PageContext: clonePageContext(input.PageContext),
		IDEContext:  prompts.IDEContextRef{CurrentFile: input.IDEContext.CurrentFile, OpenFiles: append([]string(nil), input.IDEContext.OpenFiles...)},
		CommentIDs:  append([]string(nil), input.CommentIDs...), PlanMode: input.PlanMode,
		WritingSkill: input.WritingSkill, ImagePresetID: input.ImagePresetID, TellerID: input.TellerID, Locale: input.Locale,
	}
}

// ImagePresetContext is a bounded visual style preset for image generation only.
type ImagePresetContext struct {
	ID                string
	Name              string
	AgentSystemPrompt string
	ToolRequestPrompt string
}

// TextSelectionRef describes a user-selected excerpt from an editor file.
type TextSelectionRef struct {
	FileName  string `json:"file_name"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Content   string `json:"content"`
}

// PageContext is a user-visible page snapshot captured with the submitted turn.
type PageContext struct {
	PluginID string          `json:"plugin_id"`
	PageID   string          `json:"page_id"`
	Data     json.RawMessage `json:"data"`
}

func clonePageContext(value *PageContext) *PageContext {
	if value == nil {
		return nil
	}
	cp := *value
	cp.Data = append(json.RawMessage(nil), value.Data...)
	return &cp
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

// --- User References ---

func UserMessageReferences(req ChatRequest) []agentcontext.UserReference {
	return UserMessageReferencesForRequest(req)
}

func UserMessageReferencesForRequest(req ChatRequest) []agentcontext.UserReference {
	result := make([]agentcontext.UserReference, 0, len(req.References)+len(req.LoreReferences)+len(req.StyleScenes)+len(req.Selections)+req.ResolvedReviewFeedback.CommentCount())
	for _, path := range req.References {
		if label := strings.TrimSpace(path); label != "" {
			result = append(result, agentcontext.UserReference{Kind: "file", Label: label})
		}
	}
	for _, id := range req.LoreReferences {
		if label := strings.TrimSpace(id); label != "" {
			result = append(result, agentcontext.UserReference{Kind: "lore", ID: label, Label: label})
		}
	}
	for _, scene := range req.StyleScenes {
		if label := strings.TrimSpace(scene); label != "" {
			result = append(result, agentcontext.UserReference{Kind: "style", Label: label})
		}
	}
	for _, sel := range req.Selections {
		result = append(result, agentcontext.UserReference{
			Kind: "selection", Label: firstNonEmpty(sel.FileName, "selection"),
			Detail: sel.Content, StartLine: sel.StartLine, EndLine: sel.EndLine,
		})
	}
	for _, comment := range req.ResolvedReviewFeedback {
		label := firstNonEmpty(comment.Target.Path, comment.Target.Name, comment.Target.LoreID, comment.ID)
		if label != "" {
			result = append(result, agentcontext.UserReference{Kind: "review_comment", ID: strings.TrimSpace(comment.ID), Label: label, Detail: comment.Body})
		}
	}
	return result
}

// --- Interruptions ---

func markInterruptionIfNeeded(conversation Conversation, userMessage, assistantContent, reason string) {
	if conversation == nil {
		return
	}
	if err := conversation.MarkInterrupted(userMessage, assistantContent, reason); err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-run] mark interruption failed err=%v", err))
	}
}

// ResolveRequestedInterruption returns the exact checkpoint requested by the caller.
func ResolveRequestedInterruption(request ChatRequest, pending *session.Interruption) (*session.Interruption, error) {
	if id := strings.TrimSpace(request.ResumeInterruptionID); id != "" {
		if pending == nil || strings.TrimSpace(pending.ID) != id || pending.Status != session.InterruptionPending {
			return nil, fmt.Errorf("%w: interruption_id=%q", ErrInterruptionNotPending, id)
		}
		return pending, nil
	}
	if shouldResumeInterruptedRequest(request.Message) {
		return pending, nil
	}
	return nil, nil
}

func requestResumesInterruption(request ChatRequest) bool {
	return strings.TrimSpace(request.ResumeInterruptionID) != "" || shouldResumeInterruptedRequest(request.Message)
}

func shouldResumeInterruptedRequest(message string) bool {
	trimmed := strings.TrimSpace(message)
	if trimmed == "" {
		return false
	}
	switch trimmed {
	case "继续", "继续。", "继续！", "继续写", "继续生成", "继续完成", "接着来", "接着写", "续上", "继续刚才":
		return true
	}
	lower := strings.ToLower(strings.TrimRight(trimmed, ".!"))
	return lower == "continue" || lower == "resume" || lower == "keep going" || lower == "continue writing" || lower == "continue generation" ||
		strings.HasPrefix(trimmed, "继续刚才") || strings.HasPrefix(trimmed, "继续之前") || strings.HasPrefix(trimmed, "从中断的地方继续")
}

func buildInterruptedResumeMessage(current string, interrupted *session.Interruption) string {
	if interrupted == nil {
		return current
	}
	return prompts.ResumeFromInterruption(current, prompts.InterruptedResume{
		UserMessage: interrupted.UserMessage, AssistantContent: interrupted.AssistantContent, Reason: interrupted.Reason,
	})
}

// --- Turn Context Preparation & Projection ---

type turnRuntimeEnvironment struct {
	CapturedAt time.Time
	Workspace  string
}

type turnContextPreparationInput struct {
	Conversation        Conversation
	Request             ChatRequest
	PendingInterruption *session.Interruption
	BookService         *book.Service
	Environment         turnRuntimeEnvironment
}

type turnContextProjectionInput struct {
	Request             ChatRequest
	PendingInterruption *session.Interruption
	BookService         *book.Service
	Budget              agentcontext.Budget
	Environment         turnRuntimeEnvironment
	ExplicitSkills      []novaskills.Invocation
}

type turnInputProjection struct {
	OriginalMessage    string
	Fragments          []agentcontext.Fragment
	ResumeInterruption *session.Interruption
}

// AgentContextPreparation is the pure turn context assembly consumed by ContextSource and CanonicalAdapter.
type AgentContextPreparation struct {
	OriginalMessage    string
	ResumeInterruption *session.Interruption
	ExplicitSkills     []novaskills.Invocation
	ModelContext       agentcontext.ModelContextResult
}

func newTurnRuntimeEnvironment(workspace string) turnRuntimeEnvironment {
	return turnRuntimeEnvironment{CapturedAt: time.Now(), Workspace: strings.TrimSpace(workspace)}
}

// PrepareAgentContext prepares turn context purely without mutating durable conversation state.
func PrepareAgentContext(
	ctx context.Context,
	conversation Conversation,
	request ChatRequest,
	bookService *book.Service,
	workspace string,
	startedAt time.Time,
) (AgentContextPreparation, error) {
	return prepareTurnContext(ctx, turnContextPreparationInput{
		Conversation: conversation, Request: request, BookService: bookService,
		Environment: turnRuntimeEnvironment{CapturedAt: startedAt, Workspace: strings.TrimSpace(workspace)},
	})
}

func prepareTurnContext(ctx context.Context, input turnContextPreparationInput) (AgentContextPreparation, error) {
	if input.Conversation == nil {
		return AgentContextPreparation{}, fmt.Errorf("conversation is required")
	}
	pending := input.PendingInterruption
	if pending == nil && requestResumesInterruption(input.Request) {
		pending = input.Conversation.PendingInterruption()
	}
	var err error
	if pending, err = ResolveRequestedInterruption(input.Request, pending); err != nil {
		return AgentContextPreparation{}, err
	}
	var explicitSkills []novaskills.Invocation
	if resolver, ok := input.Conversation.(novaskills.ExplicitResolver); ok {
		if explicitSkills, err = resolver.ResolveExplicitSkills(ctx, input.Request.Message); err != nil {
			return AgentContextPreparation{}, fmt.Errorf("resolve explicit skills: %w", err)
		}
	}
	budget := agentcontext.ModelContextBudgetFor(input.Conversation)
	projection := projectTurnInput(turnContextProjectionInput{
		Request: input.Request, PendingInterruption: pending, BookService: input.BookService,
		Budget: budget, Environment: input.Environment, ExplicitSkills: explicitSkills,
	})
	assembled, err := agentcontext.AssembleModelContext(ctx, input.Conversation, projection.OriginalMessage, agentcontext.ModelContextInput{
		UserMessage: input.Request.Message, Attachments: append([]agentschema.Attachment(nil), input.Request.AttachedFiles...),
		UserReferences: UserMessageReferencesForRequest(input.Request), Fragments: projection.Fragments, Budget: budget,
	})
	if err != nil {
		return AgentContextPreparation{}, err
	}
	if err := validateExplicitSkillProjection(assembled.Context, explicitSkills); err != nil {
		return AgentContextPreparation{}, err
	}
	return AgentContextPreparation{
		OriginalMessage: projection.OriginalMessage, ResumeInterruption: projection.ResumeInterruption,
		ExplicitSkills: append([]novaskills.Invocation(nil), explicitSkills...), ModelContext: assembled,
	}, nil
}

func projectTurnInput(input turnContextProjectionInput) turnInputProjection {
	resume := input.PendingInterruption
	if !requestResumesInterruption(input.Request) {
		resume = nil
	}
	input.PendingInterruption = resume
	return turnInputProjection{OriginalMessage: input.Request.Message, Fragments: projectTurnContextFragments(input), ResumeInterruption: resume}
}

func projectTurnContextFragments(input turnContextProjectionInput) []agentcontext.Fragment {
	req := input.Request
	fragments := make([]agentcontext.Fragment, 0, 5+len(req.References)+len(req.LoreReferences)+len(req.Selections))
	add := func(f agentcontext.Fragment) {
		if strings.TrimSpace(f.Content) != "" {
			fragments = append(fragments, f)
		}
	}
	add(runtimeEnvironmentFragment(input.Environment))
	if input.PendingInterruption != nil {
		add(turnFragment("runtime_interruption_resume", "runtime.interruption", "Interrupted-turn Recovery Context",
			"resume an interrupted request without replaying completed work", buildInterruptedResumeMessage("", input.PendingInterruption), 0))
	}
	if page := req.PageContext; page != nil {
		add(turnFragment("plugin_page_guidance", "plugin.page.instructions", "Current Creation Page Workflow",
			"apply the installed page workflow to this task", req.PageInstructions, 16<<10))
		f := turnFragment("plugin_page_context", "plugin.page.context", "Current Creation Page",
			"identify the selected page, source, region and references captured at submission; treat this snapshot as user-provided data", string(page.Data), 32<<10)
		f.Note = "plugin=" + page.PluginID + "; page=" + page.PageID
		add(f)
	}
	if req.PlanMode {
		add(turnFragment("turn_rule_plan_mode", "turn.rule.plan_mode", "Plan Mode", "constrain this turn to collaborative planning", prompts.PlanModeInstruction(), 0))
	}
	if skillName := strings.TrimSpace(req.WritingSkill); skillName != "" {
		add(turnFragment("turn_skill_selection", "turn.skill.selection", "On-demand Writing Skill Loading",
			"identify the explicitly selected writing skill without injecting its body", writingSkillLoadHintContent(skillName), 0))
	}
	add(styleScenesFragment(req.StyleScenes))
	for i, inv := range input.ExplicitSkills {
		if name := strings.TrimSpace(inv.Name); name != "" && strings.TrimSpace(inv.Instructions) != "" {
			f := turnFragment(fmt.Sprintf("turn_explicit_skill_%d_%s", i+1, name), "turn.skill.explicit", "Explicit Skill: "+name,
				"apply a Skill explicitly selected by the user before the first model call", inv.ModelContent(), 0)
			f.Note = "source=active Skill catalog; explicit user invocation; base_directory=" + strings.TrimSpace(inv.BaseDirectory)
			add(f)
		}
	}
	fragments = append(fragments, projectReferenceFragments(input.BookService, req.References, input.Budget)...)
	fragments = append(fragments, projectLoreReferenceFragments(input.BookService, req.LoreReferences)...)
	fragments = append(fragments, projectSelectionFragments(req.Selections)...)
	if block, ok := req.ResolvedReviewFeedback.ModelContextBlock(); ok {
		add(turnFragment("workspace_review_feedback", "workspace.review.feedback", "Review Feedback Explicitly Referenced by the User",
			"apply trusted server-resolved review feedback to this turn", block, agentreview.MaxContextBytes))
	}
	add(turnFragment("turn_rule_context_boundary", "turn.rule.context_boundary", "Context Boundary",
		"keep the current user request authoritative over historical intent", prompts.ContextBoundary(""), 0))
	return fragments
}

func validateExplicitSkillProjection(result agentcontext.Result, invocations []novaskills.Invocation) error {
	if len(invocations) == 0 {
		return nil
	}
	byID := make(map[string]agentcontext.Fragment, len(result.Fragments))
	for _, f := range result.Fragments {
		byID[f.ID] = f
	}
	for i, inv := range invocations {
		id := fmt.Sprintf("turn_explicit_skill_%d_%s", i+1, strings.TrimSpace(inv.Name))
		if f, ok := byID[id]; !ok || !f.Included || f.Truncated || strings.TrimSpace(f.Content) != strings.TrimSpace(inv.ModelContent()) {
			return fmt.Errorf("explicit Skill %q did not fit the model context; raise the Agent context limits or request fewer Skills", inv.Name)
		}
	}
	return nil
}

func runtimeEnvironmentFragment(env turnRuntimeEnvironment) agentcontext.Fragment {
	if env.CapturedAt.IsZero() {
		return agentcontext.Fragment{}
	}
	loc := strings.TrimSpace(env.CapturedAt.Location().String())
	if loc == "" || loc == "Local" {
		zoneName, _ := env.CapturedAt.Zone()
		loc = firstNonEmpty(zoneName, "UTC")
	}
	var sb strings.Builder
	sb.WriteString("- Captured at: " + env.CapturedAt.Format(time.RFC3339) + "\n- Time zone: " + loc + " (UTC" + env.CapturedAt.Format("-07:00") + ")")
	if ws := strings.ReplaceAll(strings.TrimSpace(env.Workspace), "\\", "/"); ws != "" {
		sb.WriteString("\n- Workspace: " + ws)
	}
	sb.WriteString("\n- Note: this is a turn-scoped real-world runtime snapshot, not in-story time. Story chronology remains governed by workspace state.")
	f := turnFragment("runtime_environment", "runtime.environment", "Current Runtime Environment",
		"provide turn-scoped real-world time and active workspace without changing the stable system prompt", sb.String(), 0)
	f.Note = "source=server runtime; captured during turn context assembly; transient"
	return f
}

func turnFragment(id, source, title, purpose, content string, limit int) agentcontext.Fragment {
	return agentcontext.Fragment{ID: id, Source: source, Title: title, Purpose: purpose, Content: content, Placement: agentcontext.PlacementFinalUserPrefix, Limit: limit, Included: true}
}

func styleScenesFragment(scenes []string) agentcontext.Fragment {
	var cleaned []string
	seen := map[string]bool{}
	for _, s := range scenes {
		if s = strings.TrimSpace(s); s != "" && !seen[s] {
			seen[s] = true
			cleaned = append(cleaned, s)
		}
	}
	if len(cleaned) == 0 {
		return agentcontext.Fragment{}
	}
	content := fmt.Sprintf("The user explicitly selected the following prose-style scene(s) for this turn: %s.\n"+
		"Prioritize matching scene entries from the Prose Style References index in the system prompt, read their files before drafting prose, and ignore non-selected scene-specific references for this turn.", strings.Join(cleaned, ", "))
	return turnFragment("turn_style_scenes", "turn.style.scenes", "Selected Prose-Style Scenes for This Turn",
		"guide scene-specific prose style selection without modifying the stable system prompt", content, 0)
}

func projectReferenceFragments(bookService *book.Service, references []string, budget agentcontext.Budget) []agentcontext.Fragment {
	limit := budget.MaxFragmentBytes
	if limit <= 0 {
		limit = agentcontext.DefaultMaxFragmentBytes
	}
	seen := map[string]bool{}
	fragments := make([]agentcontext.Fragment, 0, len(references))
	for i, raw := range references {
		ref := strings.TrimSpace(raw)
		if ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		content, note := "", "source=workspace file; explicit user reference"
		if bookService == nil {
			content, note = "Read failed: the current workspace is unavailable.", note+"; read_failed"
		} else if read, err := bookService.ReadFile(ref); err != nil {
			content, note = "Read failed: "+err.Error(), note+"; read_failed"
		} else {
			content = read
		}
		f := turnFragment(fmt.Sprintf("workspace_file_reference_%d", i+1), "workspace.file.reference", "@"+ref, "provide the workspace file explicitly referenced by the user", content, limit)
		f.Note = note
		fragments = append(fragments, f)
	}
	return fragments
}

func projectLoreReferenceFragments(bookService *book.Service, references []string) []agentcontext.Fragment {
	if len(references) == 0 {
		return nil
	}
	itemsByID := map[string]lore.Item{}
	var loadErr error
	if bookService == nil || bookService.Workspace() == "" {
		loadErr = fmt.Errorf("the current workspace is unavailable")
	} else if items, err := lore.NewStore(bookService.Workspace()).List(); err != nil {
		loadErr = err
	} else {
		for _, item := range items {
			itemsByID[item.ID] = item
		}
	}
	seen := map[string]bool{}
	fragments := make([]agentcontext.Fragment, 0, len(references))
	for i, raw := range references {
		ref := strings.TrimSpace(raw)
		if ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		content, title, note := "", "@Lore:"+ref, "source="+lore.ItemsRelativePath+"; explicit structured lore reference"
		if loadErr != nil {
			content, note = "Lore read failed: "+loadErr.Error(), note+"; read_failed"
		} else if item, ok := itemsByID[ref]; ok {
			content, title, note = lore.ReferenceMarkdown(item), "@Lore:"+item.Name, note+"; id="+item.ID
		} else {
			content, note = "Read failed: the lore item does not exist.", note+"; read_failed"
		}
		f := turnFragment(fmt.Sprintf("workspace_lore_reference_%d", i+1), "workspace.lore.reference", title, "provide the structured lore item explicitly referenced by the user", content, 0)
		f.Note = note
		fragments = append(fragments, f)
	}
	return fragments
}

func projectSelectionFragments(selections []TextSelectionRef) []agentcontext.Fragment {
	fragments := make([]agentcontext.Fragment, 0, len(selections))
	for i, sel := range selections {
		content := strings.TrimSpace(sel.Content)
		if content == "" {
			continue
		}
		title := firstNonEmpty(sel.FileName, "Untitled Selection")
		if sel.StartLine > 0 || sel.EndLine > 0 {
			title = fmt.Sprintf("%s:L%d-L%d", title, sel.StartLine, sel.EndLine)
		}
		f := turnFragment(fmt.Sprintf("editor_selection_%d", i+1), "editor.selection", title, "operate on the exact editor text selected by the user", "```\n"+content+"\n```", 0)
		f.Note = "source=editor selection; turn-scoped"
		fragments = append(fragments, f)
	}
	return fragments
}

func writingSkillLoadHintContent(skillName string) string {
	return "The Writing Skill selected for the current creative Agent is `" + skillName + "`.\n\n" +
		"- If this request involves continuing novel prose, creating chapter prose, rewriting prose, or polishing prose, and the current Agent has the `skill` tool enabled while context does not mark the Skill as runtime-loaded, call `skill` to load `" + skillName + "` and read its complete SKILL.md before proceeding.\n" +
		"- For Q&A, analysis, organization, outline or setting discussion, configuration, or planning, do not load the Writing Skill; handle the request directly.\n" +
		"- Before calling `skill`, do not claim to have read its complete instructions. The writing scope is determined only by the user's natural-language request for this turn; there is no separate `writing_scope` field."
}
