package generation

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"denova/config"
	"denova/internal/bailian"
)

// BailianOpenAIAdapter calls Bailian's OpenAI-compatible Images endpoint.
// Reference images stay on /images/generations through the image field and
// never switch to /images/edits.
type BailianOpenAIAdapter struct {
	client *bailian.Client
}

func NewBailianOpenAIAdapter(httpClient *http.Client) *BailianOpenAIAdapter {
	return &BailianOpenAIAdapter{client: newBailianClient(httpClient)}
}

type bailianOpenAIImageRequest struct {
	Model          string `json:"model"`
	Prompt         string `json:"prompt"`
	Image          any    `json:"image,omitempty"`
	N              int    `json:"n,omitempty"`
	Size           string `json:"size,omitempty"`
	ResponseFormat string `json:"response_format"`
	NegativePrompt string `json:"negative_prompt,omitempty"`
	Seed           *int64 `json:"seed,omitempty"`
	PromptExtend   *bool  `json:"prompt_extend,omitempty"`
}

func (adapter *BailianOpenAIAdapter) Generate(ctx context.Context, profile config.ResolvedImageAPIProfile, request GenerateRequest) (Result, error) {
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
	baseURL, err := config.OpenAIBaseURL(profile.BaseURL)
	if err != nil {
		return Result{}, err
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/images/generations"
	size := strings.TrimSpace(request.Size)
	if size == "" {
		size = strings.TrimSpace(profile.Size)
	}
	negativePrompt := request.NegativePrompt
	if strings.TrimSpace(negativePrompt) == "" {
		negativePrompt = profile.NegativePrompt
	}
	seed := request.Seed
	if seed == nil {
		seed = profile.Seed
	}
	promptExtend := request.PromptExtend
	if promptExtend == nil {
		promptExtend = profile.PromptExtend
	}
	payload := bailianOpenAIImageRequest{
		Model:          profile.Model,
		Prompt:         request.Prompt,
		N:              n,
		Size:           size,
		ResponseFormat: "b64_json",
		NegativePrompt: strings.TrimSpace(negativePrompt),
		Seed:           seed,
		PromptExtend:   promptExtend,
	}
	if len(request.Images) > 0 {
		urls := make([]string, 0, len(request.Images))
		for _, input := range request.Images {
			if len(input.Data) == 0 {
				continue
			}
			urls = append(urls, imageDataURL(input))
		}
		switch len(urls) {
		case 0:
		case 1:
			payload.Image = urls[0]
		default:
			payload.Image = urls
		}
	}
	var response imagesAPIResponse
	if err := adapter.client.DoJSON(ctx, endpoint, profile.APIKey, payload, &response); err != nil {
		return Result{}, err
	}
	result := Result{
		ProfileID:    profile.ProfileID,
		Provider:     firstNonEmptyString(profile.Provider, config.ImageProviderBailian),
		Model:        firstNonEmptyString(response.Model, profile.Model),
		Created:      response.Created,
		Size:         firstNonEmptyString(response.Size, size),
		Quality:      firstNonEmptyString(response.Quality, request.Quality),
		OutputFormat: firstNonEmptyString(response.OutputFormat, request.OutputFormat),
	}
	for index, item := range response.Data {
		var image Image
		var err error
		switch {
		case strings.TrimSpace(item.B64JSON) != "":
			image, err = decodeBailianBase64Image(item.B64JSON, item.RevisedPrompt)
		case strings.TrimSpace(item.URL) != "":
			image, err = downloadBailianImage(ctx, adapter.client, item.URL)
		default:
			err = bailian.ErrMissingResult
		}
		if err != nil {
			result.Failures = append(result.Failures, Failure{Index: index, Code: bailianFailureCode(err), Message: err.Error()})
			continue
		}
		result.Images = append(result.Images, image)
		if result.Size == "" {
			result.Size = item.Size
		}
		if result.OutputFormat == "" {
			result.OutputFormat = image.Extension
		}
	}
	return bailianResultFromImages(profile, result.Model, result.Created, result.Size, result.OutputFormat, result.Images, result.Failures)
}
