package app

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"denova/config"
	agentmodeltask "denova/internal/agents/modeltask"
	"denova/internal/agents/session"
	projectfilesapp "denova/internal/app/projectfiles"
	appsettings "denova/internal/app/settings"
	"denova/internal/book"
)

const (
	versionSummaryMaxChanges      = 8
	versionSummaryMaxSnippetRunes = 900
	versionSummaryMaxPromptRunes  = 7000
)

type versionSummaryGeneratorFunc func(context.Context, *config.Config, string) (string, error)

type versionSummaryResources struct {
	workspace      string
	cfg            *config.Config
	bookService    *book.Service
	versionService *book.VersionService
	sessionStore   *session.Store
	settings       book.VersionAutoSettings
}

func (a *App) ProjectFileMutationVersioning(projectID, workspace, stateRoot string) projectfilesapp.MutationVersioning {
	fallback := projectfilesapp.MutationVersioning{Settings: book.DefaultVersionAutoSettings()}
	if a == nil {
		return fallback
	}
	a.mu.RLock()
	if a.cfg == nil || strings.TrimSpace(projectID) == "" {
		a.mu.RUnlock()
		return fallback
	}
	cfg := *a.cfg
	if a.versionService != nil && a.cfg.ProjectID == projectID && filepath.Clean(a.workspace) == filepath.Clean(workspace) {
		versioning := projectfilesapp.MutationVersioning{Service: a.versionService, Settings: versionAutoSettingsForConfig(a.cfg)}
		a.mu.RUnlock()
		return versioning
	}
	a.mu.RUnlock()
	refreshed, err := appsettings.RefreshProject(cfg, workspace, stateRoot)
	if err != nil {
		slog.WarnContext(context.Background(), "[app/projectfiles] failed to load Project version settings; using runtime defaults", "project_id", projectID, "workspace", workspace, "error", err)
		return fallback
	}
	return projectfilesapp.MutationVersioning{Settings: versionAutoSettingsForConfig(&refreshed)}
}

func versionAutoSettingsForConfig(cfg *config.Config) book.VersionAutoSettings {
	settings := book.DefaultVersionAutoSettings()
	if cfg != nil {
		settings.TimedEnabled, settings.TimedIntervalMinutes = cfg.VersionTimedEnabled, cfg.VersionTimedIntervalMinutes
	}
	return settings
}

func withProjectOp[T any](a *App, ctx context.Context, projectID string, fn func(*ProjectOperation) (T, error)) (T, error) {
	var zero T
	op, err := a.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return zero, err
	}
	defer op.Release()
	return fn(op)
}

func (a *App) ProjectVersionStatus(ctx context.Context, projectID string) (book.VersionStatus, error) {
	return withProjectOp(a, ctx, projectID, func(op *ProjectOperation) (book.VersionStatus, error) {
		return a.ProjectFiles().VersionStatus(op.Context(), op.Layout().ProjectID)
	})
}

func (a *App) ProjectSnapshots(ctx context.Context, projectID string, filter book.SnapshotFilter) ([]book.VersionEntry, error) {
	return withProjectOp(a, ctx, projectID, func(op *ProjectOperation) ([]book.VersionEntry, error) {
		if err := op.Context().Err(); err != nil {
			return nil, err
		}
		return a.ProjectFiles().ListSnapshots(op.Layout().ProjectID, filter)
	})
}

func (a *App) DismissProjectSnapshot(ctx context.Context, projectID, snapshotID string) (book.VersionEntry, error) {
	return withProjectOp(a, ctx, projectID, func(op *ProjectOperation) (book.VersionEntry, error) {
		if err := op.Context().Err(); err != nil {
			return book.VersionEntry{}, err
		}
		return a.ProjectFiles().DismissSnapshot(op.Layout().ProjectID, snapshotID)
	})
}

func (a *App) UndoProjectTurn(ctx context.Context, projectID, snapshotID string, paths []string) (book.VersionRestoreResult, error) {
	return withProjectOp(a, ctx, projectID, func(op *ProjectOperation) (book.VersionRestoreResult, error) {
		result, err := a.ProjectFiles().UndoTurn(op.Context(), op.Layout().ProjectID, snapshotID, paths)
		if err == nil && len(result.RestoredPaths) > 0 {
			a.Automation().CheckTriggersAfterProjectMutation(op.Context(), op.Layout().ProjectID, "snapshot_undo", result.RestoredPaths)
		}
		return result, err
	})
}

func (a *App) ProjectVersionDiff(ctx context.Context, projectID, versionID string, options book.VersionDiffOptions) (book.VersionDiff, error) {
	return withProjectOp(a, ctx, projectID, func(op *ProjectOperation) (book.VersionDiff, error) {
		return a.ProjectFiles().VersionDiff(op.Context(), op.Layout().ProjectID, versionID, options)
	})
}

func (a *App) ProjectVersionRestorePlan(ctx context.Context, projectID, versionID string, paths []string) (book.VersionRestorePlan, error) {
	return withProjectOp(a, ctx, projectID, func(op *ProjectOperation) (book.VersionRestorePlan, error) {
		return a.ProjectFiles().VersionRestorePlan(op.Context(), op.Layout().ProjectID, versionID, paths)
	})
}

func (a *App) RestoreProjectVersion(ctx context.Context, projectID, versionID string, paths []string) (book.VersionRestoreResult, error) {
	return withProjectOp(a, ctx, projectID, func(op *ProjectOperation) (book.VersionRestoreResult, error) {
		result, err := a.ProjectFiles().RestoreVersion(op.Context(), op.Layout().ProjectID, versionID, paths)
		if err == nil && len(result.RestoredPaths) > 0 {
			a.Automation().CheckTriggersAfterProjectMutation(op.Context(), op.Layout().ProjectID, "version_restore", result.RestoredPaths)
		}
		return result, err
	})
}

func (a *App) CreateProjectVersion(ctx context.Context, projectID, message string) (book.VersionCommandResult, error) {
	return withProjectOp(a, ctx, projectID, func(op *ProjectOperation) (book.VersionCommandResult, error) {
		resources, err := a.ProjectFiles().ProjectVersions(op.Layout().ProjectID)
		if err != nil {
			return book.VersionCommandResult{}, err
		}
		a.mu.RLock()
		var runtimeConfig config.Config
		var store *session.Store
		if a.cfg != nil {
			runtimeConfig = *a.cfg
			if a.cfg.ProjectID == resources.ProjectID {
				store = a.sessionStore
			}
		}
		a.mu.RUnlock()
		if runtimeConfig.DataDir() == "" {
			return book.VersionCommandResult{}, fmt.Errorf("application data directory is unavailable")
		}
		runtimeConfig.Workspace, runtimeConfig.ProjectID, runtimeConfig.ProjectStoreDir = resources.Workspace, resources.ProjectID, resources.StateRoot
		if runtimeConfig, err = appsettings.RefreshProject(runtimeConfig, resources.Workspace, resources.StateRoot); err != nil {
			return book.VersionCommandResult{}, fmt.Errorf("load Project settings for version creation: %w", err)
		}
		if store == nil {
			if store, err = session.NewStore(op.Layout().SessionsDir()); err != nil {
				return book.VersionCommandResult{}, fmt.Errorf("open Project Agent session store: %w", err)
			}
			defer func() { _ = store.Close() }()
		}
		message, err = a.inferVersionMessageForResources(op.Context(), message, book.VersionSourceManual, versionSummaryResources{
			workspace: resources.Workspace, cfg: &runtimeConfig, bookService: resources.Files,
			versionService: resources.VersionService, sessionStore: store, settings: resources.Settings,
		})
		if err != nil {
			return book.VersionCommandResult{}, err
		}
		if err := op.Context().Err(); err != nil {
			return book.VersionCommandResult{}, err
		}
		return a.ProjectFiles().CreateVersion(op.Context(), resources.ProjectID, message, book.VersionSourceManual)
	})
}

func (a *App) setVersionSummaryGeneratorForTest(generator versionSummaryGeneratorFunc) func() {
	if a == nil {
		return func() {}
	}
	a.mu.Lock()
	previous := a.versionSummaryGenerator
	a.versionSummaryGenerator = generator
	a.mu.Unlock()
	return func() {
		a.mu.Lock()
		a.versionSummaryGenerator = previous
		a.mu.Unlock()
	}
}

func (a *App) versionSummaryGeneratorSnapshot() versionSummaryGeneratorFunc {
	if a != nil {
		a.mu.RLock()
		generator := a.versionSummaryGenerator
		a.mu.RUnlock()
		if generator != nil {
			return generator
		}
	}
	return agentmodeltask.GenerateVersionSummary
}

func (a *App) inferVersionMessageForResources(ctx context.Context, explicitMessage, source string, runtime versionSummaryResources) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if message := strings.TrimSpace(explicitMessage); message != "" {
		return message, nil
	}
	status, err := runtime.versionService.Status(ctx, runtime.settings)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		slog.ErrorContext(ctx, fmt.Sprintf("[versions] Failed to read changes for version summary source=%s err=%v", source, err))
		return fallbackVersionMessage(source, nil), nil
	}
	if instruction := buildVersionSummaryInstruction(status, source, runtime.bookService, runtime.versionService); instruction != "" {
		if summary, err := a.versionSummaryGeneratorSnapshot()(ctx, runtime.cfg, instruction); err == nil && strings.TrimSpace(summary) != "" {
			persistAgentCallWithStore(runtime.sessionStore, config.AgentKindVersionSummary, instruction, summary)
			return strings.TrimSpace(summary), nil
		} else if err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			slog.ErrorContext(ctx, fmt.Sprintf("[versions] LLM version summary generation failed source=%s workspace=%s err=%v", source, runtime.workspace, err))
			persistAgentCallWithStore(runtime.sessionStore, config.AgentKindVersionSummary, instruction, "执行失败："+err.Error())
		}
	}
	return fallbackVersionMessage(source, status.Changes), nil
}

func buildVersionSummaryInstruction(status book.VersionStatus, source string, bookService *book.Service, versionService *book.VersionService) string {
	changes := append([]book.VersionChange(nil), status.Changes...)
	if len(changes) == 0 {
		return ""
	}
	sort.SliceStable(changes, func(i, j int) bool { return changes[i].Path < changes[j].Path })

	var sb strings.Builder
	sb.WriteString("请根据以下 Denova 小说工程变更，推理这次版本保存说明。\n")
	sb.WriteString("要求：只概括对创作内容或工程文件最关键的变化；不要逐文件罗列；不要提到 Git、diff、快照。\n")
	fmt.Fprintf(&sb, "保存来源：%s\n变更数量：%d\n变更文件：\n", versionSourceLabel(source), len(changes))
	for i, change := range changes {
		if i >= versionSummaryMaxChanges {
			fmt.Fprintf(&sb, "- 另有 %d 个文件变更\n", len(changes)-i)
			break
		}
		fmt.Fprintf(&sb, "- %s %s\n", versionStatusLabel(change.Status), change.Path)
	}
	if bookService == nil || versionService == nil {
		return limitRunes(sb.String(), versionSummaryMaxPromptRunes)
	}
	sb.WriteString("\n变更内容摘要：\n")
	for i, change := range changes {
		if i >= versionSummaryMaxChanges {
			break
		}
		sb.WriteString(versionChangeContext(bookService, versionService, status.Latest, change))
	}
	return limitRunes(sb.String(), versionSummaryMaxPromptRunes)
}

func versionChangeContext(bookService *book.Service, versionService *book.VersionService, latest *book.VersionEntry, change book.VersionChange) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "\n### %s %s\n", versionStatusLabel(change.Status), change.Path)
	wroteText := false
	if latest != nil && change.Status != "added" {
		if content, err := versionService.ReadFileAtVersion(latest.ID, change.Path); err == nil && utf8.Valid(content) && !strings.ContainsRune(string(content), '\x00') {
			sb.WriteString("旧内容片段：\n" + limitRunes(string(content), versionSummaryMaxSnippetRunes) + "\n")
			wroteText = true
		}
	}
	if change.Status == "deleted" {
		if !wroteText {
			sb.WriteString("文件已删除。\n")
		}
		return sb.String()
	}
	content, err := bookService.ReadFile(change.Path)
	if err != nil {
		fmt.Fprintf(&sb, "读取文件失败：%v\n", err)
		return sb.String()
	}
	if utf8.ValidString(content) && !strings.ContainsRune(content, '\x00') {
		sb.WriteString("新内容片段：\n" + limitRunes(content, versionSummaryMaxSnippetRunes) + "\n")
	} else if !wroteText {
		sb.WriteString("文件不是可摘要的文本内容。\n")
	}
	return sb.String()
}

func fallbackVersionMessage(source string, changes []book.VersionChange) string {
	prefix := versionSourceLabel(source)
	if len(changes) == 0 {
		return prefix
	}
	counts, paths := map[string]int{}, make([]string, 0, min(len(changes), 3))
	for _, change := range changes {
		counts[change.Status]++
		if len(paths) < 3 {
			paths = append(paths, change.Path)
		}
	}
	var parts []string
	for _, item := range []struct{ key, label string }{{"added", "新增"}, {"modified", "修改"}, {"deleted", "删除"}} {
		if n := counts[item.key]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s%d个", item.label, n))
		}
	}
	if len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("更新%d个", len(changes)))
	}
	return fmt.Sprintf("%s：%s文件（%s）", prefix, strings.Join(parts, "、"), strings.Join(paths, "、"))
}

func versionSourceLabel(source string) string {
	switch source {
	case book.VersionSourceManual:
		return "手动保存"
	case book.VersionSourceTimer:
		return "自动版本"
	case book.VersionSourceAgent:
		return "Agent 自动保存"
	case book.VersionSourceRollbackBackup:
		return "回滚前备份"
	default:
		return "保存版本"
	}
}

func versionStatusLabel(status string) string {
	switch status {
	case "added":
		return "新增"
	case "modified":
		return "修改"
	case "deleted":
		return "删除"
	default:
		return status
	}
}

func limitRunes(value string, max int) string {
	if max <= 0 || utf8.RuneCountInString(value) <= max {
		return value
	}
	return string([]rune(value)[:max]) + "\n..."
}
