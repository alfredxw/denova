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
	NegativePrompt   string `json:"negative_prompt,omitempty"`
	PromptExtend     *bool  `json:"prompt_extend,omitempty"`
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
	size = normalizeBailianImageSize(size)
	content := make([]bailianMultimodalContent, 0, len(request.Images)+1)
	content = append(content, bailianMultimodalContent{Text: request.Prompt})
	for _, input := range request.Images {
		if len(input.Data) == 0 {
			continue
		}
		content = append(content, bailianMultimodalContent{Image: imageDataURL(input)})
	}
	negativePrompt := strings.TrimSpace(request.NegativePrompt)
	if negativePrompt == "" {
		negativePrompt = strings.TrimSpace(profile.NegativePrompt)
	}
	promptExtend := request.PromptExtend
	if promptExtend == nil {
		promptExtend = profile.PromptExtend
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
			NegativePrompt:   negativePrompt,
			PromptExtend:     promptExtend,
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

// normalizeBailianImageSize converts the WxH spelling used by the settings UI
// into the W*H form required by the native DashScope multimodal endpoint.
func normalizeBailianImageSize(size string) string {
	size = strings.TrimSpace(size)
	if size == "" || strings.EqualFold(size, "auto") {
		return size
	}
	parts := strings.FieldsFunc(size, func(r rune) bool { return r == 'x' || r == 'X' })
	if len(parts) != 2 {
		return size
	}
	width := strings.TrimSpace(parts[0])
	height := strings.TrimSpace(parts[1])
	if !isDecimalDigits(width) || !isDecimalDigits(height) {
		return size
	}
	return width + "*" + height
}

func isDecimalDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
