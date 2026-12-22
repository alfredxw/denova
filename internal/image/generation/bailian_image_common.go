package generation

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"denova/config"
	"denova/internal/bailian"
)

func newBailianClient(httpClient *http.Client) *bailian.Client {
	return bailian.NewClient(bailian.Options{HTTPClient: httpClient})
}

func decodeBailianBase64Image(encoded string, revisedPrompt string) (Image, error) {
	encoded = strings.TrimSpace(encoded)
	if _, tail, ok := strings.Cut(encoded, ","); ok && strings.HasPrefix(encoded, "data:") {
		encoded = tail
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return Image{}, fmt.Errorf("%w: decode image base64", bailian.ErrInvalidMedia)
	}
	image, err := bailianImageFromBytes(data)
	if err != nil {
		return Image{}, err
	}
	image.RevisedPrompt = revisedPrompt
	return image, nil
}

func downloadBailianImage(ctx context.Context, client *bailian.Client, rawURL string) (Image, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return Image{}, bailian.ErrMissingResult
	}
	data, err := client.Download(ctx, rawURL)
	if err != nil {
		return Image{}, err
	}
	return bailianImageFromBytes(data)
}

func bailianImageFromBytes(data []byte) (Image, error) {
	if len(data) == 0 {
		return Image{}, bailian.ErrInvalidMedia
	}
	format, mimeType, err := inferImageFormat(data, "")
	if err != nil {
		return Image{}, bailian.ErrInvalidMedia
	}
	return Image{
		Data:      data,
		MIMEType:  mimeType,
		Extension: format,
	}, nil
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func bailianFailureCode(err error) string {
	if errors.Is(err, bailian.ErrInvalidMedia) {
		return "invalid_image"
	}
	return "download_failed"
}

func bailianResultFromImages(profile config.ResolvedImageAPIProfile, model string, created int64, size, outputFormat string, images []Image, failures []Failure) (Result, error) {
	if len(images) == 0 {
		if len(failures) > 0 {
			return Result{}, fmt.Errorf("%w: %s", ErrImageDataMissing, failures[0].Message)
		}
		return Result{}, ErrImageDataMissing
	}
	if outputFormat == "" {
		outputFormat = images[0].Extension
	}
	return Result{
		ProfileID:    profile.ProfileID,
		Provider:     firstNonEmptyString(profile.Provider, config.ImageProviderBailian),
		Model:        firstNonEmptyString(model, profile.Model),
		Created:      created,
		Size:         size,
		Quality:      "",
		OutputFormat: outputFormat,
		Images:       images,
		Failures:     failures,
	}, nil
}
