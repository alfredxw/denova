package generation

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"denova/config"
	"denova/internal/bailian"
)

func TestBailianMultimodalAdapterBuildsRequestAndDownloadsAllImages(t *testing.T) {
	pngData := bailianTestPNG(t)
	var body map[string]any
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/services/aigc/multimodal-generation/generation":
			if got := r.Header.Get("Authorization"); got != "Bearer sk-sp-test" {
				t.Errorf("authorization = %q", got)
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode body: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{
					"choices": []map[string]any{{
						"message": map[string]any{
							"role": "assistant",
							"content": []map[string]any{
								{"image": server.URL + "/one.png"},
								{"image": server.URL + "/two.png"},
							},
						},
					}},
				},
			})
		case "/one.png", "/two.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngData)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	seed := int64(11)
	thinking := false
	watermark := true
	sequential := false
	extend := false
	adapter := NewBailianMultimodalAdapter(server.Client())
	profile := config.ResolvedImageAPIProfile{
		ProfileID: "wan", Provider: config.ImageProviderBailian,
		Protocol: config.ImageProtocolBailianMultimodal, BaseURL: server.URL, APIKey: "sk-sp-test", Model: "wan2.7-image-pro",
	}
	result, err := adapter.Generate(context.Background(), profile, GenerateRequest{
		Prompt: "a city", N: 2, Size: "1024x1024", NegativePrompt: "blurry", Images: []InputImage{bailianTestInput(t)},
		Seed: &seed, PromptExtend: &extend, ThinkingMode: &thinking, Watermark: &watermark, EnableSequential: &sequential,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Images) != 2 || result.Images[0].MIMEType != "image/png" {
		t.Fatalf("result = %#v", result)
	}
	if body["model"] != "wan2.7-image-pro" {
		t.Fatalf("model = %#v", body["model"])
	}
	input, ok := body["input"].(map[string]any)
	if !ok {
		t.Fatalf("input = %#v", body["input"])
	}
	messages := input["messages"].([]any)
	message := messages[0].(map[string]any)
	if message["role"] != "user" {
		t.Fatalf("message = %#v", message)
	}
	content := message["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("content = %#v", content)
	}
	textItem := content[0].(map[string]any)
	if textItem["text"] != "a city" {
		t.Fatalf("text item = %#v", textItem)
	}
	imageItem := content[1].(map[string]any)
	if imageURL, ok := imageItem["image"].(string); !ok || !strings.HasPrefix(imageURL, "data:image/png;base64,") {
		t.Fatalf("image item = %#v", imageItem)
	}
	if _, exists := imageItem["text"]; exists {
		t.Fatalf("image item included empty text: %#v", imageItem)
	}
	parameters := body["parameters"].(map[string]any)
	if parameters["size"] != "1024*1024" || parameters["n"] != float64(2) || parameters["seed"] != float64(11) ||
		parameters["negative_prompt"] != "blurry" || parameters["prompt_extend"] != false ||
		parameters["thinking_mode"] != false || parameters["watermark"] != true || parameters["enable_sequential"] != false {
		t.Fatalf("parameters = %#v", parameters)
	}
}

func TestBailianMultimodalAdapterOmitsEmptyImageItemsAndUnsetParameters(t *testing.T) {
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
					"message": map[string]any{"content": []map[string]any{{"image": server.URL + "/one.png"}}},
				}}},
			})
		case "/one.png":
			_, _ = w.Write(pngData)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	extend := false
	adapter := NewBailianMultimodalAdapter(server.Client())
	profile := config.ResolvedImageAPIProfile{
		Provider: config.ImageProviderBailian, BaseURL: server.URL, APIKey: "sk-sp-test", Model: "wan2.7-image-pro",
		NegativePrompt: "profile negative", PromptExtend: &extend,
	}
	if _, err := adapter.Generate(context.Background(), profile, GenerateRequest{
		Prompt: "plain", N: 1, Images: []InputImage{{Data: nil, MIMEType: "image/png"}},
	}); err != nil {
		t.Fatal(err)
	}
	messages := body["input"].(map[string]any)["messages"].([]any)
	content := messages[0].(map[string]any)["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("content should only contain text: %#v", content)
	}
	parameters := body["parameters"].(map[string]any)
	if _, exists := parameters["seed"]; exists {
		t.Fatalf("unset seed was sent: %#v", parameters)
	}
	if _, exists := parameters["size"]; exists {
		t.Fatalf("unset size was sent: %#v", parameters)
	}
	if parameters["n"] != float64(1) {
		t.Fatalf("n = %#v", parameters["n"])
	}
	if parameters["negative_prompt"] != "profile negative" || parameters["prompt_extend"] != false {
		t.Fatalf("profile fallback parameters = %#v", parameters)
	}
}

func TestBailianMultimodalAdapterRetainsSuccessesAndValidatesLimits(t *testing.T) {
	pngData := bailianTestPNG(t)
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/services/aigc/multimodal-generation/generation":
			mode := r.Header.Get("X-Mode")
			_ = mode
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

	adapter := NewBailianMultimodalAdapter(server.Client())
	profile := config.ResolvedImageAPIProfile{Provider: config.ImageProviderBailian, BaseURL: server.URL, APIKey: "sk-sp-test", Model: "wan2.7-image-pro"}
	result, err := adapter.Generate(context.Background(), profile, GenerateRequest{Prompt: "x", N: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Images) != 1 || len(result.Failures) != 1 || result.Failures[0].Index != 0 {
		t.Fatalf("partial result = %#v", result)
	}

	ctx := context.Background()
	if _, err := adapter.Generate(ctx, profile, GenerateRequest{Prompt: "x", N: 7}); !errors.Is(err, ErrImageCountOutOfRange) {
		t.Fatalf("n>6 error = %v", err)
	}
	tooMany := []InputImage{{Data: []byte("a")}, {Data: []byte("b")}, {Data: []byte("c")}, {Data: []byte("d")}}
	if _, err := adapter.Generate(ctx, profile, GenerateRequest{Prompt: "x", N: 1, Images: tooMany}); !errors.Is(err, ErrUnsupportedImageInput) {
		t.Fatalf("references >3 error = %v", err)
	}
	if _, err := adapter.Generate(ctx, profile, GenerateRequest{Prompt: "x", N: 1, Mask: &InputImage{Data: []byte("mask")}}); !errors.Is(err, ErrUnsupportedImageInput) {
		t.Fatalf("mask error = %v", err)
	}
}

func TestBailianMultimodalAdapterRejectsTooManyOutputsAndMapsErrors(t *testing.T) {
	pngData := bailianTestPNG(t)
	var mode string
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/services/aigc/multimodal-generation/generation":
			if mode == "error" {
				http.Error(w, `{"code":"bad"}`, http.StatusBadRequest)
				return
			}
			content := make([]map[string]any, 0, 7)
			for i := 0; i < 7; i++ {
				content = append(content, map[string]any{"image": server.URL + "/img.png"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{"choices": []map[string]any{{
					"message": map[string]any{"content": content},
				}}},
			})
		case "/img.png":
			_, _ = w.Write(pngData)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	adapter := NewBailianMultimodalAdapter(server.Client())
	profile := config.ResolvedImageAPIProfile{Provider: config.ImageProviderBailian, BaseURL: server.URL, APIKey: "sk-sp-test", Model: "wan2.7-image-pro"}
	if _, err := adapter.Generate(context.Background(), profile, GenerateRequest{Prompt: "x", N: 1}); !errors.Is(err, ErrImageCountOutOfRange) {
		t.Fatalf(">6 outputs error = %v", err)
	}
	mode = "error"
	if _, err := adapter.Generate(context.Background(), profile, GenerateRequest{Prompt: "x", N: 1}); !errors.Is(err, bailian.ErrModel) {
		t.Fatalf("400 error = %v", err)
	}
}
