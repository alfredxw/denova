package generation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"

	"denova/config"
	_ "golang.org/x/image/webp"
)

const maxImageAPIJSONBytes = 64 << 20

var (
	ErrPromptRequired        = errors.New("image prompt is required")
	ErrUnsupportedImageInput = errors.New("image input is unsupported by this protocol")
	ErrUnsupportedProtocol   = errors.New("unsupported image protocol")
	ErrImageCountOutOfRange  = errors.New("image count must be between 1 and 10")
	ErrImageDataMissing      = errors.New("image provider returned no image data")
)

type GenerateRequest struct {
	Images       []InputImage `json:"-"`
	Mask         *InputImage  `json:"-"`
	Selection    *ImageRegion `json:"-"`
	ProfileID    string       `json:"profile_id,omitempty"`
	Prompt       string       `json:"prompt"`
	N            int          `json:"n,omitempty"`
	Size         string       `json:"size,omitempty"`
	AspectRatio  string       `json:"aspect_ratio,omitempty"`
	Resolution   string       `json:"resolution,omitempty"`
	Quality      string       `json:"quality,omitempty"`
	OutputFormat string       `json:"output_format,omitempty"`
}

type Result struct {
	ProfileID, Provider, Model, Size, Quality, OutputFormat string
	Created                                                 int64
	Images                                                  []Image
	Failures                                                []Failure
}

type Failure struct {
	Index   int    `json:"index"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type Image struct {
	Data                                         []byte
	MIMEType, Extension, RevisedPrompt, SourceURL string
}

type Adapter interface {
	Generate(ctx context.Context, profile config.ResolvedImageAPIProfile, request GenerateRequest) (Result, error)
}

type InputImage struct {
	Data     []byte
	MIMEType string
}

type ImageRegion struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

type Service struct{ adapters map[string]Adapter }

func NewService() *Service {
	return &Service{adapters: map[string]Adapter{
		config.ImageProtocolOpenAI:  NewOpenAIAdapter(nil),
		config.ImageProtocolXAI:     NewXAIAdapter(nil),
		config.ImageProtocolArk:     NewArkAdapter(nil),
		config.ImageProtocolGemini:  NewGeminiAdapter(nil),
		config.ImageProtocolComfyUI: NewComfyUIAdapter(nil),
	}}
}

func (s *Service) Generate(ctx context.Context, cfg *config.Config, request GenerateRequest) (Result, error) {
	if strings.TrimSpace(request.Prompt) == "" {
		return Result{}, ErrPromptRequired
	}
	profile, err := config.ResolveImageAPIProfile(cfg, request.ProfileID)
	if err != nil {
		return Result{}, err
	}
	request.Prompt = strings.TrimSpace(request.Prompt)
	if request.N == 0 {
		request.N = 1
	}
	if request.N < 1 || request.N > 10 {
		return Result{}, ErrImageCountOutOfRange
	}
	request.Size = firstNonEmptyString(request.Size, profile.Size)
	request.AspectRatio = firstNonEmptyString(request.AspectRatio, profile.AspectRatio)
	request.Resolution = firstNonEmptyString(request.Resolution, profile.Resolution)
	request.Quality = firstNonEmptyString(request.Quality, profile.Quality)
	request.OutputFormat = firstNonEmptyString(request.OutputFormat, profile.OutputFormat)
	if strings.EqualFold(request.Size, "auto") {
		request.Size = ""
	}
	request.AspectRatio = strings.ToLower(request.AspectRatio)
	if request.AspectRatio == "auto" {
		request.AspectRatio = ""
	}
	if request.Quality != "" {
		q := strings.ToLower(request.Quality)
		switch q {
		case "auto", "standard", "hd", "low", "medium", "high":
			request.Quality = q
		default:
			return Result{}, fmt.Errorf("unsupported image quality: %s", request.Quality)
		}
	}
	if request.OutputFormat != "" {
		f := normalizeImageFormat(request.OutputFormat)
		if f == "" {
			return Result{}, fmt.Errorf("unsupported image format: %s", request.OutputFormat)
		}
		request.OutputFormat = f
	}
	if len(request.Images) > 0 && profile.Protocol == config.ImageProtocolComfyUI {
		return Result{}, fmt.Errorf("%w: ComfyUI profile does not declare image input bindings", ErrUnsupportedImageInput)
	}
	if request.Mask != nil && profile.Protocol != config.ImageProtocolOpenAI {
		return Result{}, fmt.Errorf("%w: this protocol does not support an explicit mask; use a selection instead", ErrUnsupportedImageInput)
	}
	if request, err = prepareImageEdit(request, profile.Protocol); err != nil {
		return Result{}, err
	}
	adapter := s.adapters[profile.Protocol]
	if adapter == nil {
		return Result{}, fmt.Errorf("%w: %s", ErrUnsupportedProtocol, profile.Protocol)
	}
	slog.InfoContext(ctx, fmt.Sprintf("[imagegen] generate begin provider=%s protocol=%s profile_id=%s model=%q size=%q ratio=%q resolution=%q quality=%q format=%q n=%d prompt=%s", profile.Provider, profile.Protocol, profile.ProfileID, profile.Model, request.Size, request.AspectRatio, request.Resolution, request.Quality, request.OutputFormat, request.N, promptSummary(request.Prompt)))
	result, err := adapter.Generate(ctx, profile, request)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[imagegen] generate failed provider=%s protocol=%s profile_id=%s model=%q err=%v", profile.Provider, profile.Protocol, profile.ProfileID, profile.Model, err))
		return Result{}, err
	}
	slog.InfoContext(ctx, fmt.Sprintf("[imagegen] generate done provider=%s protocol=%s profile_id=%s model=%q images=%d failures=%d", profile.Provider, profile.Protocol, profile.ProfileID, profile.Model, len(result.Images), len(result.Failures)))
	return result, nil
}

func promptSummary(prompt string) string {
	prompt = strings.TrimSpace(prompt)
	sum := sha256.Sum256([]byte(prompt))
	preview := prompt
	if len(preview) > 160 {
		out := preview[:160]
		for !utf8.ValidString(out) && len(out) > 0 {
			out = out[:len(out)-1]
		}
		preview = out + "..."
	}
	return fmt.Sprintf("chars=%d bytes=%d hash=sha256:%x preview=%q", utf8.RuneCountInString(prompt), len(prompt), sum[:8], preview)
}

func ValidRegion(r ImageRegion) bool {
	return !math.IsNaN(r.X+r.Y+r.Width+r.Height) && r.X >= 0 && r.Y >= 0 && r.Width > 0 && r.Height > 0 && r.X+r.Width <= 1 && r.Y+r.Height <= 1
}

func imageDataURL(input InputImage) string {
	return "data:" + input.MIMEType + ";base64," + base64.StdEncoding.EncodeToString(input.Data)
}

func prepareImageEdit(request GenerateRequest, protocol string) (GenerateRequest, error) {
	if request.Selection == nil {
		return request, nil
	}
	r := *request.Selection
	if len(request.Images) == 0 || !ValidRegion(r) {
		return request, fmt.Errorf("selection requires a source image and normalized bounds")
	}
	request.Prompt += fmt.Sprintf("\nEdit only the region of the first image at x=%.4f, y=%.4f, width=%.4f, height=%.4f (normalized from the top-left). Preserve all other content, layout, character identity and text unless explicitly requested.", r.X, r.Y, r.Width, r.Height)
	if protocol != config.ImageProtocolOpenAI || request.Mask != nil {
		return request, nil
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(request.Images[0].Data))
	if err != nil {
		return request, fmt.Errorf("decode source image dimensions: %w", err)
	}
	if cfg.Width*cfg.Height > 40_000_000 {
		return request, fmt.Errorf("source image exceeds selection pixel limit")
	}
	mask := image.NewNRGBA(image.Rect(0, 0, cfg.Width, cfg.Height))
	x0, y0 := int(r.X*float64(cfg.Width)), int(r.Y*float64(cfg.Height))
	x1, y1 := int(math.Ceil((r.X+r.Width)*float64(cfg.Width))), int(math.Ceil((r.Y+r.Height)*float64(cfg.Height)))
	for y := 0; y < cfg.Height; y++ {
		for x := 0; x < cfg.Width; x++ {
			if x < x0 || x >= x1 || y < y0 || y >= y1 {
				mask.SetNRGBA(x, y, color.NRGBA{255, 255, 255, 255})
			}
		}
	}
	var out bytes.Buffer
	if err := png.Encode(&out, mask); err != nil {
		return request, err
	}
	request.Mask = &InputImage{Data: out.Bytes(), MIMEType: "image/png"}
	return request, nil
}

type imageAPIHTTPError struct {
	status  int
	message string
}

func (e *imageAPIHTTPError) Error() string {
	return fmt.Sprintf("image API returned HTTP %d: %s", e.status, e.message)
}

func doJSON(ctx context.Context, client *http.Client, method, endpoint string, headers map[string]string, body, target any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode image API request: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return fmt.Errorf("create image API request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("send image API request: %w", err)
	}
	defer resp.Body.Close()
	payload, err := readLimited(resp.Body, maxImageAPIJSONBytes)
	if err != nil {
		return fmt.Errorf("read image API response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return imageAPIStatusError(resp.StatusCode, payload)
	}
	if target == nil || len(payload) == 0 {
		return nil
	}
	if err := json.Unmarshal(payload, target); err != nil {
		return fmt.Errorf("decode image API response: %w", err)
	}
	return nil
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("response exceeds %d bytes", limit)
	}
	return data, nil
}

func imageAPIStatusError(status int, payload []byte) error {
	var env struct {
		Error   any    `json:"error"`
		Message string `json:"message"`
	}
	msg := strings.TrimSpace(string(payload))
	if json.Unmarshal(payload, &env) == nil {
		switch v := env.Error.(type) {
		case string:
			msg = v
		case map[string]any:
			if t, ok := v["message"].(string); ok {
				msg = t
			}
		}
		if msg == "" {
			msg = env.Message
		}
	}
	if len(msg) > 1000 {
		msg = msg[:1000] + "..."
	}
	if msg == "" {
		msg = http.StatusText(status)
	}
	return &imageAPIHTTPError{status: status, message: msg}
}

func bearerHeaders(apiKey string, extra map[string]string) map[string]string {
	h := make(map[string]string, len(extra)+1)
	if key := strings.TrimSpace(apiKey); key != "" {
		h["Authorization"] = "Bearer " + key
	}
	for k, v := range extra {
		h[k] = v
	}
	return h
}

func endpointURL(baseURL, suffix string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("invalid image API base URL %q", baseURL)
	}
	parsed.Path = path.Join(strings.TrimSuffix(parsed.Path, "/"), suffix)
	return parsed.String(), nil
}

func defaultHTTPClient(c *http.Client) *http.Client {
	if c == nil {
		return &http.Client{}
	}
	return c
}

type imagesAPIResponse struct {
	Created      int64           `json:"created"`
	Model        string          `json:"model"`
	Size         string          `json:"size"`
	Quality      string          `json:"quality"`
	OutputFormat string          `json:"output_format"`
	Data         []imagesAPIItem `json:"data"`
}

type imagesAPIItem struct {
	B64JSON       string `json:"b64_json"`
	URL           string `json:"url"`
	RevisedPrompt string `json:"revised_prompt"`
	Size          string `json:"size"`
}

func imagesResultFromResponse(ctx context.Context, client *http.Client, profileID, provider, model string, request GenerateRequest, response imagesAPIResponse) (Result, error) {
	result := Result{
		ProfileID: profileID, Provider: provider, Model: firstNonEmptyString(response.Model, model),
		Created: response.Created, Size: firstNonEmptyString(response.Size, request.Size),
		Quality: firstNonEmptyString(response.Quality, request.Quality), OutputFormat: firstNonEmptyString(response.OutputFormat, request.OutputFormat),
	}
	for i, item := range response.Data {
		img, err := imageFromAPIItem(ctx, client, item, response.OutputFormat, request.OutputFormat)
		if err != nil {
			result.Failures = append(result.Failures, Failure{Index: i, Code: "invalid_image", Message: err.Error()})
			continue
		}
		result.Size = firstNonEmptyString(result.Size, item.Size)
		result.OutputFormat = firstNonEmptyString(result.OutputFormat, img.Extension)
		result.Images = append(result.Images, img)
	}
	if len(result.Images) == 0 {
		if len(result.Failures) > 0 {
			return Result{}, fmt.Errorf("%w: %s", ErrImageDataMissing, result.Failures[0].Message)
		}
		return Result{}, ErrImageDataMissing
	}
	return result, nil
}

func imageFromAPIItem(ctx context.Context, client *http.Client, item imagesAPIItem, formatCandidates ...string) (Image, error) {
	if item.B64JSON != "" {
		encoded := item.B64JSON
		if _, tail, ok := strings.Cut(encoded, ","); ok && strings.HasPrefix(encoded, "data:") {
			encoded = tail
		}
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return Image{}, fmt.Errorf("decode image base64: %w", err)
		}
		format, mimeType, err := inferImageFormat(data, "", formatCandidates...)
		if err != nil {
			return Image{}, err
		}
		return Image{Data: data, MIMEType: mimeType, Extension: format, RevisedPrompt: item.RevisedPrompt}, nil
	}
	if item.URL == "" {
		return Image{}, ErrImageDataMissing
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, item.URL, nil)
	if err != nil {
		return Image{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return Image{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Image{}, fmt.Errorf("download image: HTTP %d", resp.StatusCode)
	}
	data, err := readLimited(resp.Body, 64<<20)
	if err != nil {
		return Image{}, err
	}
	if parsed, err := url.Parse(item.URL); err == nil {
		formatCandidates = append(formatCandidates, strings.TrimPrefix(strings.ToLower(path.Ext(parsed.Path)), "."))
	}
	format, mimeType, err := inferImageFormat(data, resp.Header.Get("Content-Type"), formatCandidates...)
	if err != nil {
		return Image{}, err
	}
	return Image{Data: data, MIMEType: mimeType, Extension: format, RevisedPrompt: item.RevisedPrompt, SourceURL: item.URL}, nil
}

func inferImageFormat(data []byte, contentType string, candidates ...string) (string, string, error) {
	format := ""
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		format = "webp"
	} else {
		format = imageFormatFromContentType(http.DetectContentType(data))
	}
	if format == "" {
		format = imageFormatFromContentType(contentType)
	}
	for _, c := range candidates {
		if format == "" {
			format = normalizeImageFormat(c)
		}
	}
	if format == "" {
		return "", "", errors.New("cannot identify generated image format")
	}
	return format, "image/" + format, nil
}

func imageFormatFromContentType(ct string) string {
	if ct == "" {
		return ""
	}
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		mt = strings.ToLower(strings.TrimSpace(ct))
	}
	if after, ok := strings.CutPrefix(mt, "image/"); ok {
		return normalizeImageFormat(after)
	}
	return ""
}

func normalizeImageFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "png":
		return "png"
	case "jpg", "jpeg":
		return "jpeg"
	case "webp":
		return "webp"
	}
	return ""
}

func parseImageDimensions(value string) (int, int, bool) {
	l, r, ok := strings.Cut(strings.ToLower(strings.TrimSpace(value)), "x")
	if !ok {
		return 0, 0, false
	}
	w, err1 := strconv.Atoi(strings.TrimSpace(l))
	h, err2 := strconv.Atoi(strings.TrimSpace(r))
	return w, h, err1 == nil && err2 == nil && w > 0 && h > 0
}

func aspectRatioValue(value string) float64 {
	l, r, ok := strings.Cut(strings.TrimSpace(value), ":")
	if !ok {
		return 0
	}
	w, err1 := strconv.ParseFloat(strings.TrimSpace(l), 64)
	h, err2 := strconv.ParseFloat(strings.TrimSpace(r), 64)
	if err1 != nil || err2 != nil || w <= 0 || h <= 0 {
		return 0
	}
	return w / h
}

func closestAspectRatio(size, requested string, supported []string) string {
	requested = strings.TrimSpace(requested)
	for _, c := range supported {
		if c == requested {
			return requested
		}
	}
	target := aspectRatioValue(requested)
	if w, h, ok := parseImageDimensions(size); ok {
		target = float64(w) / float64(h)
	}
	if target <= 0 || len(supported) == 0 {
		return ""
	}
	best, bestDist := supported[0], math.MaxFloat64
	for _, c := range supported {
		if r := aspectRatioValue(c); r > 0 {
			if d := math.Abs(math.Log(target / r)); d < bestDist {
				best, bestDist = c, d
			}
		}
	}
	return best
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}
