package handlers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	hertzapp "github.com/cloudwego/hertz/pkg/app"

	"denova/internal/app/resourceexchange"
	"denova/internal/platform"
)

type (
	platformReq    struct{ c *hertzapp.RequestContext }
	platInstallReq struct {
		CandidateID string   `json:"candidateId"`
		Grants      []string `json:"grants"`
	}
	platUpgradeReq struct {
		ReleaseID    string                   `json:"releaseId"`
		Dependencies []platform.DependencyPin `json:"dependencies"`
	}
	platLinkDevReq struct {
		Kind         platform.Kind `json:"kind"`
		ProjectID    string        `json:"projectId"`
		RelativePath string        `json:"relativePath"`
	}
)

func (r platformReq) decode(target any) bool {
	if len(r.c.Request.Body()) > platform.MaxDefinitionBytes {
		platformManagementError(r.c, &platform.Error{Code: "LIMIT_EXCEEDED", MessageKey: "platform.errors.LIMIT_EXCEEDED", Diagnostic: "Management request is too large"})
		return false
	}
	if err := decodeStrictJSONRequest(r.c.Request.Body(), target); err != nil {
		platformManagementError(r.c, &platform.Error{Code: "INVALID_ARGUMENT", MessageKey: "platform.errors.INVALID_ARGUMENT", Diagnostic: err.Error()})
		return false
	}
	return true
}

func (r platformReq) send(res any, err error) {
	if err != nil {
		platformManagementError(r.c, err)
	} else {
		r.c.JSON(200, res)
	}
}

func (r platformReq) ok(err error) { r.send(map[string]bool{"ok": true}, err) }

func (r platformReq) zip(filename string, noStore bool, export func(*bytes.Buffer) error) {
	var out bytes.Buffer
	if err := export(&out); err != nil {
		platformManagementError(r.c, err)
		return
	}
	r.c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	if noStore {
		r.c.Header("Cache-Control", "no-store")
	}
	r.c.Data(200, "application/zip", out.Bytes())
}

func (r platformReq) locale() string { return choose(r.c.Query("locale") == "zh-CN", "zh-CN", "en-US") }

func (r platformReq) previewZipOrDir(fromZip func([]byte) (any, error), fromDir func(string) (any, error)) {
	if strings.HasPrefix(string(r.c.GetHeader("Content-Type")), "application/zip") {
		r.send(fromZip(r.c.Request.Body()))
	} else if in, ok := platDecode[struct {
		Directory string `json:"directory"`
	}](r); ok {
		r.send(fromDir(in.Directory))
	}
}

func platDecode[T any](r platformReq) (T, bool) { var in T; return in, r.decode(&in) }

func pkgRef(p []string) platform.PackageRef {
	return platform.PackageRef{Kind: platform.Kind(p[0]), ID: p[1]}
}
func relRef(c *hertzapp.RequestContext, p []string) platform.ReleaseRef {
	return platform.ReleaseRef{Package: pkgRef(p), ReleaseID: c.Query("releaseId")}
}

var platformPatterns = []string{
	"GET plugin-pages", "GET catalog", "GET game-preferences", "PATCH game-preferences", "POST plugin-actions/open",
	"GET projects/*/plugins/*/content", "POST projects/*/plugins/*/content", "GET projects/*/plugins", "GET projects/*/extensions", "PUT projects/*/extensions",
	"POST packages/preview", "POST packages/install", "GET packages/*", "POST packages/github/*", "POST packages/*/preview", "PATCH packages/*/*",
	"GET packages/game/*/cover", "GET packages/game/*/setup", "GET packages/*/*/update", "POST packages/*/*/update",
	"GET packages/*/*/archive", "GET packages/*/*/impact", "GET packages/*/*/settings", "PUT packages/*/*/settings", "PUT packages/*/*/permissions",
	"DELETE candidates/*", "GET candidates/*/setup", "GET candidates/*/archive", "POST candidates/*/prepare-preview",
	"GET instances", "POST instances", "GET instances/*", "PATCH instances/*", "DELETE instances/*",
	"POST instances/*/open", "POST instances/*/stop", "POST instances/*/upgrade", "GET instances/*/export",
	"GET runtimes", "POST runtimes/plugin", "POST runtimes/*/stop", "DELETE runtimes/*/consumers/*",
	"GET development", "POST development", "POST development/link", "GET development/*/check", "GET development/*/build",
}

func matchPlatformRoute(method string, parts []string) (string, []string) {
next:
	for _, entry := range platformPatterns {
		m, pat, _ := strings.Cut(entry, " ")
		if m != method {
			continue
		}
		segs := strings.Split(pat, "/")
		if len(segs) != len(parts) {
			continue
		}
		var params []string
		for i, seg := range segs {
			if seg == "*" {
				params = append(params, parts[i])
			} else if seg != parts[i] {
				continue next
			}
		}
		return entry, params
	}
	return "", nil
}

// HandlePlatformManagement is reachable only from the trusted App origin.
// Third-party views and backends use their own scoped HTTP runtime listener.
func (h *Handlers) HandlePlatformManagement(ctx context.Context, c *hertzapp.RequestContext) {
	mgr := h.app.Platform()
	if mgr == nil {
		platformManagementError(c, fmt.Errorf("platform manager is unavailable"))
		return
	}
	r := platformReq{c}
	route, p := matchPlatformRoute(string(c.Method()), strings.Split(strings.Trim(strings.TrimPrefix(string(c.Path()), "/api/platform/manage"), "/"), "/"))
	switch route {
	case "GET plugin-pages":
		r.send(mgr.PluginPages())
	case "GET catalog":
		r.send(h.app.ResourceExchange().ExtensionCatalog(ctx))
	case "GET game-preferences":
		r.send(mgr.GamePreferences())
	case "PATCH game-preferences":
		if in, ok := platDecode[platform.GamePreferences](r); ok {
			r.ok(mgr.SetDefaultGame(in.DefaultGameID))
		}
	case "POST plugin-actions/open":
		if in, ok := platDecode[platform.OpenPluginAction](r); ok {
			in.ParentOrigin = platformParentOrigin(c)
			r.send(mgr.OpenPluginAction(ctx, in))
		}
	case "GET projects/*/plugins/*/content":
		r.zip("plugin-content.zip", false, func(b *bytes.Buffer) error { return mgr.ExportProjectPluginContent(p[0], p[1], b) })
	case "POST projects/*/plugins/*/content":
		r.ok(mgr.ImportProjectPluginContent(p[0], p[1], c.Request.Body()))
	case "GET projects/*/plugins":
		r.send(mgr.ProjectPlugins(p[0], platform.ContributionContext(c.Query("context")), c.Query("locale")))
	case "GET projects/*/extensions":
		r.send(mgr.ProjectConfiguration(p[0]))
	case "PUT projects/*/extensions":
		if in, ok := platDecode[platform.ProjectConfigurationInput](r); ok {
			r.send(mgr.SaveProjectConfiguration(ctx, p[0], in))
		}
	case "POST packages/preview":
		r.previewZipOrDir(func(b []byte) (any, error) { return mgr.PreviewExtensionZIP(b) }, func(d string) (any, error) { return mgr.PreviewExtensionDirectory(d) })
	case "POST packages/install":
		if in, ok := platDecode[platInstallReq](r); ok {
			r.send(h.app.InstallExtensionCandidate(ctx, in.CandidateID, in.Grants))
		}
	case "GET packages/*":
		r.send(mgr.List(platform.Kind(p[0])))
	case "POST packages/github/*":
		if src, ok := platDecode[platform.GitHubSource](r); ok {
			switch p[0] {
			case "preview":
				r.send(mgr.PreviewGitHub(ctx, src))
			case "import":
				r.send(mgr.ImportGitHub(ctx, src))
			default:
				c.Status(404)
			}
		}
	case "POST packages/*/preview":
		kind := platform.Kind(p[0])
		r.previewZipOrDir(func(b []byte) (any, error) { return mgr.PreviewZIP(kind, b) }, func(d string) (any, error) { return mgr.PreviewDirectory(kind, d) })
	case "PATCH packages/*/*":
		if in, ok := platDecode[platform.PackageAvailability](r); ok {
			r.ok(mgr.SetAvailability(ctx, platform.Kind(p[0]), p[1], in))
		}
	case "GET packages/game/*/cover":
		if data, ct, err := mgr.GameCover(p[0], c.Query("releaseId")); err != nil {
			platformManagementError(c, err)
		} else {
			c.Header("X-Content-Type-Options", "nosniff")
			c.Header("Cross-Origin-Resource-Policy", "same-origin")
			c.Header("Cache-Control", "private, max-age=3600")
			c.Data(200, ct, data)
		}
	case "GET packages/game/*/setup":
		r.send(mgr.SetupConfiguration(p[0], c.Query("releaseId"), r.locale()))
	case "GET packages/*/*/update":
		r.send(h.app.ResourceExchange().CheckExtensionUpdate(ctx, pkgRef(p)))
	case "POST packages/*/*/update":
		if in, ok := platDecode[struct {
			Commit string `json:"commit"`
		}](r); ok {
			r.send(h.app.ResourceExchange().PreviewExtensionUpdate(ctx, pkgRef(p), in.Commit))
		}
	case "GET packages/*/*/archive":
		r.zip(p[1]+".zip", true, func(b *bytes.Buffer) error { return mgr.ExportInstalled(relRef(c, p), b) })
	case "GET packages/*/*/impact":
		r.send(mgr.Impact(platform.Kind(p[0]), p[1]))
	case "GET packages/*/*/settings":
		r.send(mgr.PackageConfiguration(relRef(c, p), r.locale()))
	case "PUT packages/*/*/settings":
		if in, ok := platDecode[platform.ConfigurationInput](r); ok {
			r.send(mgr.SavePackageConfiguration(platform.Kind(p[0]), p[1], r.locale(), in))
		}
	case "PUT packages/*/*/permissions":
		if in, ok := platDecode[platform.PackagePermissions](r); ok {
			r.ok(mgr.SetPackagePermissions(ctx, platform.Kind(p[0]), p[1], in))
		}
	case "DELETE candidates/*":
		mgr.DiscardCandidate(p[0])
		c.Status(204)
	case "GET candidates/*/setup":
		r.send(mgr.CandidateSetup(p[0], r.locale()))
	case "GET candidates/*/archive":
		r.zip("denova-package.zip", false, func(b *bytes.Buffer) error { return mgr.ExportCandidate(p[0], b) })
	case "POST candidates/*/prepare-preview":
		if in, ok := platDecode[struct {
			Grants []string `json:"grants"`
		}](r); ok {
			r.send(mgr.PreparePreview(p[0], in.Grants))
		}
	case "GET instances":
		r.send(mgr.Instances())
	case "POST instances":
		if in, ok := platDecode[platform.CreateInstance](r); ok {
			r.send(mgr.CreateInstance(in))
		}
	case "GET instances/*":
		r.send(mgr.Instance(p[0]))
	case "PATCH instances/*":
		if in, ok := platDecode[struct {
			Title string `json:"title"`
		}](r); ok {
			r.send(mgr.RenameInstance(p[0], in.Title))
		}
	case "DELETE instances/*":
		backup, err := mgr.RemoveInstance(ctx, p[0])
		r.send(map[string]string{"backup": backup}, err)
	case "POST instances/*/open":
		if in, ok := platDecode[platform.OpenOptions](r); ok {
			in.ParentOrigin = platformParentOrigin(c)
			r.send(mgr.OpenInstance(ctx, p[0], in))
		}
	case "POST instances/*/stop":
		r.ok(mgr.Stop(ctx, p[0]))
	case "POST instances/*/upgrade":
		if in, ok := platDecode[platUpgradeReq](r); ok {
			r.send(mgr.UpgradeInstance(ctx, p[0], in.ReleaseID, in.Dependencies))
		}
	case "GET instances/*/export":
		r.zip("game-save.zip", false, func(b *bytes.Buffer) error { return mgr.ExportInstance(ctx, p[0], b) })
	case "GET runtimes":
		c.JSON(200, mgr.RuntimeSnapshots())
	case "POST runtimes/plugin":
		if in, ok := platDecode[platform.ActivatePlugin](r); ok {
			in.ParentOrigin = platformParentOrigin(c)
			r.send(mgr.ActivatePlugin(ctx, in))
		}
	case "POST runtimes/*/stop":
		r.ok(mgr.Stop(ctx, p[0]))
	case "DELETE runtimes/*/consumers/*":
		r.ok(mgr.ReleaseConsumer(ctx, p[0], p[1]))
	case "GET development":
		r.send(mgr.DevelopmentSources())
	case "POST development":
		if in, ok := platDecode[platform.CreateDevelopment](r); ok {
			r.send(mgr.CreateDevelopment(in))
		}
	case "POST development/link":
		if in, ok := platDecode[platLinkDevReq](r); ok {
			r.send(mgr.LinkDevelopment(in.Kind, in.ProjectID, in.RelativePath))
		}
	case "GET development/*/check":
		r.send(mgr.CheckDevelopment(p[0]))
	case "GET development/*/build":
		cmd, dir, err := mgr.BuildRecipe(p[0])
		r.send(map[string]any{"command": cmd, "directory": dir}, err)
	default:
		platformManagementError(c, &platform.Error{Code: "NOT_FOUND", MessageKey: "platform.errors.NOT_FOUND", Diagnostic: "Unknown management route"})
	}
}

func platformManagementError(c *hertzapp.RequestContext, err error) {
	for cause, key := range map[error]string{
		resourceexchange.ErrSourceChanged: "market.errors.sourceChanged", resourceexchange.ErrBundleOwned: "market.errors.bundleOwned",
		resourceexchange.ErrReferenceChanged: "market.errors.referenceChanged", resourceexchange.ErrResourcesBusy: "market.errors.busy",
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
