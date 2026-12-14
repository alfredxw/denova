package generation

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"time"

	"denova/config"
)

var (
	xaiAspectRatios    = []string{"1:1", "16:9", "9:16", "4:3", "3:4", "3:2", "2:3", "2:1", "1:2", "19.5:9", "9:19.5", "20:9", "9:20"}
	geminiAspectRatios = []string{"1:1", "1:4", "1:8", "2:3", "3:2", "3:4", "4:1", "4:3", "4:5", "5:4", "8:1", "9:16", "16:9", "21:9"}
)

type OpenAIAdapter struct{ httpClient *http.Client }
type ArkAdapter struct{ httpClient *http.Client }
type XAIAdapter struct{ httpClient *http.Client }
type GeminiAdapter struct{ httpClient *http.Client }

func NewOpenAIAdapter(c *http.Client) *OpenAIAdapter { return &OpenAIAdapter{defaultHTTPClient(c)} }
func NewArkAdapter(c *http.Client) *ArkAdapter       { return &ArkAdapter{defaultHTTPClient(c)} }
func NewXAIAdapter(c *http.Client) *XAIAdapter       { return &XAIAdapter{defaultHTTPClient(c)} }
func NewGeminiAdapter(c *http.Client) *GeminiAdapter { return &GeminiAdapter{defaultHTTPClient(c)} }

func (a *OpenAIAdapter) Generate(ctx context.Context, profile config.ResolvedImageAPIProfile, request GenerateRequest) (Result, error) {
	suffix := "images/generations"
	if len(request.Images) > 0 {
		suffix = "images/edits"
	}
	endpoint, err := endpointURL(profile.BaseURL, suffix)
	if err != nil {
		return Result{}, err
	}
	size := request.Size
	if profile.Provider == config.ImageProviderOpenAI {
		size = openAIImageSize(size, request.AspectRatio)
	}
	type imgInput struct {
		ImageURL string `json:"image_url"`
	}
	payload := struct {
		Images         []imgInput `json:"images,omitempty"`
		Mask           *imgInput  `json:"mask,omitempty"`
		Model          string     `json:"model"`
		Prompt         string     `json:"prompt"`
		N              int        `json:"n,omitempty"`
		Size           string     `json:"size,omitempty"`
		Quality        string     `json:"quality,omitempty"`
		OutputFormat   string     `json:"output_format,omitempty"`
		ResponseFormat string     `json:"response_format,omitempty"`
	}{Model: profile.Model, Prompt: request.Prompt, N: request.N, Size: size, Quality: request.Quality, OutputFormat: request.OutputFormat}
	if strings.HasPrefix(strings.ToLower(profile.Model), "dall-e-") {
		payload.OutputFormat, payload.ResponseFormat, request.OutputFormat = "", "b64_json", ""
	}
	for _, in := range request.Images {
		payload.Images = append(payload.Images, imgInput{imageDataURL(in)})
	}
	if request.Mask != nil {
		payload.Mask = &imgInput{imageDataURL(*request.Mask)}
	}
	var resp imagesAPIResponse
	if err := doJSON(ctx, a.httpClient, http.MethodPost, endpoint, bearerHeaders(profile.APIKey, profile.Headers), payload, &resp); err != nil {
		return Result{}, err
	}
	request.Size = size
	return imagesResultFromResponse(ctx, a.httpClient, profile.ProfileID, profile.Provider, profile.Model, request, resp)
}

func openAIImageSize(size, aspectRatio string) string {
	switch size = strings.TrimSpace(size); size {
	case "", "1024x1024", "1536x1024", "1024x1536":
		return size
	}
	ratio := aspectRatioValue(aspectRatio)
	if w, h, ok := parseImageDimensions(size); ok {
		ratio = float64(w) / float64(h)
	}
	switch {
	case ratio > 1.15:
		return "1536x1024"
	case ratio > 0 && ratio < 0.87:
		return "1024x1536"
	default:
		return "1024x1024"
	}
}

func (a *ArkAdapter) Generate(ctx context.Context, profile config.ResolvedImageAPIProfile, request GenerateRequest) (Result, error) {
	endpoint, err := endpointURL(profile.BaseURL, "images/generations")
	if err != nil {
		return Result{}, err
	}
	combined := imagesAPIResponse{Model: profile.Model, OutputFormat: request.OutputFormat}
	var failures []Failure
	var images []string
	for _, in := range request.Images {
		images = append(images, imageDataURL(in))
	}
	payload := struct {
		Images                    []string `json:"image,omitempty"`
		Model                     string   `json:"model"`
		Prompt                    string   `json:"prompt"`
		Size                      string   `json:"size,omitempty"`
		OutputFormat              string   `json:"output_format,omitempty"`
		ResponseFormat            string   `json:"response_format"`
		SequentialImageGeneration string   `json:"sequential_image_generation"`
		Stream                    bool     `json:"stream"`
		Watermark                 bool     `json:"watermark"`
	}{
		Images: images, Model: profile.Model, Prompt: request.Prompt,
		Size: firstNonEmptyString(request.Size, request.Resolution), OutputFormat: request.OutputFormat,
		ResponseFormat: "url", SequentialImageGeneration: "disabled",
	}
	for i := 0; i < request.N; i++ {
		var resp imagesAPIResponse
		if err := doJSON(ctx, a.httpClient, http.MethodPost, endpoint, bearerHeaders(profile.APIKey, profile.Headers), payload, &resp); err != nil {
			failures = append(failures, Failure{Index: i, Code: "provider_request_failed", Message: err.Error()})
			continue
		}
		if combined.Created == 0 {
			combined.Created = resp.Created
		}
		combined.Data = append(combined.Data, resp.Data...)
	}
	if len(combined.Data) == 0 {
		if len(failures) > 0 {
			return Result{}, fmt.Errorf("Seedream generation failed: %s", failures[0].Message)
		}
		return Result{}, ErrImageDataMissing
	}
	request.N = len(combined.Data)
	res, err := imagesResultFromResponse(ctx, a.httpClient, profile.ProfileID, profile.Provider, profile.Model, request, combined)
	if err != nil {
		return Result{}, err
	}
	res.Failures = append(res.Failures, failures...)
	return res, nil
}

func (a *XAIAdapter) Generate(ctx context.Context, profile config.ResolvedImageAPIProfile, request GenerateRequest) (Result, error) {
	resolution, quality := strings.ToLower(strings.TrimSpace(request.Resolution)), strings.ToLower(strings.TrimSpace(request.Quality))
	if resolution != "" && resolution != "1k" && resolution != "2k" {
		return Result{}, fmt.Errorf("xAI image resolution must be 1k or 2k")
	}
	if quality != "" && quality != "low" && quality != "medium" {
		return Result{}, fmt.Errorf("xAI image quality must be low or medium")
	}
	if len(request.Images) > 5 {
		return Result{}, fmt.Errorf("xAI supports at most five image inputs")
	}
	suffix := "images/generations"
	if len(request.Images) > 0 {
		suffix = "images/edits"
	}
	endpoint, err := endpointURL(profile.BaseURL, suffix)
	if err != nil {
		return Result{}, err
	}
	type xaiInput struct {
		URL  string `json:"url"`
		Type string `json:"type"`
	}
	payload := struct {
		Images         []xaiInput `json:"images,omitempty"`
		Model          string     `json:"model"`
		Prompt         string     `json:"prompt"`
		N              int        `json:"n,omitempty"`
		AspectRatio    string     `json:"aspect_ratio,omitempty"`
		Resolution     string     `json:"resolution,omitempty"`
		Quality        string     `json:"quality,omitempty"`
		ResponseFormat string     `json:"response_format"`
	}{
		Model: profile.Model, Prompt: request.Prompt, N: request.N,
		AspectRatio: closestAspectRatio(request.Size, request.AspectRatio, xaiAspectRatios),
		Resolution:  resolution, Quality: quality, ResponseFormat: "b64_json",
	}
	for _, in := range request.Images {
		payload.Images = append(payload.Images, xaiInput{URL: imageDataURL(in), Type: "image_url"})
	}
	var resp imagesAPIResponse
	if err := doJSON(ctx, a.httpClient, http.MethodPost, endpoint, bearerHeaders(profile.APIKey, profile.Headers), payload, &resp); err != nil {
		return Result{}, err
	}
	request.Size, request.OutputFormat = "", ""
	return imagesResultFromResponse(ctx, a.httpClient, profile.ProfileID, profile.Provider, profile.Model, request, resp)
}

func (a *GeminiAdapter) Generate(ctx context.Context, profile config.ResolvedImageAPIProfile, request GenerateRequest) (Result, error) {
	model := strings.TrimPrefix(strings.TrimSpace(profile.Model), "models/")
	endpoint, err := endpointURL(profile.BaseURL, "models/"+model+":generateContent")
	if err != nil {
		return Result{}, err
	}
	headers := map[string]string{"x-goog-api-key": profile.APIKey}
	for k, v := range profile.Headers {
		headers[k] = v
	}
	type inlineData struct {
		MIMEType string `json:"mimeType"`
		Data     string `json:"data"`
	}
	type part struct {
		Text       string      `json:"text,omitempty"`
		InlineData *inlineData `json:"inlineData,omitempty"`
	}
	type content struct {
		Role  string `json:"role,omitempty"`
		Parts []part `json:"parts"`
	}
	parts := []part{{Text: request.Prompt}}
	for _, in := range request.Images {
		parts = append(parts, part{InlineData: &inlineData{in.MIMEType, base64.StdEncoding.EncodeToString(in.Data)}})
	}
	payload := map[string]any{
		"contents": []content{{Role: "user", Parts: parts}},
		"generationConfig": map[string]any{
			"responseModalities": []string{"IMAGE"},
			"responseFormat": map[string]any{"image": map[string]string{
				"aspectRatio": closestAspectRatio(request.Size, request.AspectRatio, geminiAspectRatios),
				"imageSize":   strings.ToUpper(strings.TrimSpace(request.Resolution)),
			}},
		},
	}
	result := Result{ProfileID: profile.ProfileID, Provider: profile.Provider, Model: profile.Model, Created: time.Now().Unix(), Size: request.Size}
	for i := 0; i < request.N; i++ {
		var resp struct {
			Candidates []struct {
				Content content `json:"content"`
			} `json:"candidates"`
		}
		if err := doJSON(ctx, a.httpClient, http.MethodPost, endpoint, headers, payload, &resp); err != nil {
			result.Failures = append(result.Failures, Failure{Index: i, Code: "provider_request_failed", Message: err.Error()})
			continue
		}
		before := len(result.Images)
		for _, cand := range resp.Candidates {
			for _, p := range cand.Content.Parts {
				if p.InlineData == nil || p.InlineData.Data == "" {
					continue
				}
				img, err := imageFromAPIItem(ctx, a.httpClient, imagesAPIItem{B64JSON: p.InlineData.Data}, p.InlineData.MIMEType)
				if err != nil {
					result.Failures = append(result.Failures, Failure{Index: i, Code: "invalid_image", Message: err.Error()})
					continue
				}
				result.Images = append(result.Images, img)
				result.OutputFormat = firstNonEmptyString(result.OutputFormat, img.Extension)
			}
		}
		if len(result.Images) == before {
			result.Failures = append(result.Failures, Failure{Index: i, Code: "empty_image", Message: "Gemini returned no image content"})
		}
	}
	if len(result.Images) == 0 {
		if len(result.Failures) > 0 {
			return Result{}, fmt.Errorf("Gemini image generation failed: %s", result.Failures[0].Message)
		}
		return Result{}, ErrImageDataMissing
	}
	return result, nil
}
