package generation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"denova/config"
	"denova/internal/bailian"
)

func bailianTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, img); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func bailianTestInput(t *testing.T) InputImage {
	t.Helper()
	return InputImage{Data: bailianTestPNG(t), MIMEType: "image/png"}
}

func TestBailianOpenAIAdapterUsesNativeMultimodalEndpoint(t *testing.T) {
	pngData := bailianTestPNG(t)
	var mu sync.Mutex
	var paths []string
	var bodies []map[string]any
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/services/aigc/multimodal-generation/generation":
			if got := r.Header.Get("Authorization"); got != "Bearer sk-sp-test" {
				t.Errorf("authorization = %q", got)
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode body: %v", err)
			}
			mu.Lock()
			paths = append(paths, r.URL.Path)
			bodies = append(bodies, body)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{"choices": []map[string]any{{
					"message": map[string]any{"content": []map[string]any{{"image": server.URL + "/result.png"}}},
				}}},
			})
		case "/result.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngData)
		default:
			t.Errorf("unexpected path = %q", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter := NewBailianOpenAIAdapter(server.Client())
	profile := config.ResolvedImageAPIProfile{
		ProfileID: "qwen", Provider: config.ImageProviderBailian,
		Protocol: config.ImageProtocolBailianOpenAI, BaseURL: server.URL, APIKey: "sk-sp-test", Model: "qwen-image-3.0-pro",
	}
	seed := int64(7)
	extend := false
	result, err := adapter.Generate(context.Background(), profile, GenerateRequest{
		Prompt: "a lighthouse", N: 2, Size: "1280x720", NegativePrompt: "blurry",
		Seed: &seed, PromptExtend: &extend,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Images) != 1 || result.Images[0].MIMEType != "image/png" || !bytes.Equal(result.Images[0].Data, pngData) {
		t.Fatalf("result = %#v", result)
	}
	if len(bodies) != 1 {
		t.Fatalf("requests = %d", len(bodies))
	}
	body := bodies[0]
	if body["model"] != "qwen-image-3.0-pro" {
		t.Fatalf("request body = %#v", body)
	}
	messages := body["input"].(map[string]any)["messages"].([]any)
	content := messages[0].(map[string]any)["content"].([]any)
	if len(content) != 1 || content[0].(map[string]any)["text"] != "a lighthouse" {
		t.Fatalf("content = %#v", content)
	}
	parameters := body["parameters"].(map[string]any)
	if parameters["size"] != "1280*720" || parameters["n"] != float64(2) ||
		parameters["negative_prompt"] != "blurry" || parameters["seed"] != float64(7) || parameters["prompt_extend"] != false {
		t.Fatalf("parameters = %#v", parameters)
	}

	one := bailianTestInput(t)
	if _, err := adapter.Generate(context.Background(), profile, GenerateRequest{Prompt: "edit", N: 1, Images: []InputImage{one}}); err != nil {
		t.Fatal(err)
	}
	oneContent := bodies[1]["input"].(map[string]any)["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if len(oneContent) != 2 {
		t.Fatalf("single reference content = %#v", oneContent)
	}
	if image, ok := oneContent[1].(map[string]any)["image"].(string); !ok || !strings.HasPrefix(image, "data:image/png;base64,") {
		t.Fatalf("single reference image = %#v", oneContent[1])
	}

	two := bailianTestInput(t)
	if _, err := adapter.Generate(context.Background(), profile, GenerateRequest{Prompt: "edit", N: 1, Images: []InputImage{one, two}}); err != nil {
		t.Fatal(err)
	}
	twoContent := bodies[2]["input"].(map[string]any)["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if len(twoContent) != 3 {
		t.Fatalf("multiple reference content = %#v", twoContent)
	}
	if len(paths) != 3 {
		t.Fatalf("paths = %#v", paths)
	}
	for _, path := range paths {
		if path != "/api/v1/services/aigc/multimodal-generation/generation" {
			t.Fatalf("legacy Bailian protocol used unexpected path: %s", path)
		}
	}
}

func TestBailianOpenAIAdapterAcceptsAutoSizeAndDownloadsURL(t *testing.T) {
	pngData := bailianTestPNG(t)
	var body map[string]any
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/services/aigc/multimodal-generation/generation":
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode body: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{"choices": []map[string]any{{
					"message": map[string]any{"content": []map[string]any{{"image": server.URL + "/result.png"}}},
				}}},
			})
		case "/result.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngData)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter := NewBailianOpenAIAdapter(server.Client())
	profile := config.ResolvedImageAPIProfile{Provider: config.ImageProviderBailian, BaseURL: server.URL, APIKey: "sk-sp-test", Model: "qwen-image-3.0-pro"}
	result, err := adapter.Generate(context.Background(), profile, GenerateRequest{Prompt: "white", N: 1, Size: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	if body["parameters"].(map[string]any)["size"] != "auto" {
		t.Fatalf("size = %#v", body["parameters"])
	}
	if len(result.Images) != 1 || result.Images[0].Extension != "png" {
		t.Fatalf("downloaded result = %#v", result)
	}
}

func TestBailianOpenAIAdapterRejectsUnsupportedInputsAndMapsErrors(t *testing.T) {
	adapter := NewBailianOpenAIAdapter(nil)
	profile := config.ResolvedImageAPIProfile{Provider: config.ImageProviderBailian, BaseURL: "https://token-plan.cn-beijing.maas.aliyuncs.com", APIKey: "sk-sp-test", Model: "qwen-image-3.0-pro"}
	ctx := context.Background()
	if _, err := adapter.Generate(ctx, profile, GenerateRequest{Prompt: "x", N: 7}); !errors.Is(err, ErrImageCountOutOfRange) {
		t.Fatalf("n>6 error = %v", err)
	}
	tooMany := []InputImage{{Data: []byte("a")}, {Data: []byte("b")}, {Data: []byte("c")}, {Data: []byte("d")}}
	if _, err := adapter.Generate(ctx, profile, GenerateRequest{Prompt: "x", N: 1, Images: tooMany}); !errors.Is(err, ErrUnsupportedImageInput) {
		t.Fatalf("4 images error = %v", err)
	}
	if _, err := adapter.Generate(ctx, profile, GenerateRequest{Prompt: "x", N: 1, Mask: &InputImage{Data: []byte("mask")}}); !errors.Is(err, ErrUnsupportedImageInput) {
		t.Fatalf("mask error = %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/services/aigc/multimodal-generation/generation":
			http.Error(w, `{"error":"bad key"}`, http.StatusUnauthorized)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	profile.BaseURL = server.URL
	if _, err := adapter.Generate(ctx, profile, GenerateRequest{Prompt: "x", N: 1}); !errors.Is(err, bailian.ErrAuth) {
		t.Fatalf("401 error = %v", err)
	}
}

func TestBailianOpenAIAdapterPreservesPerImageFailures(t *testing.T) {
	pngData := bailianTestPNG(t)
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/services/aigc/multimodal-generation/generation":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{"choices": []map[string]any{{
					"message": map[string]any{"content": []map[string]any{
						{"image": server.URL + "/missing.png"},
						{"image": server.URL + "/ok.png"},
					}},
				}}},
			})
		case "/ok.png":
			_, _ = w.Write(pngData)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter := NewBailianOpenAIAdapter(server.Client())
	profile := config.ResolvedImageAPIProfile{Provider: config.ImageProviderBailian, BaseURL: server.URL, APIKey: "sk-sp-test", Model: "qwen-image-3.0-pro"}
	result, err := adapter.Generate(context.Background(), profile, GenerateRequest{Prompt: "x", N: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Images) != 1 || len(result.Failures) != 1 || result.Failures[0].Index != 0 {
		t.Fatalf("result = %#v", result)
	}
}

func TestBailianServiceRoutesLegacyProtocolToNativeAndRejectsMask(t *testing.T) {
	pngData := bailianTestPNG(t)
	var body map[string]any
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/services/aigc/multimodal-generation/generation":
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode body: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{"choices": []map[string]any{{
					"message": map[string]any{"content": []map[string]any{{"image": server.URL + "/result.png"}}},
				}}},
			})
		case "/result.png":
			_, _ = w.Write(pngData)
		default:
			t.Errorf("unexpected path = %q", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	cfg := &config.Config{
		DefaultImageAPIProfileID: "qwen",
		ImageAPIEndpoints: []config.ImageAPIEndpointSettings{{
			ID: "bailian", Provider: config.ImageProviderBailian, Protocol: config.ImageProtocolBailianOpenAI,
			BaseURL: server.URL, APIKey: "sk-sp-test",
		}},
		ImageAPIProfiles: []config.ImageAPIProfileSettings{{
			ID: "qwen", EndpointID: "bailian", Model: "qwen-image-3.0-pro",
		}},
	}
	service := NewService()
	result, err := service.Generate(context.Background(), cfg, GenerateRequest{ProfileID: "qwen", Prompt: "x", Size: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	if body["parameters"].(map[string]any)["size"] != "auto" || len(result.Images) != 1 {
		t.Fatalf("service request body = %#v result = %#v", body, result)
	}
	if _, err := service.Generate(context.Background(), cfg, GenerateRequest{
		ProfileID: "qwen", Prompt: "x", Images: []InputImage{bailianTestInput(t)},
		Mask: &InputImage{Data: pngData, MIMEType: "image/png"},
	}); !errors.Is(err, ErrUnsupportedImageInput) {
		t.Fatalf("service mask error = %v", err)
	}
}
