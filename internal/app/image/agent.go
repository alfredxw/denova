package imageapp

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"denova/config"
	agents "denova/internal/agents"
	agentchat "denova/internal/agents/chat"
	agentcontext "denova/internal/agents/context"
	agentconversation "denova/internal/agents/conversation"
	agentexecution "denova/internal/agents/execution"
	agentlifecycle "denova/internal/agents/lifecycle"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	novaskills "denova/internal/agents/skills"
	agenttools "denova/internal/agents/tools"
	appagentruntime "denova/internal/app/agentruntime"
	appsettings "denova/internal/app/settings"
	apptask "denova/internal/app/task"
	imageasset "denova/internal/image/asset"
	imagepreset "denova/internal/image/preset"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

const (
	imageAgentRestoreDataType    = "denova.image.agent_request"
	imageAgentRestoreDataVersion = 1
)

type AgentGenerateRequest struct {
	CommandID, CustomAgentID, Purpose, SourceContext, SystemPrompt, ToolPrompt, SkillName string
	StoryID, BranchID, TurnID, AltText, LoreItemID, ImagePresetID                         string
}

type AgentGenerateResult struct {
	AssistantText    string
	InteractiveImage *imageasset.InteractiveResult
	BookCover        *imageasset.CoverResult
	imageToolCalled  bool
	imageToolError   *ImageToolError
}

func (r AgentGenerateResult) MissingImageError() error {
	if r.imageToolError != nil {
		return r.imageToolError
	}
	if !r.imageToolCalled {
		return ErrImageToolNotCalled
	}
	return ErrImageOutputMissing
}

type imageAgentRunHooks struct {
	OnAccepted         func() error
	OnInteractiveImage func(*imageasset.InteractiveResult) error
}

func (s *Service) GenerateProjectWithAgent(ctx context.Context, projectID string, req AgentGenerateRequest) (AgentGenerateResult, error) {
	if err := validateAgentCommandID(req.CommandID); err != nil {
		return AgentGenerateResult{}, err
	}
	runtime, err := s.AcquireProjectRuntime(ctx, projectID)
	if err != nil {
		return AgentGenerateResult{}, err
	}
	defer runtime.Release()
	return s.generateWithAgentUsingHooks(runtime, req, imageAgentRunHooks{})
}

func (s *Service) generateWithAgentUsingHooks(runtime *Runtime, req AgentGenerateRequest, hooks imageAgentRunHooks) (AgentGenerateResult, error) {
	req.CommandID = strings.TrimSpace(req.CommandID)
	if err := validateAgentCommandID(req.CommandID); err != nil {
		return AgentGenerateResult{}, err
	}
	cycle, conv, err := s.prepareAgentCycle(runtime, req)
	if err != nil {
		return AgentGenerateResult{}, err
	}
	var result AgentGenerateResult
	var runErr, hookErr error
	runCtx, cancelRun := context.WithCancel(runtime.Context())
	defer cancelRun()
	accepted, err := runtime.ExecutionRuntime.Start(runCtx, agentexecution.StartRequest{
		Cycle: cycle,
		Emit: func(ev agentrun.Event) {
			switch ev.Type {
			case "tool_result":
				payload, ok := ev.Data.(map[string]any)
				if !ok {
					return
				}
				toolName, _ := payload["name"].(string)
				content, _ := payload["content"].(string)
				if toolName == agenttools.GenerateImageToolName {
					result.imageToolCalled = true
					if status, _ := payload["status"].(string); status == "success" {
						result.imageToolError = nil
					} else {
						detail := strings.TrimSpace(content)
						if len(detail) > 4*1024 {
							detail = strings.ToValidUTF8(detail[:4*1024], "") + "..."
						}
						result.imageToolError = &ImageToolError{Detail: detail}
					}
				}
				if img := eventInteractiveImage(payload, toolName, content); img != nil {
					result.InteractiveImage = img
					if hooks.OnInteractiveImage != nil && hookErr == nil {
						hookErr = hooks.OnInteractiveImage(img)
					}
				}
				if cover, err := agenttools.ParseBookCoverResult(toolName, content); err != nil {
					slog.WarnContext(context.Background(), "[image-agent] decode book cover ToolResult failed", "tool", strings.TrimSpace(toolName), "error", err)
				} else if cover != nil {
					result.BookCover = cover
				}
			case "error":
				if runErr == nil {
					runErr = errors.New(eventErrorMessage(ev.Data))
				}
			}
		},
	})
	if err != nil {
		if errors.Is(err, agentrun.ErrInvalidCommand) {
			return result, fmt.Errorf("%w: command_id=%q", apptask.ErrCommandConflict, req.CommandID)
		}
		return result, err
	}
	if hooks.OnAccepted != nil {
		if err := hooks.OnAccepted(); err != nil {
			cancelRun()
			_ = accepted.Wait(runCtx)
			return result, err
		}
	}
	outcome := accepted.Wait(runCtx)
	result.AssistantText = cmp.Or(strings.TrimSpace(conv.assistant), strings.TrimSpace(outcome.Content))
	if err := cmp.Or(hookErr, runErr); err != nil {
		return result, err
	}
	if outcome.Status != agentrun.OutcomeCompleted {
		return result, cmp.Or(outcome.Error, fmt.Errorf("image Agent did not complete: status=%s reason=%s", outcome.Status, strings.TrimSpace(outcome.Reason)))
	}
	if err := runtime.Context().Err(); err != nil {
		return result, err
	}
	if purpose := strings.TrimSpace(req.Purpose); purpose == "interactive_image" && result.InteractiveImage == nil {
		return result, errors.New("image Agent did not generate an interactive image")
	} else if purpose == "book_cover" && result.BookCover == nil {
		return result, errors.New("image Agent did not generate a book cover")
	}
	if result.InteractiveImage != nil {
		slog.InfoContext(context.Background(), fmt.Sprintf("[image-agent] generated interactive image workspace=%s story_id=%s branch_id=%s turn_id=%s path=%s", runtime.Workspace, result.InteractiveImage.StoryID, result.InteractiveImage.BranchID, result.InteractiveImage.TurnID, result.InteractiveImage.ImagePath))
	} else {
		slog.InfoContext(context.Background(), fmt.Sprintf("[image-agent] completed image request workspace=%s purpose=%s", runtime.Workspace, strings.TrimSpace(req.Purpose)))
	}
	return result, nil
}

func (s *Service) prepareAgentCycle(runtime *Runtime, req AgentGenerateRequest) (agentexecution.Cycle, *imageAgentConversation, error) {
	if runtime == nil || runtime.BookState == nil || runtime.BookService == nil || runtime.ExecutionRuntime == nil {
		return agentexecution.Cycle{}, nil, errors.New("image Agent workspace runtime is incomplete")
	}
	cfg := runtime.Config
	if layered, err := config.LoadLayeredWithStartupConfigAt(cfg.DataDir(), runtime.Workspace, config.ProjectConfigPath(cfg.ProjectStoreDir)); err == nil {
		appsettings.ApplyLayered(&cfg, layered)
	} else {
		slog.ErrorContext(runtime.Context(), fmt.Sprintf("[image-agent] load layered settings failed workspace=%s err=%v", runtime.Workspace, err))
	}
	usingDefault := strings.TrimSpace(req.CustomAgentID) == ""
	if usingDefault {
		req.CustomAgentID = cfg.DefaultImageAgentID
	}
	if err := config.ApplyCustomAgent(&cfg, config.AgentKindImage, req.CustomAgentID); err != nil {
		if !usingDefault || !errors.Is(err, config.ErrCustomAgentNotFound) {
			return agentexecution.Cycle{}, nil, err
		}
		slog.WarnContext(runtime.Context(), fmt.Sprintf("[image-agent] configured default custom Agent is unavailable; using built-in Image Agent custom_agent_id=%q error=%v", req.CustomAgentID, err))
		req.CustomAgentID = ""
		if fallbackErr := config.ApplyCustomAgent(&cfg, config.AgentKindImage, ""); fallbackErr != nil {
			return agentexecution.Cycle{}, nil, fallbackErr
		}
	}
	if presetID := strings.TrimSpace(req.ImagePresetID); presetID != "" {
		preset := loadImagePreset(cfg.DataDir(), presetID)
		req.SystemPrompt = cmp.Or(strings.TrimSpace(req.SystemPrompt), preset.PromptForTargets(imagepreset.TargetAgentSystem))
		req.ToolPrompt = cmp.Or(strings.TrimSpace(req.ToolPrompt), preset.PromptForTargets(imagepreset.TargetToolRequest))
	}
	cfg.ImagePresetToolPrompt = strings.TrimSpace(req.ToolPrompt)
	sel := config.ResolveAgentModel(&cfg, config.AgentKindImage)
	slog.InfoContext(runtime.Context(), fmt.Sprintf("[image-agent] preparing run workspace=%s custom_agent_id=%q profile_id=%s thinking_level=%s", runtime.Workspace, cfg.ActiveCustomAgentID, strings.TrimSpace(sel.ProfileID), strings.TrimSpace(sel.ThinkingLevel)))
	sess, err := session.AgentInstanceSession(runtime.SessionStore, config.AgentKindImage, cfg.ActiveCustomAgentID)
	if err != nil {
		return agentexecution.Cycle{}, nil, fmt.Errorf("initialize Image Agent session: %w", err)
	}
	builtAgent, err := appagentruntime.BuildImageAgent(runtime.Context(), &cfg, runtime.BookState, req.SystemPrompt)
	if err != nil {
		return agentexecution.Cycle{}, nil, err
	}
	conv := &imageAgentConversation{
		journal:       agentconversation.NewSessionConversationForAgent(sess, &cfg, config.AgentKindImage),
		message:       imageAgentMessage(req),
		sourceContext: strings.TrimSpace(req.SourceContext),
	}
	encoded, err := json.Marshal(req)
	if err != nil {
		return agentexecution.Cycle{}, nil, fmt.Errorf("encode Image Agent restore data: %w", err)
	}
	return agentexecution.Cycle{
		Definition: builtAgent.Definition, Conversation: conv, BookService: runtime.BookService,
		Request: agentchat.ChatRequest{CommandID: req.CommandID, Message: conv.message},
		Options: agentrun.Options{
			AgentKind: config.AgentKindImage, ProjectID: runtime.ProjectID, StateRoot: cfg.ProjectStoreDir,
			SessionID: sess.ID, Workspace: runtime.Workspace, StoryID: req.StoryID, BranchID: req.BranchID,
			TurnID: req.TurnID, Mode: "image",
			RestoreData: &agentrun.RestoreData{Type: imageAgentRestoreDataType, Version: imageAgentRestoreDataVersion, Data: encoded},
			IdleTimeout: appagentruntime.IdleTimeout(cfg), ToolResultMaxBytes: appagentruntime.ToolResultMaxBytes(cfg),
			SystemPromptLog: builtAgent.Composition,
		},
	}, conv, nil
}

func (s *Service) PrepareCycle(ctx context.Context, req agentexecution.CycleRestoreRequest, binding agentrun.RuntimeBinding) (agentexecution.Cycle, error) {
	data := req.Options.RestoreData
	if data == nil || data.Type != imageAgentRestoreDataType || data.Version != imageAgentRestoreDataVersion || len(data.Data) == 0 {
		return agentexecution.Cycle{}, fmt.Errorf("%w: Image Agent restore data is unavailable", agentexecution.ErrCyclePreparationUnavailable)
	}
	var restored AgentGenerateRequest
	if err := json.Unmarshal(data.Data, &restored); err != nil {
		return agentexecution.Cycle{}, fmt.Errorf("decode Image Agent restore data: %w", errors.Join(agentexecution.ErrCyclePreparationUnavailable, err))
	}
	if err := validateAgentCommandID(restored.CommandID); err != nil {
		return agentexecution.Cycle{}, fmt.Errorf("%w: invalid Image Agent restore command: %v", agentexecution.ErrCyclePreparationUnavailable, err)
	}
	runtime, err := s.AcquireProjectRuntime(ctx, binding.ProjectID)
	if err != nil {
		return agentexecution.Cycle{}, err
	}
	defer runtime.Release()
	if runtime.ProjectID != binding.ProjectID || restored.CommandID != string(req.CommandID) {
		return agentexecution.Cycle{}, fmt.Errorf("%w: Image Agent runtime changed", agentexecution.ErrCyclePreparationUnavailable)
	}
	cycle, _, err := s.prepareAgentCycle(runtime, restored)
	return cycle, err
}

func validateAgentCommandID(commandID string) error {
	if commandID = strings.TrimSpace(commandID); commandID == "" {
		return apptask.ErrCommandIDRequired
	}
	return agentrun.ValidateCommandID(commandID)
}

type imageAgentConversation struct {
	journal                           *agentconversation.SessionConversation
	message, sourceContext, assistant string
}

type imageAgentContextCommitState struct {
	conversation *imageAgentConversation
	messageHash  string
}

func (c *imageAgentConversation) ModelContextBudget() agentcontext.Budget {
	if c == nil || c.journal == nil {
		return agentcontext.DefaultBudget()
	}
	return c.journal.ModelContextBudget()
}
func (c *imageAgentConversation) ResolveExplicitSkills(ctx context.Context, message string) ([]novaskills.Invocation, error) {
	if c == nil || c.journal == nil {
		return nil, nil
	}
	return c.journal.ResolveExplicitSkills(ctx, message)
}
func (c *imageAgentConversation) AssembleModelContext(ctx context.Context, _ string, input agentcontext.ModelContextInput) (agentcontext.ModelContextResult, error) {
	if strings.TrimSpace(c.message) == "" {
		return agentcontext.ModelContextResult{}, errors.New("image Agent input is empty")
	}
	fragments := append([]agentcontext.Fragment(nil), input.Fragments...)
	if c.sourceContext != "" {
		fragments = append(fragments, agentcontext.Fragment{
			ID: "image_request_source_context", Source: "image.request.source_context", Title: "Image Generation Source Context",
			Purpose: "ground the generated image in the bounded source material selected for this request",
			Content: c.sourceContext, Placement: agentcontext.PlacementFinalUserPrefix, Included: true,
			Note: "source=image generation request; turn-scoped",
		})
	}
	assembled, err := agentcontext.NewAssembler(input.Budget).Assemble(ctx, agentcontext.AssembleRequest{
		Messages: []*agents.Message{agents.UserMessage(c.message)}, Fragments: fragments,
	})
	if err != nil {
		return agentcontext.ModelContextResult{}, err
	}
	return agentcontext.ModelContextResult{
		Messages: assembled.Messages, Context: assembled,
		CommitState: imageAgentContextCommitState{conversation: c, messageHash: imageAgentSemanticHash(c.message)},
	}, nil
}
func (c *imageAgentConversation) AppendAssistant(content string) error {
	c.assistant = strings.TrimSpace(content)
	if c.journal == nil {
		return errors.New("Image Agent journal is unavailable")
	}
	return c.journal.AppendAssistant(content)
}
func (c *imageAgentConversation) BindAgentCycleIdentity(id agentrun.CycleIdentity) {
	if c != nil && c.journal != nil {
		c.journal.BindAgentCycleIdentity(id)
	}
}
func (c *imageAgentConversation) BindAgentKind(kind string) {
	if c != nil && c.journal != nil {
		c.journal.BindAgentKind(kind)
	}
}
func (c *imageAgentConversation) MarkInterrupted(_, _, _ string) error       { return nil }
func (c *imageAgentConversation) PendingInterruption() *session.Interruption { return nil }
func (c *imageAgentConversation) ResolveInterruption(string) error           { return nil }

func (c *imageAgentConversation) NewAgentConversationCommitter(options agentrun.Options) (agentlifecycle.ConversationCommitter, error) {
	delegate, err := agentlifecycle.NewSessionConversationCommitter(agentlifecycle.SessionCommitterConfig{
		Conversation: c.journal, Session: c.journal.CanonicalSession(), Options: options,
		Request: agentchat.ChatRequest{Message: c.message},
		ProjectOutput: func(_ context.Context, _ agentchat.AgentContextPreparation, req agentcanonical.OutputCommitRequest, meta session.MessageMetadata) (agentlifecycle.SessionOutputCommit, error) {
			c.assistant = req.Message.Content
			return agentlifecycle.SessionOutputCommit{Message: req.Message.Clone(), Metadata: meta}, nil
		},
	})
	if err != nil {
		return nil, err
	}
	return &imageAgentConversationCommitter{ConversationCommitter: delegate, conversation: c}, nil
}

type imageAgentConversationCommitter struct {
	agentlifecycle.ConversationCommitter
	conversation *imageAgentConversation
}

func (cm *imageAgentConversationCommitter) ApplyPreparedContext(ctx context.Context, prepared agentchat.AgentContextPreparation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if cm == nil || cm.conversation == nil {
		return errors.New("Image Agent context committer is unavailable")
	}
	want := imageAgentContextCommitState{conversation: cm.conversation, messageHash: imageAgentSemanticHash(cm.conversation.message)}
	if state, ok := prepared.ModelContext.CommitState.(imageAgentContextCommitState); !ok || state != want {
		return errors.New("Image Agent context commit state does not match the current request")
	}
	return nil
}

func (cm *imageAgentConversationCommitter) CommitContext(ctx context.Context, req agentcanonical.ContextCommitRequest) (agentcanonical.CommitReceipt, error) {
	if delegate, ok := cm.ConversationCommitter.(agentlifecycle.ConversationContextCommitter); ok {
		return delegate.CommitContext(ctx, req)
	}
	return agentcanonical.CommitReceipt{}, agentschema.ErrCapabilityUnsupported
}

var (
	_ agentlifecycle.ConversationCommitterProvider = (*imageAgentConversation)(nil)
	_ agentlifecycle.ConversationCommitter         = (*imageAgentConversationCommitter)(nil)
	_ agentlifecycle.ConversationContextCommitter  = (*imageAgentConversationCommitter)(nil)
)

func imageAgentMessage(req AgentGenerateRequest) string {
	var sb strings.Builder
	if skill := strings.TrimSpace(req.SkillName); skill != "" {
		sb.WriteString("/" + skill + "\n\n")
	}
	sb.WriteString("# Image Generation Request\n\n")
	for _, kv := range [][2]string{
		{"purpose", req.Purpose}, {"story_id", req.StoryID}, {"branch_id", req.BranchID}, {"turn_id", req.TurnID},
		{"alt_text", req.AltText}, {"lore_item_id", req.LoreItemID},
		{"source_context_sha256", imageAgentSemanticHash(req.SourceContext)},
		{"system_prompt_sha256", imageAgentSemanticHash(req.SystemPrompt)},
		{"tool_prompt_sha256", imageAgentSemanticHash(req.ToolPrompt)},
	} {
		if v := strings.TrimSpace(kv[1]); v != "" {
			sb.WriteString("- " + kv[0] + ": " + v + "\n")
		}
	}
	sb.WriteString("\nLoad the required Skill, then call generate_image to complete the request.")
	return strings.TrimSpace(sb.String())
}

func imageAgentSemanticHash(value string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.TrimSpace(value))))
}

func eventInteractiveImage(payload map[string]any, toolName, content string) *imageasset.InteractiveResult {
	switch v := payload["interactive_image"].(type) {
	case *imageasset.InteractiveResult:
		return v
	case imageasset.InteractiveResult:
		return &v
	}
	img, err := agenttools.ParseInteractiveImageResult(toolName, content)
	if err != nil {
		slog.WarnContext(context.Background(), "[image-agent] decode interactive image ToolResult failed", "tool", strings.TrimSpace(toolName), "error", err)
		return nil
	}
	return img
}

func eventErrorMessage(data any) string {
	switch p := data.(type) {
	case map[string]string:
		return cmp.Or(strings.TrimSpace(p["message"]), strings.TrimSpace(p["error"]), "image Agent execution failed")
	case map[string]any:
		m, _ := p["message"].(string)
		e, _ := p["error"].(string)
		return cmp.Or(strings.TrimSpace(m), strings.TrimSpace(e), "image Agent execution failed")
	}
	return "image Agent execution failed"
}
