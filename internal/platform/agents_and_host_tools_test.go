package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"denova/config"
	productagents "denova/internal/agents"
	"denova/internal/agents/canonicalstore"
	"denova/internal/agents/prompts"
	"github.com/alfredxw/denova/agent"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agenttool "github.com/alfredxw/denova/agent/tool"
	"github.com/google/uuid"
)

type staticChatModel struct {
	reply string
	block <-chan struct{}
}

func (m staticChatModel) Generate(ctx context.Context, _ []*agentschema.Message, _ ...agentmodel.ModelOption) (*agentschema.Message, error) {
	if m.block != nil {
		select {
		case <-m.block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return agentschema.AssistantMessage(m.reply, nil), nil
}

func (m staticChatModel) Stream(ctx context.Context, in []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	msg, err := m.Generate(ctx, in, opts...)
	return agentstream.StreamReaderFromArray([]*agentschema.Message{msg}), err
}

type pluginCallingModel struct{}

func (pluginCallingModel) Generate(_ context.Context, messages []*agentschema.Message, options ...agentmodel.ModelOption) (*agentschema.Message, error) {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == agentschema.ToolRole {
			return agentschema.AssistantMessage("Used plugin: "+messages[i].Content, nil), nil
		}
	}
	for _, tool := range agentmodel.GetCommonOptions(nil, options...).Tools {
		if strings.HasPrefix(tool.Name, "plugin_") {
			return agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "c1", Type: "function", Function: agentschema.FunctionCall{Name: tool.Name, Arguments: `{"text":"A🌷中"}`}}}), nil
		}
	}
	return nil, fmt.Errorf("plugin tool missing")
}

func (m pluginCallingModel) Stream(ctx context.Context, in []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	msg, err := m.Generate(ctx, in, opts...)
	return agentstream.StreamReaderFromArray([]*agentschema.Message{msg}), err
}

func TestAgentSessionsReplayCancelAndEvents(t *testing.T) {
	ctx := context.Background()
	m, projectID := testManager(t)
	canonical, err := canonicalstore.New(m.root, m.registry)
	if err != nil {
		t.Fatal(err)
	}
	m.ConfigureAgents(canonical, func(_ context.Context, _ string) (agentmodel.BaseChatModel, agentschema.CapabilityIdentity, error) {
		return staticChatModel{reply: "Hello writer"}, agentschema.CapabilityIdentity{Kind: "test", Version: 1, ConfigHash: "h1"}, nil
	})
	rel := testInstall(t, m, testCandidate(t, m, projectID, "agent", "test.agent", Game))
	inst, err := m.CreateInstance(CreateInstance{GameID: rel.Manifest.ID, ReleaseID: rel.Ref.ReleaseID, ProjectID: projectID, Title: "Agent", Models: map[string]string{"local:writer": "p1"}})
	if err != nil {
		t.Fatal(err)
	}
	open, err := m.OpenInstance(ctx, inst.ID, OpenOptions{ParentOrigin: "http://127.0.0.1:15173"})
	if err != nil {
		t.Fatal(err)
	}
	// Ensure session, verify definitions & idempotent ensure
	status, raw := testRequest(t, open.Connection, "GET", "/agents/definitions", "", nil)
	if status != 200 || !strings.Contains(string(raw), "local:character") {
		t.Fatalf("definitions: %d %s", status, raw)
	}
	status, raw = testRequest(t, open.Connection, "POST", "/agents/sessions", "", EnsureAgentSession{ProjectID: projectID, Definition: "local:character", Key: "hero"})
	if status != 201 {
		t.Fatalf("create session: %d %s", status, raw)
	}
	var sess AgentSession
	_ = json.Unmarshal(raw, &sess)
	if status, _ := testRequest(t, open.Connection, "POST", "/agents/sessions", "", EnsureAgentSession{ProjectID: projectID, Definition: "local:character", Key: "hero"}); status != 200 {
		t.Fatalf("re-ensure session: %d", status)
	}
	// Start run, await completion, verify command replay and conflict
	status, raw = testRequest(t, open.Connection, "POST", "/agents/sessions/"+sess.Ref.SessionID+"/runs", "", map[string]any{"commandId": "cmd-1", "input": map[string]any{"text": "Greet me"}})
	if status != 202 {
		t.Fatalf("start run: %d %s", status, raw)
	}
	var accepted RunResult
	_ = json.Unmarshal(raw, &accepted)
	deadline := time.Now().Add(5 * time.Second)
	var final RunResult
	for time.Now().Before(deadline) {
		_, rRaw := testRequest(t, open.Connection, "GET", "/agents/runs/"+accepted.Run.RunID, "", nil)
		_ = json.Unmarshal(rRaw, &final)
		if final.Status == "completed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if final.Status != "completed" || final.Text != "Hello writer" || final.Completion == nil {
		t.Fatalf("run did not complete: %+v", final)
	}
	// Replay identical commandId returns completed result; different input returns 409
	if status, _ := testRequest(t, open.Connection, "POST", "/agents/sessions/"+sess.Ref.SessionID+"/runs", "", map[string]any{"commandId": "cmd-1", "input": map[string]any{"text": "Different"}}); status != 409 {
		t.Fatalf("conflicting commandId status = %d", status)
	}
	if status, raw := testRequest(t, open.Connection, "GET", "/agents/sessions/"+sess.Ref.SessionID+"/runs?commandId=cmd-1", "", nil); status != 200 || !strings.Contains(string(raw), "Hello writer") {
		t.Fatalf("lookup commandId: %d %s", status, raw)
	}
	if status, raw := testRequest(t, open.Connection, "GET", "/agents/sessions/"+sess.Ref.SessionID+"/history", "", nil); status != 200 || !strings.Contains(string(raw), "Hello writer") {
		t.Fatalf("history: %d %s", status, raw)
	}
	// SSE state event projection & pending question replay
	exec := &agentExecution{generation: "gen1", done: make(chan struct{})}
	exec.consume(agentevent.Event{Payload: agentevent.RunStarted{}})
	exec.consume(agentevent.Event{Payload: agentevent.InteractionRequested{Request: agentinteraction.InteractionRequest{ID: "q1", Kind: agentinteraction.InteractionAsk}}})
	close(exec.done)
	rec := httptest.NewRecorder()
	serveAgentEvents(rec, httptest.NewRequest("GET", "http://localhost/events", nil), exec, exec.receipt.Result)
	if !strings.Contains(rec.Body.String(), "event: interaction") || !strings.Contains(rec.Body.String(), `"q1"`) {
		t.Fatalf("SSE omitted pending interaction: %s", rec.Body.String())
	}
}

func TestHostAgentToolsIsolationAndConsumerCancellation(t *testing.T) {
	ctx := context.Background()
	m, projectID := testManager(t)
	plugRel := testInstall(t, m, testCandidate(t, m, projectID, "tool", "test.shared-tools", Plugin))
	// Broken plugin must not block unrelated healthy host tools
	brokenDir := filepath.Join(m.root, "plugins", "test.broken")
	_ = os.MkdirAll(brokenDir, 0o700)
	_ = os.WriteFile(filepath.Join(brokenDir, "installed.json"), []byte("{bad"), 0o600)

	for _, kind := range []string{config.AgentKindIDE, config.AgentKindGeneral, config.AgentKindInteractiveStory} {
		cfg := pluginTestConfig(t, m, projectID)
		if kind == config.AgentKindInteractiveStory {
			cfg.AgentPluginScope = config.AgentPluginScope{StoryID: "story", BranchID: "main"}
		}
		plugins, err := m.HostAgentTools(cfg, kind)
		if err != nil || plugins == nil {
			t.Fatalf("HostAgentTools(%s): %v %v", kind, plugins, err)
		}
		host := productagents.AgentHostCapabilities{PluginTools: plugins}
		runCtx, cancel := context.WithCancel(ctx)
		var def agent.Definition
		switch kind {
		case config.AgentKindIDE:
			def, _, err = productagents.BuildDefinitionWithCompositionForHost(runCtx, cfg, nil, prompts.IDEStoryTeller{}, host)
		case config.AgentKindGeneral:
			def, _, err = productagents.BuildGeneralDefinitionWithCompositionForHost(runCtx, cfg, nil, host)
		case config.AgentKindInteractiveStory:
			def, _, err = productagents.BuildInteractiveStoryDefinitionWithCompositionForHost(runCtx, cfg, nil, prompts.InteractiveStorySystemInstructionInput{}, host)
		}
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if _, err := def.Tools.PrepareTools(runCtx, agenttool.ToolRequest{}); err != nil {
			cancel()
			t.Fatal(err)
		}
		if len(m.RuntimeSnapshots()) != 0 {
			cancel()
			t.Fatal("schema inspection started plugin code")
		}
		def.Model, def.ModelIdentity = pluginCallingModel{}, agentschema.CapabilityIdentity{Kind: "test.plugin_model", Version: 1}
		owner, err := agent.New(runCtx, def)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		sess, err := owner.Session(runCtx, agentsession.Key{Namespace: "test", ID: kind})
		if err != nil {
			_ = owner.Close(ctx)
			cancel()
			t.Fatal(err)
		}
		run, err := sess.Run(runCtx, agent.Input{Text: "Count characters"})
		if err != nil {
			_ = owner.Close(ctx)
			cancel()
			t.Fatal(err)
		}
		res, err := run.Wait(runCtx)
		snap, snapErr := sess.Snapshot(runCtx)
		_ = owner.Close(ctx)
		cancel()
		if err != nil || snapErr != nil || res.Status != agentschema.ResultCompleted || len(snap.RecentRuns) == 0 || !strings.Contains(snap.RecentRuns[0].Output, `"value":3`) {
			t.Fatalf("host tool (%s) status=%v snap=%+v err=%v", kind, res.Status, snap.RecentRuns, err)
		}
	}

	_ = os.RemoveAll(brokenDir)
	// Consumer release cancels owned image generation
	imgHost := &resourceTestHost{project: projectID, profile: "img", image: resourcePNG(t), blocking: true, entered: make(chan struct{})}
	m.ConfigureResources(imgHost)
	dev := testSource(t, m, projectID, "cons-plug", "tool", "test.consumer-plug", Plugin)
	_, layout, _ := m.registry.Resolve(projectID, true)
	mp := filepath.Join(layout.ContentRoot, "cons-plug", "denova.plugin.json")
	var mf Manifest
	_ = readJSON(mp, &mf)
	mf.Permissions.Required = []string{"images.generate", "assets.read"}
	mf.Contributes.Tools = nil
	mf.Contributes.Toolsets = nil
	_ = writeJSON(mp, mf)
	cand, err := m.CheckDevelopment(dev.ID)
	if err != nil {
		t.Fatal(err)
	}
	cRel := testInstall(t, m, cand)
	cid := uuid.NewString()
	act, err := m.ActivatePlugin(ctx, ActivatePlugin{
		ConsumerID: cid, PluginID: cRel.Manifest.ID, ReleaseID: cRel.Ref.ReleaseID,
		Scope: Scope{Kind: "project", ProjectID: projectID}, OpenOptions: OpenOptions{ParentOrigin: "http://127.0.0.1:15173"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if status, data := testRequest(t, act.Connection, "POST", "/images/generations", "", ImageRequest{CommandID: "c-img", ModelID: "img", Prompt: "Sky"}); status != 202 {
		t.Fatalf("start image: %d %s", status, data)
	}
	<-imgHost.entered
	if err := m.ReleaseConsumer(ctx, act.ID, cid); err != nil {
		t.Fatal(err)
	}
	// Also verify plugin identity changes when settings change
	cfg := pluginTestConfig(t, m, projectID)
	t1, _ := m.HostAgentTools(cfg, config.AgentKindIDE)
	doc, _ := m.PackageConfiguration(plugRel.Ref, "en-US")
	_, _ = m.SavePackageConfiguration(Plugin, plugRel.Manifest.ID, "en-US", ConfigurationInput{ExpectedRevision: doc.Revision, ReleaseID: plugRel.Ref.ReleaseID, Overrides: map[string]any{"enabled": true}})
	t2, _ := m.HostAgentTools(cfg, config.AgentKindIDE)
	if t1.Identity().ConfigHash == t2.Identity().ConfigHash {
		t.Fatal("host toolset identity did not change after settings update")
	}
}
