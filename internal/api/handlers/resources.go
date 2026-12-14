package handlers

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/route"

	appsvc "denova/internal/app"
	"denova/internal/app/resourcecatalog"
	"denova/internal/app/resourceexchange"
	"denova/internal/book/lore"
	"denova/internal/platform"
	"denova/internal/revisionfile"
	"denova/internal/style"
)

var (
	exchangeErrRules = []errRule{
		{400, "api.lore.nameRequiredForID", []error{lore.ErrNameRequiredForID}},
		{409, "api.characterCard.reviewPlanRequired", []error{resourceexchange.ErrImportReviewRequired}},
		{400, "market.errors.creatorInvalid", []error{resourceexchange.ErrCreatorInvalid}},
		{409, "market.errors.localModified", []error{resourceexchange.ErrLocalModified}},
		{409, "market.errors.resourceOwned", []error{resourceexchange.ErrResourceOwned}},
		{409, "market.errors.skillExists", []error{resourceexchange.ErrSkillExists}},
		{409, "market.errors.sourceChanged", []error{resourceexchange.ErrSourceChanged}},
		{409, "market.errors.bundleOwned", []error{resourceexchange.ErrBundleOwned}},
		{409, "market.errors.busy", []error{resourceexchange.ErrResourcesBusy}},
		{409, "market.errors.referenceChanged", []error{resourceexchange.ErrReferenceChanged}},
	}
	exchangePlatformCodeKeys = map[string]struct {
		status int
		key    string
	}{
		"GITHUB_UNAVAILABLE": {502, "market.errors.downloadFailed"}, "GITHUB_FORBIDDEN": {502, "market.errors.githubDenied"},
		"GITHUB_AUTH_FAILED": {502, "market.errors.githubTokenRejected"}, "GITHUB_RATE_LIMIT": {429, "market.errors.githubRateLimited"},
	}
)

func exchangeError(ctx context.Context, c *app.RequestContext, err error) {
	slog.WarnContext(ctx, "resource_exchange_failed", "error", err)
	status, key := 400, "market.errors.operationFailed"
	var platformErr *platform.Error
	var conflict *revisionfile.ConflictError
	if errors.As(err, &platformErr) {
		if platformErr.Code == "GITHUB_RATE_LIMIT" && platformErr.RetryAt != "" {
			writeErrorKey(c, 429, "market.errors.githubRateLimitedUntil", "time", platformErr.RetryAt, "detail", err.Error())
			return
		}
		if mapped, ok := exchangePlatformCodeKeys[platformErr.Code]; ok {
			status, key = mapped.status, mapped.key
		}
	}
	if key == "market.errors.operationFailed" {
		if errors.As(err, &conflict) {
			status, key = 409, "api.resource.revisionConflict"
		} else {
			status, key = matchErrRule(err, exchangeErrRules, status, key)
		}
	}
	writeErrorKey(c, status, key, "detail", err.Error())
}

func exSend(ctx context.Context, c *app.RequestContext, value any, err error) {
	if err != nil {
		exchangeError(ctx, c, err)
	} else {
		writeJSON(c, 200, value)
	}
}
func exOK(ctx context.Context, c *app.RequestContext, err error) {
	exSend(ctx, c, map[string]bool{"ok": true}, err)
}
func exZip(ctx context.Context, c *app.RequestContext, filename string, raw []byte, err error) {
	if err != nil {
		exchangeError(ctx, c, err)
	} else {
		c.Header("Content-Disposition", "attachment; filename="+filename)
		c.Data(200, "application/zip", raw)
	}
}
func exCtx[T any](fn func(context.Context) (T, error)) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) { v, err := fn(ctx); exSend(ctx, c, v, err) }
}
func exID[T any](fn func(context.Context, string) (T, error)) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		v, err := fn(ctx, c.Param("id"))
		exSend(ctx, c, v, err)
	}
}
func exZipID(name string, fn func(context.Context, string) ([]byte, error)) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		raw, err := fn(ctx, c.Param("id"))
		exZip(ctx, c, name, raw, err)
	}
}
func exBind[Req any](fn func(context.Context, *app.RequestContext, Req)) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		var req Req
		if err := c.BindJSON(&req); err != nil {
			exchangeError(ctx, c, err)
		} else {
			fn(ctx, c, req)
		}
	}
}
func exBindSend[Req, Res any](fn func(context.Context, Req) (Res, error)) app.HandlerFunc {
	return exBind(func(ctx context.Context, c *app.RequestContext, req Req) {
		v, err := fn(ctx, req)
		exSend(ctx, c, v, err)
	})
}

type skillMutationReq struct {
	Scope        appsvc.SkillScope `json:"scope"`
	Name         string            `json:"name"`
	Path         string            `json:"path"`
	Content      string            `json:"content"`
	TargetScope  appsvc.SkillScope `json:"target_scope"`
	TargetName   string            `json:"target_name"`
	BaseRevision string            `json:"base_revision"`
	Description  string            `json:"description"`
	Agents       []string          `json:"agents"`
	Category     string            `json:"category"`
	Capabilities []string          `json:"capabilities"`
}

func (h *Handlers) registerResourceRoutes(api, projects *route.RouterGroup, local app.HandlerFunc) {
	market := func(refresh bool) app.HandlerFunc {
		return func(ctx context.Context, c *app.RequestContext) {
			if res, err := h.app.ResourceMarketCatalog(ctx, refresh); err != nil {
				writeErrorKey(c, 503, "market.errors.catalogUnavailable")
			} else {
				writeJSON(c, 200, res)
			}
		}
	}
	api.GET("/resource-market/catalog", market(false))
	api.POST("/resource-market/catalog/refresh", local, market(true))

	re, ex := api.Group("/resource-exchange"), h.app.ResourceExchange()
	re.POST("/previews", local, h.handleResourcePreview)
	re.GET("/previews/:id/files", func(ctx context.Context, c *app.RequestContext) {
		res, err := ex.PreviewFiles(ctx, c.Param("id"), c.Query("candidate_id"), c.Query("resource_id"), c.Query("path"), c.Query("item_id"))
		exSend(ctx, c, res, err)
	})
	re.DELETE("/previews/:id", local, func(ctx context.Context, c *app.RequestContext) { exOK(ctx, c, ex.DiscardPreview(c.Param("id"))) })
	re.POST("/plans", local, exBind(func(ctx context.Context, c *app.RequestContext, req resourceexchange.PlanRequest) {
		plan, err := ex.Plan(ctx, req)
		exSend(ctx, c, plan.PublicPlan(), err)
	}))
	re.POST("/plans/:id/apply", local, exID(h.app.ApplyResourcePlan))
	re.GET("/installations", exCtx(ex.Installations))
	re.GET("/export-resources", func(ctx context.Context, c *app.RequestContext) {
		res, err := ex.ExportResources(ctx, c.Query("project_id"))
		exSend(ctx, c, res, err)
	})
	re.POST("/exports", local, exBindSend(ex.PrepareExport))
	re.GET("/exports/:id/download", exZipID("denova-resources.zip", ex.ReadExport))
	re.GET("/export-definitions", exCtx(ex.ExportDefinitions))
	re.PUT("/export-definitions", local, exBindSend(ex.SaveExportDefinition))
	re.DELETE("/export-definitions/:id", local, func(ctx context.Context, c *app.RequestContext) {
		exOK(ctx, c, ex.DeleteExportDefinition(ctx, c.Param("id"), c.Query("revision")))
	})
	re.POST("/export", local, exBind(func(ctx context.Context, c *app.RequestContext, req resourceexchange.ExportRequest) {
		raw, err := ex.Export(ctx, req)
		exZip(ctx, c, "denova-resources.zip", raw, err)
	}))
	re.GET("/installations/:id/backups", exID(ex.Backups))
	re.GET("/backups/:id/download", exZipID("denova-installation-backup.zip", ex.DownloadBackup))
	re.POST("/backups/:id/restore-plan", local, func(ctx context.Context, c *app.RequestContext) {
		plan, err := ex.PlanRestore(ctx, c.Param("id"))
		exSend(ctx, c, plan.PublicPlan(), err)
	})
	re.POST("/installations/:id/detach", local, func(ctx context.Context, c *app.RequestContext) { exOK(ctx, c, ex.Detach(ctx, c.Param("id"))) })
	re.POST("/installations/:id/check", local, exID(ex.CheckUpdate))
	re.POST("/installations/:id/policy", local, exBind(func(ctx context.Context, c *app.RequestContext, body struct {
		Mode string `json:"update_mode"`
	}) {
		exOK(ctx, c, ex.SetUpdateMode(ctx, c.Param("id"), body.Mode))
	}))

	cat := h.app.ResourceCatalog()
	// Skills mounted identically at global (/api) and project-scoped (/api/projects/:project_id) levels.
	for _, g := range []*route.RouterGroup{projects, api} {
		sk := g.Group("/skills")
		sk.GET("", callJSON(500, func(ctx context.Context, c *app.RequestContext) (any, error) {
			return cat.SkillSnapshot(ctx, skillTarget(c))
		}))
		sk.PATCH("/preferences", func(ctx context.Context, c *app.RequestContext) {
			if ch, ok := bindJSON[resourcecatalog.SkillPreferenceChange](c, "detail:api.skills.preferenceFailed"); ok {
				if snap, err := cat.SetSkillPreference(ctx, skillTarget(c), ch); err != nil {
					slog.ErrorContext(ctx, "Change Skill preference failed", "error", err)
					writeErrorKey(c, 400, "api.skills.preferenceFailed", "detail", err.Error())
				} else {
					writeJSON(c, 200, snap)
				}
			}
		})
		sk.GET("/document", func(ctx context.Context, c *app.RequestContext) {
			if scope, name, _, ok := requireSkillQuery(c, false); ok {
				doc, err := cat.SkillDocument(ctx, skillTarget(c), scope, name)
				respondJSON(c, doc, err, 400)
			}
		})
		sk.GET("/file", func(ctx context.Context, c *app.RequestContext) {
			if scope, name, p, ok := requireSkillQuery(c, true); ok {
				doc, err := cat.SkillFileDocument(ctx, skillTarget(c), scope, name, p)
				respondJSON(c, doc, err, 400)
			}
		})
		sk.POST("", bindCall("detail:", 400, func(ctx context.Context, c *app.RequestContext, b skillMutationReq) (any, error) {
			return cat.CreateSkill(ctx, skillTarget(c), appsvc.SkillScope(strings.TrimSpace(string(b.Scope))), strings.TrimSpace(b.Name),
				appsvc.SkillCreateMetadata{Description: b.Description, Agents: b.Agents, Category: b.Category, Capabilities: b.Capabilities})
		}))
		sk.PUT("/document", func(ctx context.Context, c *app.RequestContext) {
			if b, ok := bindJSON[skillMutationReq](c, "detail:"); ok {
				scope, name := appsvc.SkillScope(strings.TrimSpace(string(b.Scope))), strings.TrimSpace(b.Name)
				doc, err := cat.SaveSkillAs(ctx, skillTarget(c), scope, name,
					appsvc.SkillScope(firstNonEmpty(string(b.TargetScope), string(scope))), firstNonEmpty(b.TargetName, name), b.Content, strings.TrimSpace(b.BaseRevision))
				respondSkillSave(c, doc, err)
			}
		})
		sk.PUT("/file", func(ctx context.Context, c *app.RequestContext) {
			if b, ok := bindJSON[skillMutationReq](c, "detail:"); ok {
				scope, name, p := appsvc.SkillScope(strings.TrimSpace(string(b.Scope))), strings.TrimSpace(b.Name), strings.TrimSpace(b.Path)
				if scope == "" || name == "" || p == "" {
					writeErrorKey(c, 400, "api.skills.scopeNamePathRequired")
				} else {
					doc, err := cat.SaveSkillFile(ctx, skillTarget(c), scope, name, p, b.Content, strings.TrimSpace(b.BaseRevision))
					respondSkillSave(c, doc, err)
				}
			}
		})
		sk.DELETE("/document", func(ctx context.Context, c *app.RequestContext) {
			if scope, name, _, ok := requireSkillQuery(c, false); ok {
				respondStatusOK(c, cat.DeleteSkill(ctx, skillTarget(c), scope, name))
			}
		})
	}

	st := api.Group("/styles")
	st.GET("", callJSON(409, func(_ context.Context, _ *app.RequestContext) (any, error) {
		refs, err := cat.StyleReferences()
		return map[string]any{"styles": refs}, err
	}))
	st.POST("", bindCall("detail:", 400, func(_ context.Context, _ *app.RequestContext, body style.WriteRequest) (any, error) {
		return cat.SaveStyleReference(body)
	}))
	st.GET("/file", func(_ context.Context, c *app.RequestContext) {
		if p := strings.TrimSpace(c.Query("path")); p == "" {
			writeError(c, 400, "文风参考路径不能为空")
		} else if doc, err := cat.StyleReferenceFile(p); err != nil {
			writeError(c, fileReadStatus(err), err.Error())
		} else {
			writeJSON(c, 200, doc)
		}
	})
	st.PUT("/file", func(_ context.Context, c *app.RequestContext) {
		if body, ok := bindJSON[style.UpdateRequest](c, "detail:"); ok {
			doc, err := cat.UpdateStyleReferenceFile(body)
			respondJSON(c, doc, err, choose(errors.Is(err, style.ErrReferenceRevisionConflict), 409, choose(os.IsNotExist(err), 404, 400)))
		}
	})
	st.DELETE("", callOK(func(_ context.Context, c *app.RequestContext) error {
		return cat.DeleteStyleReference(firstNonEmpty(c.Query("path"), c.Param("path")))
	}))
}

func (h *Handlers) handleResourcePreview(ctx context.Context, c *app.RequestContext) {
	var source resourceexchange.Source
	var raw []byte
	if strings.HasPrefix(string(c.ContentType()), "multipart/form-data") {
		header, err := c.FormFile("file")
		if err != nil || header.Size > platform.MaxPackageBytes {
			writeErrorKey(c, 400, "market.errors.invalidFile")
			return
		}
		file, err := header.Open()
		if err != nil {
			exchangeError(ctx, c, err)
			return
		}
		defer file.Close()
		if raw, err = io.ReadAll(io.LimitReader(file, platform.MaxPackageBytes+1)); err != nil || len(raw) > platform.MaxPackageBytes {
			writeErrorKey(c, 400, "market.errors.invalidFile")
			return
		}
		source = resourceexchange.Source{Kind: "file", Filename: header.Filename}
	} else {
		var in struct {
			resourceexchange.Source
			Directory string `json:"directory"`
		}
		if err := c.BindJSON(&in); err != nil {
			exchangeError(ctx, c, err)
			return
		}
		if in.Kind == "directory" {
			cand, err := h.app.Platform().PreviewExtensionDirectory(in.Directory)
			if err != nil {
				platformManagementError(c, err)
				return
			}
			defer h.app.Platform().DiscardCandidate(cand.ID)
			res, err := h.app.ResourceExchange().PreviewExtension(ctx, cand.ID)
			exSend(ctx, c, res, err)
			return
		}
		source = in.Source
		source.Commit, source.Filename = "", ""
	}
	res, err := h.app.ResourceExchange().Preview(ctx, source, raw)
	exSend(ctx, c, res, err)
}

func skillTarget(c *app.RequestContext) resourcecatalog.SkillTarget {
	if layout := projectScope(c); layout.ProjectID != "" {
		return resourcecatalog.ProjectSkills(layout.ProjectID)
	}
	return resourcecatalog.GlobalSkills()
}

func requireSkillQuery(c *app.RequestContext, needPath bool) (appsvc.SkillScope, string, string, bool) {
	scope, name, p := appsvc.SkillScope(strings.TrimSpace(c.Query("scope"))), strings.TrimSpace(c.Query("name")), strings.TrimSpace(c.Query("path"))
	if scope == "" || name == "" || (needPath && p == "") {
		writeErrorKey(c, 400, choose(needPath, "api.skills.scopeNamePathRequired", "api.skills.scopeNameRequired"))
		return "", "", "", false
	}
	return scope, name, p, true
}

func respondSkillSave[T any](c *app.RequestContext, doc T, err error) {
	if errors.Is(err, appsvc.ErrSkillRevisionConflict) {
		writeErrorKey(c, 409, "api.resource.revisionConflict")
	} else {
		respondJSON(c, doc, err, 400)
	}
}
