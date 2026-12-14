package platform

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstanceIsolationSandboxBackendAndUpgradeLifecycle(t *testing.T) {
	ctx := context.Background()
	m, projectID := testManager(t)
	release := testInstall(t, m, testCandidate(t, m, projectID, "static", "test.storage", Game))
	var runtimes []RuntimeSnapshot
	for _, title := range []string{"First", "Second"} {
		inst, err := m.CreateInstance(CreateInstance{GameID: release.Manifest.ID, ReleaseID: release.Ref.ReleaseID, ProjectID: projectID, Title: title})
		if err != nil {
			t.Fatal(err)
		}
		rt, err := m.OpenInstance(ctx, inst.ID, OpenOptions{ParentOrigin: "http://127.0.0.1:15173", Locale: "zh-CN", Theme: "light"})
		if err != nil {
			t.Fatal(err)
		}
		runtimes = append(runtimes, rt)
	}
	first, second := runtimes[0], runtimes[1]
	if first.Connection.Token == second.Connection.Token || first.Connection.BaseURL == second.Connection.BaseURL {
		t.Fatal("instances share credentials or origin")
	}
	if status, data := testRequest(t, first.Connection, "PUT", "/game-data/file?path=state.json", "", map[string]any{"path": "state.json", "content": `{"value":1}`, "expectedRevision": nil}); status != 200 {
		t.Fatalf("save: %d %s", status, data)
	}
	if status, _ := testRequest(t, second.Connection, "GET", "/game-data/file?path=state.json", "", nil); status != 404 {
		t.Fatalf("other instance read save: %d", status)
	}
	if status, _ := testRequest(t, Connection{BaseURL: second.Connection.BaseURL, Token: first.Connection.Token}, "GET", "/context", "", nil); status != 403 {
		t.Fatalf("cross-instance token accepted: %d", status)
	}
	if status, _ := testRequest(t, first.Connection, "GET", "/context", "http://malicious.example", nil); status != 403 {
		t.Fatalf("foreign origin accepted: %d", status)
	}
	if status, _ := testRequest(t, first.Connection, "PUT", "/game-data/file?path=state.json", "", map[string]any{"path": "state.json", "content": "overwrite", "expectedRevision": nil}); status != 409 {
		t.Fatalf("stale save overwrote content: %d", status)
	}
	// Disable stops active runtime and preserves save after re-enable
	if err := m.SetAvailability(ctx, Game, release.Manifest.ID, PackageAvailability{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if len(m.RuntimeSnapshots()) != 0 {
		t.Fatalf("disabled game runtime stayed active: %+v", m.RuntimeSnapshots())
	}
	if err := m.SetAvailability(ctx, Game, release.Manifest.ID, PackageAvailability{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	reopened, err := m.OpenInstance(ctx, first.ID, OpenOptions{ParentOrigin: "http://127.0.0.1:15173"})
	if err != nil {
		t.Fatal(err)
	}
	if status, data := testRequest(t, reopened.Connection, "GET", "/game-data/file?path=state.json", "", nil); status != 200 || !strings.Contains(string(data), "value") {
		t.Fatalf("save lost after disable/reopen: %d %s", status, data)
	}
	// Node backend game POST & persistent save across restart
	beRel := testInstall(t, m, testCandidate(t, m, projectID, "backend", "test.backend", Game))
	beInst, err := m.CreateInstance(CreateInstance{GameID: beRel.Manifest.ID, ReleaseID: beRel.Ref.ReleaseID, Title: "Backend"})
	if err != nil {
		t.Fatal(err)
	}
	opts := OpenOptions{ParentOrigin: "http://127.0.0.1:15173"}
	beOpen, err := m.OpenInstance(ctx, beInst.ID, opts)
	if err != nil {
		t.Fatal(err)
	}
	if status, data := testRequest(t, Connection{BaseURL: beOpen.ViewURL}, "POST", "increment", strings.TrimSuffix(beOpen.Connection.BaseURL, "/api/platform/v1"), map[string]any{}); status != 200 {
		t.Fatalf("backend POST: %d %s", status, data)
	}
	_ = m.Stop(ctx, beInst.ID)
	beOpen, err = m.OpenInstance(ctx, beInst.ID, opts)
	if err != nil {
		t.Fatal(err)
	}
	if status, data := testRequest(t, Connection{BaseURL: beOpen.ViewURL}, "GET", "state", "", nil); status != 200 || !strings.Contains(string(data), `"value":1`) {
		t.Fatalf("backend save lost: %d %s", status, data)
	}
	// Reauthorization / permission change revokes old runtime credentials
	if err := m.SetPackagePermissions(ctx, Game, release.Manifest.ID, PackagePermissions{ReleaseID: release.Ref.ReleaseID, Grants: []string{"gameData", "tools.invoke"}}); err != nil {
		t.Fatal(err)
	}
	if len(m.RuntimeSnapshots()) != 1 {
		t.Fatalf("reauthorized runtime not stopped: %+v", m.RuntimeSnapshots())
	}
}

func TestConfigurationSettingsUpgradeAndRuntimeSettingsCAS(t *testing.T) {
	ctx := context.Background()
	m, projectID := testManager(t)
	// Parse/validate TOML bounds & merge
	if _, err := parseConfiguration([]byte(`n = 9007199254740993`)); err == nil {
		t.Fatal("unsafe JS int accepted")
	}
	// Install plugin with settings and optional settings.write permission
	dev := testSource(t, m, projectID, "cfg-plug", "tool", "test.cfg-plug", Plugin)
	_, layout, _ := m.registry.Resolve(projectID, true)
	mp := filepath.Join(layout.ContentRoot, "cfg-plug", "denova.plugin.json")
	var manifest Manifest
	_ = readJSON(mp, &manifest)
	manifest.Permissions.Optional = []string{"settings.write"}
	_ = writeJSON(mp, manifest)
	cand, err := m.CheckDevelopment(dev.ID)
	if err != nil {
		t.Fatal(err)
	}
	rel := testInstall(t, m, cand, "settings.write")
	doc, err := m.PackageConfiguration(rel.Ref, "en-US")
	if err != nil || doc.Form == nil || doc.Values["enabled"] != false {
		t.Fatalf("initial settings: %+v %v", doc, err)
	}
	saved, err := m.SavePackageConfiguration(Plugin, rel.Manifest.ID, "en-US", ConfigurationInput{
		ExpectedRevision: doc.Revision, ReleaseID: rel.Ref.ReleaseID, Overrides: map[string]any{"enabled": true},
	})
	if err != nil || saved.Values["enabled"] != true {
		t.Fatalf("save settings: %+v %v", saved, err)
	}
	// Stale revision rejected
	if _, err := m.SavePackageConfiguration(Plugin, rel.Manifest.ID, "en-US", ConfigurationInput{
		ExpectedRevision: doc.Revision, ReleaseID: rel.Ref.ReleaseID, Overrides: map[string]any{"enabled": false},
	}); err == nil {
		t.Fatal("stale settings revision accepted")
	}
	// Runtime /settings GET & PUT with CAS and frozen active context
	rt, err := m.ActivatePlugin(ctx, ActivatePlugin{
		PluginID: rel.Manifest.ID, ReleaseID: rel.Ref.ReleaseID,
		Scope: Scope{Kind: "project", ProjectID: projectID}, OpenOptions: OpenOptions{ParentOrigin: "http://127.0.0.1:15173"},
	})
	if err != nil {
		t.Fatal(err)
	}
	status, raw := testRequest(t, rt.Connection, "GET", "/settings", "", nil)
	if status != 200 {
		t.Fatalf("runtime GET /settings: %d %s", status, raw)
	}
	var rtDoc ConfigurationDocument
	_ = json.Unmarshal(raw, &rtDoc)
	status, raw = testRequest(t, rt.Connection, "PUT", "/settings", "", ConfigurationInput{
		ExpectedRevision: rtDoc.Revision, ReleaseID: rel.Ref.ReleaseID, Overrides: map[string]any{"enabled": false},
	})
	if status != 200 {
		t.Fatalf("runtime PUT /settings: %d %s", status, raw)
	}
	// Active runtime context remains frozen until restart
	_, ctxRaw := testRequest(t, rt.Connection, "GET", "/context", "", nil)
	if !strings.Contains(string(ctxRaw), `"enabled":true`) {
		t.Fatalf("active runtime context mutated: %s", ctxRaw)
	}
	// Corrupt settings file keeps editor open with Problem and allows repair
	_ = os.WriteFile(m.settingsPath(rel.Ref), []byte("invalid = ["), 0o600)
	broken, err := m.PackageConfiguration(rel.Ref, "en-US")
	if err != nil || broken.Problem == nil {
		t.Fatalf("broken settings not reported: %+v %v", broken, err)
	}
	if _, err := m.SavePackageConfiguration(Plugin, rel.Manifest.ID, "en-US", ConfigurationInput{
		ExpectedRevision: broken.Revision, ReleaseID: rel.Ref.ReleaseID, Overrides: map[string]any{"enabled": true},
	}); err != nil {
		t.Fatalf("repair settings failed: %v", err)
	}
	// CandidateSetup projects model requirements
	agentCand := testCandidate(t, m, projectID, "agent", "test.agent-setup", Game)
	setup, err := m.CandidateSetup(agentCand.ID, "en-US")
	if err != nil || len(setup.Models) != 1 || setup.Models[0].Key != "local:writer" {
		t.Fatalf("candidate setup models = %+v %v", setup.Models, err)
	}
}
