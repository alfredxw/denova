package config

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestImageAPIProfileSharedEndpointAndDrafts(t *testing.T) {
	cfg := &Config{
		ImageAPIEndpoints: []ImageAPIEndpointSettings{{
			ID: "shared", Provider: ImageProviderOpenAI, Protocol: ImageProtocolOpenAI,
			APIKey: "shared-key", BaseURL: "https://images.example/v1",
		}},
		ImageAPIProfiles: []ImageAPIProfileSettings{
			{ID: "cover", EndpointID: "shared", Model: "cover-m"},
			{ID: "comfy", Provider: ImageProviderComfyUI, BaseURL: "http://127.0.0.1:8188"},
		},
	}
	cover, err := ResolveImageAPIProfile(cfg, "cover")
	if err != nil || cover.APIKey != "shared-key" || cover.BaseURL != "https://images.example/v1" || cover.Model != "cover-m" {
		t.Fatalf("resolved cover = %#v, %v", cover, err)
	}
	draft, err := ResolveImageAPIProfileEndpointDraft(cfg,
		ImageAPIEndpointSettings{ID: "shared", Provider: ImageProviderOpenAI, Protocol: ImageProtocolOpenAI, BaseURL: "https://new.example/v1", APIKey: "new-key"},
		ImageAPIProfileSettings{ID: "cover", EndpointID: "shared", Model: "cover-m"},
	)
	if err != nil || draft.BaseURL != "https://new.example/v1" || draft.APIKey != "new-key" {
		t.Fatalf("endpoint draft = %#v, %v", draft, err)
	}
	comfyDraft := ImageAPIProfileSettings{ID: "comfy", Provider: ImageProviderComfyUI}
	conn, err := ResolveImageAPIProfileConnectionDraft(cfg, comfyDraft)
	if err != nil || conn.Protocol != ImageProtocolComfyUI || conn.ComfyUI.WorkflowMode != ComfyUIWorkflowRemote {
		t.Fatalf("connection draft = %#v, %v", conn, err)
	}
	if _, err := ResolveImageAPIProfileDraft(cfg, comfyDraft); !errors.Is(err, ErrComfyUIWorkflowMissing) {
		t.Fatalf("generation draft without workflow = %v", err)
	}
}

func TestComfyUIWorkflowBindingsAndRoundTrip(t *testing.T) {
	workflow := `{"1":{"class_type":"Example","inputs":{"seed":9007199254740993}}}`
	profile := ImageAPIProfileSettings{
		ID: "comfy", Provider: ImageProviderComfyUI,
		ComfyUI: &ComfyUIProfileSettings{
			WorkflowMode: ComfyUIWorkflowRemote, Workflow: workflow, WorkflowName: "Saved",
			WorkflowID: "wf-1", WorkflowPath: "folder/saved.json",
			Bindings: &ComfyUIBindings{
				Prompt: &ComfyUIInputBinding{NodeID: " 2 ", InputName: " text "},
				Count:  &ComfyUIInputBinding{NodeID: "4", InputName: "batch_size"},
			},
		},
	}
	resolved, err := ResolveImageAPIProfile(&Config{DefaultImageAPIProfileID: "comfy", ImageAPIProfiles: []ImageAPIProfileSettings{profile}}, "")
	if err != nil || resolved.ComfyUI.Bindings.Prompt.NodeID != "2" || resolved.ComfyUI.Bindings.Prompt.InputName != "text" {
		t.Fatalf("resolved ComfyUI = %#v, %v", resolved.ComfyUI, err)
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := WriteSettingsFile(path, Settings{ImageAPIProfiles: []ImageAPIProfileSettings{profile}}); err != nil {
		t.Fatal(err)
	}
	loaded, err := ReadSettingsFile(path)
	if err != nil || len(loaded.ImageAPIProfiles) != 1 || loaded.ImageAPIProfiles[0].ComfyUI.Workflow != workflow || loaded.ImageAPIProfiles[0].ComfyUI.Bindings.Count.InputName != "batch_size" {
		t.Fatalf("reloaded ComfyUI = %#v, %v", loaded.ImageAPIProfiles, err)
	}
}
