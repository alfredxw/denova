package agentchat

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	agentconversation "denova/internal/agents/conversation"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/session"
	"denova/internal/i18n"
	projectdomain "denova/internal/project"
)

const historyContentPageSize = 100

var (
	branchSuffixZHPattern = regexp.MustCompile(`（分支(?:\s+\d+)?）$`)
	branchSuffixENPattern = regexp.MustCompile(`\s+\(Branch(?:\s+\d+)?\)$`)
)

func (s *Service) CreateDirectoryProject(request projectdomain.CreateDirectoryRequest) (projectdomain.Record, error) {
	return s.registry.CreateDirectory(request)
}

func (s *Service) AddProject(path string) (projectdomain.Record, error) {
	if s == nil || s.registry == nil {
		return projectdomain.Record{}, fmt.Errorf("project registry is unavailable")
	}
	kind, err := projectdomain.DetectType(path)
	if err != nil {
		return projectdomain.Record{}, err
	}
	if existing, found, err := s.registry.FindByPath(path, true); err != nil {
		return projectdomain.Record{}, err
	} else if found {
		kind = existing.Type
	}
	record, err := s.registry.Add(path, kind, "")
	if err != nil {
		return projectdomain.Record{}, err
	}
	if _, err := s.registry.EnsureStore(record); err != nil {
		return projectdomain.Record{}, err
	}
	return record, nil
}

func (s *Service) RenameProject(id, name string) (projectdomain.Record, error) {
	if s == nil || s.registry == nil {
		return projectdomain.Record{}, fmt.Errorf("project registry is unavailable")
	}
	return s.registry.Rename(id, name)
}

func (s *Service) ReorderProjects(ids []string) error {
	if s == nil || s.registry == nil {
		return fmt.Errorf("project registry is unavailable")
	}
	return s.registry.Reorder(ids)
}

func (s *Service) Projects(projectID string) []Project {
	if s == nil || s.registry == nil {
		return nil
	}
	if err := s.registry.DiscoverBooks(); err != nil {
		slog.Error("Discover Projects failed", "error", err)
		return []Project{}
	}
	startedAt := time.Now()
	currentWorkspace := ""
	if s.host != nil {
		currentWorkspace = s.host.CurrentWorkspace()
	}
	currentKey := canonicalWorkspaceKey(currentWorkspace)
	records, err := s.registry.List(false)
	if err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[app/agentchat] list projects failed err=%v", err))
		return []Project{}
	}
	runningBindings := s.runningBindingKeys()
	projects := make([]Project, 0, len(records))
	totalSessions := 0
	for _, record := range records {
		if projectID != "" && record.ID != projectID {
			continue
		}
		project := Project{
			ID: record.ID, Type: record.Type, Path: record.WorkspacePath,
			Name: record.Name, Status: record.Status,
			Current: record.Type == projectdomain.TypeBook && canonicalWorkspaceKey(record.WorkspacePath) == currentKey,
		}
		layout, err := s.registry.Layout(record)
		if err != nil {
			project.Error = err.Error()
			projects = append(projects, project)
			continue
		}
		metas, err := s.readProjectSessions(record.ID, layout.SessionsDir())
		if err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[app/agentchat] read project sessions failed project_id=%s err=%v", record.ID, err))
			project.Error = err.Error()
			projects = append(projects, project)
			continue
		}
		project.Total = len(metas)
		totalSessions += project.Total
		metas = visibleProjectSessions(metas, record.ID, runningBindings)
		project.Sessions = make([]Session, 0, len(metas))
		for _, meta := range metas {
			project.Sessions = append(project.Sessions, sessionFromMeta(meta, record.ID, runningBindings))
		}
		projects = append(projects, project)
	}
	slog.DebugContext(context.Background(), fmt.Sprintf("[app/agentchat] listed project session metadata projects=%d sessions=%d duration=%s", len(projects), totalSessions, time.Since(startedAt)))
	return projects
}

func visibleProjectSessions(metas []session.SessionMeta, projectID string, runningBindings map[string]struct{}) []session.SessionMeta {
	if len(metas) <= ProjectSessionsLimit {
		return metas
	}
	visible := slices.Clone(metas[:ProjectSessionsLimit])
	for _, meta := range metas[ProjectSessionsLimit:] {
		if sessionRunning(projectID, meta.ID, runningBindings) {
			visible = append(visible, meta)
		}
	}
	return visible
}

func sessionRunning(projectID, sessionID string, runningBindings map[string]struct{}) bool {
	_, running := runningBindings[bindingKey(Binding{ProjectID: projectID, SessionID: sessionID})]
	return running
}

func sessionFromMeta(meta session.SessionMeta, projectID string, runningBindings map[string]struct{}) Session {
	customAgentID := ""
	if meta.RuntimeConfig != nil {
		customAgentID = meta.RuntimeConfig.CustomAgentID
	}
	return Session{
		ID: meta.ID, Title: meta.Title, CreatedAt: meta.CreatedAt, UpdatedAt: meta.UpdatedAt,
		MessageCount: meta.MessageCount, Running: sessionRunning(projectID, meta.ID, runningBindings), CustomAgentID: customAgentID,
	}
}

func (s *Service) History(ctx context.Context, query HistoryQuery) (HistoryPage, error) {
	page := HistoryPage{Items: []HistoryItem{}, Offset: max(query.Offset, 0)}
	if s == nil || s.registry == nil || query.Limit <= 0 {
		return page, nil
	}
	startedAt := time.Now()
	normalizedQuery := strings.ToLower(strings.TrimSpace(query.Search))
	projectID := strings.TrimSpace(query.ProjectID)
	runningBindings := s.runningBindingKeys()
	var records []projectdomain.Record
	if projectID != "" {
		if rec, err := s.registry.Get(projectID); err == nil && rec.Status != projectdomain.StatusArchived {
			records = []projectdomain.Record{rec}
		}
	} else {
		records, _ = s.registry.List(false)
	}
	var items []HistoryItem
	for _, record := range records {
		if projectID != "" && record.ID != projectID {
			continue
		}
		layout, err := s.registry.Layout(record)
		if err != nil {
			continue
		}
		metas, err := s.readProjectSessions(record.ID, layout.SessionsDir())
		if err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[app/agentchat] read project history failed project_id=%s err=%v", record.ID, err))
			continue
		}
		bodyMatches, searchBody := make([]string, len(metas)), make([]bool, len(metas))
		if normalizedQuery != "" && !strings.Contains(strings.ToLower(record.Name+" "+record.WorkspacePath), normalizedQuery) {
			store, err := s.projectSessionStore(record.ID, layout.SessionsDir(), false)
			if err != nil {
				return HistoryPage{}, err
			}
			group, searchCtx := errgroup.WithContext(ctx)
			group.SetLimit(8)
			for i, meta := range metas {
				if strings.Contains(strings.ToLower(meta.Title+" "+meta.ID), normalizedQuery) {
					continue
				}
				searchBody[i] = true
				group.Go(func() (err error) {
					defer func() {
						if recovered := recover(); recovered != nil {
							err = fmt.Errorf("history search panic for %s: %v", meta.ID, recovered)
							slog.ErrorContext(searchCtx, "History search failed", "session_id", meta.ID, "err", err)
						}
					}()
					bodyMatches[i], err = store.SearchHistoryContent(searchCtx, meta.ID, normalizedQuery)
					return err
				})
			}
			if err := group.Wait(); err != nil {
				return HistoryPage{}, err
			}
		}
		for i, meta := range metas {
			if err := ctx.Err(); err != nil {
				return HistoryPage{}, err
			}
			if searchBody[i] && bodyMatches[i] == "" {
				continue
			}
			items = append(items, HistoryItem{
				ProjectID: record.ID, ProjectName: record.Name,
				Session: sessionFromMeta(meta, record.ID, runningBindings), Excerpt: bodyMatches[i],
			})
		}
	}
	slices.SortStableFunc(items, func(a, b HistoryItem) int {
		if !a.Session.UpdatedAt.Equal(b.Session.UpdatedAt) {
			if a.Session.UpdatedAt.After(b.Session.UpdatedAt) {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.ProjectID, b.ProjectID), cmp.Compare(a.Session.ID, b.Session.ID))
	})
	page.Total = len(items)
	if page.Offset >= page.Total {
		return page, nil
	}
	end := min(page.Offset+query.Limit, page.Total)
	page.Items = append(page.Items, items[page.Offset:end]...)
	page.HasMore = end < page.Total
	slog.DebugContext(context.Background(), fmt.Sprintf("[app/agentchat] searched conversation history query_length=%d total=%d offset=%d returned=%d duration=%s", len([]rune(normalizedQuery)), page.Total, page.Offset, len(page.Items), time.Since(startedAt)))
	return page, nil
}

func (s *Service) readProjectSessions(projectID, sessionsDir string) ([]session.SessionMeta, error) {
	store, err := s.projectSessionStore(projectID, sessionsDir, false)
	if err != nil {
		return nil, err
	}
	metas, err := store.List("")
	if err != nil {
		return nil, err
	}
	visible := make([]session.SessionMeta, 0, len(metas))
	for _, meta := range metas {
		if !agentconversation.IsReservedSessionID(meta.ID) {
			visible = append(visible, meta)
		}
	}
	return visible, nil
}

func (s *Service) CreateSession(projectID, title string, customAgentID *string) (Session, error) {
	binding, err := s.ResolveBinding(Binding{ProjectID: projectID, SessionID: "draft"})
	if err != nil {
		return Session{}, err
	}
	project, err := s.projectRuntime(context.Background(), binding.ProjectID)
	if err != nil {
		return Session{}, err
	}
	runtimeCfg, err := refreshRuntimeConfig(project)
	if err != nil {
		return Session{}, err
	}
	var seed conversationconfig.Config
	if customAgentID == nil {
		seed, err = agentconversation.RecentSessionSeed(project.store, &runtimeCfg, binding.agentKind, "")
	} else {
		seed, err = conversationconfig.DefaultWithCustomAgent(&runtimeCfg, binding.agentKind, *customAgentID)
	}
	if err != nil {
		return Session{}, err
	}
	sess, err := project.store.CreateWithRuntimeConfig(title, seed)
	if err != nil {
		return Session{}, err
	}
	slog.InfoContext(context.Background(), fmt.Sprintf("[app/agentchat] created project session project_id=%s workspace=%q session_id=%s custom_agent_id=%q", binding.ProjectID, binding.Workspace, sess.ID, seed.CustomAgentID))
	return Session{ID: sess.ID, Title: sess.Title(), CreatedAt: sess.CreatedAt, UpdatedAt: sess.UpdatedAt, MessageCount: sess.MessageCount(), CustomAgentID: seed.CustomAgentID}, nil
}

func (s *Service) RenameSession(projectID, sessionID, title string) error {
	binding, err := s.ResolveBinding(Binding{ProjectID: projectID, SessionID: sessionID})
	if err != nil {
		return err
	}
	project, err := s.projectRuntime(context.Background(), binding.ProjectID)
	if err != nil {
		return err
	}
	return project.store.Rename(binding.SessionID, title)
}

func (s *Service) DeleteSession(projectID, sessionID string) error {
	s.admission.Lock()
	defer s.admission.Unlock()
	ctx := context.Background()
	binding, err := s.ResolveBinding(Binding{ProjectID: projectID, SessionID: sessionID})
	if err != nil {
		return err
	}
	if err := s.requireIdle(binding); err != nil {
		return err
	}
	project, err := s.projectRuntime(ctx, binding.ProjectID)
	if err != nil {
		return err
	}
	if err := project.store.CheckDelete(binding.SessionID); err != nil {
		return err
	}
	roots, err := project.executionRuntime.ProjectSessionBindings(ctx, binding.ProjectID, binding.SessionID)
	if err != nil {
		return err
	}
	if err := project.executionRuntime.CloseProjectSessionBindings(ctx, binding.ProjectID, binding.SessionID); err != nil {
		return err
	}
	err = project.store.Delete(binding.SessionID)
	if err != nil && !errors.Is(err, session.ErrDeletionCleanup) {
		return err
	}
	for _, root := range roots {
		err = errors.Join(err, project.executionRuntime.DeleteSessionChildren(ctx, root))
	}
	s.starts.ReleaseScope(binding.ProjectID, binding.SessionID)
	if err != nil {
		slog.ErrorContext(ctx, "[app/agentchat] conversation deleted with cleanup errors", "project_id", binding.ProjectID, "session_id", binding.SessionID, "error", err)
	}
	return nil
}

func (s *Service) BranchSession(ctx context.Context, req BranchSessionRequest) (Session, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	binding, err := s.ResolveBinding(Binding{ProjectID: req.ProjectID, SessionID: req.SessionID})
	if err != nil {
		return Session{}, err
	}
	messageID := strings.TrimSpace(req.MessageID)
	if messageID == "" {
		return Session{}, session.ErrBranchTargetNotFound
	}
	store, err := s.openReadOnlyStore(binding.ProjectID)
	if err != nil {
		return Session{}, err
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		source, err := store.Get(binding.SessionID)
		if err != nil {
			if !store.Exists(binding.SessionID) {
				return Session{}, fmt.Errorf("%w: %s", session.ErrSessionNotFound, binding.SessionID)
			}
			return Session{}, err
		}
		metas, err := store.List("")
		if err != nil {
			return Session{}, err
		}
		existing := make(map[string]struct{}, len(metas))
		for _, meta := range metas {
			existing[strings.TrimSpace(meta.Title)] = struct{}{}
		}
		title = deriveBranchSessionTitle(source.Title(), req.Locale, existing)
	}
	branched, err := store.Branch(ctx, session.BranchRequest{SourceSessionID: binding.SessionID, TargetMessageID: messageID, Title: title})
	if err != nil {
		if !errors.Is(err, session.ErrSessionNotFound) && !errors.Is(err, session.ErrBranchTargetNotFound) {
			slog.ErrorContext(ctx, "[app/agentchat] branch session failed", "project_id", binding.ProjectID, "session_id", binding.SessionID, "message_id", messageID, "error", err)
		}
		return Session{}, err
	}
	customAgentID := ""
	if cfg, ok := branched.RuntimeConfig(); ok {
		customAgentID = cfg.CustomAgentID
	}
	slog.InfoContext(ctx, "[app/agentchat] branched project session", "project_id", binding.ProjectID, "source_session_id", binding.SessionID, "branch_session_id", branched.ID, "target_message_id", messageID)
	return Session{ID: branched.ID, CustomAgentID: customAgentID, Title: branched.Title(), CreatedAt: branched.CreatedAt, UpdatedAt: branched.UpdatedAt, MessageCount: branched.MessageCount()}, nil
}

func deriveBranchSessionTitle(sourceTitle, locale string, existing map[string]struct{}) string {
	loc := i18n.New(locale)
	base := stripBranchTitleSuffix(strings.TrimSpace(sourceTitle))
	if base == "" {
		base = loc.T("api.agentChat.untitled")
	}
	if candidate := loc.T("api.agentChat.branchTitle", "title", base); !hasKey(existing, candidate) {
		return candidate
	}
	for index := 2; ; index++ {
		if numbered := loc.T("api.agentChat.branchTitleNumbered", "title", base, "index", index); !hasKey(existing, numbered) {
			return numbered
		}
	}
}

func hasKey(m map[string]struct{}, k string) bool { _, ok := m[k]; return ok }

func stripBranchTitleSuffix(title string) string {
	for {
		next := strings.TrimSpace(branchSuffixENPattern.ReplaceAllString(strings.TrimSpace(branchSuffixZHPattern.ReplaceAllString(title, "")), ""))
		if next == title {
			return title
		}
		title = next
	}
}

func (s *Service) ExportMarkdown(ctx context.Context, binding Binding, locale string) ([]byte, error) {
	resolved, sess, err := s.openReadOnlySession(binding)
	if err != nil {
		return nil, err
	}
	startedAt, loc := time.Now(), i18n.New(locale)
	title := cmp.Or(strings.Join(strings.Fields(sess.Title()), " "), loc.T("api.agentChat.untitled"))
	var pages []string
	for before := -1; ; {
		page, err := sess.ReadHistoryPage(ctx, before, historyContentPageSize)
		if err != nil {
			return nil, err
		}
		var block strings.Builder
		for _, entry := range page.Entries {
			if !session.IsTranscriptMessage(entry) {
				continue
			}
			role := loc.T("api.agentChat.exportAssistant")
			if entry.Role == "user" {
				role = loc.T("api.agentChat.exportUser")
			}
			fmt.Fprintf(&block, "## %s\n\n%s\n\n", role, entry.Content)
			for _, att := range entry.Attachments {
				fmt.Fprintf(&block, "%s\n\n", loc.T("api.agentChat.exportAttachment", "name", strings.Join(strings.Fields(att.Name), " ")))
			}
		}
		pages = append(pages, block.String())
		if !page.HasMore {
			break
		}
		before = page.NextBefore
	}
	var out strings.Builder
	fmt.Fprintf(&out, "# %s\n\n", title)
	for i := len(pages) - 1; i >= 0; i-- {
		out.WriteString(pages[i])
	}
	slog.InfoContext(ctx, "Exported conversation Markdown", "project_id", resolved.ProjectID, "session_id", resolved.SessionID, "bytes", out.Len(), "duration", time.Since(startedAt))
	return []byte(out.String()), nil
}

func (s *Service) ExportJSONL(ctx context.Context, binding Binding) ([]byte, error) {
	resolved, sess, err := s.openReadOnlySession(binding)
	if err != nil {
		return nil, err
	}
	startedAt := time.Now()
	var out bytes.Buffer
	if err := sess.ExportHistoryJSONL(ctx, &out); err != nil {
		return nil, err
	}
	slog.InfoContext(ctx, "Exported conversation JSONL", "project_id", resolved.ProjectID, "session_id", resolved.SessionID, "bytes", out.Len(), "duration", time.Since(startedAt))
	return out.Bytes(), nil
}

func (s *Service) openReadOnlyStore(projectID string) (*session.Store, error) {
	if s == nil || s.registry == nil {
		return nil, fmt.Errorf("project registry is unavailable")
	}
	_, layout, err := s.registry.Resolve(projectID, true)
	if err != nil {
		return nil, err
	}
	return s.projectSessionStore(projectID, layout.SessionsDir(), false)
}

func (s *Service) openReadOnlySession(binding Binding) (Binding, *session.Session, error) {
	resolved, err := s.ResolveBinding(binding)
	if err != nil {
		return Binding{}, nil, err
	}
	store, err := s.openReadOnlyStore(resolved.ProjectID)
	if err != nil {
		return Binding{}, nil, err
	}
	sess, err := store.Get(resolved.SessionID)
	return resolved, sess, err
}
