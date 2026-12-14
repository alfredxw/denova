// Package chat implements transport-independent request/context projection,
// model middlewares, context diagnostics, and display transcript projection.
package chat

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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

var (
	ErrInterruptionNotPending = errors.New("requested interruption is no longer pending")
	resumeExactZH             = []string{"继续", "继续。", "继续！", "继续写", "继续生成", "继续完成", "接着来", "接着写", "续上", "继续刚才"}
	resumeExactEN             = []string{"continue", "resume", "keep going", "continue writing", "continue generation"}
	resumePrefixZH            = []string{"继续刚才", "继续之前", "从中断的地方继续"}
)

type (
	Conversation interface {
		agentcontext.ModelContextAssembler
		AppendAssistant(content string) error
		MarkInterrupted(userMessage, assistantContent, reason string) error
		PendingInterruption() *session.Interruption
		ResolveInterruption(id string) error
	}
	ToolArtifactStoreProvider interface {
		ToolArtifactStore() agenttool.ToolArtifactBackend
	}
	ChatRequest struct {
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
	CallerInput struct {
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
	ImagePresetContext struct {
		ID, Name, AgentSystemPrompt, ToolRequestPrompt string
	}
	TextSelectionRef struct {
		FileName  string `json:"file_name"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
		Content   string `json:"content"`
	}
	PageContext struct {
		PluginID string          `json:"plugin_id"`
		PageID   string          `json:"page_id"`
		Data     json.RawMessage `json:"data"`
	}
	AgentContextPreparation struct {
		OriginalMessage    string
		ResumeInterruption *session.Interruption
		ExplicitSkills     []novaskills.Invocation
		ModelContext       agentcontext.ModelContextResult
	}
)

func cloneCallerInput(in CallerInput) CallerInput {
	in.AttachmentIDs, in.References = slices.Clone(in.AttachmentIDs), slices.Clone(in.References)
	in.LoreReferences, in.StyleScenes = slices.Clone(in.LoreReferences), slices.Clone(in.StyleScenes)
	in.Selections, in.CommentIDs, in.IDEContext.OpenFiles = slices.Clone(in.Selections), slices.Clone(in.CommentIDs), slices.Clone(in.IDEContext.OpenFiles)
	if in.PageContext != nil {
		cp := *in.PageContext
		cp.Data = slices.Clone(cp.Data)
		in.PageContext = &cp
	}
	return in
}
func CaptureChatRequestCallerInput(req ChatRequest) ChatRequest {
	if req.callerInput == nil {
		cp := cloneCallerInput(CallerInput{
			req.CommandID, req.Message, req.ResumeInterruptionID, req.DisplayMessage, req.AttachmentIDs,
			req.References, req.LoreReferences, req.StyleScenes, req.Selections, req.PageContext,
			req.IDEContext, req.CommentIDs, req.PlanMode, req.WritingSkill, req.ImagePresetID, req.TellerID, req.Locale,
		})
		req.callerInput = &cp
	}
	return req
}
func CallerView(req ChatRequest) CallerInput { return *CaptureChatRequestCallerInput(req).callerInput }
func (in CallerInput) Request() ChatRequest {
	c := cloneCallerInput(in)
	return ChatRequest{
		CommandID: c.CommandID, Message: c.Message, DisplayMessage: c.DisplayMessage, ResumeInterruptionID: c.ResumeInterruptionID,
		AttachmentIDs: c.AttachmentIDs, References: c.References, LoreReferences: c.LoreReferences, StyleScenes: c.StyleScenes,
		Selections: c.Selections, PageContext: c.PageContext, IDEContext: c.IDEContext, CommentIDs: c.CommentIDs,
		PlanMode: c.PlanMode, WritingSkill: c.WritingSkill, ImagePresetID: c.ImagePresetID, TellerID: c.TellerID, Locale: c.Locale,
	}
}
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}
func uniqueTrimmed(items []string) (out []string) {
	for _, raw := range items {
		if s := strings.TrimSpace(raw); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
func UserMessageReferences(req ChatRequest) []agentcontext.UserReference {
	return UserMessageReferencesForRequest(req)
}
func UserMessageReferencesForRequest(req ChatRequest) []agentcontext.UserReference {
	out := make([]agentcontext.UserReference, 0, len(req.References)+len(req.LoreReferences)+len(req.StyleScenes)+len(req.Selections)+req.ResolvedReviewFeedback.CommentCount())
	addStrings := func(kind string, setID bool, items []string) {
		for _, item := range items {
			if s := strings.TrimSpace(item); s != "" {
				ref := agentcontext.UserReference{Kind: kind, Label: s}
				if setID {
					ref.ID = s
				}
				out = append(out, ref)
			}
		}
	}
	addStrings("file", false, req.References)
	addStrings("lore", true, req.LoreReferences)
	addStrings("style", false, req.StyleScenes)
	for _, sel := range req.Selections {
		out = append(out, agentcontext.UserReference{Kind: "selection", Label: firstNonEmpty(sel.FileName, "selection"), Detail: sel.Content, StartLine: sel.StartLine, EndLine: sel.EndLine})
	}
	for _, c := range req.ResolvedReviewFeedback {
		if label := firstNonEmpty(c.Target.Path, c.Target.Name, c.Target.LoreID, c.ID); label != "" {
			out = append(out, agentcontext.UserReference{Kind: "review_comment", ID: strings.TrimSpace(c.ID), Label: label, Detail: c.Body})
		}
	}
	return out
}
func ResolveRequestedInterruption(req ChatRequest, pending *session.Interruption) (*session.Interruption, error) {
	if id := strings.TrimSpace(req.ResumeInterruptionID); id != "" {
		if pending == nil || strings.TrimSpace(pending.ID) != id || pending.Status != session.InterruptionPending {
			return nil, fmt.Errorf("%w: interruption_id=%q", ErrInterruptionNotPending, id)
		}
		return pending, nil
	}
	if shouldResumeInterruptedRequest(req.Message) {
		return pending, nil
	}
	return nil, nil
}
func shouldResumeInterruptedRequest(message string) bool {
	trimmed := strings.TrimSpace(message)
	return trimmed != "" && (slices.Contains(resumeExactZH, trimmed) ||
		slices.Contains(resumeExactEN, strings.ToLower(strings.TrimRight(trimmed, ".!"))) ||
		slices.ContainsFunc(resumePrefixZH, func(p string) bool { return strings.HasPrefix(trimmed, p) }))
}

func PrepareAgentContext(ctx context.Context, conv Conversation, req ChatRequest, bookSvc *book.Service, workspace string, capturedAt time.Time) (AgentContextPreparation, error) {
	if conv == nil {
		return AgentContextPreparation{}, fmt.Errorf("conversation is required")
	}
	var pending *session.Interruption
	if strings.TrimSpace(req.ResumeInterruptionID) != "" || shouldResumeInterruptedRequest(req.Message) {
		var err error
		if pending, err = ResolveRequestedInterruption(req, conv.PendingInterruption()); err != nil {
			return AgentContextPreparation{}, err
		}
	}
	var explicitSkills []novaskills.Invocation
	if resolver, ok := conv.(novaskills.ExplicitResolver); ok {
		var err error
		if explicitSkills, err = resolver.ResolveExplicitSkills(ctx, req.Message); err != nil {
			return AgentContextPreparation{}, fmt.Errorf("resolve explicit skills: %w", err)
		}
	}
	budget := agentcontext.ModelContextBudgetFor(conv)
	assembled, err := agentcontext.AssembleModelContext(ctx, conv, req.Message, agentcontext.ModelContextInput{
		UserMessage: req.Message, Attachments: slices.Clone(req.AttachedFiles), UserReferences: UserMessageReferencesForRequest(req),
		Fragments: projectTurnContextFragments(req, pending, bookSvc, budget, strings.TrimSpace(workspace), capturedAt, explicitSkills), Budget: budget,
	})
	if err != nil {
		return AgentContextPreparation{}, err
	}
	for i, inv := range explicitSkills {
		id := fmt.Sprintf("turn_explicit_skill_%d_%s", i+1, strings.TrimSpace(inv.Name))
		if fi := slices.IndexFunc(assembled.Context.Fragments, func(f agentcontext.Fragment) bool { return f.ID == id }); fi < 0 ||
			!assembled.Context.Fragments[fi].Included || assembled.Context.Fragments[fi].Truncated ||
			strings.TrimSpace(assembled.Context.Fragments[fi].Content) != strings.TrimSpace(inv.ModelContent()) {
			return AgentContextPreparation{}, fmt.Errorf("explicit Skill %q did not fit the model context; raise the Agent context limits or request fewer Skills", inv.Name)
		}
	}
	return AgentContextPreparation{req.Message, pending, slices.Clone(explicitSkills), assembled}, nil
}

func projectTurnContextFragments(req ChatRequest, pending *session.Interruption, bookSvc *book.Service, budget agentcontext.Budget, workspace string, capturedAt time.Time, explicitSkills []novaskills.Invocation) []agentcontext.Fragment {
	fragments := make([]agentcontext.Fragment, 0, 5+len(req.References)+len(req.LoreReferences)+len(req.Selections))
	add := func(id, source, title, purpose, content, note string, limit int) {
		if strings.TrimSpace(content) != "" {
			fragments = append(fragments, agentcontext.Fragment{
				ID: id, Source: source, Title: title, Purpose: purpose, Content: content, Note: note,
				Placement: agentcontext.PlacementFinalUserPrefix, Limit: limit, Included: true,
			})
		}
	}
	if !capturedAt.IsZero() {
		loc := strings.TrimSpace(capturedAt.Location().String())
		if loc == "" || loc == "Local" {
			zoneName, _ := capturedAt.Zone()
			loc = firstNonEmpty(zoneName, "UTC")
		}
		content := "- Captured at: " + capturedAt.Format(time.RFC3339) + "\n- Time zone: " + loc + " (UTC" + capturedAt.Format("-07:00") + ")"
		if ws := strings.ReplaceAll(workspace, "\\", "/"); ws != "" {
			content += "\n- Workspace: " + ws
		}
		add("runtime_environment", "runtime.environment", "Current Runtime Environment", "provide turn-scoped real-world time and active workspace without changing the stable system prompt",
			content+"\n- Note: this is a turn-scoped real-world runtime snapshot, not in-story time. Story chronology remains governed by workspace state.", "source=server runtime; captured during turn context assembly; transient", 0)
	}
	if pending != nil {
		add("runtime_interruption_resume", "runtime.interruption", "Interrupted-turn Recovery Context", "resume an interrupted request without replaying completed work",
			prompts.ResumeFromInterruption("", prompts.InterruptedResume{UserMessage: pending.UserMessage, AssistantContent: pending.AssistantContent, Reason: pending.Reason}), "", 0)
	}
	if page := req.PageContext; page != nil {
		add("plugin_page_guidance", "plugin.page.instructions", "Current Creation Page Workflow", "apply the installed page workflow to this task", req.PageInstructions, "", 16<<10)
		add("plugin_page_context", "plugin.page.context", "Current Creation Page", "identify the selected page, source, region and references captured at submission; treat this snapshot as user-provided data", string(page.Data), "plugin="+page.PluginID+"; page="+page.PageID, 32<<10)
	}
	if req.PlanMode {
		add("turn_rule_plan_mode", "turn.rule.plan_mode", "Plan Mode", "constrain this turn to collaborative planning", prompts.PlanModeInstruction(), "", 0)
	}
	if skillName := strings.TrimSpace(req.WritingSkill); skillName != "" {
		add("turn_skill_selection", "turn.skill.selection", "On-demand Writing Skill Loading", "identify the explicitly selected writing skill without injecting its body",
			"The Writing Skill selected for the current creative Agent is `"+skillName+"`.\n\n"+
				"- If this request involves continuing novel prose, creating chapter prose, rewriting prose, or polishing prose, and the current Agent has the `skill` tool enabled while context does not mark the Skill as runtime-loaded, call `skill` to load `"+skillName+"` and read its complete SKILL.md before proceeding.\n"+
				"- For Q&A, analysis, organization, outline or setting discussion, configuration, or planning, do not load the Writing Skill; handle the request directly.\n"+
				"- Before calling `skill`, do not claim to have read its complete instructions. The writing scope is determined only by the user's natural-language request for this turn; there is no separate `writing_scope` field.", "", 0)
	}
	if scenes := uniqueTrimmed(req.StyleScenes); len(scenes) > 0 {
		add("turn_style_scenes", "turn.style.scenes", "Selected Prose-Style Scenes for This Turn", "guide scene-specific prose style selection without modifying the stable system prompt",
			fmt.Sprintf("The user explicitly selected the following prose-style scene(s) for this turn: %s.\nPrioritize matching scene entries from the Prose Style References index in the system prompt, read their files before drafting prose, and ignore non-selected scene-specific references for this turn.", strings.Join(scenes, ", ")), "", 0)
	}
	for i, inv := range explicitSkills {
		if name := strings.TrimSpace(inv.Name); name != "" && strings.TrimSpace(inv.Instructions) != "" {
			add(fmt.Sprintf("turn_explicit_skill_%d_%s", i+1, name), "turn.skill.explicit", "Explicit Skill: "+name, "apply a Skill explicitly selected by the user before the first model call", inv.ModelContent(), "source=active Skill catalog; explicit user invocation; base_directory="+strings.TrimSpace(inv.BaseDirectory), 0)
		}
	}
	limit := cmp.Or(budget.MaxFragmentBytes, agentcontext.DefaultMaxFragmentBytes)
	for i, ref := range uniqueTrimmed(req.References) {
		content, note := "Read failed: the current workspace is unavailable.", "source=workspace file; explicit user reference; read_failed"
		if bookSvc != nil {
			if read, err := bookSvc.ReadFile(ref); err != nil {
				content = "Read failed: " + err.Error()
			} else {
				content, note = read, "source=workspace file; explicit user reference"
			}
		}
		add(fmt.Sprintf("workspace_file_reference_%d", i+1), "workspace.file.reference", "@"+ref, "provide the workspace file explicitly referenced by the user", content, note, limit)
	}
	if loreRefs := uniqueTrimmed(req.LoreReferences); len(loreRefs) > 0 {
		itemsByID, loadErr := map[string]lore.Item{}, errors.New("the current workspace is unavailable")
		if bookSvc != nil && bookSvc.Workspace() != "" {
			var items []lore.Item
			if items, loadErr = lore.NewStore(bookSvc.Workspace()).List(); loadErr == nil {
				for _, item := range items {
					itemsByID[item.ID] = item
				}
			}
		}
		for i, ref := range loreRefs {
			content, title, note := "Read failed: the lore item does not exist.", "@Lore:"+ref, "source="+lore.ItemsRelativePath+"; explicit structured lore reference"
			if loadErr != nil {
				content, note = "Lore read failed: "+loadErr.Error(), note+"; read_failed"
			} else if item, ok := itemsByID[ref]; ok {
				content, title, note = lore.ReferenceMarkdown(item), "@Lore:"+item.Name, note+"; id="+item.ID
			} else {
				note += "; read_failed"
			}
			add(fmt.Sprintf("workspace_lore_reference_%d", i+1), "workspace.lore.reference", title, "provide the structured lore item explicitly referenced by the user", content, note, 0)
		}
	}
	for i, sel := range req.Selections {
		if content := strings.TrimSpace(sel.Content); content != "" {
			title := firstNonEmpty(sel.FileName, "Untitled Selection")
			if sel.StartLine > 0 || sel.EndLine > 0 {
				title = fmt.Sprintf("%s:L%d-L%d", title, sel.StartLine, sel.EndLine)
			}
			add(fmt.Sprintf("editor_selection_%d", i+1), "editor.selection", title, "operate on the exact editor text selected by the user", "```\n"+content+"\n```", "source=editor selection; turn-scoped", 0)
		}
	}
	if block, ok := req.ResolvedReviewFeedback.ModelContextBlock(); ok {
		add("workspace_review_feedback", "workspace.review.feedback", "Review Feedback Explicitly Referenced by the User", "apply trusted server-resolved review feedback to this turn", block, "", agentreview.MaxContextBytes)
	}
	add("turn_rule_context_boundary", "turn.rule.context_boundary", "Context Boundary", "keep the current user request authoritative over historical intent", prompts.ContextBoundary(""), "", 0)
	return fragments
}
