package skillassembly

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"denova/config"
	"denova/internal/agents/prompts"
)

func TestBuildAdvertisesEffectiveCatalogAndLoadsSkillByName(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	skillsDir, ws := filepath.Join(root, "builtin-skills"), filepath.Join(root, "workspace")
	_ = os.MkdirAll(ws, 0o755)
	for _, s := range [][3]string{
		{"alpha", "Pinned routing guidance.", "Always use alpha."},
		{"beta", "General routing guidance.", "Always use beta."},
		{"blocked", "Unavailable guidance.", "Never load this."},
	} {
		dir := filepath.Join(skillsDir, s[0])
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+s[0]+"\ndescription: "+s[1]+"\n---\n\n"+s[2]+"\n"), 0o644)
	}
	cfg := &config.Config{
		SkillsDir: skillsDir, DenovaDir: filepath.Join(root, "data"), Workspace: ws,
		AgentSkills: config.AgentSkillSettings{General: config.AgentSkillOverride{"alpha": true, "blocked": false}},
	}
	base, err := prompts.ComposeBuiltinSystemInstruction(cfg, config.AgentKindGeneral, "general", ws, "test_base", "Test workflow", "exercise Skill assembly", "Follow the user request.")
	if err != nil {
		t.Fatal(err)
	}
	asm, err := Build(ctx, cfg, config.AgentKindGeneral, true, config.ResolvedAgentToolSettings{config.AgentToolSkills: true}, base)
	if err != nil {
		t.Fatal(err)
	}
	prompt := asm.SystemPrompt.Instruction()
	if !strings.Contains(prompt, "- alpha: Pinned routing guidance.") || !strings.Contains(prompt, "- beta: General routing guidance.") ||
		strings.Contains(prompt, "- blocked:") || strings.Contains(prompt, "action `list`") {
		t.Fatalf("unexpected prompt:\n%s", prompt)
	}
	if len(asm.Tools) != 1 || len(asm.ReadAdapters) != 1 {
		t.Fatalf("tools=%d adapters=%d", len(asm.Tools), len(asm.ReadAdapters))
	}
	info, err := asm.Tools[0].Tool.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := info.ParamsOneOf.ToJSONSchema()
	if err != nil {
		t.Fatal(err)
	}
	_, hasName := schema.Properties.Get("name")
	_, hasAction := schema.Properties.Get("action")
	if info.Name != "skill" || len(schema.OneOf) != 0 || schema.Properties.Len() != 1 || !hasName || hasAction || !slices.Contains(schema.Required, "name") {
		t.Fatalf("schema=%#v", schema)
	}
	res, err := asm.Tools[0].Tool.Run(ctx, `{"name":"beta"}`)
	if err != nil || !strings.Contains(res.ModelContent, "# Skill: beta") || !strings.Contains(res.ModelContent, "Always use beta.") {
		t.Fatalf("result=%q err=%v", res.ModelContent, err)
	}
}
