package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/route"

	"denova/config"
	"denova/internal/agentprofiles"
	agentattachment "denova/internal/agents/attachment"
	agentruntime "denova/internal/agents/runtime"
	"denova/internal/analytics"
	appsvc "denova/internal/app"
	imageapp "denova/internal/app/image"
	modelsapp "denova/internal/app/models"
	appsettings "denova/internal/app/settings"
	imagegen "denova/internal/image/generation"
	projectdomain "denova/internal/project"
	"denova/internal/speech"
	"denova/internal/webaccess"
)

func (h *Handlers) registerSettingsRoutes(api, projects *route.RouterGroup) {
	for _, g := range []*route.RouterGroup{projects, api} {
		g.GET("/settings", func(_ context.Context, c *app.RequestContext) {
			if layered, err := h.app.SettingsService().Snapshot(settingsTarget(c)); err != nil {
				writeError(c, 500, err.Error())
			} else {
				writeSettingsSnapshot(c, layered)
			}
		})
		g.PATCH("/settings", h.handleSettingsPatch)
	}
	projects.GET("/attachments/:attachment_id", scoped(h.handleAttachmentImage))

	api.POST("/settings/web-search/test", h.HandleWebSearchTest)
	api.DELETE("/settings/agent-approval-rules/:id", func(_ context.Context, c *app.RequestContext) {
		if id := strings.TrimSpace(c.Param("id")); id == "" {
			writeErrorKey(c, 400, "api.common.invalidRequestWithDetail", "detail", "agent approval rule id is required")
		} else if _, layered, err := h.app.SettingsService().RemoveAgentApprovalRule(id); err != nil {
			writeError(c, 500, err.Error())
		} else {
			writeSettingsSnapshot(c, layered)
		}
	})

	api.GET("/models/catalog", func(_ context.Context, c *app.RequestContext) {
		catalog, err := h.app.Models().Catalog()
		if err != nil {
			writeError(c, 500, err.Error())
			return
		}
		payload, err := json.Marshal(catalog)
		if err != nil {
			writeError(c, 500, err.Error())
			return
		}
		sum := sha256.Sum256(payload)
		etag := `"` + hex.EncodeToString(sum[:12]) + `"`
		c.Response.Header.Set("Cache-Control", "no-cache")
		c.Response.Header.Set("ETag", etag)
		if etagMatches(string(c.Request.Header.Peek("If-None-Match")), etag) {
			c.SetStatusCode(304)
			return
		}
		c.Data(200, "application/json; charset=utf-8", payload)
	})
	api.POST("/models/discover", probeHandler(modelsapp.IsProviderRequestError, func(ctx context.Context, r modelProfileProbeReq) (any, error) {
		return h.app.Models().List(ctx, r.Endpoint, r.Profile)
	}))
	api.POST("/models/ping", probeHandler(modelsapp.IsProviderRequestError, func(ctx context.Context, r modelProfileProbeReq) (any, error) {
		return h.app.Models().Ping(ctx, r.Endpoint, r.Profile)
	}))

	api.POST("/decision/ping", h.HandleDecisionPing)

	api.POST("/images/generate", h.handleImageGenerate)
	api.POST("/images/ping", probeHandler(imageapp.IsProviderRequestError, func(ctx context.Context, r imageEndpointProbeReq) (any, error) {
		return h.app.Images().Ping(ctx, r.Endpoint, r.Profile)
	}))
	api.POST("/images/comfyui/workflows/discover", probeHandler(imageapp.IsProviderRequestError, func(ctx context.Context, r imageEndpointProbeReq) (any, error) {
		return h.app.Images().DiscoverComfyUIWorkflows(ctx, r.Endpoint, r.Profile)
	}))
	api.POST("/images/comfyui/workflows/load", probeHandler(imageapp.IsProviderRequestError, func(ctx context.Context, r struct {
		Endpoint config.ImageAPIEndpointSettings `json:"endpoint"`
		Profile  config.ImageAPIProfileSettings  `json:"profile"`
		Path     string                          `json:"path"`
	}) (any, error) {
		return h.app.Images().LoadComfyUIWorkflow(ctx, r.Endpoint, r.Profile, r.Path)
	}))

	api.POST("/speech", h.handleSpeech)
	api.DELETE("/speech/:id", func(_ context.Context, c *app.RequestContext) { h.speechRequests.Cancel(c.Param("id")); c.Status(204) })
}

func (h *Handlers) handleSettingsPatch(_ context.Context, c *app.RequestContext) {
	body, ok := bindStrict[struct {
		Layer        string          `json:"layer"`
		BaseRevision string          `json:"base_revision,omitempty"`
		Changes      json.RawMessage `json:"changes"`
	}](c, "detail:")
	if !ok {
		return
	}
	layer, err := config.ParseSettingsLayer(body.Layer)
	if err != nil {
		writeErrorKey(c, 400, "api.common.invalidRequestWithDetail", "detail", err.Error())
		return
	}
	var changed map[string]json.RawMessage
	_ = json.Unmarshal(body.Changes, &changed)
	_, hasTheme := changed["theme"]
	_, hasLang := changed["language"]
	var before config.LayeredSettings
	var beforeErr error
	if hasTheme || hasLang {
		before, beforeErr = h.app.SettingsService().Snapshot(settingsTarget(c))
	}
	layered, err := h.app.SettingsService().Patch(settingsTarget(c), layer, body.Changes, body.BaseRevision)
	if err != nil {
		if writeSettingsMutationError(c, err) {
			return
		}
		if status, key := matchErrRule(err, settingsFieldErrRules, 0, ""); key == "api.common.invalidRequestWithDetail" {
			writeErrorKey(c, status, key, "detail", err.Error())
		} else if key != "" {
			writeErrorKey(c, status, key)
		} else {
			writeError(c, 500, err.Error())
		}
		return
	}
	if beforeErr == nil {
		if hasTheme && before.Effective.Theme != layered.Effective.Theme {
			h.app.Analytics().SettingChanged("theme", layered.Effective.Theme)
		}
		if hasLang && before.Effective.Language != layered.Effective.Language {
			h.app.Analytics().SettingChanged("language", layered.Effective.Language)
		}
	}
	writeSettingsSnapshot(c, layered)
}

var settingsFieldErrRules = []errRule{
	{409, "api.settings.revisionConflict", []error{config.ErrSettingsRevisionConflict}},
	{400, "api.settings.workspaceMissing", []error{appsvc.ErrNoWorkspaceOpen}},
	{400, "api.common.invalidRequestWithDetail", []error{
		config.ErrInvalidTerminalCommand, config.ErrInvalidAgentQuickPrompt,
		config.ErrInvalidSettingsPatch, config.ErrUnsupportedSettingsLayer,
	}},
	{400, "market.errors.invalidRegistryURL", []error{config.ErrInvalidMarketRegistryURL}},
	{400, "api.settings.lanUsernameRequired", []error{config.ErrRemoteAccessUsernameRequired}},
	{400, "api.settings.lanPasswordRequired", []error{config.ErrRemoteAccessPasswordRequired}},
}

func writeSettingsSnapshot(c *app.RequestContext, layered config.LayeredSettings) {
	c.JSON(200, struct {
		config.LayeredSettings
		AgentConfiguration map[string]agentruntime.AgentConfiguration `json:"agent_configuration"`
	}{layered, agentruntime.ProjectAgentConfiguration(layered.Effective)})
}

func etagMatches(header, etag string) bool {
	if header == "" || etag == "" {
		return false
	}
	target := strings.TrimPrefix(strings.TrimSpace(etag), "W/")
	for part := range strings.SplitSeq(header, ",") {
		candidate := strings.TrimSpace(part)
		if candidate == "*" || strings.TrimPrefix(candidate, "W/") == target {
			return true
		}
	}
	return false
}

func settingsTarget(c *app.RequestContext) appsettings.Target {
	if layout := projectScope(c); layout.ProjectID != "" {
		return appsettings.Project(layout.ProjectID)
	}
	return appsettings.Global()
}

func writeSettingsMutationError(c *app.RequestContext, err error) bool {
	var partial *agentprofiles.MutationError
	if !errors.As(err, &partial) {
		return false
	}
	status := choose(errors.Is(err, config.ErrSettingsRevisionConflict), 409, choose(errors.Is(err, config.ErrInvalidAgentProfile), 400, 500))
	c.JSON(status, map[string]any{
		"error": messageKey(c, "api.settings.fileSaveFailed", "paths", strings.Join(partial.FailedPaths(), ", ")),
		"code":  "settings_file_save_failed", "details": map[string]any{"files": partial.Files},
	})
	return true
}

func (h *Handlers) HandleWebSearchTest(ctx context.Context, c *app.RequestContext) {
	c.Header("Cache-Control", "no-store")
	var body struct {
		Settings *config.WebAccessSettings `json:"settings"`
		Query    string                    `json:"query"`
	}
	if decodeStrictJSONRequest(c.Request.Body(), &body) != nil || body.Settings == nil {
		writeWebSearchError(c, "invalid_request")
		return
	}
	if body.Settings.Validate() != nil {
		writeWebSearchError(c, "configuration")
		return
	}
	resolved := webaccess.ConfigFromSettings(config.ResolveWebAccessSettings(*body.Settings))
	resolved.SearchFallback = "none"
	client, err := webaccess.New(resolved)
	if err != nil {
		writeWebSearchError(c, "configuration")
		return
	}
	defer func() {
		if err := client.Close(ctx); err != nil {
			slog.WarnContext(ctx, "[webaccess] preview cleanup failed", "error", err)
		}
	}()
	probe, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	started := time.Now()
	if res, err := client.Search(probe, webaccess.SearchRequest{Query: body.Query}); err != nil {
		code := webaccess.SearchErrorCode(err)
		slog.WarnContext(ctx, "[webaccess] search preview failed", "provider", resolved.SearchProvider, "code", code)
		writeWebSearchError(c, code)
	} else if res.Status == webaccess.SearchStatusProvidersUnavailable {
		writeWebSearchError(c, "unavailable")
	} else {
		c.JSON(200, struct {
			Provider  string                   `json:"provider"`
			Status    webaccess.SearchStatus   `json:"status"`
			Results   []webaccess.SearchResult `json:"results"`
			ElapsedMS int64                    `json:"elapsed_ms"`
		}{res.Provider, res.Status, res.Results, time.Since(started).Milliseconds()})
	}
}

func writeWebSearchError(c *app.RequestContext, code string) {
	key := "settings.webAccess.error." + code
	c.JSON(400, map[string]string{"error": messageKey(c, key), "code": key})
}

func probeHandler[Req, Res any](isProviderErr func(error) bool, run func(context.Context, Req) (Res, error)) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		if body, ok := bindStrict[Req](c, "detail:"); ok {
			if res, err := run(ctx, body); err == nil {
				c.JSON(200, res)
			} else if isProviderErr(err) {
				writeError(c, 422, err.Error())
			} else {
				writeErrorKey(c, 400, "api.common.invalidRequestWithDetail", "detail", err.Error())
			}
		}
	}
}

type modelProfileProbeReq struct {
	Endpoint config.ModelEndpointSettings `json:"endpoint"`
	Profile  config.ModelProfileSettings  `json:"profile"`
}

type imageEndpointProbeReq struct {
	Endpoint config.ImageAPIEndpointSettings `json:"endpoint"`
	Profile  config.ImageAPIProfileSettings  `json:"profile"`
}

func (h *Handlers) handleImageGenerate(ctx context.Context, c *app.RequestContext) {
	req, ok := bindJSON[imagegen.GenerateRequest](c, "detail:")
	if !ok {
		return
	}
	usageRun := h.app.Analytics().BeginRun(analytics.Image, analytics.Native, analytics.User)
	if res, err := h.app.Images().Generate(ctx, req); err != nil {
		usageRun.Fail(err)
		if err == appsvc.ErrNoWorkspace {
			writeErrorKey(c, 400, "api.settings.workspaceMissing")
		} else {
			writeError(c, 400, err.Error())
		}
	} else {
		usageRun.Finish(analytics.Success)
		c.JSON(200, res)
	}
}

func (h *Handlers) resolveSpeechSettings(c *app.RequestContext, preview *config.SpeechSettings) (config.SpeechSettings, bool) {
	if preview != nil {
		return *preview, true
	}
	layered, err := h.app.SettingsService().Snapshot(appsettings.Global())
	if err != nil {
		writeSpeechError(c, 500, speech.Service)
		return config.SpeechSettings{}, false
	}
	if layered.Effective.Speech == nil {
		writeSpeechError(c, 400, speech.Unconfigured)
		return config.SpeechSettings{}, false
	}
	return *layered.Effective.Speech, true
}

func (h *Handlers) handleSpeech(ctx context.Context, c *app.RequestContext) {
	var body struct {
		ID      string                 `json:"id"`
		Input   string                 `json:"input"`
		Preview *config.SpeechSettings `json:"preview,omitempty"`
	}
	if decodeStrictJSONRequest(c.Request.Body(), &body) != nil {
		writeSpeechError(c, 400, speech.InvalidInput)
		return
	}
	preview := body.Preview
	if preview != nil {
		if !config.ValidSpeechProvider(preview.Provider) {
			writeSpeechError(c, 400, speech.Provider)
			return
		}
		normalized := config.NormalizeSpeechSettings(*preview)
		preview = &normalized
	}
	settings, ok := h.resolveSpeechSettings(c, preview)
	if !ok {
		return
	}
	if data, err := h.speechRequests.Synthesize(ctx, body.ID, settings, body.Input); errors.Is(err, context.Canceled) {
		c.Status(204)
	} else if err != nil {
		slog.Warn("Speech synthesis failed", "reason", speech.ErrorKey(err))
		writeSpeechError(c, speechErrorStatus(err), err)
	} else {
		c.Header("Cache-Control", "no-store")
		c.Data(200, "audio/mpeg", data)
	}
}

// speechErrorStatus separates configuration/input failures from upstream
// service failures without exposing upstream response details.
func speechErrorStatus(err error) int {
	for _, target := range []speech.Error{speech.Unconfigured, speech.InvalidURL, speech.InvalidInput, speech.Provider, speech.Format} {
		if errors.Is(err, target) {
			return 400
		}
	}
	return 502
}

func writeSpeechError(c *app.RequestContext, status int, err error) {
	key := speech.ErrorKey(err)
	c.JSON(status, map[string]string{"error": messageKey(c, key), "code": key})
}

func (h *Handlers) handleAttachmentImage(ctx context.Context, c *app.RequestContext, project projectdomain.Layout) {
	scopeID, attachmentID := strings.TrimSpace(c.Query("scope_id")), strings.TrimSpace(c.Param("attachment_id"))
	var scope agentattachment.Scope
	switch strings.TrimSpace(c.Query("scope")) {
	case "session":
		scope = agentattachment.SessionScope(scopeID)
	case "story":
		scope = agentattachment.StoryScope(scopeID)
	}
	if scopeID == "" || attachmentID == "" || scope.Kind == "" {
		writeErrorKey(c, 400, "api.attachments.scopeRequired")
		return
	}
	res, err := agentattachment.ReadImageConditional(project.StoreRoot, scope, attachmentID, string(c.Request.Header.Peek("If-None-Match")))
	if err != nil {
		status := choose(errors.Is(err, agentattachment.ErrImageNotFound) || errors.Is(err, agentattachment.ErrImagePreviewDisabled), 404, 500)
		slog.WarnContext(ctx, "[handlers] attachment image preview failed", "project_id", project.ProjectID, "scope", scope.Kind, "scope_id", scope.ID, "attachment_id", attachmentID, "error", err)
		writeErrorKey(c, status, "api.attachments.previewUnavailable")
		return
	}
	etag := `"` + res.SHA256 + `"`
	c.Response.Header.Set("Cache-Control", "private, max-age=31536000, immutable")
	c.Response.Header.Set("ETag", etag)
	c.Response.Header.Set("X-Content-Type-Options", "nosniff")
	if res.NotModified {
		c.SetStatusCode(304)
		return
	}
	c.Data(200, res.MediaType, res.Data)
}
