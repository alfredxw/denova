// Package conversationapp owns the shared project conversation runtime policy
// used by foreground Writing and independent AgentChat sessions.
package conversationapp

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"denova/config"
	"denova/internal/agents"
	agentchat "denova/internal/agents/chat"
	agentconversation "denova/internal/agents/conversation"
	agentexecution "denova/internal/agents/execution"
	"denova/internal/agents/prompts"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	novaskills "denova/internal/agents/skills"
	appagentruntime "denova/internal/app/agentruntime"
	interactiveapp "denova/internal/app/interactive"
	reviewapp "denova/internal/app/review"
	appsettings "denova/internal/app/settings"
	"denova/internal/book"
	booklore "denova/internal/book/lore"
	imagepreset "denova/internal/image/preset"
	projectdomain "denova/internal/project"
	"denova/internal/style"

	"github.com/alfredxw/denova/agent"
)

// Runtime is an immutable project adapter snapshot. Request preparation may
// replace Config and IDETeller in the returned value without re-resolving host state.
type Runtime struct {
	PageInstructions func(context.Context, string, string, string) (string, error)
	ProjectID        string
	ProjectType      projectdomain.Type
	ProjectStore     string
	AgentKind        string
	Session          *session.Session
	State            *book.State
	BookService      *book.Service
	ExecutionRuntime *agentexecution.Runtime
	Workspace        string
	VersionService   *book.VersionService
	Config           config.Config
	IDETeller        prompts.IDEStoryTeller
}

// InspectedTurn is the read-only prospective provider request and prompt composition.
type InspectedTurn struct {
	Inspection  agent.Inspection
	Composition prompts.SystemPromptComposition
}

func InspectPrepared(ctx context.Context, runtime Runtime, request agentchat.ChatRequest, options agentrun.Options) (InspectedTurn, error) {
	if runtime.ExecutionRuntime == nil {
		return InspectedTurn{}, fmt.Errorf("conversation Agent runtime is unavailable")
	}
	built, err := appagentruntime.BuildConversationAgent(ctx, &runtime.Config, runtime.State, runtime.IDETeller, runtime.AgentKind, agents.AgentHostCapabilities{Interactive: true})
	if err != nil {
		return InspectedTurn{}, err
	}
	options.IdleTimeout = appagentruntime.IdleTimeout(runtime.Config)
	options.ToolResultMaxBytes = appagentruntime.ToolResultMaxBytes(runtime.Config)
	options.SystemPromptLog = built.Composition
	inspection, err := runtime.ExecutionRuntime.Inspect(ctx, agentexecution.Cycle{
		Definition: built.Definition, Conversation: ProjectConversation(runtime, request),
		BookService: runtime.BookService, Request: request, Options: options,
	})
	if err != nil {
		return InspectedTurn{}, err
	}
	return InspectedTurn{Inspection: inspection, Composition: built.Composition}, nil
}

func Prepare(ctx context.Context, runtime Runtime, request agentchat.ChatRequest) (Runtime, agentchat.ChatRequest, error) {
	if page := request.PageContext; page != nil {
		if page.PluginID == "" || page.PageID == "" || len(page.Data) > 32<<10 || !json.Valid(page.Data) || runtime.PageInstructions == nil {
			return Runtime{}, request, fmt.Errorf("invalid plugin page context")
		}
		var err error
		if request.PageInstructions, err = runtime.PageInstructions(ctx, runtime.ProjectID, page.PluginID, page.PageID); err != nil {
			return Runtime{}, request, err
		}
		request.WritingSkill = ""
	}
	switch runtime.ProjectType {
	case projectdomain.TypeGeneral, projectdomain.TypeAgents:
		return prepareGeneral(ctx, runtime, request)
	case projectdomain.TypeBook:
		return prepareWriting(ctx, runtime, request)
	default:
		return Runtime{}, request, fmt.Errorf("unsupported project type %q", runtime.ProjectType)
	}
}

func prepareGeneral(ctx context.Context, runtime Runtime, request agentchat.ChatRequest) (Runtime, agentchat.ChatRequest, error) {
	if err := ctx.Err(); err != nil {
		return Runtime{}, request, err
	}
	bindWorkspace := func() {
		runtime.Config.Workspace, runtime.Config.ProjectID, runtime.Config.ProjectStoreDir = runtime.Workspace, runtime.ProjectID, runtime.ProjectStore
	}
	bindWorkspace()
	layered, err := config.LoadLayeredWithStartupConfigAt(runtime.Config.DataDir(), runtime.Workspace, config.ProjectConfigPath(runtime.ProjectStore))
	if err != nil {
		return Runtime{}, request, fmt.Errorf("load General Agent project settings: %w", err)
	}
	appsettings.ApplyLayered(&runtime.Config, layered)
	bindWorkspace()
	appsettings.ApplyLocale(&runtime.Config, request.Locale)
	if err := reviewapp.Resolve(ctx, ReviewRuntime(runtime), &request); err != nil {
		return Runtime{}, request, err
	}
	if _, err := agentconversation.ApplySession(runtime.Session, &runtime.Config, runtime.AgentKind); err != nil {
		return Runtime{}, request, err
	}
	return runtime, request, nil
}

func prepareWriting(ctx context.Context, runtime Runtime, request agentchat.ChatRequest) (Runtime, agentchat.ChatRequest, error) {
	runtime.Config.Workspace = runtime.Workspace
	runtime.IDETeller = appagentruntime.WritingTellerForConfig(&runtime.Config)
	dataDir := runtime.Config.DataDir()
	if layered, err := config.LoadLayeredWithStartupConfigAt(dataDir, runtime.Workspace, config.ProjectConfigPath(runtime.Config.ProjectStoreDir)); err == nil {
		appsettings.ApplyLayered(&runtime.Config, layered)
		appsettings.ApplyLocale(&runtime.Config, request.Locale)
		runtime.Config.IDEStoryTellerID = cmp.Or(strings.TrimSpace(request.TellerID), layered.Effective.IDEStoryTellerID, style.DefaultID)
		teller := interactiveapp.LoadWritingTeller(dataDir, runtime.Config.IDEStoryTellerID)
		if teller.ID != "" {
			runtime.Config.IDEStoryTellerID = teller.ID
		}
		request.TellerID = runtime.Config.IDEStoryTellerID
		slog.InfoContext(ctx, fmt.Sprintf("[agent-task] load ide narrative style id=%s workspace=%s", runtime.Config.IDEStoryTellerID, runtime.Workspace))
		if len(teller.StyleRefs) > 0 || len(teller.StyleRules) > 0 {
			converted := appagentruntime.StyleRules(dataDir, teller.StyleRefs, teller.StyleRules)
			request.StyleRules = converted
			slog.InfoContext(ctx, fmt.Sprintf("[agent-task] inject teller style rules teller_id=%s scenes=%q count=%d rules=%q", teller.ID, request.StyleScenes, len(converted), appagentruntime.StyleRuleNames(converted)))
		}
		runtime.IDETeller = appagentruntime.WritingTeller(teller, request.StyleRules)
	} else {
		slog.ErrorContext(ctx, fmt.Sprintf("[agent-task] load layered settings failed workspace=%s err=%v", runtime.Workspace, err))
		appsettings.ApplyLocale(&runtime.Config, request.Locale)
	}
	if request.PageContext == nil {
		applyImagePresetPolicy(&runtime, &request)
		if err := ApplyWritingSkillPolicy(ctx, &runtime, &request); err != nil {
			return Runtime{}, request, err
		}
	}
	if err := reviewapp.Resolve(ctx, ReviewRuntime(runtime), &request); err != nil {
		return Runtime{}, request, err
	}
	if _, err := booklore.NewStore(runtime.Workspace).ProgressiveContextMarkdown(); err != nil {
		return Runtime{}, request, fmt.Errorf("prepare lore index context: %w", err)
	}
	if _, err := agentconversation.ApplySession(runtime.Session, &runtime.Config, runtime.AgentKind); err != nil {
		return Runtime{}, request, err
	}
	return runtime, request, nil
}

func ProjectConversation(runtime Runtime, request agentchat.ChatRequest) *agentconversation.SessionConversation {
	if runtime.AgentKind == agentrun.AgentKindGeneral {
		return agentconversation.NewSessionConversationForAgent(runtime.Session, &runtime.Config, runtime.AgentKind).
			WithInputVisibility(request.InputVisibility).WithInputDisplayContent(request.DisplayMessage)
	}
	rc := prompts.IDEWorkspaceRuntimeContextsForContext(runtime.State, request.IDEContext)
	return agentconversation.NewSessionConversationForAgentWithRuntimeContexts(
		runtime.Session, &runtime.Config, config.AgentKindIDE, rc.StableTitle, rc.Stable, rc.DynamicTitle, rc.Dynamic,
	).WithInputVisibility(request.InputVisibility).WithInputDisplayContent(request.DisplayMessage)
}

func BindReviewFeedback(options agentrun.Options, runtime Runtime, request agentchat.ChatRequest) agentrun.Options {
	return reviewapp.BindInputCommit(options, ReviewRuntime(runtime), request)
}

func ReviewRuntime(runtime Runtime) reviewapp.Runtime {
	sessionID := ""
	if runtime.Session != nil {
		sessionID = runtime.Session.ID
	}
	return reviewapp.Runtime{
		Workspace: runtime.Workspace, StateRoot: runtime.ProjectStore, SessionID: sessionID,
		BookService: runtime.BookService, VersionService: runtime.VersionService,
	}
}

func applyImagePresetPolicy(runtime *Runtime, request *agentchat.ChatRequest) {
	if runtime == nil || request == nil {
		return
	}
	presetID := cmp.Or(imagepreset.NormalizeID(request.ImagePresetID), imagepreset.NormalizeID(runtime.Config.IDEImagePresetID), imagepreset.DefaultID)
	request.ImagePresetID = presetID
	preset := imagepreset.DefaultPreset()
	if strings.TrimSpace(runtime.Config.DataDir()) != "" {
		if loaded, err := imagepreset.NewLibrary(runtime.Config.DataDir()).Get(presetID); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-task] load image preset failed id=%s workspace=%s err=%v; fallback=%s", presetID, runtime.Workspace, err, imagepreset.DefaultID))
		} else {
			preset = loaded
		}
	}
	sysPrompt := preset.PromptForTargets(imagepreset.TargetAgentSystem)
	toolPrompt := preset.PromptForTargets(imagepreset.TargetToolRequest)
	request.ImagePreset = agentchat.ImagePresetContext{ID: preset.ID, Name: preset.Name, AgentSystemPrompt: sysPrompt, ToolRequestPrompt: toolPrompt}
	runtime.Config.ImagePresetToolPrompt = toolPrompt
	runtime.IDETeller.ImagePresetID, runtime.IDETeller.ImagePresetName, runtime.IDETeller.ImagePresetSystemPrompt = preset.ID, preset.Name, sysPrompt
	slog.InfoContext(context.Background(), fmt.Sprintf("[agent-task] selected image preset id=%s name=%q workspace=%s agent_system_chars=%d tool_request_chars=%d", preset.ID, preset.Name, runtime.Workspace, len([]rune(sysPrompt)), len([]rune(toolPrompt))))
}

func ApplyWritingSkillPolicy(ctx context.Context, runtime *Runtime, request *agentchat.ChatRequest) error {
	if runtime == nil || request == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	selected := novaskills.ResolveWritingSkillName(&runtime.Config, request.WritingSkill)
	backend := novaskills.NewAgentBackend(
		novaskills.NewDirectories(runtime.Config.SkillsDir, runtime.Config.DataDir(), runtime.Workspace),
		config.AgentKindIDE, config.ResolveAgentSkillOverrides(&runtime.Config, config.AgentKindIDE),
	)
	available, err := backend.List(ctx)
	if err != nil {
		return fmt.Errorf("list available writing Skills: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	availableNames := make(map[string]bool, len(available))
	for _, skill := range available {
		if skill.HasCapability(novaskills.CapabilityWritingWorkflow) {
			availableNames[skill.Name] = true
		}
	}
	switch {
	case availableNames[selected]:
		request.WritingSkill = selected
		slog.InfoContext(ctx, fmt.Sprintf("[agent-task] selected writing skill name=%s workspace=%s", request.WritingSkill, runtime.Workspace))
	case selected != config.DefaultWritingSkillName && availableNames[config.DefaultWritingSkillName]:
		request.WritingSkill = config.DefaultWritingSkillName
		slog.WarnContext(ctx, fmt.Sprintf("[agent-task] writing skill unavailable name=%s workspace=%s; fallback=%s", selected, runtime.Workspace, config.DefaultWritingSkillName))
	default:
		request.WritingSkill = ""
		slog.InfoContext(ctx, fmt.Sprintf("[agent-task] no active writing skill available requested=%s workspace=%s; continue without writing skill", selected, runtime.Workspace))
	}
	return nil
}
