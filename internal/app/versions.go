package app

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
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
	if a == nil || strings.TrimSpace(projectID) == "" {
		return fallback
	}
	a.mu.RLock()
	if a.cfg == nil {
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

func restorePathsAffectInteractive(paths []string) bool {
	if len(paths) == 0 {
		return true
	}
	for _, p := range paths {
		clean := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(strings.TrimSpace(p))), "./")
		if clean == "interactive" || strings.HasPrefix(clean, "interactive/") {
			return true
		}
	}
	return false
}

func (a *App) restoreProjectFiles(ctx context.Context, projectID, source string, paths []string, fn func(context.Context, string) (book.VersionRestoreResult, error)) (book.VersionRestoreResult, error) {
	return withProjectOp(a, ctx, projectID, func(op *ProjectOperation) (book.VersionRestoreResult, error) {
		pid := op.Layout().ProjectID
		var interactiveStore interface{ Close() error }
		if restorePathsAffectInteractive(paths) {
			a.interactiveAdmission.Lock()
			defer a.interactiveAdmission.Unlock()
			a.mu.RLock()
			isForeground := a.cfg != nil && a.cfg.ProjectID == pid
			running := isForeground && a.interactiveRunActiveLocked()
			if isForeground && a.interactive != nil {
				interactiveStore = a.interactive
			}
			a.mu.RUnlock()
			if running {
				return book.VersionRestoreResult{}, fmt.Errorf("%w: cannot restore version while an interactive story turn is active", ErrAgentOperationActive)
			}
			if interactiveStore != nil {
				// Release open story journal handles before mutating files on disk (critical on Windows)
				// and evict cached projections again after restore so reads re-open from restored JSONL.
				if err := interactiveStore.Close(); err != nil {
					slog.WarnContext(op.Context(), "[versions] failed to close interactive store before restore", "project_id", pid, "error", err)
				}
				defer func() {
					if err := interactiveStore.Close(); err != nil {
						slog.WarnContext(op.Context(), "[versions] failed to invalidate interactive store after restore", "project_id", pid, "error", err)
					}
				}()
			}
		}
		result, err := fn(op.Context(), pid)
		if err == nil && len(result.RestoredPaths) > 0 {
			a.Automation().CheckTriggersAfterProjectMutation(op.Context(), pid, source, result.RestoredPaths)
		}
		return result, err
	})
}

func (a *App) UndoProjectTurn(ctx context.Context, projectID, snapshotID string, paths []string) (book.VersionRestoreResult, error) {
	return a.restoreProjectFiles(ctx, projectID, "snapshot_undo", paths, func(ctx context.Context, pid string) (book.VersionRestoreResult, error) {
		return a.ProjectFiles().UndoTurn(ctx, pid, snapshotID, paths)
	})
}

func (a *App) RestoreProjectVersion(ctx context.Context, projectID, versionID string, paths []string) (book.VersionRestoreResult, error) {
	return a.restoreProjectFiles(ctx, projectID, "version_restore", paths, func(ctx context.Context, pid string) (book.VersionRestoreResult, error) {
		return a.ProjectFiles().RestoreVersion(ctx, pid, versionID, paths)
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
		message, err = inferVersionMessageForResources(op.Context(), message, book.VersionSourceManual, versionSummaryResources{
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

func inferVersionMessageForResources(ctx context.Context, explicitMessage, source string, runtime versionSummaryResources) (string, error) {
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
		if summary, err := agentmodeltask.GenerateVersionSummary(ctx, runtime.cfg, instruction); err == nil && strings.TrimSpace(summary) != "" {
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
	changes := slices.Clone(status.Changes)
	if len(changes) == 0 {
		return ""
	}
	slices.SortStableFunc(changes, func(a, b book.VersionChange) int { return cmp.Compare(a.Path, b.Path) })

	var sb strings.Builder
	sb.WriteString("请根据以下 Denova 小说工程变更，推理这次版本保存说明。\n")
	sb.WriteString("要求：只概括对创作内容或工程文件最关键的变化；不要逐文件罗列；不要提到 Git、diff、快照。\n")
	fmt.Fprintf(&sb, "保存来源：%s\n变更数量：%d\n变更文件：\n", versionSourceLabel(source), len(changes))
	shown := changes[:min(len(changes), versionSummaryMaxChanges)]
	for _, change := range shown {
		fmt.Fprintf(&sb, "- %s %s\n", versionStatusLabel(change.Status), change.Path)
	}
	if extra := len(changes) - len(shown); extra > 0 {
		fmt.Fprintf(&sb, "- 另有 %d 个文件变更\n", extra)
	}
	if bookService == nil || versionService == nil {
		return limitRunes(sb.String(), versionSummaryMaxPromptRunes)
	}
	sb.WriteString("\n变更内容摘要：\n")
	for _, change := range shown {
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

var versionSourceLabels = map[string]string{
	book.VersionSourceManual: "手动保存", book.VersionSourceTimer: "自动版本",
	book.VersionSourceAgent: "Agent 自动保存", book.VersionSourceRollbackBackup: "回滚前备份",
}
var versionStatusLabels = map[string]string{"added": "新增", "modified": "修改", "deleted": "删除"}

func versionSourceLabel(source string) string {
	return cmp.Or(versionSourceLabels[source], "保存版本")
}
func versionStatusLabel(status string) string { return cmp.Or(versionStatusLabels[status], status) }

func limitRunes(value string, max int) string {
	if max <= 0 || utf8.RuneCountInString(value) <= max {
		return value
	}
	return string([]rune(value)[:max]) + "\n..."
}
