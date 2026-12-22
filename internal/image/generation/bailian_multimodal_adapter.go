package generation

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"denova/config"
	"denova/internal/bailian"
)

// BailianMultimodalAdapter calls Bailian's DashScope multimodal synchronous
// generation endpoint used by Wan image models.
type BailianMultimodalAdapter struct {
	client *bailian.Client
}

func NewBailianMultimodalAdapter(httpClient *http.Client) *BailianMultimodalAdapter {
	return &BailianMultimodalAdapter{client: newBailianClient(httpClient)}
}

type bailianMultimodalRequest struct {
	Model      string                      `json:"model"`
	Input      bailianMultimodalInput      `json:"input"`
	Parameters bailianMultimodalParameters `json:"parameters"`
}

type bailianMultimodalInput struct {
	Messages []bailianMultimodalMessage `json:"messages"`
}

type bailianMultimodalMessage struct {
	Role    string                     `json:"role"`
	Content []bailianMultimodalContent `json:"content"`
}

type bailianMultimodalContent struct {
	Text  string `json:"text,omitempty"`
	Image string `json:"image,omitempty"`
}

type bailianMultimodalParameters struct {
	Size             string `json:"size,omitempty"`
	N                int    `json:"n,omitempty"`
	ThinkingMode     *bool  `json:"thinking_mode,omitempty"`
	Watermark        *bool  `json:"watermark,omitempty"`
	Seed             *int64 `json:"seed,omitempty"`
	EnableSequential *bool  `json:"enable_sequential,omitempty"`
}

type bailianMultimodalResponse struct {
	Output struct {
		Choices []struct {
			Message struct {
				Content []struct {
					Image string `json:"image"`
					Text  string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	} `json:"output"`
}

func (adapter *BailianMultimodalAdapter) Generate(ctx context.Context, profile config.ResolvedImageAPIProfile, request GenerateRequest) (Result, error) {
	if request.Mask != nil {
		return Result{}, fmt.Errorf("%w: Bailian does not support an explicit mask", ErrUnsupportedImageInput)
	}
	if len(request.Images) > 3 {
		return Result{}, fmt.Errorf("%w: Bailian supports at most three reference images", ErrUnsupportedImageInput)
	}
	n := request.N
	if n == 0 {
		n = 1
	}
	if n < 1 || n > 6 {
		return Result{}, fmt.Errorf("%w: Bailian supports between one and six images", ErrImageCountOutOfRange)
	}
	endpoint, err := config.NativeURL(profile.BaseURL, "/services/aigc/multimodal-generation/generation")
	if err != nil {
		return Result{}, err
	}
	size := strings.TrimSpace(request.Size)
	if size == "" {
		size = strings.TrimSpace(profile.Size)
	}
	content := make([]bailianMultimodalContent, 0, len(request.Images)+1)
	content = append(content, bailianMultimodalContent{Text: request.Prompt})
	for _, input := range request.Images {
		if len(input.Data) == 0 {
			continue
		}
		content = append(content, bailianMultimodalContent{Image: imageDataURL(input)})
	}
	thinkingMode := request.ThinkingMode
	if thinkingMode == nil {
		thinkingMode = profile.ThinkingMode
	}
	watermark := request.Watermark
	if watermark == nil {
		watermark = profile.Watermark
	}
	seed := request.Seed
	if seed == nil {
		seed = profile.Seed
	}
	enableSequential := request.EnableSequential
	if enableSequential == nil {
		enableSequential = profile.EnableSequential
	}
	payload := bailianMultimodalRequest{
		Model: profile.Model,
		Input: bailianMultimodalInput{Messages: []bailianMultimodalMessage{{
			Role:    "user",
			Content: content,
		}}},
		Parameters: bailianMultimodalParameters{
			Size:             size,
			N:                n,
			ThinkingMode:     thinkingMode,
			Watermark:        watermark,
			Seed:             seed,
			EnableSequential: enableSequential,
		},
	}
	var response bailianMultimodalResponse
	if err := adapter.client.DoJSON(ctx, endpoint, profile.APIKey, payload, &response); err != nil {
		return Result{}, err
	}
	urls := make([]string, 0)
	for _, choice := range response.Output.Choices {
		for _, item := range choice.Message.Content {
			if imageURL := strings.TrimSpace(item.Image); imageURL != "" {
				urls = append(urls, imageURL)
			}
		}
	}
	if len(urls) > 6 {
		return Result{}, fmt.Errorf("%w: Bailian returned more than six images", ErrImageCountOutOfRange)
	}
	images := make([]Image, 0, len(urls))
	failures := make([]Failure, 0)
	for index, imageURL := range urls {
		image, err := downloadBailianImage(ctx, adapter.client, imageURL)
		if err != nil {
			failures = append(failures, Failure{Index: index, Code: bailianFailureCode(err), Message: err.Error()})
			continue
		}
		images = append(images, image)
	}
	outputFormat := request.OutputFormat
	if outputFormat == "" && len(images) > 0 {
		outputFormat = images[0].Extension
	}
	return bailianResultFromImages(profile, profile.Model, time.Now().Unix(), size, outputFormat, images, failures)
}
