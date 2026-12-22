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

func TestBailianOpenAIAdapterGeneratesAndKeepsReferenceImagesOnGenerations(t *testing.T) {
	pngData := bailianTestPNG(t)
	var mu sync.Mutex
	var paths []string
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/compatible-mode/v1/images/generations" {
			t.Errorf("unexpected path = %q", r.URL.Path)
			http.NotFound(w, r)
			return
		}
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
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"created": 123,
			"model":   "qwen-image-3.0-pro",
			"data":    []map[string]any{{"b64_json": base64.StdEncoding.EncodeToString(pngData)}},
		})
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
	if body["model"] != "qwen-image-3.0-pro" || body["prompt"] != "a lighthouse" || body["size"] != "1280x720" ||
		body["response_format"] != "b64_json" || body["negative_prompt"] != "blurry" || body["seed"] != float64(7) ||
		body["prompt_extend"] != false || body["n"] != float64(2) {
		t.Fatalf("request body = %#v", body)
	}

	one := bailianTestInput(t)
	result, err = adapter.Generate(context.Background(), profile, GenerateRequest{Prompt: "edit", N: 1, Images: []InputImage{one}})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Images) != 1 {
		t.Fatalf("edit result = %#v", result)
	}
	if _, ok := bodies[1]["image"].(string); !ok {
		t.Fatalf("single image field = %#v", bodies[1]["image"])
	}

	two := bailianTestInput(t)
	if _, err := adapter.Generate(context.Background(), profile, GenerateRequest{Prompt: "edit", N: 1, Images: []InputImage{one, two}}); err != nil {
		t.Fatal(err)
	}
	images, ok := bodies[2]["image"].([]any)
	if !ok || len(images) != 2 {
		t.Fatalf("multiple image field = %#v", bodies[2]["image"])
	}
	if len(paths) != 3 {
		t.Fatalf("paths = %#v", paths)
	}
	for _, path := range paths {
		if strings.Contains(path, "/images/edits") {
			t.Fatalf("Bailian adapter used images/edits: %s", path)
		}
	}
}

func TestBailianOpenAIAdapterAcceptsAutoSizeAndDownloadsURL(t *testing.T) {
	pngData := bailianTestPNG(t)
	var body map[string]any
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/compatible-mode/v1/images/generations":
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode body: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"url": server.URL + "/result.png"}},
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
	if body["size"] != "auto" {
		t.Fatalf("size = %#v", body["size"])
	}
	if len(result.Images) != 1 || result.Images[0].Extension != "png" {
		t.Fatalf("downloaded result = %#v", result)
	}
}

func TestBailianOpenAIAdapterRejectsUnsupportedInputsAndMapsErrors(t *testing.T) {
	adapter := NewBailianOpenAIAdapter(nil)
	profile := config.ResolvedImageAPIProfile{Provider: config.ImageProviderBailian, BaseURL: "https://token-plan.cn-beijing.maas.aliyuncs.com", APIKey: "sk-sp-test", Model: "qwen-image-3.0-pro"}
	context := context.Background()
	if _, err := adapter.Generate(context, profile, GenerateRequest{Prompt: "x", N: 7}); !errors.Is(err, ErrImageCountOutOfRange) {
		t.Fatalf("n>6 error = %v", err)
	}
	tooMany := []InputImage{{Data: []byte("a")}, {Data: []byte("b")}, {Data: []byte("c")}, {Data: []byte("d")}}
	if _, err := adapter.Generate(context, profile, GenerateRequest{Prompt: "x", N: 1, Images: tooMany}); !errors.Is(err, ErrUnsupportedImageInput) {
		t.Fatalf("4 images error = %v", err)
	}
	if _, err := adapter.Generate(context, profile, GenerateRequest{Prompt: "x", N: 1, Mask: &InputImage{Data: []byte("mask")}}); !errors.Is(err, ErrUnsupportedImageInput) {
		t.Fatalf("mask error = %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/compatible-mode/v1/images/generations":
			http.Error(w, `{"error":"bad key"}`, http.StatusUnauthorized)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	profile.BaseURL = server.URL
	if _, err := adapter.Generate(context, profile, GenerateRequest{Prompt: "x", N: 1}); !errors.Is(err, bailian.ErrAuth) {
		t.Fatalf("401 error = %v", err)
	}
}

func TestBailianOpenAIAdapterPreservesPerImageFailures(t *testing.T) {
	pngData := bailianTestPNG(t)
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/compatible-mode/v1/images/generations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"url": server.URL + "/missing.png"},
					{"b64_json": base64.StdEncoding.EncodeToString(pngData)},
				},
			})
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

func TestBailianServiceRoutesOpenAIProtocolPreservesAutoSizeAndRejectsMask(t *testing.T) {
	pngData := bailianTestPNG(t)
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/compatible-mode/v1/images/generations" {
			t.Errorf("unexpected path = %q", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"b64_json": base64.StdEncoding.EncodeToString(pngData)}},
		})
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
	if body["size"] != "auto" || len(result.Images) != 1 {
		t.Fatalf("service request body = %#v result = %#v", body, result)
	}
	if _, err := service.Generate(context.Background(), cfg, GenerateRequest{
		ProfileID: "qwen", Prompt: "x", Images: []InputImage{bailianTestInput(t)},
		Mask: &InputImage{Data: pngData, MIMEType: "image/png"},
	}); !errors.Is(err, ErrUnsupportedImageInput) {
		t.Fatalf("service mask error = %v", err)
	}
}
