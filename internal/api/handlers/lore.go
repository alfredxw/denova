package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"

	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/route"

	imageapp "denova/internal/app/image"
	loreapp "denova/internal/app/lore"
	appsettings "denova/internal/app/settings"
	"denova/internal/book/lore"
	projectdomain "denova/internal/project"
	"denova/internal/speech"
)

func scopedLore[T any](fn func(context.Context, *app.RequestContext, projectdomain.Layout) (T, error)) app.HandlerFunc {
	return scoped(func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout) {
		v, err := fn(ctx, c, s)
		respondLore(c, v, err)
	})
}

func respondLore[T any](c *app.RequestContext, val T, err error) {
	respondProjectBook(c, val, err, "api.projectBook.loreFailed")
}

func respondLoreRules[T any](c *app.RequestContext, val T, err error, rules []errRule) {
	if err == nil || !writeErrRules(c, err, rules) {
		respondLore(c, val, err)
	}
}

func (h *Handlers) registerLoreRoutes(projects *route.RouterGroup) {
	l := projects.Group("/book/lore")
	l.GET("/items", scopedLore(func(ctx context.Context, _ *app.RequestContext, s projectdomain.Layout) (any, error) {
		items, err := h.app.Lore().Items(ctx, s.ProjectID)
		return map[string]any{"project_id": s.ProjectID, "items": items}, err
	}))
	l.POST("/items", scopedBind("detail:", func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout, input lore.ItemInput) {
		item, err := h.app.Lore().CreateItem(ctx, s.ProjectID, input)
		respondLore(c, map[string]any{"project_id": s.ProjectID, "item": item}, err)
	}))
	l.PUT("/items/:id", scopedBind("detail:", h.handleProjectLoreItemUpdate))
	l.DELETE("/items/:id", scopedLore(func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout) (any, error) {
		return map[string]string{"project_id": s.ProjectID, "status": "ok"}, h.app.Lore().DeleteItem(ctx, s.ProjectID, c.Param("id"))
	}))
	l.GET("/categories", scopedLore(func(ctx context.Context, _ *app.RequestContext, s projectdomain.Layout) (any, error) {
		return h.app.Lore().Categories(ctx, s.ProjectID)
	}))
	l.POST("/categories", scopedBind("api.common.invalidRequest", func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout, input lore.CategoryMutation) {
		items, err := h.app.Lore().MutateCategory(ctx, s.ProjectID, input)
		if err != nil {
			slog.WarnContext(ctx, "[lore] category mutation failed", "project_id", s.ProjectID, "operation", input.Op, "error", err)
		}
		respondLoreRules(c, items, err, []errRule{{400, "lore.categories.invalid", []error{lore.ErrCategory}}})
	}))
	l.GET("/index", scopedLore(func(ctx context.Context, _ *app.RequestContext, s projectdomain.Layout) (any, error) {
		return h.app.Lore().IndexGuide(ctx, s.ProjectID)
	}))
	l.PUT("/index", scopedBind("api.common.invalidRequest", func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout, input lore.IndexGuideUpdate) {
		res, err := h.app.Lore().UpdateIndexGuide(ctx, s.ProjectID, input)
		if err != nil {
			slog.WarnContext(ctx, "[lore] index update failed", "project_id", s.ProjectID, "error", err)
		}
		respondLoreRules(c, res, err, []errRule{
			{409, "api.resource.revisionConflict", []error{lore.ErrRevisionConflict}},
			{400, "lore.index.invalid", []error{lore.ErrIndexGuide}},
		})
	}))
	l.POST("/index/preview", scopedBind("api.common.invalidRequest", func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout, guide lore.IndexGuide) {
		if preview, err := h.app.Lore().PreviewIndexGuide(ctx, s.ProjectID, guide); err != nil {
			slog.WarnContext(ctx, "[lore] index preview failed", "project_id", s.ProjectID, "error", err)
			writeErrorKey(c, 400, "lore.index.previewFailed")
		} else {
			writeJSON(c, 200, struct {
				lore.IndexPreview
				TokenEstimate int `json:"token_estimate"`
			}{preview, agentmodel.EstimateTextTokens(preview.Markdown)})
		}
	}))
	l.POST("/classification/preview", scopedBind("?detail:", func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout, body loreapp.ClassificationPreviewRequest) {
		preview, err := h.app.Lore().PreviewClassification(ctx, s.ProjectID, body)
		respondLore(c, preview, err)
	}))
	l.POST("/classification/apply", scopedBind("detail:", func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout, body loreapp.ClassificationApplyRequest) {
		res, err := h.app.Lore().ApplyClassification(ctx, s.ProjectID, body)
		respondLoreRules(c, res, err, []errRule{{409, "api.resource.revisionConflict", []error{lore.ErrRevisionConflict}}})
	}))
	l.POST("/items/:id/image/generate", scopedBind("?detail:", h.handleLoreItemImageGenerate))
	l.POST("/items/:id/speech/generate", scoped(h.handleLoreItemSpeechGenerate))
	l.POST("/items/:id/materials/upload", scoped(func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout) {
		if fn, data, ok := readUploadedFile(c, lore.MaxMaterialUploadBytes, "api.lore.materialUploadRequired", "api.lore.materialTooLarge", "api.lore.materialReadFailed"); ok {
			item, err := h.app.Lore().UploadItemMaterial(ctx, s.ProjectID, c.Param("id"), fn, data)
			respondLoreRules(c, item, err, loreMaterialErrRules)
		}
	}))
	l.POST("/items/:id/materials", scopedBind("api.common.invalidRequest", func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout, body lore.MaterialMutation) {
		item, err := h.app.Lore().MutateMaterial(ctx, s.ProjectID, c.Param("id"), body)
		respondLoreRules(c, item, err, loreMaterialErrRules)
	}))
	l.GET("/assets", scopedLore(func(ctx context.Context, _ *app.RequestContext, s projectdomain.Layout) (any, error) {
		return h.app.Lore().MaterialAssets(ctx, s.ProjectID)
	}))
}

var loreMaterialErrRules = []errRule{
	{400, "api.lore.materialInvalid", []error{lore.ErrMaterialInvalid}},
	{400, "api.lore.materialTooLarge", []error{lore.ErrMaterialTooLarge}},
	{400, "api.lore.materialURL", []error{lore.ErrMaterialURL}},
	{400, "api.lore.materialDownload", []error{lore.ErrMaterialDownload}},
	{400, "api.lore.materialRemoteImage", []error{lore.ErrMaterialRemoteImage}},
}

func (h *Handlers) handleProjectLoreItemUpdate(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout, input lore.ItemInput) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(c.Request.Body(), &fields); err != nil {
		writeErrorKey(c, 400, "api.common.invalidRequestWithDetail", "detail", err.Error())
		return
	}
	var missing []string
	for _, f := range [...]string{"enabled", "type", "name", "importance", "tags", "brief_description", "keywords", "load_mode", "content"} {
		if _, exists := fields[f]; !exists {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		writeErrorKey(c, 400, "api.projectBook.loreFieldsRequired", "fields", strings.Join(missing, ", "))
		return
	}
	if bodyID := strings.TrimSpace(input.ID); bodyID != "" && bodyID != strings.TrimSpace(c.Param("id")) {
		writeErrorKey(c, 400, "api.projectBook.loreIDMismatch")
		return
	}
	item, err := h.app.Lore().UpdateItem(ctx, scope.ProjectID, c.Param("id"), input)
	respondLoreRules(c, map[string]any{"project_id": scope.ProjectID, "item": item}, err, []errRule{
		{409, "api.resource.revisionConflict", []error{lore.ErrRevisionConflict}},
	})
}

func (h *Handlers) handleLoreItemImageGenerate(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout, body loreapp.ItemImageGenerateRequest) {
	item, err := h.app.Lore().GenerateItemImage(ctx, scope.ProjectID, c.Param("id"), body)
	if err == nil {
		writeJSON(c, 200, item)
		return
	}
	var toolErr *imageapp.ImageToolError
	switch {
	case errors.Is(err, imageapp.ErrImageToolNotCalled):
		writeErrorKey(c, 400, "api.lore.imageAgentNotCalled")
	case errors.Is(err, imageapp.ErrImageOutputMissing):
		writeErrorKey(c, 400, "api.lore.imageAgentOutputMissing")
	case errors.As(err, &toolErr):
		if toolErr.Detail == "" {
			writeErrorKey(c, 400, "api.lore.imageAgentToolFailed")
		} else {
			writeErrorKey(c, 400, "api.lore.imageAgentToolFailedWithDetail", "detail", toolErr.Detail)
		}
	default:
		writeProjectBookError(c, err, "api.projectBook.loreFailed")
	}
}

func (h *Handlers) handleLoreItemSpeechGenerate(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout) {
	var body loreapp.ItemSpeechGenerateRequest
	if decodeStrictJSONRequest(c.Request.Body(), &body) != nil {
		writeSpeechError(c, 400, speech.InvalidInput)
		return
	}
	layered, err := h.app.SettingsService().Snapshot(appsettings.Global())
	if err != nil {
		writeSpeechError(c, 500, speech.Service)
		return
	}
	if layered.Effective.Speech == nil {
		writeSpeechError(c, 400, speech.Unconfigured)
		return
	}
	item, err := h.app.Lore().GenerateItemSpeech(ctx, scope.ProjectID, c.Param("id"), body, *layered.Effective.Speech)
	var speechErr speech.Error
	if errors.As(err, &speechErr) {
		writeSpeechError(c, choose(speechErr == speech.Unconfigured || speechErr == speech.InvalidInput || speechErr == speech.InvalidURL, 400, 502), err)
		return
	}
	respondLore(c, item, err)
}
