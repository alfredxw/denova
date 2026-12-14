package providers

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/disintegration/imaging"
)

// ImageInput is an ephemeral native image part sent over the wire.
type ImageInput struct {
	MediaType string
	Base64    string
}

func (input ImageInput) DataURL() string { return "data:" + input.MediaType + ";base64," + input.Base64 }

func NativeImageCount(messages []*agentschema.Message) int {
	count := 0
	for _, m := range messages {
		if m != nil && (m.Role == agentschema.User || m.Role == agentschema.ToolRole) {
			for _, att := range m.Attachments {
				if agentschema.IsNativeImageMediaType(att.MediaType) {
					count++
				}
			}
		}
	}
	return count
}

func (config ModelConfig) InputEstimator() agentmodel.InputEstimator {
	return agentmodel.InputEstimator{ImageTokens: config.imagePolicy().tokens}
}

type imagePolicy struct {
	patchSize  int
	tokens     func(int, int) int
	dimensions func(int, int) (int, int)
}

func (config ModelConfig) imagePolicy() imagePolicy {
	model := strings.ToLower(path.Base(strings.TrimSpace(config.Model)))
	switch {
	case strings.HasPrefix(model, "claude-"):
		edge, patches := 1568, 1568
		parts := strings.FieldsFunc(model, func(r rune) bool { return r == '-' || r == '.' })
		if len(parts) >= 3 {
			major, _ := strconv.Atoi(parts[2])
			minor := 0
			if len(parts) >= 4 {
				minor, _ = strconv.Atoi(parts[3])
			}
			if major >= 5 || major == 4 && minor >= 7 {
				edge, patches = 2576, 4784
			}
		}
		return patchImagePolicy(28, edge, patches, 1)
	case hasModelPrefix(model, "gpt-6-astra", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna"):
		return patchImagePolicy(32, 65535, 0, 1.2)
	case hasModelPrefix(model, "gpt-5.5"):
		return patchImagePolicy(32, 6000, 10000, 1.2)
	case hasModelPrefix(model, "gpt-5.4"):
		return patchImagePolicy(32, 2048, 2500, 1.2)
	case hasModelPrefix(model, "gpt-5.2"):
		return patchImagePolicy(32, 2048, 6144, 1.2)
	case hasModelPrefix(model, "gpt-4.1-mini"):
		return patchImagePolicy(32, 2048, 6144, 1.62)
	case hasModelPrefix(model, "gpt-4.1-nano"):
		return patchImagePolicy(32, 2048, 1536, 2.46)
	case hasModelPrefix(model, "o4-mini"):
		return patchImagePolicy(32, 2048, 1536, 1.72)
	case hasModelPrefix(model, "gpt-5-mini"):
		return patchImagePolicy(32, 2048, 1536, 1.2)
	case hasModelPrefix(model, "gpt-5-nano"):
		return patchImagePolicy(32, 2048, 1536, 1.5)
	case hasModelPrefix(model, "gpt-4o-mini"):
		return tileImagePolicy(2833, 5667)
	case hasModelPrefix(model, "gpt-4o", "gpt-4.1"):
		return tileImagePolicy(85, 170)
	case hasModelPrefix(model, "gpt-5.1") || model == "gpt-5" || strings.HasPrefix(model, "gpt-5-20"):
		return tileImagePolicy(70, 140)
	case hasModelPrefix(model, "o1", "o3"):
		return tileImagePolicy(75, 150)
	default:
		return imagePolicy{}
	}
}

func patchImagePolicy(patch, edge, patches int, multiplier float64) imagePolicy {
	dims := func(w, h int) (int, int) { return imageDimensions(w, h, patch, edge, patches) }
	return imagePolicy{patchSize: patch, dimensions: dims, tokens: func(w, h int) int {
		w, h = dims(w, h)
		return int(math.Ceil(float64(((w+patch-1)/patch)*((h+patch-1)/patch)) * multiplier))
	}}
}

func tileImagePolicy(base, tile int) imagePolicy {
	return imagePolicy{
		dimensions: func(w, h int) (int, int) { return imageDimensions(w, h, 1, 2048, 0) },
		tokens: func(w, h int) int {
			width, height := float64(w), float64(h)
			scale := min(1, 2048/max(width, height), 768/min(width, height))
			cols := int(math.Ceil(max(1, math.Floor(width*scale)) / 512))
			rows := int(math.Ceil(max(1, math.Floor(height*scale)) / 512))
			return base + tile*cols*rows
		},
	}
}

func imageDimensions(w, h, patch, edge, limit int) (int, int) {
	width, height := float64(w), float64(h)
	scale := min(1, float64(edge)/max(width, height))
	count := func(s float64) int {
		return int(math.Ceil(max(1, math.Floor(width*s))/float64(patch)) * math.Ceil(max(1, math.Floor(height*s))/float64(patch)))
	}
	if limit == 0 || count(scale) <= limit {
		return max(1, int(math.Floor(width*scale))), max(1, int(math.Floor(height*scale)))
	}
	low, high := 0.0, scale
	for range 48 {
		mid := (low + high) / 2
		if count(mid) <= limit {
			low = mid
		} else {
			high = mid
		}
	}
	return max(1, int(math.Floor(width*low))), max(1, int(math.Floor(height*low)))
}

// PrepareImage resizes/normalizes an attached image according to the model's visual tier.
func (config ModelConfig) PrepareImage(attachment agentschema.Attachment, requestImageCount int) (ImageInput, error) {
	fail := func(detail string) (ImageInput, error) {
		return ImageInput{}, &APIError{StatusCode: http.StatusBadRequest, Kind: "image_input_error", Message: fmt.Sprintf("attached image %q: %s", attachment.Name, detail)}
	}
	data, err := agentschema.ReadAttachmentImage(attachment)
	if err != nil {
		return fail(err.Error())
	}
	dims, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || dims.Width <= 0 || dims.Height <= 0 {
		return fail("invalid image dimensions or encoding")
	}
	mediaType := "image/" + format
	if !agentschema.IsNativeImageMediaType(mediaType) {
		return fail("unsupported native image encoding")
	}
	width, height := dims.Width, dims.Height
	policy := config.imagePolicy()
	if policy.dimensions != nil {
		width, height = policy.dimensions(width, height)
	}
	host := ""
	if endpoint, _ := url.Parse(config.BaseURL); endpoint != nil {
		host = strings.ToLower(endpoint.Hostname())
	}
	if host == "" {
		switch config.Protocol {
		case ProtocolAnthropicMessages:
			host = "api.anthropic.com"
		case ProtocolOpenAIResponses, ProtocolOpenAIChatCompletions:
			host = "api.openai.com"
		}
	}
	maxEncodedBytes := 0
	switch host {
	case "api.anthropic.com":
		if requestImageCount > 600 {
			return fail("request exceeds 600 images")
		}
		edge := 8000
		if requestImageCount > 20 {
			edge = 2000
		}
		width, height = imageDimensions(width, height, 1, edge, 0)
		maxEncodedBytes = 10 << 20
	case "api.openai.com":
		if requestImageCount > 1500 || policy.patchSize == 32 && ((int64(width)+31)/32)*((int64(height)+31)/32) > 30000 {
			return fail("request exceeds the image count or native image patch limit")
		}
	}
	if width != dims.Width || height != dims.Height || format == "gif" {
		if int64(dims.Width)*int64(dims.Height) > 64_000_000 {
			return fail("image exceeds the 64 megapixel local conversion limit")
		}
		picture, err := imaging.Decode(bytes.NewReader(data), imaging.AutoOrientation(true))
		if err != nil {
			return fail(fmt.Sprintf("decode image: %v", err))
		}
		if format == "gif" && picture.Bounds() != image.Rect(0, 0, dims.Width, dims.Height) {
			canvas := image.NewNRGBA(image.Rect(0, 0, dims.Width, dims.Height))
			draw.Draw(canvas, picture.Bounds(), picture, picture.Bounds().Min, draw.Src)
			picture = canvas
		}
		if picture.Bounds().Dx() == dims.Height && picture.Bounds().Dy() == dims.Width {
			width, height = height, width
		}
		picture = imaging.Resize(picture, width, height, imaging.Lanczos)
		var encoded bytes.Buffer
		if format == "jpeg" {
			err = jpeg.Encode(&encoded, picture, &jpeg.Options{Quality: 90})
		} else {
			mediaType = "image/png"
			err = png.Encode(&encoded, picture)
		}
		if err != nil {
			return fail(fmt.Sprintf("encode sending image: %v", err))
		}
		data = encoded.Bytes()
	}
	if maxEncodedBytes > 0 && base64.StdEncoding.EncodedLen(len(data)) > maxEncodedBytes {
		return fail(fmt.Sprintf("encoded image exceeds %d bytes", maxEncodedBytes))
	}
	return ImageInput{MediaType: mediaType, Base64: base64.StdEncoding.EncodeToString(data)}, nil
}
