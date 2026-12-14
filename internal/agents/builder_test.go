package agents

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"denova/config"
	agentdelegation "denova/internal/agents/delegation"
	agentinteractive "denova/internal/agents/interactive"
	"denova/internal/agents/prompts"
	agenttoolruntime "denova/internal/agents/toolruntime"
	producttools "denova/internal/agents/tools"

	"github.com/alfredxw/denova/agent"
	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
	publictools "github.com/alfredxw/denova/agent/tool/builtin"
)

func mustComp(t *testing.T, kind, text string) prompts.SystemPromptComposition {
	t.Helper()
	c, err := prompts.ComposeBuiltinSystemInstruction(&config.Config{}, kind, "test", "", "test", "Test", "test", text)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNativeSubAgentDelegationPoliciesAndMiddlewares(t *testing.T) {
	if agentExecutionPolicy(&config.Config{}).MaxIterations != 0 || agentExecutionPolicy(&config.Config{MaxIteration: 32}).MaxIterations != 32 {
		t.Fatal("max iteration policy mismatch")
	}
	childWindow := 32_000
	disabled := config.AgentToolOverride{
		config.AgentToolFilesystemRead: false, config.AgentToolWorkspaceWrite: false, config.AgentToolShell: false,
		config.AgentToolSkills: false, config.AgentToolLoreRead: false, config.AgentToolLoreWrite: false,
		config.AgentToolTodo: false, config.AgentToolWebSearch: false, config.AgentToolWebFetch: false,
	}
	cfg := &config.Config{
		DenovaDir: filepath.Join(t.TempDir(), ".denova"), OpenAIBaseURL: "https://example.invalid", OpenAIModel: "test-model",
		ModelProfiles: []config.ModelProfileSettings{{ID: "child-small", Model: "child-test", ContextWindowTokens: &childWindow}},
		AgentTools:    config.AgentToolSettings{Default: disabled},
		SubAgents:     []config.SubAgentConfig{{ID: "researcher", Name: "Researcher", Description: "Researches context", Parents: []string{config.AgentKindIDE}, Model: config.AgentModelOverride{ProfileID: "child-small"}, SystemPrompt: "Return concise findings."}},
	}
	def, _, err := buildRootAgent(context.Background(), cfg, nil, AgentHostCapabilities{}, config.AgentKindIDE, "DenovaAgent", "test", mustComp(t, config.AgentKindIDE, "test"), nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	catalog, ok := agentdelegation.AsCatalog(def.Tools)
	if !ok || len(catalog.Children()) != 2 || catalog.Children()[0].Name != "general-purpose" || catalog.Children()[1].Name != "researcher" {
		t.Fatalf("catalog ok=%v children=%d", ok, len(catalog.Children()))
	}
	children := catalog.Children()
	owner, err := agent.New(context.Background(), children[0].Definition)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(context.Background())
	exec, err := publictools.NewLocalTasks(publictools.LocalTaskOptions{Parallelism: 1, Self: publictools.TaskRef{Agent: "parent", Session: "parent"}}, publictools.LocalTaskAgent{Name: children[0].Name, Description: children[0].Description, Identity: children[0].Identity, Opener: owner})
	if err != nil {
		t.Fatal(err)
	}
	bound, err := catalog.Bind(exec)
	if err != nil {
		t.Fatal(err)
	}
	defs, err := bound.PrepareTools(context.Background(), agenttool.ToolRequest{})
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, d := range defs {
		info, _ := d.Tool.Info(context.Background())
		names[info.Name] = true
		if info.Name == "send" && (!strings.Contains(info.Desc, "interrupt pauses") || !strings.Contains(info.Desc, "Accepted receipts")) {
			t.Fatalf("send desc=%s", info.Desc)
		}
	}
	if !names["send"] || !names["await"] || !names["list_agents"] {
		t.Fatalf("missing delegation tools: %v", names)
	}
	for _, c := range children {
		if c.Definition.Goal != nil || c.Definition.Compaction == nil || c.Definition.ResultProcessor == nil || c.Definition.Permission == nil {
			t.Fatalf("child %s capabilities invalid", c.Name)
		}
		if c.Name == "researcher" {
			if plan, err := c.Definition.Compaction.Plan(context.Background(), agentcompaction.CompactionPlanRequest{ModelSnapshot: (&agentmodel.ModelCall{Messages: []*agentschema.Message{agentschema.UserMessage("x")}}).Snapshot()}); err != nil || plan.Metrics.ContextWindowTokens != childWindow {
				t.Fatalf("child window=%d err=%v", plan.Metrics.ContextWindowTokens, err)
			}
		}
	}

	parentText := "# Denova 运行时契约（不可覆盖）\n\n作品根目录：/tmp/book"
	if subComp, err := prompts.ComposeSubAgentInstruction(&config.Config{}, mustComp(t, config.AgentKindIDE, parentText), config.SubAgentConfig{ID: "r", Name: "R", Description: "D", SystemPrompt: "Brief."}); err != nil || !strings.Contains(subComp.Instruction(), parentText) || !strings.Contains(subComp.Instruction(), "SubAgent-specific Instructions") {
		t.Fatalf("sub instruction err=%v", err)
	}
	if storySub, err := prompts.ComposeSubAgentInstruction(&config.Config{}, mustComp(t, config.AgentKindInteractiveStory, "rules"), config.SubAgentConfig{ID: "sr", Name: "SR", Description: "D", SystemPrompt: "Brief."}); err != nil || !strings.Contains(storySub.Instruction(), "Game Mode is read-only for workspace files") {
		t.Fatalf("story sub err=%v", err)
	}

	off, noDelTools := false, config.AgentToolOverride{config.AgentToolDelegation: false}
	for k, v := range disabled {
		noDelTools[k] = v
	}
	noDel, _, err := buildRootAgent(context.Background(), &config.Config{
		OpenAIBaseURL: "https://example.invalid", OpenAIModel: "test-model",
		GeneralSubAgents: config.AgentGeneralSubAgentSettings{IDE: &off}, AgentTools: config.AgentToolSettings{Default: noDelTools},
	}, nil, AgentHostCapabilities{}, config.AgentKindIDE, "DenovaAgent", "test", mustComp(t, config.AgentKindIDE, "test"), nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := agentdelegation.AsCatalog(noDel.Tools); ok {
		t.Fatal("delegation catalog should be absent")
	}

	profileMax := 4096
	_, _, mws, err := buildChatAssembly(context.Background(), &config.Config{AgentToolResultLimitKB: 64}, "researcher", config.AgentKindInteractiveStory, prompts.SystemPromptComposition{}, providers.ModelConfig{MaxOutputTokens: &profileMax}, config.ResolvedAgentToolSettings{}, false, nil, nil, nil, nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	call, ctx := &agentmodel.ModelCall{Messages: []*agentschema.Message{agentschema.UserMessage("x")}}, context.Background()
	var orch *agenttoolruntime.OrchestratorMiddleware
	for _, mw := range mws {
		if m, ok := mw.(*agenttoolruntime.OrchestratorMiddleware); ok {
			orch = m
		}
		if ctx, call, err = mw.BeforeModelCall(ctx, call, &agentmiddleware.ModelContext{}); err != nil {
			t.Fatal(err)
		}
	}
	if orch == nil || orch.Configuration().PolicyKind != config.AgentKindInteractiveStory || orch.Configuration().ToolResultMaxBytes != 64*1024 {
		t.Fatalf("orch=%+v", orch.Configuration())
	}
	if opts := agentmodel.GetCommonOptions(&agentmodel.Options{}, call.Options...); opts.MaxTokens == nil || *opts.MaxTokens != profileMax {
		t.Fatalf("max tokens=%v", opts.MaxTokens)
	}
}

type externalPluginToolset struct {
	agenttool.Toolset
	owner context.Context
}

func (p *externalPluginToolset) PrepareTools(ctx context.Context, req agenttool.ToolRequest) ([]agenttool.ToolDefinition, error) {
	p.owner = ctx
	return p.Toolset.PrepareTools(ctx, req)
}

func TestExternalAssembliesExcludeNativeCoordination(t *testing.T) {
	for _, rt := range []config.RuntimeSelection{
		{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "test-model"}},
		{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "test-model"}},
	} {
		for _, kind := range config.SubAgentParentKinds() {
			t.Run(string(rt.Kind)+"/"+kind, func(t *testing.T) {
				cfg := &config.Config{
					Workspace: t.TempDir(), DenovaDir: t.TempDir(), ActiveAgentRuntime: &rt,
					AgentTools: config.AgentToolSettings{Default: config.AgentToolOverride{config.AgentToolDelegation: true}, InteractiveStory: config.AgentToolOverride{config.AgentToolDelegation: true}},
				}
				called := false
				var bound *externalPluginToolset
				plugin, _ := agenttool.InferTool("plugin_validation", "Read plugin.", func(context.Context, struct{}) (string, error) {
					if err := bound.owner.Err(); err != nil {
						return "", err
					}
					called = true
					return "ok", nil
				})
				desc := producttools.BoundedReadDescriptor(agenttool.ToolSourceOther, "")
				pts, _ := agenttool.StaticTools(agenttool.ToolDefinition{Tool: plugin, Descriptor: desc})
				bound = &externalPluginToolset{Toolset: pts}
				host := AgentHostCapabilities{Interactive: true, PluginTools: bound}
				admission, cancel := context.WithCancel(t.Context())
				defer cancel()
				var asm ExternalAssembly
				var err error
				if kind == config.AgentKindInteractiveStory {
					asm, err = BuildExternalGameAssembly(admission, cfg, nil, prompts.InteractiveStorySystemInstructionInput{}, host, agentinteractive.InteractiveStoryToolContext{})
				} else {
					asm, err = BuildExternalConversationAssembly(admission, cfg, nil, prompts.IDEStoryTeller{}, kind, host)
				}
				if err != nil {
					t.Fatal(err)
				}
				cancel()
				if bound.owner != nil {
					t.Fatal("plugin bound to admission context")
				}
				defs, err := asm.PrepareTools(t.Context())
				if err != nil || asm.ToolSettings.Allows(config.AgentToolDelegation) || len(asm.Tools) == 0 {
					t.Fatalf("prepare err=%v", err)
				}
				inst := asm.Composition.Instruction()
				for _, m := range []string{"send delegate", "list_agents", "TASK_RESULT"} {
					if strings.Contains(inst, m) {
						t.Errorf("leaked Native guidance %q", m)
					}
				}
				for _, r := range []string{"Denova Runtime Contract", "## Output Protocol", "## Language Alignment"} {
					if !strings.Contains(inst, r) {
						t.Errorf("missing shared rule %q", r)
					}
				}
				for _, d := range defs {
					info, _ := d.Tool.Info(t.Context())
					switch info.Name {
					case "plugin_validation":
						if d.Descriptor != desc {
							t.Fatal("descriptor changed")
						}
						if _, err := d.Tool.Run(t.Context(), "{}"); err != nil {
							t.Fatal(err)
						}
					case "send", "await", "list_agents", "task", "task_wait", "todo":
						t.Errorf("exposed Native tool %q", info.Name)
					}
				}
				if !called {
					t.Fatal("plugin not dispatched")
				}
			})
		}
	}
}
