package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"denova/config"

	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agenttool "github.com/alfredxw/denova/agent/tool"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
)

func TestDenovaPermissionPolicyEvaluateAndRemember(t *testing.T) {
	bashReq := func(args string) agentpermission.PermissionRequest {
		return agentpermission.PermissionRequest{
			Tool: "bash", Arguments: json.RawMessage(args),
			Descriptor: agenttool.ToolDescriptor{Source: agenttool.ToolSourceShell, MutationScope: agenttool.ToolMutationWorkspace, Recovery: agenttool.ToolRecoveryNonIdempotent},
		}
	}

	// 1. Critical shell commands blocked even in FullAccess; non-interactive blocks prompts; trajectory read allowed.
	fullPol, _ := NewPermissionPolicy(PermissionConfig{Mode: config.AgentApprovalFullAccess, Workspace: t.TempDir(), GOOS: "linux"})
	if d, err := fullPol.Evaluate(context.Background(), agentpermission.PermissionRequest{
		Tool: "bash", Arguments: json.RawMessage(`{"command":"rm -rf /"}`),
		Descriptor: agenttool.ToolDescriptor{Source: agenttool.ToolSourceShell, MutationScope: agenttool.ToolMutationExternal},
	}); err != nil || d.Kind != agentpermission.PermissionBlock {
		t.Fatalf("critical command decision=%#v err=%v", d, err)
	}
	if d, err := fullPol.Evaluate(context.Background(), agentpermission.PermissionRequest{Tool: "read", Arguments: json.RawMessage(`{"path":"trajectory://index"}`)}); err != nil || d.Kind != agentpermission.PermissionAllow {
		t.Fatalf("trajectory decision=%#v err=%v", d, err)
	}
	nonIntPol, _ := NewPermissionPolicy(PermissionConfig{Mode: config.AgentApprovalAsk, Workspace: t.TempDir(), GOOS: "linux", NonInteractive: true})
	if d, err := nonIntPol.Evaluate(context.Background(), bashReq(`{"command":"go test ./..."}`)); err != nil || d.Kind != agentpermission.PermissionBlock || d.Details.CanRemember || d.Reason.Chinese == "" || d.Reason.English == "" {
		t.Fatalf("non-interactive decision=%#v err=%v", d, err)
	}

	// 2. Remember persists rule, applies immediately, keeps identity stable across reopen.
	ws := t.TempDir()
	var durable []config.AgentApprovalRule
	load := func(context.Context) ([]config.AgentApprovalRule, error) { return append([]config.AgentApprovalRule(nil), durable...), nil }
	persist := func(_ context.Context, rule config.AgentApprovalRule) error { durable = config.NormalizeAgentApprovalRules(append(durable, rule)); return nil }
	pol, err := NewPermissionPolicy(PermissionConfig{
		Mode: config.AgentApprovalAsk, ProjectID: "p1", Workspace: ws, GOOS: "linux",
		LoadRules: load, PersistRule: persist, clock: func() time.Time { return time.Unix(100, 0).UTC() },
	})
	if err != nil {
		t.Fatal(err)
	}
	req := bashReq(`{"command":"go test ./..."}`)
	before := pol.Identity()
	if d, err := pol.Evaluate(context.Background(), req); err != nil || d.Kind != agentpermission.PermissionAsk || d.Reason.Chinese == "" || d.Reason.English == "" {
		t.Fatalf("initial=%#v err=%v", d, err)
	}
	res, err := pol.Resolve(context.Background(), agentpermission.PermissionResolveRequest{
		Request: req, Resolution: agentinteraction.InteractionResolution{Permission: agentinteraction.PermissionRemember},
	})
	if err != nil || !res.Allowed || !res.Remembered || len(durable) != 1 || durable[0].ToolName != "bash" || durable[0].ApprovedArgsHash == "" {
		t.Fatalf("resolved=%#v durable=%#v err=%v", res, durable, err)
	}
	if d, err := pol.Evaluate(context.Background(), req); err != nil || d.Kind != agentpermission.PermissionAllow || pol.Identity() != before {
		t.Fatalf("same-run=%#v err=%v", d, err)
	}
	reopened, _ := NewPermissionPolicy(PermissionConfig{Mode: config.AgentApprovalAsk, ProjectID: "p1", Workspace: ws, GOOS: "linux", Rules: durable, LoadRules: load, PersistRule: persist})
	if d, err := reopened.Evaluate(context.Background(), req); err != nil || d.Kind != agentpermission.PermissionAllow || reopened.Identity() != before {
		t.Fatalf("reopened=%#v err=%v", d, err)
	}

	// 3. Failed persist must not authorize; conflicting deterministic rule id rejected before persist.
	failPol, _ := NewPermissionPolicy(PermissionConfig{Mode: config.AgentApprovalAsk, ProjectID: "p1", Workspace: ws, GOOS: "linux", PersistRule: func(context.Context, config.AgentApprovalRule) error { return errors.New("disk full") }})
	if _, err := failPol.Resolve(context.Background(), agentpermission.PermissionResolveRequest{Request: req, Resolution: agentinteraction.InteractionResolution{Permission: agentinteraction.PermissionRemember}}); err == nil {
		t.Fatal("expected persist failure")
	}
	if d, err := failPol.Evaluate(context.Background(), req); err != nil || d.Kind != agentpermission.PermissionAsk {
		t.Fatalf("post-failure decision=%#v err=%v", d, err)
	}

	conflictRule := durable[0]
	conflictRule.ProjectID = "other-project"
	persisted := false
	conflictPol, _ := NewPermissionPolicy(PermissionConfig{
		Mode: config.AgentApprovalAsk, ProjectID: "p1", Workspace: ws, GOOS: "linux",
		Rules: []config.AgentApprovalRule{conflictRule}, PersistRule: func(context.Context, config.AgentApprovalRule) error { persisted = true; return nil },
	})
	if _, err := conflictPol.Resolve(context.Background(), agentpermission.PermissionResolveRequest{Request: req, Resolution: agentinteraction.InteractionResolution{Permission: agentinteraction.PermissionRemember}}); err == nil || persisted {
		t.Fatalf("conflict should fail before persist: persisted=%t err=%v", persisted, err)
	}
}
