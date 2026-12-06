package api

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	hertzapp "github.com/cloudwego/hertz/pkg/app"
	hertzserver "github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/adaptor"
	"github.com/cloudwego/hertz/pkg/protocol/consts"

	"denova/internal/api/handlers"
	"denova/internal/webfs"
)

// registerRoutes 注册 HTTP API 和静态文件路由。
func (s *Server) registerRoutes(h *hertzserver.Hertz) {
	apiHandlers := handlers.New(s.app)
	// Management reads back the workbench UI for authenticated LAN browsers.
	// Only actions that depend on this host stay loopback-only; see
	// platformManagementLocalHostMiddleware.
	h.Any("/api/platform/manage/*path", platformManagementLocalHostMiddleware, apiHandlers.HandlePlatformManagement)
	api := h.Group("/api")
	{
		api.POST("/autosave-conflicts", apiHandlers.HandleAutosaveConflictCreate)
		api.GET("/resource-market/catalog", apiHandlers.HandleResourceMarketCatalog)
		api.POST("/resource-exchange/previews", localHostEffectMiddleware, apiHandlers.HandleResourcePreview)
		api.GET("/resource-exchange/previews/:id/files", apiHandlers.HandleResourcePreviewFiles)
		api.DELETE("/resource-exchange/previews/:id", localHostEffectMiddleware, apiHandlers.HandleResourceDiscard)
		api.POST("/resource-exchange/plans", localHostEffectMiddleware, apiHandlers.HandleResourcePlan)
		api.POST("/resource-exchange/plans/:id/apply", localHostEffectMiddleware, apiHandlers.HandleResourceApply)
		api.GET("/resource-exchange/installations", apiHandlers.HandleResourceInstallations)
		api.GET("/resource-exchange/export-resources", apiHandlers.HandleResourceExportChoices)
		api.POST("/resource-exchange/exports", localHostEffectMiddleware, apiHandlers.HandleResourceExportPlan)
		api.GET("/resource-exchange/exports/:id/download", apiHandlers.HandleResourceExportDownload)
		api.GET("/resource-exchange/export-definitions", apiHandlers.HandleResourceExportDefinitions)
		api.PUT("/resource-exchange/export-definitions", localHostEffectMiddleware, apiHandlers.HandleResourceExportDefinitions)
		api.DELETE("/resource-exchange/export-definitions/:id", localHostEffectMiddleware, apiHandlers.HandleResourceExportDefinitionDelete)
		api.POST("/resource-exchange/export", localHostEffectMiddleware, apiHandlers.HandleResourceExport)
		api.GET("/resource-exchange/installations/:id/backups", apiHandlers.HandleResourceBackups)
		api.GET("/resource-exchange/backups/:id/download", apiHandlers.HandleResourceBackupDownload)
		api.POST("/resource-exchange/backups/:id/restore-plan", localHostEffectMiddleware, apiHandlers.HandleResourceBackupPlan)
		api.POST("/resource-exchange/installations/:id/detach", localHostEffectMiddleware, apiHandlers.HandleResourceDetach)
		api.POST("/resource-exchange/installations/:id/check", localHostEffectMiddleware, apiHandlers.HandleResourceCheckUpdate)
		api.POST("/resource-exchange/installations/:id/policy", localHostEffectMiddleware, apiHandlers.HandleResourceUpdateMode)
		api.POST("/resource-market/catalog/refresh", localHostEffectMiddleware, apiHandlers.HandleResourceMarketRefresh)
		api.GET("/agent-runs", apiHandlers.HandleGlobalAgentRunTraces)
		api.GET("/statistics", apiHandlers.HandleStatistics)
		api.GET("/agent-runtimes", apiHandlers.HandleAgentEngines)
		api.POST("/agent-runtimes/:id/check", apiHandlers.HandleAgentEngineCheck)
		api.GET("/agent-runtimes/:id/models", apiHandlers.HandleAgentEngineModels)
		trajectory := api.Group("/trajectory")
		trajectory.GET("/outcomes", apiHandlers.HandleTrajectoryOutcomes)
		trajectory.POST("/outcomes", apiHandlers.HandleTrajectoryOutcomeCreate)
		projects := api.Group("/projects/:project_id", apiHandlers.ProjectScopeMiddleware)
		projects.POST("/files/resolve", apiHandlers.HandleProjectFileTreeResolve)
		projects.GET("/files/file", apiHandlers.HandleProjectFileRead)
		projects.GET("/files/asset", apiHandlers.HandleProjectFileAsset)
		projects.GET("/attachments/:attachment_id", apiHandlers.HandleAttachmentImage)
		projects.PUT("/files/file", apiHandlers.HandleProjectFileSave)
		projects.POST("/files/operations", apiHandlers.HandleProjectFileOperations)
		projects.POST("/files/reveal", localHostEffectMiddleware, apiHandlers.HandleProjectFileReveal)
		projects.GET("/book", apiHandlers.HandleProjectBookSnapshot)
		projects.POST("/book/structure/preview", apiHandlers.HandleBookStructure)
		projects.PUT("/book/structure", apiHandlers.HandleBookStructure)
		projects.POST("/book/chapters/insert", apiHandlers.HandleBookChapterInsert)
		projects.POST("/book/chapters/delete", apiHandlers.HandleBookChapterDelete)
		projects.POST("/book/chapters/renumber/preview", apiHandlers.HandleBookChapterRenumber)
		projects.PUT("/book/chapters/renumber", apiHandlers.HandleBookChapterRenumber)
		projects.GET("/book/tree", apiHandlers.HandleProjectBookTree)
		projects.GET("/book/summary", apiHandlers.HandleProjectBookSummary)
		projects.GET("/book/export", apiHandlers.HandleProjectBookExport)
		projects.PATCH("/book/chapter-status", apiHandlers.HandleProjectBookChapterStatus)
		projects.POST("/book/import-character-card", apiHandlers.HandleProjectCharacterCardImport)
		projects.GET("/book/lore/items", apiHandlers.HandleProjectLoreItems)
		projects.GET("/interactive/stories", apiHandlers.HandleProjectStories)
		projects.GET("/interactive/stories/:id/branches", apiHandlers.HandleProjectStoryBranches)
		projects.GET("/interactive/stories/:id/mentions", apiHandlers.HandleProjectStoryMentions)
		projects.GET("/interactive/stories/:id/narrative", apiHandlers.HandleProjectStoryNarrative)
		projects.GET("/book/lore/categories", apiHandlers.HandleLoreCategories)
		projects.GET("/book/lore/index", apiHandlers.HandleLoreIndex)
		projects.PUT("/book/lore/index", apiHandlers.HandleLoreIndexUpdate)
		projects.POST("/book/lore/index/preview", apiHandlers.HandleLoreIndexPreview)
		projects.POST("/book/lore/categories", apiHandlers.HandleLoreCategoryMutation)
		projects.POST("/book/lore/items", apiHandlers.HandleProjectLoreItemCreate)
		projects.PUT("/book/lore/items/:id", apiHandlers.HandleProjectLoreItemUpdate)
		projects.DELETE("/book/lore/items/:id", apiHandlers.HandleProjectLoreItemDelete)
		projects.POST("/book/lore/classification/preview", apiHandlers.HandleLoreClassificationPreview)
		projects.POST("/book/lore/classification/apply", apiHandlers.HandleLoreClassificationApply)
		projects.POST("/book/lore/items/:id/image/generate", apiHandlers.HandleLoreItemImageGenerate)
		projects.POST("/book/lore/items/:id/speech/generate", apiHandlers.HandleLoreItemSpeechGenerate)
		projects.POST("/book/lore/items/:id/materials/upload", apiHandlers.HandleLoreItemMaterialUpload)
		projects.POST("/book/lore/items/:id/materials", apiHandlers.HandleLoreMaterialMutation)
		projects.GET("/book/lore/assets", apiHandlers.HandleLoreMaterialAssets)
		projects.GET("/book/document-review", apiHandlers.HandleProjectDocumentReview)
		projects.POST("/book/document-comments", apiHandlers.HandleProjectDocumentCommentCreate)
		projects.PATCH("/book/document-comments/:id", apiHandlers.HandleProjectDocumentCommentUpdate)
		projects.DELETE("/book/document-comments/:id", apiHandlers.HandleProjectDocumentCommentDelete)
		projects.GET("/changes/groups", apiHandlers.HandleWorkspaceChangeGroups)
		projects.GET("/changes/groups/:id", apiHandlers.HandleWorkspaceChangeGroup)
		projects.GET("/changes/review-threads/:id", apiHandlers.HandleWorkspaceChangeReviewThread)
		projects.POST("/changes/groups/:id/review", apiHandlers.HandleWorkspaceChangeReview)
		projects.POST("/changes/groups/:id/undo", apiHandlers.HandleWorkspaceChangeUndo)
		projects.POST("/changes/groups/:id/redo", apiHandlers.HandleWorkspaceChangeRedo)
		projects.POST("/changes/comments", apiHandlers.HandleWorkspaceChangeCommentCreate)
		projects.PATCH("/changes/comments/:id", apiHandlers.HandleWorkspaceChangeCommentUpdate)
		projects.DELETE("/changes/comments/:id", apiHandlers.HandleWorkspaceChangeCommentDelete)
		projects.GET("/events", apiHandlers.HandleProjectFileEvents)
		projects.GET("/skills", apiHandlers.HandleSkills)
		projects.PATCH("/skills/preferences", apiHandlers.HandleSkillPreference)
		projects.GET("/skills/document", apiHandlers.HandleSkillDocument)
		projects.GET("/skills/file", apiHandlers.HandleSkillFileDocument)
		projects.POST("/skills", apiHandlers.HandleSkillCreate)
		projects.PUT("/skills/document", apiHandlers.HandleSkillSave)
		projects.PUT("/skills/file", apiHandlers.HandleSkillFileSave)
		projects.DELETE("/skills/document", apiHandlers.HandleSkillDelete)
		projects.GET("/settings", apiHandlers.HandleSettingsGet)
		projects.PATCH("/settings", apiHandlers.HandleSettingsPatch)
		projects.GET("/agent-runs", apiHandlers.HandleAgentRunTraces)
		projects.GET("/agent-runs/:id/export", apiHandlers.HandleAgentRunTraceExport)
		projects.GET("/agent-runs/:id", apiHandlers.HandleAgentRunTrace)
		projects.GET("/workspace/search", apiHandlers.HandleWorkspaceSearch)
		projects.POST("/workspace/replace", apiHandlers.HandleWorkspaceReplace)
		projects.POST("/inline-edit/stream", apiHandlers.HandleProjectInlineEditStream)
		projects.GET("/versions/status", apiHandlers.HandleVersionStatus)
		projects.GET("/versions", apiHandlers.HandleVersionHistory)
		projects.POST("/versions", apiHandlers.HandleVersionCreate)
		projects.GET("/versions/:id/diff", apiHandlers.HandleVersionDiff)
		projects.POST("/versions/:id/restore-plan", apiHandlers.HandleVersionRestorePlan)
		projects.POST("/versions/:id/restore", apiHandlers.HandleVersionRestore)
		projects.POST("/agent-chat/sessions", apiHandlers.HandleAgentChatSessionCreate)
		projects.POST("/agent-chat/sessions/rename", apiHandlers.HandleAgentChatSessionRename)
		projects.POST("/agent-chat/sessions/delete", apiHandlers.HandleAgentChatSessionDelete)
		projects.POST("/agent-chat/chat", apiHandlers.HandleAgentChat)
		projects.GET("/agent-chat/chat/stream", apiHandlers.HandleAgentChatStream)
		projects.GET("/agent-chat/chat/active", apiHandlers.HandleAgentChatActive)
		projects.POST("/agent-chat/chat/commands", apiHandlers.HandleAgentChatCommand)
		projects.POST("/agent-chat/chat/recovery", apiHandlers.HandleAgentChatRecovery)
		projects.POST("/agent-chat/chat/context-analysis", apiHandlers.HandleAgentChatContextAnalysis)
		projects.GET("/agent-chat/session/messages", apiHandlers.HandleAgentChatMessages)
		projects.GET("/agent-chat/session/export", apiHandlers.HandleAgentChatExport)
		projects.POST("/agent-chat/session/asks/:ask_id/answer", apiHandlers.HandleAgentChatAskAnswer)
		projects.POST("/agent-chat/session/asks/:ask_id/cancel", apiHandlers.HandleAgentChatAskCancel)
		projects.POST("/agent-chat/command", apiHandlers.HandleAgentChatSlashCommand)
		projects.POST("/terminal/sessions", apiHandlers.HandleTerminalSessionCreate)
		projects.GET("/conversation-config", apiHandlers.HandleConversationConfigGet)
		projects.PATCH("/conversation-config", apiHandlers.HandleConversationConfigPatch)
		projects.GET("/conversation-goal", apiHandlers.HandleConversationGoalGet)
		projects.POST("/conversation-goal", apiHandlers.HandleConversationGoalMutate)
		api.POST("/imports/character-card/preview", apiHandlers.HandleCharacterCardPreview)
		api.POST("/books/import-character-card", apiHandlers.HandleNewBookCharacterCardImport)
		api.POST("/workspace/switch", apiHandlers.HandleWorkspaceSwitch)
		api.GET("/workspace/current", apiHandlers.HandleWorkspaceCurrent)
		api.GET("/books", apiHandlers.HandleBooks)
		api.POST("/books/create", apiHandlers.HandleCreateBook)
		api.GET("/books/cover", apiHandlers.HandleBookCover)
		api.POST("/books/cover/generate", apiHandlers.HandleBookCoverGenerate)
		api.POST("/books/cover/upload", apiHandlers.HandleBookCoverUpload)
		api.GET("/books/export", apiHandlers.HandleBookExport)
		api.POST("/books/import-novel/preview", apiHandlers.HandlePreviewNovelImport)
		api.POST("/books/import-novel/preview/stream", apiHandlers.HandlePreviewNovelImportStream)
		api.POST("/books/import-novel", apiHandlers.HandleNovelImport)
		api.POST("/books/remove", apiHandlers.HandleBookRemove)
		api.POST("/books/reorder", apiHandlers.HandleBookReorder)
		api.POST("/books/sort-mode", apiHandlers.HandleBookSortMode)
		api.GET("/books/info", apiHandlers.HandleBookInfo)
		api.PUT("/books/info", apiHandlers.HandleUpdateBookInfo)
		api.GET("/interactive/stories", apiHandlers.HandleInteractiveStories)
		api.POST("/interactive/stories", apiHandlers.HandleInteractiveStoryCreate)
		api.PATCH("/interactive/stories/:id", apiHandlers.HandleInteractiveStoryUpdate)
		api.POST("/interactive/stories/:id/select", apiHandlers.HandleInteractiveStorySelect)
		api.DELETE("/interactive/stories/:id", apiHandlers.HandleInteractiveStoryDelete)
		api.GET("/interactive/stories/:id/snapshot", apiHandlers.HandleInteractiveSnapshot)
		api.GET("/interactive/stories/:id/history", apiHandlers.HandleInteractiveHistory)
		api.GET("/interactive/stories/:id/history/execution", apiHandlers.HandleInteractiveExecutionDetails)
		api.POST("/interactive/stories/:id/rules/resolutions/:resolution_id/reroll", apiHandlers.HandleInteractiveRuleResolutionReroll)
		api.GET("/interactive/stories/:id/branches", apiHandlers.HandleInteractiveBranches)
		api.POST("/interactive/stories/:id/branches", apiHandlers.HandleInteractiveBranchCreate)
		api.DELETE("/interactive/stories/:id/branches/:branch", apiHandlers.HandleInteractiveBranchDelete)
		api.PUT("/interactive/stories/:id/branches/:branch/plan", apiHandlers.HandleInteractiveBranchPlanUpdate)
		api.POST("/interactive/stories/:id/switch-branch", apiHandlers.HandleInteractiveBranchSwitch)
		api.POST("/interactive/stories/:id/switch-turn-version", apiHandlers.HandleInteractiveTurnVersionSwitch)
		api.PATCH("/interactive/stories/:id/turns/:turn_id/presentation", apiHandlers.HandleInteractiveTurnPresentationUpdate)
		api.PATCH("/interactive/stories/:id/turns/:turn_id/narrative", apiHandlers.HandleInteractiveTurnNarrativeUpdate)
		api.POST("/interactive/stories/:id/images/generate", apiHandlers.HandleInteractiveImageGenerate)
		api.POST("/interactive/stories/:id/context-compaction", apiHandlers.HandleInteractiveContextCompaction)
		api.DELETE("/interactive/stories/:id/context-compaction/active", apiHandlers.HandleInteractiveContextCompactionRemove)
		api.GET("/interactive/tellers", apiHandlers.HandleInteractiveTellers)
		api.POST("/interactive/tellers", apiHandlers.HandleInteractiveTellerCreate)
		api.GET("/interactive/tellers/:id", apiHandlers.HandleInteractiveTeller)
		api.PATCH("/interactive/tellers/:id", apiHandlers.HandleInteractiveTellerUpdate)
		api.DELETE("/interactive/tellers/:id", apiHandlers.HandleInteractiveTellerDelete)
		api.GET("/styles", apiHandlers.HandleStyleReferences)
		api.POST("/styles", apiHandlers.HandleStyleReferenceSave)
		api.GET("/styles/file", apiHandlers.HandleStyleReferenceFile)
		api.PUT("/styles/file", apiHandlers.HandleStyleReferenceFileUpdate)
		api.DELETE("/styles", apiHandlers.HandleStyleReferenceDelete)
		api.POST("/interactive/actor-traits/roll", apiHandlers.HandleInteractiveActorTraitRoll)
		api.POST("/interactive/chat", apiHandlers.HandleInteractiveChat)
		api.POST("/interactive/chat/commands", apiHandlers.HandleInteractiveChatCommand)
		api.POST("/interactive/chat/asks/:ask_id/answer", apiHandlers.HandleInteractiveAskAnswer)
		api.POST("/interactive/chat/asks/:ask_id/cancel", apiHandlers.HandleInteractiveAskCancel)
		api.POST("/interactive/chat/recovery", apiHandlers.HandleInteractiveChatRecovery)
		api.POST("/interactive/chat/context-analysis", apiHandlers.HandleInteractiveChatContextAnalysis)
		api.GET("/interactive/chat/stream", apiHandlers.HandleInteractiveChatStream)
		api.GET("/interactive/chat/active", apiHandlers.HandleInteractiveChatActive)
		api.POST("/chat", apiHandlers.HandleChat)
		api.POST("/chat/commands", apiHandlers.HandleChatCommand)
		api.POST("/chat/recovery", apiHandlers.HandleChatRecovery)
		api.POST("/chat/context-analysis", apiHandlers.HandleChatContextAnalysis)
		api.POST("/chat/context-compaction", apiHandlers.HandleChatContextCompaction)
		api.DELETE("/chat/context-compaction/active", apiHandlers.HandleChatContextCompactionRemove)
		api.GET("/chat/stream", apiHandlers.HandleChatStream)
		api.GET("/chat/active", apiHandlers.HandleChatActive)
		api.POST("/images/generate", apiHandlers.HandleImageGenerate)
		api.GET("/game-planning-templates", apiHandlers.HandleGamePlanningTemplates)
		api.POST("/game-planning-templates", apiHandlers.HandleGamePlanningTemplateCreate)
		api.GET("/game-planning-templates/:id", apiHandlers.HandleGamePlanningTemplate)
		api.PATCH("/game-planning-templates/:id", apiHandlers.HandleGamePlanningTemplateUpdate)
		api.DELETE("/game-planning-templates/:id", apiHandlers.HandleGamePlanningTemplateDelete)
		api.GET("/event-packages", apiHandlers.HandleEventPackages)
		api.POST("/event-packages", apiHandlers.HandleEventPackageCreate)
		api.GET("/event-packages/:id", apiHandlers.HandleEventPackage)
		api.PATCH("/event-packages/:id", apiHandlers.HandleEventPackageUpdate)
		api.DELETE("/event-packages/:id", apiHandlers.HandleEventPackageDelete)
		api.GET("/rule-systems", apiHandlers.HandleRuleSystems)
		api.POST("/rule-systems", apiHandlers.HandleRuleSystemCreate)
		api.GET("/rule-systems/:id", apiHandlers.HandleRuleSystem)
		api.PATCH("/rule-systems/:id", apiHandlers.HandleRuleSystemUpdate)
		api.DELETE("/rule-systems/:id", apiHandlers.HandleRuleSystemDelete)
		api.GET("/actor-states", apiHandlers.HandleActorStates)
		api.POST("/actor-states", apiHandlers.HandleActorStateCreate)
		api.GET("/actor-states/:id", apiHandlers.HandleActorState)
		api.PATCH("/actor-states/:id", apiHandlers.HandleActorStateUpdate)
		api.DELETE("/actor-states/:id", apiHandlers.HandleActorStateDelete)
		api.GET("/image-presets", apiHandlers.HandleImagePresets)
		api.POST("/image-presets", apiHandlers.HandleImagePresetCreate)
		api.GET("/image-presets/:id", apiHandlers.HandleImagePreset)
		api.PATCH("/image-presets/:id", apiHandlers.HandleImagePresetUpdate)
		api.DELETE("/image-presets/:id", apiHandlers.HandleImagePresetDelete)
		api.GET("/activity/summary", apiHandlers.HandleActivitySummary)
		api.GET("/messages", apiHandlers.HandleMessages)
		api.POST("/messages/read-all", apiHandlers.HandleMessagesReadAll)
		api.POST("/messages/:id/read", apiHandlers.HandleMessageRead)
		api.GET("/agents/:agent/session/messages", apiHandlers.HandleAgentSessionMessages)
		api.GET("/skills", apiHandlers.HandleSkills)
		api.PATCH("/skills/preferences", apiHandlers.HandleSkillPreference)
		api.GET("/skills/document", apiHandlers.HandleSkillDocument)
		api.GET("/skills/file", apiHandlers.HandleSkillFileDocument)
		api.POST("/skills", apiHandlers.HandleSkillCreate)
		api.PUT("/skills/document", apiHandlers.HandleSkillSave)
		api.PUT("/skills/file", apiHandlers.HandleSkillFileSave)
		api.DELETE("/skills/document", apiHandlers.HandleSkillDelete)
		api.GET("/automations", apiHandlers.HandleAutomations)
		api.GET("/automations/templates", apiHandlers.HandleAutomationTemplates)
		api.GET("/automations/catalog", apiHandlers.HandleAutomationCatalog)
		api.POST("/automations", apiHandlers.HandleAutomationCreate)
		api.GET("/automations/inbox", apiHandlers.HandleAutomationInbox)
		api.POST("/automations/inbox/:item_id/confirm", apiHandlers.HandleAutomationInboxConfirm)
		api.POST("/automations/inbox/:item_id/dismiss", apiHandlers.HandleAutomationInboxDismiss)
		api.POST("/automations/inbox/:item_id/read", apiHandlers.HandleAutomationInboxRead)
		api.PATCH("/automations/:id", apiHandlers.HandleAutomationUpdate)
		api.DELETE("/automations/:id", apiHandlers.HandleAutomationDelete)
		api.POST("/automations/:id/check", apiHandlers.HandleAutomationCheck)
		api.POST("/automations/:id/run", apiHandlers.HandleAutomationRun)
		api.POST("/command", apiHandlers.HandleCommand)
		api.GET("/session/messages", apiHandlers.HandleSessionMessages)
		api.POST("/session/asks/:ask_id/answer", apiHandlers.HandleSessionAskAnswer)
		api.POST("/session/asks/:ask_id/cancel", apiHandlers.HandleSessionAskCancel)
		api.GET("/sessions", apiHandlers.HandleSessions)
		api.POST("/sessions", apiHandlers.HandleSessionCreate)
		api.POST("/sessions/switch", apiHandlers.HandleSessionSwitch)
		api.POST("/sessions/rename", apiHandlers.HandleSessionRename)
		api.POST("/sessions/delete", apiHandlers.HandleSessionDelete)
		api.GET("/settings", apiHandlers.HandleSettingsGet)
		api.GET("/analytics", apiHandlers.HandleAnalyticsGet)
		api.PATCH("/analytics", apiHandlers.HandleAnalyticsPatch)
		api.POST("/analytics/activity", apiHandlers.HandleAnalyticsActivity)
		api.POST("/analytics/open", apiHandlers.HandleAnalyticsOpen)
		api.POST("/analytics/error", apiHandlers.HandleAnalyticsError)
		api.PATCH("/settings", apiHandlers.HandleSettingsPatch)
		api.POST("/settings/web-search/test", apiHandlers.HandleWebSearchTest)
		api.DELETE("/settings/agent-approval-rules/:id", apiHandlers.HandleAgentApprovalRuleDelete)
		api.GET("/models/catalog", apiHandlers.HandleModelCatalog)
		api.POST("/models/discover", apiHandlers.HandleModelList)
		api.POST("/models/ping", apiHandlers.HandleModelPing)
		api.POST("/images/ping", apiHandlers.HandleImagePing)
		api.POST("/speech", apiHandlers.HandleSpeech)
		api.DELETE("/speech/:id", apiHandlers.HandleSpeechCancel)
		api.POST("/images/comfyui/workflows/discover", apiHandlers.HandleComfyUIWorkflowDiscovery)
		api.POST("/images/comfyui/workflows/load", apiHandlers.HandleComfyUIWorkflowLoad)
		api.GET("/conversation-config", apiHandlers.HandleConversationConfigGet)
		api.PATCH("/conversation-config", apiHandlers.HandleConversationConfigPatch)
		api.GET("/update/status", apiHandlers.HandleUpdateStatus)
		api.GET("/update/check", apiHandlers.HandleUpdateCheck)
		api.GET("/update/notes", apiHandlers.HandleUpdateNotes)
		api.POST("/update/install", apiHandlers.HandleUpdateInstall)
		api.POST("/update/install/stream", apiHandlers.HandleUpdateInstallStream)
		api.POST("/update/upload", apiHandlers.HandleUpdateUpload)
		api.POST("/update/apply", apiHandlers.HandleUpdateApply)
		api.POST("/host/dialogs/directory", localHostEffectMiddleware, apiHandlers.HandleDirectoryPicker)
		api.GET("/agent-chat/projects", apiHandlers.HandleAgentChatProjects)
		api.GET("/agent-chat/activity", apiHandlers.HandleAgentChatActivity)
		api.POST("/agent-chat/projects", apiHandlers.HandleAgentChatProjectCreate)
		api.POST("/agent-chat/projects/directory", apiHandlers.HandleAgentChatDirectoryCreate)
		api.POST("/agent-chat/projects/reorder", apiHandlers.HandleAgentChatProjectReorder)
		api.PATCH("/agent-chat/projects/:id", apiHandlers.HandleAgentChatProjectUpdate)
		api.DELETE("/agent-chat/projects/:id", apiHandlers.HandleAgentChatProjectArchive)
		api.GET("/agent-chat/history", apiHandlers.HandleAgentChatHistory)
		api.GET("/terminal/sessions", apiHandlers.HandleTerminalSessions)
		api.DELETE("/terminal/sessions/:id", apiHandlers.HandleTerminalSessionDelete)
		api.GET("/terminal/sessions/:id/attach", apiHandlers.HandleTerminalAttach)
		api.GET("/status", apiHandlers.HandleStatus)
	}

	if embedded := webfs.Handler(); embedded != nil {
		// Release frontend and backend must come from the same executable.
		// Disk overrides and repository discovery belong to development builds.
		slog.InfoContext(context.Background(), "[startup] Serving embedded frontend")
		static := func(ctx context.Context, c *hertzapp.RequestContext) {
			// These finite assets must remain buffered until Hertz's gzip and
			// response middleware finish. HertzHandler writes straight to the
			// connection and bypasses that middleware, so use the buffered adapter.
			request, err := adaptor.GetCompatRequest(&c.Request)
			if err != nil {
				c.AbortWithStatus(consts.StatusBadRequest)
				return
			}
			embedded.ServeHTTP(adaptor.GetCompatResponseWriter(&c.Response), request.WithContext(ctx))
		}
		h.GET("/*filepath", static)
		h.HEAD("/*filepath", static)
	} else if webRoot := resolveWebRoot(); webRoot != "" {
		slog.InfoContext(context.Background(), fmt.Sprintf("[startup] Web static asset directory: %s", webRoot))
		staticFS := &hertzapp.FS{Root: webRoot, IndexNames: []string{"index.html"}}
		if spaFallback := spaFallbackHandler(webRoot); spaFallback != nil {
			staticFS.PathNotFound = spaFallback
		}
		h.StaticFS("/", staticFS)
	} else {
		slog.InfoContext(context.Background(), "[startup] Web static asset directory not found; registering API routes only")
	}
}

// spaFallbackHandler serves index.html for unknown GET/HEAD paths so that
// client-side deep links and full-page reloads resolve to the SPA shell
// instead of Hertz's default "Cannot open requested path" 404. This matters
// most on phones, where refresh and "add to home screen" deep links land on
// arbitrary in-app paths. Real API requests are matched under the /api group
// before the static catch-all, so they are unaffected; a genuinely missing
// static asset simply gets the shell, matching standard SPA behaviour.
//
// Returns nil (keeping the default 404) if index.html cannot be read, which
// should not happen given resolveWebRoot already verified its presence.
func spaFallbackHandler(webRoot string) hertzapp.HandlerFunc {
	indexPath := filepath.Join(webRoot, "index.html")
	indexHTML, err := os.ReadFile(indexPath)
	if err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[startup] failed to read index.html; disabling SPA fallback: %v", err))
		return nil
	}
	return func(ctx context.Context, c *hertzapp.RequestContext) {
		method := string(c.Request.Method())
		if method != "GET" && method != "HEAD" {
			c.SetStatusCode(consts.StatusNotFound)
			return
		}
		c.SetContentType("text/html; charset=utf-8")
		c.SetStatusCode(consts.StatusOK)
		c.SetBodyString(string(indexHTML))
	}
}

func resolveWebRoot() string {
	candidates := []string{}
	if v := os.Getenv("DENOVA_WEB_DIR"); v != "" {
		candidates = append(candidates, v)
	} else if v := os.Getenv("NOVA_WEB_DIR"); v != "" {
		candidates = append(candidates, v)
	}
	candidates = append(candidates, "web")
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(exeDir, "web"),
			filepath.Join(exeDir, "..", "web"),
			filepath.Join(exeDir, "..", "..", "web"),
		)
	}
	for _, candidate := range candidates {
		root := normalizeStaticRoot(candidate)
		if root == "" {
			continue
		}
		// A checkout's web/index.html loads TypeScript that only Vite can serve.
		// LAN links use this server, so serve the checkout's build just like a
		// release bundle. Never fall back to exposing the uncompiled source tree.
		if _, err := os.Stat(filepath.Join(root, "src", "main.tsx")); err == nil {
			root = filepath.Join(root, "dist")
			if _, err := os.Stat(filepath.Join(root, "index.html")); err != nil {
				slog.WarnContext(context.Background(), "[startup] Compiled frontend missing; run pnpm --dir web build to enable browser access", "path", root)
				continue
			}
		}
		if fi, err := os.Stat(root); err == nil && fi.IsDir() {
			if _, err := os.Stat(filepath.Join(root, "index.html")); err == nil {
				return root
			}
		}
	}
	return ""
}

func normalizeStaticRoot(root string) string {
	if root == "" {
		return ""
	}
	if abs, err := filepath.Abs(root); err == nil {
		return abs
	}
	return filepath.Clean(root)
}
