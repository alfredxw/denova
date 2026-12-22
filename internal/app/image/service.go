// Package image owns application-level image generation for both writing and game modes.
package imageapp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"denova/config"
	agentexecution "denova/internal/agents/execution"
	"denova/internal/agents/session"
	"denova/internal/assetstore"
	"denova/internal/book"
	imagegen "denova/internal/image/generation"
	"denova/internal/interactive"
)

var (
	ErrNoWorkspace        = errors.New("no workspace is selected")
	ErrExecution          = errors.New("image Agent execution failed")
	ErrImageToolNotCalled = errors.New("image Agent did not call the image generation tool")
	ErrImageOutputMissing = errors.New("image generation tool completed without the requested image")
)

type ImageToolError struct{ Detail string }

func (err *ImageToolError) Error() string {
	if err.Detail == "" {
		return "image generation tool failed"
	}
	return "image generation tool failed: " + err.Detail
}

type Operation interface {
	Context() context.Context
	Release()
}

type Runtime struct {
	Operation        Operation
	ProjectID        string
	Workspace        string
	Config           config.Config
	BookState        *book.State
	BookService      *book.Service
	Interactive      *interactive.Store
	SessionStore     *session.Store
	ExecutionRuntime *agentexecution.Runtime
}

func (r *Runtime) Context() context.Context {
	if r == nil || r.Operation == nil {
		return context.Background()
	}
	return r.Operation.Context()
}

func (r *Runtime) Release() {
	if r != nil && r.Operation != nil {
		r.Operation.Release()
	}
}

type Host interface {
	AcquireImageRuntime(context.Context, string) (*Runtime, error)
	AcquireProjectImageRuntime(context.Context, string) (*Runtime, error)
	ImageConfigSnapshot() config.Config
}

type Service struct{ host Host }

func NewService(host Host) *Service { return &Service{host: host} }

func (s *Service) AcquireRuntime(ctx context.Context, expectedWorkspace string) (*Runtime, error) {
	if s == nil || s.host == nil {
		return nil, ErrNoWorkspace
	}
	return s.host.AcquireImageRuntime(ctx, expectedWorkspace)
}

func (s *Service) AcquireProjectRuntime(ctx context.Context, projectID string) (*Runtime, error) {
	if s == nil || s.host == nil {
		return nil, ErrNoWorkspace
	}
	return s.host.AcquireProjectImageRuntime(ctx, projectID)
}

type GenerateResult struct {
	ProfileID    string             `json:"profile_id"`
	Provider     string             `json:"provider"`
	Model        string             `json:"model"`
	Created      int64              `json:"created,omitempty"`
	Size         string             `json:"size,omitempty"`
	Quality      string             `json:"quality,omitempty"`
	OutputFormat string             `json:"output_format,omitempty"`
	Images       []SavedImage       `json:"images"`
	Failures     []imagegen.Failure `json:"failures,omitempty"`
}

type SavedImage struct {
	Path          string `json:"path"`
	MIMEType      string `json:"mime_type"`
	SizeBytes     int    `json:"size_bytes"`
	RevisedPrompt string `json:"revised_prompt,omitempty"`
}

type PingResult struct {
	OK        bool   `json:"ok"`
	LatencyMS int64  `json:"latency_ms"`
	ProfileID string `json:"profile_id"`
	Provider  string `json:"provider"`
	BaseURL   string `json:"base_url"`
	Model     string `json:"model"`
}

type providerRequestError struct{ cause error }

func (err *providerRequestError) Error() string {
	if err == nil || err.cause == nil {
		return "image provider request failed"
	}
	return err.cause.Error()
}
func (err *providerRequestError) Unwrap() error { return err.cause }

func IsProviderRequestError(err error) bool {
	var target *providerRequestError
	return errors.As(err, &target)
}

func (s *Service) Generate(ctx context.Context, request imagegen.GenerateRequest) (GenerateResult, error) {
	runtime, err := s.AcquireRuntime(ctx, "")
	if err != nil {
		return GenerateResult{}, err
	}
	defer runtime.Release()
	result, err := imagegen.NewService().Generate(runtime.Context(), &runtime.Config, request)
	if err != nil {
		return GenerateResult{}, err
	}
	saved := GenerateResult{
		ProfileID: result.ProfileID, Provider: result.Provider, Model: result.Model,
		Created: result.Created, Size: result.Size, Quality: result.Quality,
		OutputFormat: result.OutputFormat, Images: make([]SavedImage, 0, len(result.Images)),
		Failures: append([]imagegen.Failure(nil), result.Failures...),
	}
	for _, img := range result.Images {
		if img.Extension == "" {
			return GenerateResult{}, errors.New("cannot save an image with an unknown format")
		}
		if err := runtime.Context().Err(); err != nil {
			return GenerateResult{}, err
		}
		relPath := assetstore.NewPath(assetstore.Writing, img.Extension)
		if err := assetstore.Save(runtime.Context(), runtime.Workspace, assetstore.File{Path: relPath, Data: img.Data, Generation: struct {
			Request       imagegen.GenerateRequest `json:"request"`
			ProfileID     string                   `json:"profile_id"`
			Provider      string                   `json:"provider"`
			Model         string                   `json:"model"`
			RevisedPrompt string                   `json:"revised_prompt,omitempty"`
		}{request, result.ProfileID, result.Provider, result.Model, img.RevisedPrompt}}); err != nil {
			return GenerateResult{}, fmt.Errorf("save generated image: %w", err)
		}
		slog.InfoContext(ctx, fmt.Sprintf("[imagegen] saved image path=%s bytes=%d mime=%s", relPath, len(img.Data), img.MIMEType))
		saved.Images = append(saved.Images, SavedImage{Path: relPath, MIMEType: img.MIMEType, SizeBytes: len(img.Data), RevisedPrompt: img.RevisedPrompt})
	}
	return saved, nil
}

func (s *Service) resolveDraftProfile(endpoint config.ImageAPIEndpointSettings, profile config.ImageAPIProfileSettings, comfyOnly bool) (config.ResolvedImageAPIProfile, error) {
	if s == nil || s.host == nil {
		return config.ResolvedImageAPIProfile{}, errors.New("image service host is unavailable")
	}
	snapshot := s.host.ImageConfigSnapshot()
	if !comfyOnly {
		return config.ResolveImageAPIProfileEndpointDraft(&snapshot, endpoint, profile)
	}
	resolved, err := config.ResolveImageAPIConnectionEndpointDraft(&snapshot, endpoint, profile)
	if err != nil {
		return config.ResolvedImageAPIProfile{}, err
	}
	if resolved.Protocol != config.ImageProtocolComfyUI {
		return config.ResolvedImageAPIProfile{}, errors.New("image profile does not use the ComfyUI workflow protocol")
	}
	return resolved, nil
}

const (
	imagePingTimeout       = 90 * time.Second
	comfyUIMetadataTimeout = 30 * time.Second
)

func withBoundTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= timeout {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, timeout)
}

func (s *Service) Ping(ctx context.Context, endpoint config.ImageAPIEndpointSettings, profile config.ImageAPIProfileSettings) (PingResult, error) {
	resolved, err := s.resolveDraftProfile(endpoint, profile, false)
	if err != nil {
		return PingResult{}, fmt.Errorf("image ping: %w", err)
	}
	const id = "__image_ping__"
	cfg := config.Config{
		DefaultImageAPIProfileID: id,
		ImageAPIEndpoints:        []config.ImageAPIEndpointSettings{{ID: id, Name: endpoint.Name, Provider: resolved.Provider, Protocol: resolved.Protocol, APIKey: resolved.APIKey, BaseURL: resolved.BaseURL, Headers: resolved.Headers}},
		ImageAPIProfiles: []config.ImageAPIProfileSettings{{
			ID: id, Name: resolved.Name, EndpointID: id, Model: resolved.Model, DefaultSize: resolved.Size,
			DefaultAspectRatio: resolved.AspectRatio, DefaultResolution: resolved.Resolution,
			DefaultQuality: resolved.Quality, DefaultOutputFormat: resolved.OutputFormat,
			DefaultNegativePrompt: resolved.NegativePrompt, DefaultSeed: resolved.Seed,
			DefaultPromptExtend: resolved.PromptExtend, DefaultThinkingMode: resolved.ThinkingMode,
			DefaultWatermark: resolved.Watermark, DefaultEnableSequential: resolved.EnableSequential,
			ComfyUI: &resolved.ComfyUI,
		}},
	}
	generateRequest := imagegen.GenerateRequest{
		ProfileID: id,
		Prompt:    "A plain white square on a plain white background.",
		N:         1,
	}
	if isBailianImageProtocol(resolved.Protocol) && (resolved.Size == "" || strings.EqualFold(resolved.Size, "auto")) {
		generateRequest.Size = "1024*1024"
	}
	pingCtx, cancel := withBoundTimeout(ctx, imagePingTimeout)
	defer cancel()
	started := time.Now()
	if _, err = imagegen.NewService().Generate(pingCtx, &cfg, generateRequest); err != nil {
		return PingResult{}, &providerRequestError{cause: fmt.Errorf("image ping: %w", err)}
	}
	return PingResult{OK: true, LatencyMS: time.Since(started).Milliseconds(), ProfileID: resolved.ProfileID, Provider: resolved.Provider, BaseURL: resolved.BaseURL, Model: resolved.Model}, nil
}

func (s *Service) DiscoverComfyUIWorkflows(ctx context.Context, endpoint config.ImageAPIEndpointSettings, profile config.ImageAPIProfileSettings) (imagegen.ComfyUIWorkflowCatalog, error) {
	resolved, err := s.resolveDraftProfile(endpoint, profile, true)
	if err != nil {
		return imagegen.ComfyUIWorkflowCatalog{}, fmt.Errorf("discover ComfyUI workflows: %w", err)
	}
	metaCtx, cancel := withBoundTimeout(ctx, comfyUIMetadataTimeout)
	defer cancel()
	catalog, err := imagegen.NewComfyUIAdapter(nil).DiscoverWorkflows(metaCtx, resolved)
	if err != nil {
		return imagegen.ComfyUIWorkflowCatalog{}, &providerRequestError{cause: fmt.Errorf("discover ComfyUI workflows: %w", err)}
	}
	slog.InfoContext(ctx, fmt.Sprintf("[image-comfyui] discovered saved workflows profile_id=%s count=%d", resolved.ProfileID, len(catalog.Workflows)))
	return catalog, nil
}

func (s *Service) LoadComfyUIWorkflow(ctx context.Context, endpoint config.ImageAPIEndpointSettings, profile config.ImageAPIProfileSettings, workflowPath string) (imagegen.ComfyUIWorkflowSnapshot, error) {
	resolved, err := s.resolveDraftProfile(endpoint, profile, true)
	if err != nil {
		return imagegen.ComfyUIWorkflowSnapshot{}, fmt.Errorf("load ComfyUI workflow: %w", err)
	}
	metaCtx, cancel := withBoundTimeout(ctx, comfyUIMetadataTimeout)
	defer cancel()
	snapshot, err := imagegen.NewComfyUIAdapter(nil).LoadWorkflow(metaCtx, resolved, strings.TrimSpace(workflowPath))
	if err != nil {
		return imagegen.ComfyUIWorkflowSnapshot{}, &providerRequestError{cause: fmt.Errorf("load ComfyUI workflow: %w", err)}
	}
	slog.InfoContext(ctx, fmt.Sprintf("[image-comfyui] loaded workflow snapshot profile_id=%s workflow_id=%s prompt_candidates=%d", resolved.ProfileID, snapshot.WorkflowID, len(snapshot.Candidates.Prompt)))
	return snapshot, nil
}

func isBailianImageProtocol(protocol string) bool {
	return protocol == config.ImageProtocolBailianOpenAI || protocol == config.ImageProtocolBailianMultimodal
}
