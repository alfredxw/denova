package generation

import (
	"bytes"
	"cmp"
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
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"denova/config"
	_ "golang.org/x/image/webp"
)

const (
	maxImageAPIBytes = 64 << 20

	// DefaultRequestTimeout bounds a single image API call or asset download so
	// stalled proxies or upstream endpoints cannot hang indefinitely.
	DefaultRequestTimeout = 360 * time.Second
	// DefaultResponseHeaderTimeout bounds waiting for upstream image response
	// headers while allowing slow synchronous image models to finish rendering.
	DefaultResponseHeaderTimeout = 300 * time.Second

	defaultDialTimeout           = 30 * time.Second
	defaultKeepAliveIdle         = 15 * time.Second
	defaultKeepAliveInterval     = 5 * time.Second
	defaultKeepAliveCount        = 3
	defaultTLSHandshakeTimeout   = 15 * time.Second
	defaultExpectContinueTimeout = 1 * time.Second
	defaultIdleConnTimeout       = 90 * time.Second
	defaultH2SendPingTimeout     = 30 * time.Second
	defaultH2PingTimeout         = 15 * time.Second
	defaultH2WriteByteTimeout    = 30 * time.Second
)

var (
	imageTransportOnce sync.Once
	imageTransport     *http.Transport
)

// sharedImageTransport returns a hardened clone of http.DefaultTransport for
// image provider calls without mutating the process-wide default transport.
func sharedImageTransport() *http.Transport {
	imageTransportOnce.Do(func() {
		base, ok := http.DefaultTransport.(*http.Transport)
		var t *http.Transport
		if ok && base != nil {
			t = base.Clone()
		} else {
			t = &http.Transport{Proxy: http.ProxyFromEnvironment}
		}
		dialer := &net.Dialer{
			Timeout: defaultDialTimeout,
			KeepAliveConfig: net.KeepAliveConfig{
				Enable:   true,
				Idle:     defaultKeepAliveIdle,
				Interval: defaultKeepAliveInterval,
				Count:    defaultKeepAliveCount,
			},
		}
		t.DialContext = dialer.DialContext
		t.MaxIdleConnsPerHost = 16
		t.IdleConnTimeout = defaultIdleConnTimeout
		t.TLSHandshakeTimeout = defaultTLSHandshakeTimeout
		t.ExpectContinueTimeout = defaultExpectContinueTimeout
		t.ResponseHeaderTimeout = DefaultResponseHeaderTimeout
		t.HTTP2 = &http.HTTP2Config{
			SendPingTimeout:  defaultH2SendPingTimeout,
			PingTimeout:      defaultH2PingTimeout,
			WriteByteTimeout: defaultH2WriteByteTimeout,
		}
		imageTransport = t
	})
	return imageTransport
}

func defaultHTTPClient() *http.Client {
	return &http.Client{
		Transport: sharedImageTransport(),
		Timeout:   DefaultRequestTimeout,
	}
}

func withDefaultTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		return ctx, func() {}
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= timeout {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, timeout)
}

var (
	ErrPromptRequired          = errors.New("image prompt is required")
	ErrUnsupportedImageInput   = errors.New("image input is unsupported by this protocol")
	ErrUnsupportedProtocol     = errors.New("unsupported image protocol")
	ErrImageCountOutOfRange    = errors.New("image count must be between 1 and 10")
	ErrImageDataMissing        = errors.New("image provider returned no image data")
	errUnsupportedProtocol     = ErrUnsupportedProtocol
	errImageCountOutOfRange    = ErrImageCountOutOfRange
	errImageDataMissing        = ErrImageDataMissing

	xaiAspectRatios    = []string{"1:1", "16:9", "9:16", "4:3", "3:4", "3:2", "2:3", "2:1", "1:2", "19.5:9", "9:19.5", "20:9", "9:20"}
	geminiAspectRatios = []string{"1:1", "1:4", "1:8", "2:3", "3:2", "3:4", "4:1", "4:3", "4:5", "5:4", "8:1", "9:16", "16:9", "21:9"}
)

type GenerateRequest struct {
	Images           []InputImage `json:"-"`
	Mask             *InputImage  `json:"-"`
	Selection        *ImageRegion `json:"-"`
	ProfileID        string       `json:"profile_id,omitempty"`
	Prompt           string       `json:"prompt"`
	N                int          `json:"n,omitempty"`
	Size             string       `json:"size,omitempty"`
	AspectRatio      string       `json:"aspect_ratio,omitempty"`
	Resolution       string       `json:"resolution,omitempty"`
	Quality          string       `json:"quality,omitempty"`
	OutputFormat     string       `json:"output_format,omitempty"`
	NegativePrompt   string       `json:"negative_prompt,omitempty"`
	Seed             *int64       `json:"seed,omitempty"`
	PromptExtend     *bool        `json:"prompt_extend,omitempty"`
	ThinkingMode     *bool        `json:"thinking_mode,omitempty"`
	Watermark        *bool        `json:"watermark,omitempty"`
	EnableSequential *bool        `json:"enable_sequential,omitempty"`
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
	Data                                          []byte
	MIMEType, Extension, RevisedPrompt, SourceURL string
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

type Service struct{ httpClient *http.Client }

func NewService() *Service { return &Service{httpClient: defaultHTTPClient()} }

func (s *Service) client() *http.Client {
	if s != nil && s.httpClient != nil {
		return s.httpClient
	}
	return defaultHTTPClient()
}

func (s *Service) Generate(ctx context.Context, cfg *config.Config, req GenerateRequest) (Result, error) {
	if req.Prompt = strings.TrimSpace(req.Prompt); req.Prompt == "" {
		return Result{}, ErrPromptRequired
	}
	profile, err := config.ResolveImageAPIProfile(cfg, req.ProfileID)
	if err != nil {
		return Result{}, err
	}
	if req.N == 0 {
		req.N = 1
	}
	if req.N < 1 || req.N > 10 {
		return Result{}, errImageCountOutOfRange
	}
	req.Size = cmp.Or(strings.TrimSpace(req.Size), strings.TrimSpace(profile.Size))
	req.AspectRatio = strings.ToLower(cmp.Or(strings.TrimSpace(req.AspectRatio), strings.TrimSpace(profile.AspectRatio)))
	req.Resolution = cmp.Or(strings.TrimSpace(req.Resolution), strings.TrimSpace(profile.Resolution))
	req.Quality = strings.ToLower(cmp.Or(strings.TrimSpace(req.Quality), strings.TrimSpace(profile.Quality)))
	req.OutputFormat = cmp.Or(strings.TrimSpace(req.OutputFormat), strings.TrimSpace(profile.OutputFormat))
	if req.NegativePrompt == "" {
		req.NegativePrompt = profile.NegativePrompt
	}
	if req.Seed == nil {
		req.Seed = profile.Seed
	}
	if req.PromptExtend == nil {
		req.PromptExtend = profile.PromptExtend
	}
	if req.ThinkingMode == nil {
		req.ThinkingMode = profile.ThinkingMode
	}
	if req.Watermark == nil {
		req.Watermark = profile.Watermark
	}
	if req.EnableSequential == nil {
		req.EnableSequential = profile.EnableSequential
	}
	preserveAutoSize := profile.Protocol == config.ImageProtocolBailianOpenAI || profile.Protocol == config.ImageProtocolBailianMultimodal
	if !preserveAutoSize && strings.EqualFold(req.Size, "auto") {
		req.Size = ""
	}
	if req.AspectRatio == "auto" {
		req.AspectRatio = ""
	}
	switch req.Quality {
	case "", "auto", "standard", "hd", "low", "medium", "high":
	default:
		return Result{}, fmt.Errorf("unsupported image quality: %s", req.Quality)
	}
	if req.OutputFormat != "" {
		if f := normalizeImageFormat(req.OutputFormat); f == "" {
			return Result{}, fmt.Errorf("unsupported image format: %s", req.OutputFormat)
		} else {
			req.OutputFormat = f
		}
	}
	if len(req.Images) > 0 && profile.Protocol == config.ImageProtocolComfyUI {
		return Result{}, fmt.Errorf("%w: ComfyUI profile does not declare image input bindings", ErrUnsupportedImageInput)
	}
	if req.Mask != nil && profile.Protocol != config.ImageProtocolOpenAI {
		return Result{}, fmt.Errorf("%w: this protocol does not support an explicit mask; use a selection instead", ErrUnsupportedImageInput)
	}
	if req, err = prepareImageEdit(req, profile.Protocol); err != nil {
		return Result{}, err
	}
	slog.InfoContext(ctx, fmt.Sprintf("[imagegen] generate begin provider=%s protocol=%s profile_id=%s model=%q size=%q ratio=%q resolution=%q quality=%q format=%q n=%d prompt=%s", profile.Provider, profile.Protocol, profile.ProfileID, profile.Model, req.Size, req.AspectRatio, req.Resolution, req.Quality, req.OutputFormat, req.N, promptSummary(req.Prompt)))
	res, err := s.generateProtocol(ctx, profile, req)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[imagegen] generate failed provider=%s protocol=%s profile_id=%s model=%q err=%v", profile.Provider, profile.Protocol, profile.ProfileID, profile.Model, err))
		return Result{}, err
	}
	slog.InfoContext(ctx, fmt.Sprintf("[imagegen] generate done provider=%s protocol=%s profile_id=%s model=%q images=%d failures=%d", profile.Provider, profile.Protocol, profile.ProfileID, profile.Model, len(res.Images), len(res.Failures)))
	return res, nil
}

func (s *Service) generateProtocol(ctx context.Context, profile config.ResolvedImageAPIProfile, req GenerateRequest) (Result, error) {
	c := s.client()
	switch profile.Protocol {
	case config.ImageProtocolOpenAI:
		return generateOpenAI(ctx, c, profile, req)
	case config.ImageProtocolArk:
		return generateArk(ctx, c, profile, req)
	case config.ImageProtocolXAI:
		return generateXAI(ctx, c, profile, req)
	case config.ImageProtocolGemini:
		return generateGemini(ctx, c, profile, req)
	case config.ImageProtocolComfyUI:
		return NewComfyUIAdapter(c).generate(ctx, profile, req)
	case config.ImageProtocolBailianOpenAI:
		return NewBailianMultimodalAdapter(c).Generate(ctx, profile, req)
	case config.ImageProtocolBailianMultimodal:
		return NewBailianMultimodalAdapter(c).Generate(ctx, profile, req)
	default:
		return Result{}, fmt.Errorf("%w: %s", errUnsupportedProtocol, profile.Protocol)
	}
}

// --- Protocol handlers (OpenAI / Ark / xAI / Gemini) ---

func setNonEmpty(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func generateOpenAI(ctx context.Context, client *http.Client, profile config.ResolvedImageAPIProfile, req GenerateRequest) (Result, error) {
	suffix := "images/generations"
	if len(req.Images) > 0 {
		suffix = "images/edits"
	}
	endpoint, err := endpointURL(profile.BaseURL, suffix)
	if err != nil {
		return Result{}, err
	}
	size := req.Size
	if profile.Provider == config.ImageProviderOpenAI {
		size = openAIImageSize(size, req.AspectRatio)
	}
	payload := map[string]any{"model": profile.Model, "prompt": req.Prompt}
	if req.N > 0 {
		payload["n"] = req.N
	}
	setNonEmpty(payload, "size", size)
	setNonEmpty(payload, "quality", req.Quality)
	if strings.HasPrefix(strings.ToLower(profile.Model), "dall-e-") {
		payload["response_format"], req.OutputFormat = "b64_json", ""
	} else {
		setNonEmpty(payload, "output_format", req.OutputFormat)
	}
	if len(req.Images) > 0 {
		imgs := make([]map[string]string, len(req.Images))
		for i, in := range req.Images {
			imgs[i] = map[string]string{"image_url": imageDataURL(in)}
		}
		payload["images"] = imgs
	}
	if req.Mask != nil {
		payload["mask"] = map[string]string{"image_url": imageDataURL(*req.Mask)}
	}
	var resp imagesAPIResponse
	if err := doJSON(ctx, client, http.MethodPost, endpoint, bearerHeaders(profile.APIKey, profile.Headers), payload, &resp); err != nil {
		return Result{}, err
	}
	req.Size = size
	return imagesResultFromResponse(ctx, client, profile, req, resp)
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
	if ratio > 1.15 {
		return "1536x1024"
	}
	if ratio > 0 && ratio < 0.87 {
		return "1024x1536"
	}
	return "1024x1024"
}

func generateArk(ctx context.Context, client *http.Client, profile config.ResolvedImageAPIProfile, req GenerateRequest) (Result, error) {
	endpoint, err := endpointURL(profile.BaseURL, "images/generations")
	if err != nil {
		return Result{}, err
	}
	payload := map[string]any{
		"model": profile.Model, "prompt": req.Prompt, "response_format": "url",
		"sequential_image_generation": "disabled", "stream": false, "watermark": false,
	}
	setNonEmpty(payload, "size", cmp.Or(req.Size, req.Resolution))
	setNonEmpty(payload, "output_format", req.OutputFormat)
	if len(req.Images) > 0 {
		imgs := make([]string, len(req.Images))
		for i, in := range req.Images {
			imgs[i] = imageDataURL(in)
		}
		payload["image"] = imgs
	}
	combined := imagesAPIResponse{Model: profile.Model, OutputFormat: req.OutputFormat}
	var failures []Failure
	for i := range req.N {
		var resp imagesAPIResponse
		if err := doJSON(ctx, client, http.MethodPost, endpoint, bearerHeaders(profile.APIKey, profile.Headers), payload, &resp); err != nil {
			failures = append(failures, Failure{Index: i, Code: "provider_request_failed", Message: err.Error()})
			continue
		}
		combined.Created = cmp.Or(combined.Created, resp.Created)
		combined.Data = append(combined.Data, resp.Data...)
	}
	if len(combined.Data) == 0 {
		return finalizeImageResult(Result{Failures: failures}, "Seedream generation failed")
	}
	req.N = len(combined.Data)
	res, err := imagesResultFromResponse(ctx, client, profile, req, combined)
	if err != nil {
		return Result{}, err
	}
	res.Failures = append(res.Failures, failures...)
	return res, nil
}

func generateXAI(ctx context.Context, client *http.Client, profile config.ResolvedImageAPIProfile, req GenerateRequest) (Result, error) {
	resolution, quality := strings.ToLower(strings.TrimSpace(req.Resolution)), strings.ToLower(strings.TrimSpace(req.Quality))
	switch {
	case resolution != "" && resolution != "1k" && resolution != "2k":
		return Result{}, errors.New("xAI image resolution must be 1k or 2k")
	case quality != "" && quality != "low" && quality != "medium":
		return Result{}, errors.New("xAI image quality must be low or medium")
	case len(req.Images) > 5:
		return Result{}, errors.New("xAI supports at most five image inputs")
	}
	suffix := "images/generations"
	if len(req.Images) > 0 {
		suffix = "images/edits"
	}
	endpoint, err := endpointURL(profile.BaseURL, suffix)
	if err != nil {
		return Result{}, err
	}
	payload := map[string]any{"model": profile.Model, "prompt": req.Prompt, "response_format": "b64_json"}
	if req.N > 0 {
		payload["n"] = req.N
	}
	setNonEmpty(payload, "aspect_ratio", closestAspectRatio(req.Size, req.AspectRatio, xaiAspectRatios))
	setNonEmpty(payload, "resolution", resolution)
	setNonEmpty(payload, "quality", quality)
	if len(req.Images) > 0 {
		imgs := make([]map[string]string, len(req.Images))
		for i, in := range req.Images {
			imgs[i] = map[string]string{"url": imageDataURL(in), "type": "image_url"}
		}
		payload["images"] = imgs
	}
	var resp imagesAPIResponse
	if err := doJSON(ctx, client, http.MethodPost, endpoint, bearerHeaders(profile.APIKey, profile.Headers), payload, &resp); err != nil {
		return Result{}, err
	}
	req.Size, req.OutputFormat = "", ""
	return imagesResultFromResponse(ctx, client, profile, req, resp)
}

func generateGemini(ctx context.Context, client *http.Client, profile config.ResolvedImageAPIProfile, req GenerateRequest) (Result, error) {
	endpoint, err := endpointURL(profile.BaseURL, "models/"+strings.TrimPrefix(strings.TrimSpace(profile.Model), "models/")+":generateContent")
	if err != nil {
		return Result{}, err
	}
	headers := map[string]string{"x-goog-api-key": profile.APIKey}
	for k, v := range profile.Headers {
		headers[k] = v
	}
	parts := []map[string]any{{"text": req.Prompt}}
	for _, in := range req.Images {
		parts = append(parts, map[string]any{"inlineData": map[string]string{"mimeType": in.MIMEType, "data": base64.StdEncoding.EncodeToString(in.Data)}})
	}
	payload := map[string]any{
		"contents": []map[string]any{{"role": "user", "parts": parts}},
		"generationConfig": map[string]any{
			"responseModalities": []string{"IMAGE"},
			"responseFormat": map[string]any{"image": map[string]string{
				"aspectRatio": closestAspectRatio(req.Size, req.AspectRatio, geminiAspectRatios),
				"imageSize":   strings.ToUpper(strings.TrimSpace(req.Resolution)),
			}},
		},
	}
	result := Result{ProfileID: profile.ProfileID, Provider: profile.Provider, Model: profile.Model, Created: time.Now().Unix(), Size: req.Size}
	for i := range req.N {
		var resp struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						InlineData *struct {
							MIMEType string `json:"mimeType"`
							Data     string `json:"data"`
						} `json:"inlineData"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if err := doJSON(ctx, client, http.MethodPost, endpoint, headers, payload, &resp); err != nil {
			result.Failures = append(result.Failures, Failure{Index: i, Code: "provider_request_failed", Message: err.Error()})
			continue
		}
		before := len(result.Images)
		for _, cand := range resp.Candidates {
			for _, p := range cand.Content.Parts {
				if p.InlineData == nil || p.InlineData.Data == "" {
					continue
				}
				img, err := imageFromAPIItem(ctx, client, imagesAPIItem{B64JSON: p.InlineData.Data}, p.InlineData.MIMEType)
				if err != nil {
					result.Failures = append(result.Failures, Failure{Index: i, Code: "invalid_image", Message: err.Error()})
					continue
				}
				result.Images = append(result.Images, img)
				result.OutputFormat = cmp.Or(result.OutputFormat, img.Extension)
			}
		}
		if len(result.Images) == before {
			result.Failures = append(result.Failures, Failure{Index: i, Code: "empty_image", Message: "Gemini returned no image content"})
		}
	}
	return finalizeImageResult(result, "Gemini image generation failed")
}

// --- Edit preparation, HTTP helpers, image decoding & geometry ---

func ValidRegion(r ImageRegion) bool {
	return !math.IsNaN(r.X+r.Y+r.Width+r.Height) && r.X >= 0 && r.Y >= 0 && r.Width > 0 && r.Height > 0 && r.X+r.Width <= 1 && r.Y+r.Height <= 1
}

func imageDataURL(input InputImage) string {
	return "data:" + input.MIMEType + ";base64," + base64.StdEncoding.EncodeToString(input.Data)
}

func prepareImageEdit(req GenerateRequest, protocol string) (GenerateRequest, error) {
	if req.Selection == nil {
		return req, nil
	}
	r := *req.Selection
	if len(req.Images) == 0 || !ValidRegion(r) {
		return req, errors.New("selection requires a source image and normalized bounds")
	}
	req.Prompt += fmt.Sprintf("\nEdit only the region of the first image at x=%.4f, y=%.4f, width=%.4f, height=%.4f (normalized from the top-left). Preserve all other content, layout, character identity and text unless explicitly requested.", r.X, r.Y, r.Width, r.Height)
	if protocol != config.ImageProtocolOpenAI || req.Mask != nil {
		return req, nil
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(req.Images[0].Data))
	if err != nil {
		return req, fmt.Errorf("decode source image dimensions: %w", err)
	}
	if cfg.Width*cfg.Height > 40_000_000 {
		return req, errors.New("source image exceeds selection pixel limit")
	}
	mask := image.NewNRGBA(image.Rect(0, 0, cfg.Width, cfg.Height))
	x0, y0 := int(r.X*float64(cfg.Width)), int(r.Y*float64(cfg.Height))
	x1, y1 := int(math.Ceil((r.X+r.Width)*float64(cfg.Width))), int(math.Ceil((r.Y+r.Height)*float64(cfg.Height)))
	for y := range cfg.Height {
		for x := range cfg.Width {
			if x < x0 || x >= x1 || y < y0 || y >= y1 {
				mask.SetNRGBA(x, y, color.NRGBA{255, 255, 255, 255})
			}
		}
	}
	var out bytes.Buffer
	if err := png.Encode(&out, mask); err != nil {
		return req, err
	}
	req.Mask = &InputImage{Data: out.Bytes(), MIMEType: "image/png"}
	return req, nil
}

type imageAPIHTTPError struct {
	status  int
	message string
}

func (e *imageAPIHTTPError) Error() string {
	return fmt.Sprintf("image API returned HTTP %d: %s", e.status, e.message)
}

func doHTTP(ctx context.Context, client *http.Client, method, endpoint string, headers map[string]string, body io.Reader, acceptJSON bool) ([]byte, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, nil, fmt.Errorf("create image API request: %w", err)
	}
	if acceptJSON {
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Accept", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("send image API request: %w", err)
	}
	defer resp.Body.Close()
	limit := int64(maxImageAPIBytes)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if !acceptJSON {
			limit = 64 << 10
		}
		payload, _ := readLimited(resp.Body, limit)
		return nil, resp.Header, imageAPIStatusError(resp.StatusCode, payload)
	}
	data, err := readLimited(resp.Body, limit)
	if err != nil {
		return nil, resp.Header, fmt.Errorf("read image API response: %w", err)
	}
	return data, resp.Header, nil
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
	payload, _, err := doHTTP(ctx, client, method, endpoint, headers, reader, true)
	if err != nil || target == nil || len(payload) == 0 {
		return err
	}
	if err := json.Unmarshal(payload, target); err != nil {
		return fmt.Errorf("decode image API response: %w", err)
	}
	return nil
}

func downloadImage(ctx context.Context, client *http.Client, targetURL string, headers map[string]string, revisedPrompt string, formatCandidates ...string) (Image, error) {
	data, respHeaders, err := doHTTP(ctx, client, http.MethodGet, targetURL, headers, nil, false)
	if err != nil {
		return Image{}, err
	}
	if parsed, err := url.Parse(targetURL); err == nil {
		formatCandidates = append(formatCandidates, strings.TrimPrefix(strings.ToLower(path.Ext(parsed.Path)), "."))
	}
	format, mimeType, err := inferImageFormat(data, respHeaders.Get("Content-Type"), formatCandidates...)
	if err != nil {
		return Image{}, err
	}
	return Image{Data: data, MIMEType: mimeType, Extension: format, RevisedPrompt: revisedPrompt, SourceURL: targetURL}, nil
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err == nil && int64(len(data)) > limit {
		return nil, fmt.Errorf("response exceeds %d bytes", limit)
	}
	return data, err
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
		msg = cmp.Or(msg, env.Message)
	}
	if len(msg) > 1000 {
		msg = msg[:1000] + "..."
	}
	return &imageAPIHTTPError{status: status, message: cmp.Or(msg, http.StatusText(status))}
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

func imagesResultFromResponse(ctx context.Context, client *http.Client, profile config.ResolvedImageAPIProfile, req GenerateRequest, resp imagesAPIResponse) (Result, error) {
	result := Result{
		ProfileID: profile.ProfileID, Provider: profile.Provider,
		Model: cmp.Or(strings.TrimSpace(resp.Model), profile.Model), Created: resp.Created,
		Size: cmp.Or(strings.TrimSpace(resp.Size), req.Size), Quality: cmp.Or(strings.TrimSpace(resp.Quality), req.Quality),
		OutputFormat: cmp.Or(strings.TrimSpace(resp.OutputFormat), req.OutputFormat),
	}
	for i, item := range resp.Data {
		img, err := imageFromAPIItem(ctx, client, item, resp.OutputFormat, req.OutputFormat)
		if err != nil {
			result.Failures = append(result.Failures, Failure{Index: i, Code: "invalid_image", Message: err.Error()})
			continue
		}
		result.Size = cmp.Or(result.Size, strings.TrimSpace(item.Size))
		result.OutputFormat = cmp.Or(result.OutputFormat, img.Extension)
		result.Images = append(result.Images, img)
	}
	return finalizeImageResult(result, "")
}

func finalizeImageResult(result Result, prefix string) (Result, error) {
	if len(result.Images) > 0 {
		return result, nil
	}
	if len(result.Failures) > 0 {
		if prefix != "" {
			return Result{}, fmt.Errorf("%s: %s", prefix, result.Failures[0].Message)
		}
		return Result{}, fmt.Errorf("%w: %s", errImageDataMissing, result.Failures[0].Message)
	}
	return Result{}, errImageDataMissing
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
		return Image{}, errImageDataMissing
	}
	return downloadImage(ctx, client, item.URL, nil, item.RevisedPrompt, formatCandidates...)
}

func inferImageFormat(data []byte, contentType string, candidates ...string) (string, string, error) {
	format := imageFormatFromContentType(http.DetectContentType(data))
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		format = "webp"
	}
	format = cmp.Or(format, imageFormatFromContentType(contentType))
	for _, c := range candidates {
		format = cmp.Or(format, normalizeImageFormat(c))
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
	after, _ := strings.CutPrefix(mt, "image/")
	return normalizeImageFormat(after)
}

func normalizeImageFormat(format string) string {
	switch f := strings.ToLower(strings.TrimSpace(format)); f {
	case "png", "webp":
		return f
	case "jpg", "jpeg":
		return "jpeg"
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
	if requested = strings.TrimSpace(requested); slices.Contains(supported, requested) {
		return requested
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

func promptSummary(prompt string) string {
	prompt = strings.TrimSpace(prompt)
	sum := sha256.Sum256([]byte(prompt))
	preview := prompt
	if len(preview) > 160 {
		preview = strings.ToValidUTF8(preview[:160], "") + "..."
	}
	return fmt.Sprintf("chars=%d bytes=%d hash=sha256:%x preview=%q", utf8.RuneCountInString(prompt), len(prompt), sum[:8], preview)
}
