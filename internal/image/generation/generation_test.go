package generation

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"denova/config"
)

func TestComfyUIWorkflowDiscoveryLoadAndBindings(t *testing.T) {
	wfMap := func() map[string]any {
		return map[string]any{
			"1": map[string]any{"class_type": "CheckpointLoaderSimple", "inputs": map[string]any{"ckpt_name": "model.safetensors"}},
			"2": map[string]any{"class_type": "CLIPTextEncode", "_meta": map[string]any{"title": "Positive Prompt"}, "inputs": map[string]any{"text": "saved positive", "clip": []any{"1", 1}}},
			"3": map[string]any{"class_type": "CLIPTextEncode", "_meta": map[string]any{"title": "Negative Prompt"}, "inputs": map[string]any{"text": "saved negative", "clip": []any{"1", 1}}},
			"4": map[string]any{"class_type": "EmptyLatentImage", "inputs": map[string]any{"width": 512, "height": 512, "batch_size": 1}},
			"5": map[string]any{"class_type": "KSampler", "inputs": map[string]any{"seed": json.Number("9007199254740993"), "steps": 20, "cfg": 7.0, "positive": []any{"2", 0}, "negative": []any{"3", 0}, "latent_image": []any{"4", 0}}},
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/userdata" && r.URL.Query().Get("dir") == "workflows":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"path": "ready.json", "modified": 100}, {"path": "stale.json", "modified": 300}, {"path": "never-run.json", "modified": 100}, {"path": "invalid.json", "modified": 100}})
		case strings.HasSuffix(r.URL.Path, "/ready.json"):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "ready-workflow"})
		case strings.HasSuffix(r.URL.Path, "/stale.json"):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "stale-workflow"})
		case strings.HasSuffix(r.URL.Path, "/never-run.json"):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "never-run-workflow"})
		case strings.HasSuffix(r.URL.Path, "/invalid.json"):
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case r.URL.Path == "/api/jobs" && r.URL.Query().Get("workflow_id") == "ready-workflow":
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": []map[string]any{{"id": "ready-job", "status": "failed", "create_time": 200, "workflow_id": "ready-workflow"}}})
		case r.URL.Path == "/api/jobs" && r.URL.Query().Get("workflow_id") == "stale-workflow":
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": []map[string]any{{"id": "stale-job", "status": "completed", "create_time": 200, "workflow_id": "stale-workflow"}}})
		case r.URL.Path == "/api/jobs" && r.URL.Query().Get("workflow_id") == "never-run-workflow":
			_ = json.NewEncoder(w).Encode(map[string]any{"jobs": nil})
		case r.URL.Path == "/api/jobs/ready-job":
			_ = json.NewEncoder(w).Encode(map[string]any{"workflow": map[string]any{"prompt": wfMap()}})
		default:
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	adapter := NewComfyUIAdapter(server.Client())
	profile := config.ResolvedImageAPIProfile{BaseURL: server.URL}
	cat, err := adapter.DiscoverWorkflows(context.Background(), profile)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, wf := range cat.Workflows {
		got[wf.Path] = wf.Status
	}
	if want := map[string]string{"invalid.json": comfyUIWorkflowStatusInvalid, "never-run.json": comfyUIWorkflowStatusNotRun, "ready.json": comfyUIWorkflowStatusReady, "stale.json": comfyUIWorkflowStatusStale}; !reflect.DeepEqual(got, want) {
		t.Fatalf("statuses = %#v, want %#v", got, want)
	}

	snap, err := adapter.LoadWorkflow(context.Background(), profile, "ready.json")
	if err != nil || snap.Bindings == nil || snap.Bindings.Prompt == nil || snap.Bindings.Prompt.NodeID != "2" || snap.Bindings.Count.NodeID != "4" || len(snap.Candidates.Prompt) != 1 {
		t.Fatalf("unexpected workflow snapshot: %#v err=%v", snap, err)
	}
	raw, _ := json.Marshal(wfMap())
	prepared, err := prepareUploadedComfyUIWorkflow(config.ComfyUIProfileSettings{WorkflowMode: config.ComfyUIWorkflowRemote, Workflow: string(raw), Bindings: snap.Bindings}, GenerateRequest{Prompt: "runtime prompt", N: 3, Size: "768x1024"})
	if err != nil || prepared["2"].(map[string]any)["inputs"].(map[string]any)["text"] != "runtime prompt" || prepared["4"].(map[string]any)["inputs"].(map[string]any)["batch_size"] != 3 || prepared["5"].(map[string]any)["inputs"].(map[string]any)["seed"] == json.Number("9007199254740993") {
		t.Fatalf("unexpected remote workflow preparation: %#v err=%v", prepared, err)
	}
	apiWF, err := prepareUploadedComfyUIWorkflow(config.ComfyUIProfileSettings{WorkflowMode: config.ComfyUIWorkflowAPI, Workflow: string(raw)}, GenerateRequest{Prompt: "api prompt", N: 2, Size: "768x1024"})
	if err != nil || apiWF["2"].(map[string]any)["inputs"].(map[string]any)["text"] != "api prompt" || apiWF["4"].(map[string]any)["inputs"].(map[string]any)["width"] != 768 {
		t.Fatalf("unexpected api workflow preparation: %#v err=%v", apiWF, err)
	}

	ambig, _ := parseComfyUIWorkflow(raw)
	ambig["6"] = map[string]any{"class_type": "CLIPTextEncode", "inputs": map[string]any{"text": "second positive", "clip": []any{"1", 1}}}
	ambig["5"].(map[string]any)["inputs"].(map[string]any)["positive"] = []any{"7", 0}
	ambig["7"] = map[string]any{"class_type": "ConditioningCombine", "inputs": map[string]any{"conditioning_1": []any{"2", 0}, "conditioning_2": []any{"6", 0}}}
	if b, c := analyzeComfyUIBindings(ambig); b == nil || b.Prompt != nil || len(c.Prompt) != 2 {
		t.Fatalf("ambiguous prompt should require manual selection: %#v %#v", b, c)
	}
}

func TestImageEditsDeliverSourcesReferencesAndSelection(t *testing.T) {
	var pngData bytes.Buffer
	src := image.NewNRGBA(image.Rect(0, 0, 8, 12))
	src.SetNRGBA(2, 3, color.NRGBA{R: 255, A: 255})
	_ = png.Encode(&pngData, src)
	encoded := base64.StdEncoding.EncodeToString(pngData.Bytes())

	for _, protocol := range []string{config.ImageProtocolOpenAI, config.ImageProtocolGemini, config.ImageProtocolArk, config.ImageProtocolXAI} {
		t.Run(protocol, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				if protocol == config.ImageProtocolGemini {
					parts := body["contents"].([]any)[0].(map[string]any)["parts"].([]any)
					if len(parts) != 3 || parts[1].(map[string]any)["inlineData"].(map[string]any)["data"] != encoded {
						t.Errorf("missing Gemini source/reference")
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": encoded}}}}}}})
					return
				}
				key := "images"
				if protocol == config.ImageProtocolArk {
					key = "image"
				}
				if len(body[key].([]any)) != 2 {
					t.Errorf("source or reference omitted")
				}
				if protocol == config.ImageProtocolOpenAI {
					maskURL := body["mask"].(map[string]any)["image_url"].(string)
					maskBytes, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(maskURL, "data:image/png;base64,"))
					mask, _ := png.Decode(bytes.NewReader(maskBytes))
					_, _, _, in := mask.At(3, 4).RGBA()
					_, _, _, out := mask.At(0, 0).RGBA()
					if r.URL.Path != "/images/edits" || in != 0 || out != 65535 {
						t.Errorf("wrong OpenAI edit endpoint or mask")
					}
				}
				if protocol == config.ImageProtocolXAI && r.URL.Path != "/images/edits" {
					t.Errorf("wrong xAI endpoint")
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"b64_json": encoded}}})
			}))
			defer server.Close()
			req := GenerateRequest{Prompt: "Change the dialogue.", N: 1, Images: []InputImage{{pngData.Bytes(), "image/png"}, {pngData.Bytes(), "image/png"}}, Selection: &ImageRegion{X: .25, Y: .25, Width: .5, Height: .5}}
			prepared, err := prepareImageEdit(req, protocol)
			if err != nil {
				t.Fatal(err)
			}
			svc := &Service{httpClient: server.Client()}
			res, err := svc.generateProtocol(context.Background(), config.ResolvedImageAPIProfile{BaseURL: server.URL, Model: "test", Protocol: protocol}, prepared)
			if err != nil || len(res.Images) != 1 || !bytes.Equal(res.Images[0].Data, pngData.Bytes()) {
				t.Fatalf("edit failed: %v %+v", err, res)
			}
		})
	}
}

func TestDefaultClientsConfigureBoundedTimeouts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		client *http.Client
	}{
		{"service", NewService().client()},
		{"nil_service", (*Service)(nil).client()},
		{"comfyui_default", NewComfyUIAdapter(nil).httpClient},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.client == nil || tc.client.Timeout != DefaultRequestTimeout {
				t.Fatalf("client timeout = %v, want %v", tc.client, DefaultRequestTimeout)
			}
			tr, ok := tc.client.Transport.(*http.Transport)
			if !ok || tr == nil {
				t.Fatalf("expected *http.Transport, got %T", tc.client.Transport)
			}
			if tr == http.DefaultTransport {
				t.Fatal("image transport must not reuse or mutate process-wide http.DefaultTransport")
			}
			if tr.ResponseHeaderTimeout != DefaultResponseHeaderTimeout || tr.TLSHandshakeTimeout == 0 || tr.DialContext == nil {
				t.Fatalf("incomplete transport timeouts: header=%v tls=%v dial=%v", tr.ResponseHeaderTimeout, tr.TLSHandshakeTimeout, tr.DialContext != nil)
			}
			if tr.HTTP2 == nil || tr.HTTP2.SendPingTimeout == 0 || tr.HTTP2.PingTimeout == 0 {
				t.Fatalf("expected HTTP/2 ping timeouts configured, got %+v", tr.HTTP2)
			}
		})
	}
}

func TestComfyUIWaitForHistoryRespectsDeadlineAndPollTimeout(t *testing.T) {
	t.Run("overall_deadline", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}))
		t.Cleanup(server.Close)

		adapter := NewComfyUIAdapter(server.Client())
		adapter.historyTimeout = 80 * time.Millisecond
		adapter.pollInterval = 10 * time.Millisecond
		started := time.Now()
		_, err := adapter.waitForHistory(context.Background(), config.ResolvedImageAPIProfile{BaseURL: server.URL}, "stalled-job")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded, got %v", err)
		}
		if elapsed := time.Since(started); elapsed > 2*time.Second {
			t.Fatalf("waitForHistory exceeded bounded deadline: %v", elapsed)
		}
	})

	t.Run("per_poll_request_timeout", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		t.Cleanup(server.Close)

		adapter := NewComfyUIAdapter(server.Client())
		adapter.historyTimeout = 5 * time.Second
		adapter.pollRequestTimeout = 60 * time.Millisecond
		adapter.pollInterval = 10 * time.Millisecond
		started := time.Now()
		_, err := adapter.waitForHistory(context.Background(), config.ResolvedImageAPIProfile{BaseURL: server.URL}, "hung-poll")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected per-poll DeadlineExceeded, got %v", err)
		}
		if elapsed := time.Since(started); elapsed > 2*time.Second {
			t.Fatalf("per-poll timeout waited too long: %v", elapsed)
		}
	})
}
