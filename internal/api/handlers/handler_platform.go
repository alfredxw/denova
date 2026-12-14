package handlers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"denova/internal/app/resourceexchange"
	"denova/internal/platform"
	hertzapp "github.com/cloudwego/hertz/pkg/app"
)

type platformManageCall struct {
	h       *Handlers
	ctx     context.Context
	c       *hertzapp.RequestContext
	manager *platform.Manager
	handled bool
}

type platformManageKey struct{}

type discardResponseWriter struct{}

func (discardResponseWriter) Header() http.Header         { return http.Header{} }
func (discardResponseWriter) Write(p []byte) (int, error) { return len(p), nil }
func (discardResponseWriter) WriteHeader(int)             {}

func (p *platformManageCall) decode(target any) bool {
	if len(p.c.Request.Body()) > platform.MaxDefinitionBytes {
		platformManagementError(p.c, &platform.Error{Code: "LIMIT_EXCEEDED", MessageKey: "platform.errors.LIMIT_EXCEEDED", Diagnostic: "Management request is too large"})
		return false
	}
	if err := decodeStrictJSONRequest(p.c.Request.Body(), target); err != nil {
		platformManagementError(p.c, &platform.Error{Code: "INVALID_ARGUMENT", MessageKey: "platform.errors.INVALID_ARGUMENT", Diagnostic: err.Error()})
		return false
	}
	return true
}

func (p *platformManageCall) respond(result any, err error) {
	if err != nil {
		platformManagementError(p.c, err)
	} else {
		p.c.JSON(http.StatusOK, result)
	}
}

func (p *platformManageCall) sendZIP(filename string, noStore bool, write func(*bytes.Buffer) error) {
	var out bytes.Buffer
	if err := write(&out); err != nil {
		platformManagementError(p.c, err)
		return
	}
	p.c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	if noStore {
		p.c.Header("Cache-Control", "no-store")
	}
	p.c.Data(http.StatusOK, "application/zip", out.Bytes())
}

func (p *platformManageCall) locale() string {
	if p.c.Query("locale") == "zh-CN" {
		return "zh-CN"
	}
	return "en-US"
}

var platformManageMux = newPlatformManageMux()

func newPlatformManageMux() *http.ServeMux {
	mux := http.NewServeMux()
	route := func(pattern string, fn func(*platformManageCall, *http.Request)) {
		mux.HandleFunc(pattern, func(_ http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				return
			}
			call := r.Context().Value(platformManageKey{}).(*platformManageCall)
			call.handled = true
			fn(call, r)
		})
	}
	okResp := map[string]bool{"ok": true}

	// Plugin pages, contributions, project extensions, and consumers
	route("GET /plugin-pages", func(p *platformManageCall, _ *http.Request) { p.respond(p.manager.PluginPages()) })
	route("GET /projects/{projectId}/plugins/{pluginId}/content", func(p *platformManageCall, r *http.Request) {
		p.sendZIP("plugin-content.zip", false, func(b *bytes.Buffer) error {
			return p.manager.ExportProjectPluginContent(r.PathValue("projectId"), r.PathValue("pluginId"), b)
		})
	})
	route("POST /projects/{projectId}/plugins/{pluginId}/content", func(p *platformManageCall, r *http.Request) {
		p.respond(okResp, p.manager.ImportProjectPluginContent(r.PathValue("projectId"), r.PathValue("pluginId"), p.c.Request.Body()))
	})
	route("GET /projects/{projectId}/plugins", func(p *platformManageCall, r *http.Request) {
		p.respond(p.manager.ProjectPlugins(r.PathValue("projectId"), platform.ContributionContext(p.c.Query("context")), p.c.Query("locale")))
	})
	route("GET /projects/{projectId}/extensions", func(p *platformManageCall, r *http.Request) {
		p.respond(p.manager.ProjectConfiguration(r.PathValue("projectId")))
	})
	route("PUT /projects/{projectId}/extensions", func(p *platformManageCall, r *http.Request) {
		var input platform.ProjectConfigurationInput
		if p.decode(&input) {
			p.respond(p.manager.SaveProjectConfiguration(p.ctx, r.PathValue("projectId"), input))
		}
	})
	route("POST /plugin-actions/open", func(p *platformManageCall, _ *http.Request) {
		var input platform.OpenPluginAction
		if p.decode(&input) {
			input.ParentOrigin = platformParentOrigin(p.c)
			p.respond(p.manager.OpenPluginAction(p.ctx, input))
		}
	})
	route("DELETE /runtimes/{id}/consumers/{consumerId}", func(p *platformManageCall, r *http.Request) {
		p.respond(okResp, p.manager.ReleaseConsumer(p.ctx, r.PathValue("id"), r.PathValue("consumerId")))
	})

	// Catalog & game preferences
	route("GET /catalog", func(p *platformManageCall, _ *http.Request) { p.respond(p.h.app.ResourceExchange().ExtensionCatalog(p.ctx)) })
	route("GET /game-preferences", func(p *platformManageCall, _ *http.Request) { p.respond(p.manager.GamePreferences()) })
	route("PATCH /game-preferences", func(p *platformManageCall, _ *http.Request) {
		var input platform.GamePreferences
		if p.decode(&input) {
			p.respond(okResp, p.manager.SetDefaultGame(input.DefaultGameID))
		}
	})

	// Packages & candidates
	route("GET /packages/game/{id}/cover", func(p *platformManageCall, r *http.Request) {
		data, contentType, err := p.manager.GameCover(r.PathValue("id"), p.c.Query("releaseId"))
		if err != nil {
			platformManagementError(p.c, err)
			return
		}
		p.c.Header("X-Content-Type-Options", "nosniff")
		p.c.Header("Cross-Origin-Resource-Policy", "same-origin")
		p.c.Header("Cache-Control", "private, max-age=3600")
		p.c.Data(http.StatusOK, contentType, data)
	})
	route("GET /packages/game/{id}/setup", func(p *platformManageCall, r *http.Request) {
		p.respond(p.manager.SetupConfiguration(r.PathValue("id"), p.c.Query("releaseId"), p.locale()))
	})
	route("POST /packages/github/preview", func(p *platformManageCall, _ *http.Request) {
		var source platform.GitHubSource
		if p.decode(&source) {
			p.respond(p.manager.PreviewGitHub(p.ctx, source))
		}
	})
	route("POST /packages/github/import", func(p *platformManageCall, _ *http.Request) {
		var source platform.GitHubSource
		if p.decode(&source) {
			p.respond(p.manager.ImportGitHub(p.ctx, source))
		}
	})
	route("POST /packages/preview", func(p *platformManageCall, _ *http.Request) {
		if strings.HasPrefix(string(p.c.GetHeader("Content-Type")), "application/zip") {
			p.respond(p.manager.PreviewExtensionZIP(p.c.Request.Body()))
			return
		}
		var input struct {
			Directory string `json:"directory"`
		}
		if p.decode(&input) {
			p.respond(p.manager.PreviewExtensionDirectory(input.Directory))
		}
	})
	route("POST /packages/install", func(p *platformManageCall, _ *http.Request) {
		var input struct {
			CandidateID string   `json:"candidateId"`
			Grants      []string `json:"grants"`
		}
		if p.decode(&input) {
			p.respond(p.h.app.InstallExtensionCandidate(p.ctx, input.CandidateID, input.Grants))
		}
	})
	route("GET /packages/{kind}", func(p *platformManageCall, r *http.Request) {
		p.respond(p.manager.List(platform.Kind(r.PathValue("kind"))))
	})
	route("POST /packages/{kind}/preview", func(p *platformManageCall, r *http.Request) {
		kind := platform.Kind(r.PathValue("kind"))
		if strings.HasPrefix(string(p.c.GetHeader("Content-Type")), "application/zip") {
			p.respond(p.manager.PreviewZIP(kind, p.c.Request.Body()))
			return
		}
		var input struct {
			Directory string `json:"directory"`
		}
		if p.decode(&input) {
			p.respond(p.manager.PreviewDirectory(kind, input.Directory))
		}
	})
	route("PATCH /packages/{kind}/{id}", func(p *platformManageCall, r *http.Request) {
		var input platform.PackageAvailability
		if p.decode(&input) {
			p.respond(okResp, p.manager.SetAvailability(p.ctx, platform.Kind(r.PathValue("kind")), r.PathValue("id"), input))
		}
	})
	route("GET /packages/{kind}/{id}/update", func(p *platformManageCall, r *http.Request) {
		p.respond(p.h.app.ResourceExchange().CheckExtensionUpdate(p.ctx, platform.PackageRef{Kind: platform.Kind(r.PathValue("kind")), ID: r.PathValue("id")}))
	})
	route("POST /packages/{kind}/{id}/update", func(p *platformManageCall, r *http.Request) {
		var input struct {
			Commit string `json:"commit"`
		}
		if p.decode(&input) {
			p.respond(p.h.app.ResourceExchange().PreviewExtensionUpdate(p.ctx, platform.PackageRef{Kind: platform.Kind(r.PathValue("kind")), ID: r.PathValue("id")}, input.Commit))
		}
	})
	route("GET /packages/{kind}/{id}/archive", func(p *platformManageCall, r *http.Request) {
		ref := platform.ReleaseRef{Package: platform.PackageRef{Kind: platform.Kind(r.PathValue("kind")), ID: r.PathValue("id")}, ReleaseID: p.c.Query("releaseId")}
		p.sendZIP(ref.Package.ID+".zip", true, func(b *bytes.Buffer) error { return p.manager.ExportInstalled(ref, b) })
	})
	route("GET /packages/{kind}/{id}/impact", func(p *platformManageCall, r *http.Request) {
		p.respond(p.manager.Impact(platform.Kind(r.PathValue("kind")), r.PathValue("id")))
	})
	route("GET /packages/{kind}/{id}/settings", func(p *platformManageCall, r *http.Request) {
		ref := platform.ReleaseRef{Package: platform.PackageRef{Kind: platform.Kind(r.PathValue("kind")), ID: r.PathValue("id")}, ReleaseID: p.c.Query("releaseId")}
		p.respond(p.manager.PackageConfiguration(ref, p.locale()))
	})
	route("PUT /packages/{kind}/{id}/settings", func(p *platformManageCall, r *http.Request) {
		var input platform.ConfigurationInput
		if p.decode(&input) {
			p.respond(p.manager.SavePackageConfiguration(platform.Kind(r.PathValue("kind")), r.PathValue("id"), p.locale(), input))
		}
	})
	route("PUT /packages/{kind}/{id}/permissions", func(p *platformManageCall, r *http.Request) {
		var input platform.PackagePermissions
		if p.decode(&input) {
			p.respond(okResp, p.manager.SetPackagePermissions(p.ctx, platform.Kind(r.PathValue("kind")), r.PathValue("id"), input))
		}
	})
	route("GET /candidates/{id}/setup", func(p *platformManageCall, r *http.Request) {
		p.respond(p.manager.CandidateSetup(r.PathValue("id"), p.locale()))
	})
	route("GET /candidates/{id}/archive", func(p *platformManageCall, r *http.Request) {
		p.sendZIP("denova-package.zip", false, func(b *bytes.Buffer) error { return p.manager.ExportCandidate(r.PathValue("id"), b) })
	})
	route("DELETE /candidates/{id}", func(p *platformManageCall, r *http.Request) {
		p.manager.DiscardCandidate(r.PathValue("id"))
		p.c.Status(http.StatusNoContent)
	})
	route("POST /candidates/{id}/prepare-preview", func(p *platformManageCall, r *http.Request) {
		var input struct {
			Grants []string `json:"grants"`
		}
		if p.decode(&input) {
			p.respond(p.manager.PreparePreview(r.PathValue("id"), input.Grants))
		}
	})

	// Game instances & runtimes
	route("GET /instances", func(p *platformManageCall, _ *http.Request) { p.respond(p.manager.Instances()) })
	route("POST /instances", func(p *platformManageCall, _ *http.Request) {
		var input platform.CreateInstance
		if p.decode(&input) {
			p.respond(p.manager.CreateInstance(input))
		}
	})
	route("GET /instances/{id}", func(p *platformManageCall, r *http.Request) { p.respond(p.manager.Instance(r.PathValue("id"))) })
	route("PATCH /instances/{id}", func(p *platformManageCall, r *http.Request) {
		var input struct {
			Title string `json:"title"`
		}
		if p.decode(&input) {
			p.respond(p.manager.RenameInstance(r.PathValue("id"), input.Title))
		}
	})
	route("DELETE /instances/{id}", func(p *platformManageCall, r *http.Request) {
		backup, err := p.manager.RemoveInstance(p.ctx, r.PathValue("id"))
		p.respond(map[string]string{"backup": backup}, err)
	})
	route("POST /instances/{id}/open", func(p *platformManageCall, r *http.Request) {
		var options platform.OpenOptions
		if p.decode(&options) {
			options.ParentOrigin = platformParentOrigin(p.c)
			p.respond(p.manager.OpenInstance(p.ctx, r.PathValue("id"), options))
		}
	})
	route("POST /instances/{id}/stop", func(p *platformManageCall, r *http.Request) {
		p.respond(okResp, p.manager.Stop(p.ctx, r.PathValue("id")))
	})
	route("POST /instances/{id}/upgrade", func(p *platformManageCall, r *http.Request) {
		var input struct {
			ReleaseID    string                   `json:"releaseId"`
			Dependencies []platform.DependencyPin `json:"dependencies"`
		}
		if p.decode(&input) {
			p.respond(p.manager.UpgradeInstance(p.ctx, r.PathValue("id"), input.ReleaseID, input.Dependencies))
		}
	})
	route("GET /instances/{id}/export", func(p *platformManageCall, r *http.Request) {
		p.sendZIP("game-save.zip", false, func(b *bytes.Buffer) error { return p.manager.ExportInstance(p.ctx, r.PathValue("id"), b) })
	})
	route("GET /runtimes", func(p *platformManageCall, _ *http.Request) { p.c.JSON(http.StatusOK, p.manager.RuntimeSnapshots()) })
	route("POST /runtimes/plugin", func(p *platformManageCall, _ *http.Request) {
		var input platform.ActivatePlugin
		if p.decode(&input) {
			input.ParentOrigin = platformParentOrigin(p.c)
			p.respond(p.manager.ActivatePlugin(p.ctx, input))
		}
	})
	route("POST /runtimes/{id}/stop", func(p *platformManageCall, r *http.Request) {
		p.respond(okResp, p.manager.Stop(p.ctx, r.PathValue("id")))
	})

	// Extension development
	route("GET /development", func(p *platformManageCall, _ *http.Request) { p.respond(p.manager.DevelopmentSources()) })
	route("POST /development", func(p *platformManageCall, _ *http.Request) {
		var input platform.CreateDevelopment
		if p.decode(&input) {
			p.respond(p.manager.CreateDevelopment(input))
		}
	})
	route("POST /development/link", func(p *platformManageCall, _ *http.Request) {
		var input struct {
			Kind         platform.Kind `json:"kind"`
			ProjectID    string        `json:"projectId"`
			RelativePath string        `json:"relativePath"`
		}
		if p.decode(&input) {
			p.respond(p.manager.LinkDevelopment(input.Kind, input.ProjectID, input.RelativePath))
		}
	})
	route("GET /development/{id}/check", func(p *platformManageCall, r *http.Request) {
		p.respond(p.manager.CheckDevelopment(r.PathValue("id")))
	})
	route("GET /development/{id}/build", func(p *platformManageCall, r *http.Request) {
		command, directory, err := p.manager.BuildRecipe(r.PathValue("id"))
		p.respond(map[string]any{"command": command, "directory": directory}, err)
	})
	return mux
}

// HandlePlatformManagement is reachable only from the trusted App origin.
// Third-party views and backends use their own scoped HTTP runtime listener.
func (h *Handlers) HandlePlatformManagement(ctx context.Context, c *hertzapp.RequestContext) {
	manager := h.app.Platform()
	if manager == nil {
		platformManagementError(c, fmt.Errorf("platform manager is unavailable"))
		return
	}
	trimmed := strings.Trim(strings.TrimPrefix(string(c.Path()), "/api/platform/manage"), "/")
	subPath := "/" + trimmed
	call := &platformManageCall{h: h, ctx: ctx, c: c, manager: manager}
	req := (&http.Request{Method: string(c.Method()), URL: &url.URL{Path: subPath}}).WithContext(context.WithValue(ctx, platformManageKey{}, call))
	platformManageMux.ServeHTTP(discardResponseWriter{}, req)
	if !call.handled {
		platformManagementError(c, &platform.Error{Code: "NOT_FOUND", MessageKey: "platform.errors.NOT_FOUND", Diagnostic: "Unknown management route"})
	}
}

func platformManagementError(c *hertzapp.RequestContext, err error) {
	for cause, key := range map[error]string{
		resourceexchange.ErrSourceChanged:    "market.errors.sourceChanged",
		resourceexchange.ErrBundleOwned:      "market.errors.bundleOwned",
		resourceexchange.ErrReferenceChanged: "market.errors.referenceChanged",
		resourceexchange.ErrResourcesBusy:    "market.errors.busy",
	} {
		if errors.Is(err, cause) {
			err = &platform.Error{Code: "DOCUMENT_CONFLICT", MessageKey: key, Diagnostic: err.Error()}
			break
		}
	}
	status, body := platform.ErrorResponse(err)
	slog.Warn("platform_management_failed", "code", body.Code, "diagnostic", body.Diagnostic)
	c.JSON(status, body)
}

func platformParentOrigin(c *hertzapp.RequestContext) string {
	for _, name := range []string{"Origin", "Referer"} {
		if parsed, err := url.Parse(string(c.GetHeader(name))); err == nil && parsed.Host != "" {
			return parsed.Scheme + "://" + parsed.Host
		}
	}
	return string(c.Request.URI().Scheme()) + "://" + string(c.Host())
}
