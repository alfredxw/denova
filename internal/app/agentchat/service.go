// Package agentchat owns project-scoped Agent conversations. Unlike foreground
// Writing, every operation is bound to an explicit stable Project and Session
// and never changes the currently open Book.
package agentchat

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"denova/config"
	agents "denova/internal/agents"
	agentattachment "denova/internal/agents/attachment"
	chatagent "denova/internal/agents/chat"
	agentconversation "denova/internal/agents/conversation"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	"denova/internal/agents/session"
	agenttool "denova/internal/agents/tool"
	"denova/internal/analytics"
	appagentruntime "denova/internal/app/agentruntime"
	conversationapp "denova/internal/app/conversation"
	appsettings "denova/internal/app/settings"
	apptask "denova/internal/app/task"
	"denova/internal/book"
	projectdomain "denova/internal/project"
	workspacefs "denova/internal/workspace/fs"
)

const (
	RuntimeMode                   = "agent_chat"
	TurnOriginAutomation          = "automation"
	ProjectSessionsLimit          = 50
	maxCachedProjectRuntimes      = 8
	maxCachedProjectSessionStores = 16
)

type (
	// Host supplies process-wide policy that cannot be owned by one Project runtime.
	Host interface {
		BeginUsageRun(config.Config, string) analytics.Run
		BaseRuntime() (config.Config, *agentexecution.Runtime)
		PageInstructions(context.Context, string, string, string) (string, error)
		AgentEngines() *agentruntime.Engines
		ProjectVersionService(string) (*book.VersionService, error)
		CurrentWorkspace() string
		OnVerifiedMutations(context.Context, string, *book.VersionService, config.Config, []agenttool.Mutation, agenttool.Verification)
		ProjectAgentHostCapabilities(context.Context, projectdomain.Type, *config.Config, string) (agents.AgentHostCapabilities, error)
	}
	// Binding is the explicit Project conversation identity carried by every AgentChat operation.
	Binding struct {
		ProjectID            string `json:"project_id"`
		SessionID            string `json:"session_id"`
		Workspace            string `json:"-"`
		agentKind, stateRoot string
	}
	ProjectRuntime struct {
		Conversation conversationapp.Runtime
		SessionStore *session.Store
	}
	ActiveView struct {
		Task                  *apptask.Snapshot
		Runtime               agentrun.RuntimeStatus
		RuntimeProjectionOK   bool
		StreamAttached        bool
		PendingAsks           []*session.AskInteraction
		PendingInterruptionID string
	}
	Session struct {
		ID            string    `json:"id"`
		CustomAgentID string    `json:"custom_agent_id,omitempty"`
		Title         string    `json:"title"`
		CreatedAt     time.Time `json:"created_at"`
		UpdatedAt     time.Time `json:"updated_at"`
		MessageCount  int       `json:"message_count"`
		Active        bool      `json:"active"`
		Running       bool      `json:"running"`
	}
	Project struct {
		ID       string               `json:"id"`
		Type     projectdomain.Type   `json:"type"`
		Path     string               `json:"path"`
		Name     string               `json:"name"`
		Status   projectdomain.Status `json:"status"`
		Current  bool                 `json:"current"`
		Total    int                  `json:"total"`
		Sessions []Session            `json:"sessions"`
		Error    string               `json:"error,omitempty"`
	}
	HistoryItem struct {
		ProjectID   string  `json:"project_id"`
		ProjectName string  `json:"project_name"`
		Session     Session `json:"session"`
		Excerpt     string  `json:"excerpt,omitempty"`
	}
	HistoryPage struct {
		Items   []HistoryItem `json:"items"`
		Total   int           `json:"total"`
		Offset  int           `json:"offset"`
		HasMore bool          `json:"has_more"`
	}
	HistoryQuery struct {
		ProjectID, Search string
		Offset, Limit     int
	}
	BranchSessionRequest struct {
		ProjectID, SessionID, MessageID, Title, Locale string
	}
	ChatRequest = chatagent.ChatRequest
	TurnPolicy  struct {
		Origin, OriginID, TraceID, SessionTitle, ModelProfileID string
		DisabledCapabilities                                    []string
	}
	TurnRequest struct {
		Binding Binding
		ChatRequest
		Task   *apptask.Task
		Policy TurnPolicy
		Emit   func(agentrun.Event)
	}
)

type projectRuntime struct {
	pageInstructions                           func(context.Context, string, string, string) (string, error)
	projectID, agentKind, stateRoot, workspace string
	projectType                                projectdomain.Type
	state                                      *book.State
	store                                      *session.Store
	bookService                                *book.Service
	versionService                             *book.VersionService
	executionRuntime                           *agentexecution.Runtime
	cfg                                        config.Config
	used                                       uint64
	closeOnce                                  sync.Once
}

func (rt *projectRuntime) conversation(sess *session.Session) conversationapp.Runtime {
	if rt == nil {
		return conversationapp.Runtime{}
	}
	return conversationapp.Runtime{
		PageInstructions: rt.pageInstructions, ProjectID: rt.projectID, ProjectType: rt.projectType,
		ProjectStore: rt.stateRoot, AgentKind: rt.agentKind, Session: sess, State: rt.state,
		BookService: rt.bookService, ExecutionRuntime: rt.executionRuntime, Workspace: rt.workspace,
		VersionService: rt.versionService, Config: rt.cfg,
	}
}

func (rt *projectRuntime) close() {
	if rt == nil {
		return
	}
	rt.closeOnce.Do(func() {
		if rt.store != nil {
			if err := rt.store.Close(); err != nil {
				slog.ErrorContext(context.Background(), fmt.Sprintf("[app/agentchat] close project session store failed workspace=%q err=%v", rt.workspace, err))
			}
		}
	})
}

type runKind uint8

const (
	turnRun runKind = iota
	compactionRun
)

type run struct {
	kind            runKind
	binding         Binding
	commandID       string
	task            *apptask.Task
	runtime         conversationapp.Runtime
	request         ChatRequest
	policy          TurnPolicy
	recovery        *agentexecution.RecoveryObservation
	recoveryActions map[string]agentrun.CommandReceipt
}

func (r *run) running() bool { return r != nil && r.task != nil && !r.task.Finished() }

type cachedProjectSessionStore struct {
	dir    string
	store  *session.Store
	used   uint64
	pinned bool
}

// Service owns project runtime caching, scoped admission, reconnectable tasks,
// and durable Agent commands for every AgentChat conversation.
type Service struct {
	host                             Host
	registry                         *projectdomain.Registry
	onRunSettled                     func()
	admission, projectBuild, storeMu sync.Mutex
	storeSequence, projectSequence   uint64
	starts                           apptask.StartRegistry
	mu                               sync.RWMutex
	closed                           bool
	projects                         map[string]*projectRuntime
	active                           map[string]*run
	stores                           map[string]cachedProjectSessionStore
}

func NewService(host Host, registry *projectdomain.Registry) *Service {
	return &Service{
		host: host, registry: registry,
		starts:   apptask.NewStartRegistry(apptask.StartRegistryOptions{Label: "Agent Chat", ReplayByteLimit: apptask.DefaultActiveReplayByteLimit}),
		projects: map[string]*projectRuntime{}, active: map[string]*run{}, stores: map[string]cachedProjectSessionStore{},
	}
}

func (s *Service) MaterializeAttachments(ctx context.Context, binding Binding, commandID string, request *chatagent.ChatRequest) error {
	if request == nil || len(request.AttachmentUploads) == 0 {
		return nil
	}
	resolved, err := s.ResolveBinding(binding)
	if err != nil {
		return err
	}
	project, err := s.projectRuntime(ctx, resolved.ProjectID)
	if err != nil {
		return err
	}
	files, err := agentattachment.Materialize(project.stateRoot, agentattachment.SessionScope(resolved.SessionID), commandID, request.AttachmentUploads)
	if err != nil {
		return fmt.Errorf("materialize AgentChat attachments: %w", err)
	}
	request.AttachmentUploads, request.AttachedFiles, request.AttachmentIDs = nil, files, make([]string, len(files))
	for i, f := range files {
		request.AttachmentIDs[i] = f.ID
	}
	return nil
}

func agentKindForProjectType(kind projectdomain.Type) (string, error) {
	switch kind {
	case projectdomain.TypeBook:
		return agentrun.AgentKindIDE, nil
	case projectdomain.TypeGeneral, projectdomain.TypeAgents:
		return agentrun.AgentKindGeneral, nil
	default:
		return "", fmt.Errorf("unsupported project type %q", kind)
	}
}

func (s *Service) ResolveBinding(binding Binding) (Binding, error) {
	if s == nil || s.registry == nil {
		return Binding{}, appagentruntime.ErrNoWorkspace
	}
	projectID := strings.TrimSpace(binding.ProjectID)
	if projectID == "" {
		return Binding{}, fmt.Errorf("AgentChat Project ID is required / AgentChat 项目标识不能为空")
	}
	record, layout, err := s.registry.Resolve(projectID, true)
	if err != nil {
		return Binding{}, err
	}
	agentKind, err := agentKindForProjectType(record.Type)
	if err != nil {
		return Binding{}, err
	}
	binding.ProjectID, binding.Workspace, binding.stateRoot, binding.agentKind = record.ID, layout.ContentRoot, layout.StoreRoot, agentKind
	if binding.SessionID = strings.TrimSpace(binding.SessionID); binding.SessionID == "" {
		return Binding{}, fmt.Errorf("AgentChat session is required / AgentChat 会话不能为空")
	}
	if agentconversation.IsReservedSessionID(binding.SessionID) {
		return Binding{}, fmt.Errorf("reserved Agent session cannot be opened as a Project conversation")
	}
	return binding, nil
}

func (s *Service) ProjectRuntime(ctx context.Context, projectID string) (ProjectRuntime, error) {
	rt, err := s.projectRuntime(ctx, projectID)
	if err != nil {
		return ProjectRuntime{}, err
	}
	return ProjectRuntime{Conversation: rt.conversation(nil), SessionStore: rt.store}, nil
}

func (s *Service) projectRuntime(ctx context.Context, projectID string) (*projectRuntime, error) {
	s.projectBuild.Lock()
	defer s.projectBuild.Unlock()
	s.mu.Lock()
	project, closed := s.projects[projectID], s.closed
	if project != nil {
		s.projectSequence++
		project.used = s.projectSequence
	}
	s.mu.Unlock()
	if closed {
		return nil, fmt.Errorf("AgentChat service is closed")
	}
	if project != nil {
		return project, nil
	}
	if s.host == nil || s.registry == nil {
		return nil, appagentruntime.ErrNoWorkspace
	}
	runtimeCfg, executionRuntime := s.host.BaseRuntime()
	if executionRuntime == nil || strings.TrimSpace(runtimeCfg.DataDir()) == "" {
		return nil, appagentruntime.ErrNoWorkspace
	}
	record, layout, err := s.registry.Resolve(projectID, true)
	if err != nil {
		return nil, err
	}
	workspace := layout.ContentRoot
	fsSvc, err := workspacefs.ForWorkspaceAt(workspace, layout.StoreRoot)
	if err != nil {
		return nil, err
	}
	agentKind, err := agentKindForProjectType(record.Type)
	if err != nil {
		return nil, err
	}
	var state *book.State
	if record.Type == projectdomain.TypeBook {
		state = book.NewState(workspace)
		if err := fsSvc.WithWriteLock(ctx, state.InitWorkspace); err != nil {
			return nil, err
		}
	}
	versionService, err := s.host.ProjectVersionService(record.ID)
	if err != nil {
		return nil, fmt.Errorf("resolve shared Project version service: %w", err)
	}
	store, err := s.projectSessionStore(record.ID, layout.SessionsDir(), true)
	if err != nil {
		return nil, err
	}
	runtimeCfg.Workspace, runtimeCfg.ProjectID, runtimeCfg.ProjectStoreDir = workspace, record.ID, layout.StoreRoot
	if runtimeCfg, err = appsettings.RefreshProject(runtimeCfg, workspace, layout.StoreRoot); err != nil {
		s.dropProjectSessionStore(record.ID, store)
		_ = store.Close()
		return nil, err
	}
	runtimeCfg.ProjectID = record.ID
	project = &projectRuntime{
		pageInstructions: s.host.PageInstructions, projectID: record.ID, projectType: record.Type,
		agentKind: agentKind, stateRoot: layout.StoreRoot, workspace: workspace, state: state, store: store,
		bookService: book.NewService(workspace), versionService: versionService, executionRuntime: executionRuntime, cfg: runtimeCfg,
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.dropProjectSessionStore(record.ID, store)
		project.close()
		return nil, fmt.Errorf("AgentChat service is closed")
	}
	if existing := s.projects[projectID]; existing != nil {
		s.projectSequence++
		existing.used = s.projectSequence
		s.mu.Unlock()
		project.close()
		return existing, nil
	}
	s.projectSequence++
	project.used, s.projects[projectID] = s.projectSequence, project
	evictedID, evicted := s.evictProjectRuntimeLocked(projectID)
	s.mu.Unlock()
	if evicted != nil {
		s.dropProjectSessionStore(evictedID, evicted.store)
		evicted.close()
	}
	return project, nil
}

func oldestEvictableKey[V any](m map[string]V, skip func(string, V) bool, used func(V) uint64) string {
	victim, oldest := "", uint64(0)
	for k, v := range m {
		if skip(k, v) {
			continue
		}
		if u := used(v); victim == "" || u < oldest {
			victim, oldest = k, u
		}
	}
	return victim
}

func (s *Service) projectSessionStore(projectID, dir string, pin bool) (*session.Store, error) {
	projectID, dir = strings.TrimSpace(projectID), filepath.Clean(dir)
	s.storeMu.Lock()
	if cached := s.stores[projectID]; cached.store != nil && cached.dir == dir {
		s.storeSequence++
		cached.used, cached.pinned = s.storeSequence, cached.pinned || pin
		s.stores[projectID] = cached
		s.storeMu.Unlock()
		return cached.store, nil
	}
	s.storeMu.Unlock()
	store, err := session.NewStore(dir)
	if err != nil {
		return nil, err
	}
	var evictedStores []*session.Store
	s.storeMu.Lock()
	if cached := s.stores[projectID]; cached.store != nil && cached.dir == dir {
		s.storeSequence++
		cached.used, cached.pinned = s.storeSequence, cached.pinned || pin
		s.stores[projectID] = cached
		s.storeMu.Unlock()
		_ = store.Close()
		return cached.store, nil
	}
	if prev := s.stores[projectID]; prev.store != nil {
		evictedStores = append(evictedStores, prev.store)
	}
	s.storeSequence++
	s.stores[projectID] = cachedProjectSessionStore{dir, store, s.storeSequence, pin}
	for len(s.stores) > maxCachedProjectSessionStores {
		victim := oldestEvictableKey(s.stores, func(k string, c cachedProjectSessionStore) bool { return k == projectID || c.pinned }, func(c cachedProjectSessionStore) uint64 { return c.used })
		if victim == "" {
			break
		}
		if v := s.stores[victim].store; v != nil {
			evictedStores = append(evictedStores, v)
		}
		delete(s.stores, victim)
	}
	s.storeMu.Unlock()
	for _, stale := range evictedStores {
		_ = stale.Close()
	}
	return store, nil
}

func (s *Service) dropProjectSessionStore(projectID string, match *session.Store) *session.Store {
	s.storeMu.Lock()
	defer s.storeMu.Unlock()
	key := strings.TrimSpace(projectID)
	cached := s.stores[key]
	if match == nil || cached.store == match {
		delete(s.stores, key)
	}
	return cached.store
}

func (s *Service) evictProjectRuntimeLocked(protected string) (string, *projectRuntime) {
	if len(s.projects) <= maxCachedProjectRuntimes {
		return "", nil
	}
	victim := oldestEvictableKey(s.projects, func(id string, p *projectRuntime) bool {
		return id == protected || p == nil || s.projectHasActiveRunLocked(id)
	}, func(p *projectRuntime) uint64 { return p.used })
	if victim == "" {
		return "", nil
	}
	evicted := s.projects[victim]
	delete(s.projects, victim)
	return victim, evicted
}

func (s *Service) projectHasActiveRunLocked(projectID string) bool {
	for _, active := range s.active {
		if active.running() && active.binding.ProjectID == projectID {
			return true
		}
	}
	return false
}

func (s *Service) activeRun(binding Binding) *run {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.active[bindingKey(binding)]
}

func (s *Service) installActiveRun(active *run) error {
	if active == nil || active.task == nil {
		return fmt.Errorf("cannot install an empty AgentChat run")
	}
	key := bindingKey(active.binding)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return fmt.Errorf("AgentChat service is closed")
	}
	if s.active[key].running() {
		return agentruntime.ErrOperationActive
	}
	s.active[key] = active
	return nil
}

func (s *Service) SetOnRunSettled(fn func()) {
	if s != nil {
		s.mu.Lock()
		s.onRunSettled = fn
		s.mu.Unlock()
	}
}

func (s *Service) releaseActiveRun(active *run) {
	if s == nil || active == nil {
		return
	}
	key := bindingKey(active.binding)
	s.mu.Lock()
	if s.active[key] == active {
		delete(s.active, key)
	}
	evictedID, evicted := s.evictProjectRuntimeLocked("")
	onSettled := s.onRunSettled
	s.mu.Unlock()
	if evicted != nil {
		s.dropProjectSessionStore(evictedID, evicted.store)
	}
	if onSettled != nil {
		onSettled()
	}
}

func (s *Service) InvalidateBookSummary(projectID string, paths []string, resync bool) {
	if s == nil {
		return
	}
	s.mu.RLock()
	project := s.projects[strings.TrimSpace(projectID)]
	s.mu.RUnlock()
	if project == nil || project.bookService == nil {
		return
	}
	project.bookService.InvalidateSummary(paths, resync)
	if project.state != nil {
		project.state.InvalidateChapterPaths(paths, resync)
	}
}

func (s *Service) CloseProject(ctx context.Context, projectID string) error {
	if s == nil {
		return nil
	}
	if projectID = strings.TrimSpace(projectID); projectID == "" {
		return fmt.Errorf("project ID is required")
	}
	s.admission.Lock()
	defer s.admission.Unlock()
	s.mu.Lock()
	if s.projectHasActiveRunLocked(projectID) {
		s.mu.Unlock()
		return fmt.Errorf("%w: project has a running Agent conversation", agentruntime.ErrOperationActive)
	}
	project := s.projects[projectID]
	delete(s.projects, projectID)
	s.mu.Unlock()
	store := s.dropProjectSessionStore(projectID, nil)
	if project != nil {
		defer project.close()
	} else if store != nil {
		defer func() {
			if err := store.Close(); err != nil {
				slog.ErrorContext(context.Background(), fmt.Sprintf("[app/agentchat] close project session catalog failed project_id=%s err=%v", projectID, err))
			}
		}()
	}
	if s.host != nil {
		if _, execRuntime := s.host.BaseRuntime(); execRuntime != nil {
			return execRuntime.CloseProjectBindings(ctx, projectID)
		}
	}
	return nil
}

func (s *Service) Close(ctx context.Context) {
	if s == nil {
		return
	}
	ctx = cmp.Or(ctx, context.Background())
	// Do not block shutdown indefinitely on s.admission if an external probe is still running.
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	runs, projects := slices.Collect(maps.Values(s.active)), slices.Collect(maps.Values(s.projects))
	s.projects = map[string]*projectRuntime{}
	s.mu.Unlock()

	s.storeMu.Lock()
	cachedStores := slices.Collect(maps.Values(s.stores))
	s.stores = map[string]cachedProjectSessionStore{}
	s.storeMu.Unlock()

	for _, active := range runs {
		if active != nil && active.task != nil {
			active.task.Abort()
		}
	}
	timedOut := false
	for _, active := range runs {
		if active == nil || active.task == nil {
			continue
		}
		select {
		case <-active.task.Done():
		case <-ctx.Done():
			slog.WarnContext(ctx, "[app/agentchat] shutdown deadline reached while waiting for active runs", "error", ctx.Err())
			timedOut = true
		}
		if timedOut {
			break
		}
	}
	for _, project := range projects {
		project.close()
	}
	for _, cached := range cachedStores {
		if cached.store != nil {
			if err := cached.store.Close(); err != nil {
				slog.ErrorContext(context.Background(), fmt.Sprintf("[app/agentchat] close cached project session store failed err=%v", err))
			}
		}
	}
}

func (s *Service) ActiveView(ctx context.Context, binding Binding) ActiveView {
	binding, err := s.ResolveBinding(binding)
	if err != nil || s.host == nil {
		return ActiveView{}
	}
	var view ActiveView
	active := s.activeRun(binding)
	if active == nil || active.kind != compactionRun || active.task.Finished() {
		if bound, err := s.agentSession(ctx, binding, ""); err == nil {
			view.Runtime, err = bound.Status(ctx)
			view.RuntimeProjectionOK = err == nil
		}
	}
	if active != nil && active.kind == turnRun && active.task != nil {
		snap := active.task.Snapshot()
		view.Task, view.StreamAttached = &snap, !snap.Finished
	}
	if view.RuntimeProjectionOK {
		for _, req := range view.Runtime.PendingInteractions {
			view.PendingAsks = append(view.PendingAsks, chatagent.ProjectPendingInteraction(req, view.Runtime))
		}
	}
	if _, conv, err := s.loadSession(ctx, binding); err == nil {
		if pending := conv.PendingInterruption(); pending != nil {
			view.PendingInterruptionID = strings.TrimSpace(pending.ID)
		}
	}
	return view
}

func (s *Service) DisplayTask(binding Binding, taskID string) *apptask.Task {
	binding, err := s.ResolveBinding(binding)
	if err != nil || strings.TrimSpace(taskID) == "" {
		return nil
	}
	if active := s.activeRun(binding); active != nil && active.kind == turnRun && active.task != nil && active.task.ID() == taskID {
		return active.task
	}
	if record := s.starts.Latest(binding.ProjectID, binding.SessionID); record.Task != nil && record.Task.ID() == taskID {
		return record.Task
	}
	return nil
}

func (s *Service) MessagesPage(ctx context.Context, binding Binding, before, limit int) (session.HistoryPage, error) {
	_, _, sess, err := s.openProjectSession(ctx, binding)
	if err != nil {
		return session.HistoryPage{}, err
	}
	return sess.ReadHistoryPage(ctx, before, limit)
}

func (s *Service) AnalyzeContext(ctx context.Context, binding Binding, request chatagent.ChatRequest) (chatagent.ContextAnalysis, error) {
	resolved, project, sess, err := s.openProjectSession(ctx, binding)
	if err != nil {
		return chatagent.ContextAnalysis{}, err
	}
	runtime, request, err := conversationapp.Prepare(ctx, project.conversation(sess), request)
	if err != nil {
		return chatagent.ContextAnalysis{}, err
	}
	inspected, err := conversationapp.InspectPrepared(ctx, runtime, request, runtimeOptions(resolved, ""))
	if err != nil {
		return chatagent.ContextAnalysis{}, err
	}
	mode := "ide"
	if runtime.AgentKind == agentrun.AgentKindGeneral {
		mode = "general"
	}
	return chatagent.BuildInspectedContextAnalysis(&runtime.Config, runtime.AgentKind, mode, inspected.Composition, inspected.Inspection)
}

func (s *Service) AnswerAsk(ctx context.Context, binding Binding, askID string, answers []agentconversation.HostAskAnswer) (agentconversation.HostAskResolution, error) {
	return s.resolveAsk(ctx, binding, askID, session.AskAnswered, answers, "")
}

func (s *Service) CancelAsk(ctx context.Context, binding Binding, askID, reason string) (agentconversation.HostAskResolution, error) {
	return s.resolveAsk(ctx, binding, askID, session.AskCancelled, nil, reason)
}

func (s *Service) resolveAsk(ctx context.Context, binding Binding, askID, status string, answers []agentconversation.HostAskAnswer, cancelReason string) (agentconversation.HostAskResolution, error) {
	resolved, project, sess, err := s.openProjectSession(ctx, binding)
	if err != nil {
		return agentconversation.HostAskResolution{}, err
	}
	if engines := s.host.AgentEngines(); engines != nil {
		if res, owned, err := engines.Operations.ResolveAsk(ctx, resolved.ProjectID, sess, askID, status, answers, cancelReason); owned || err != nil {
			return res, err
		}
	}
	return project.executionRuntime.ResolveAsk(ctx, runtimeOptions(resolved, ""), askID, status, answers, cancelReason)
}

func (s *Service) SessionBusy(binding Binding) bool {
	if resolved, err := s.ResolveBinding(binding); err == nil {
		binding = resolved
	}
	binding.SessionID = strings.TrimSpace(binding.SessionID)
	return s.activeRun(binding).running()
}

func (s *Service) Activity() []Binding {
	s.mu.RLock()
	bindings := make([]Binding, 0, len(s.active))
	for _, active := range s.active {
		if active.running() {
			bindings = append(bindings, active.binding)
		}
	}
	s.mu.RUnlock()
	slices.SortFunc(bindings, func(a, b Binding) int {
		return cmp.Or(cmp.Compare(a.ProjectID, b.ProjectID), cmp.Compare(a.SessionID, b.SessionID))
	})
	return bindings
}

func (s *Service) runningBindingKeys() map[string]bool {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	keys := make(map[string]bool, len(s.active))
	for key, active := range s.active {
		if active.running() {
			keys[key] = true
		}
	}
	return keys
}

func (s *Service) requireIdle(binding Binding) error {
	if s.SessionBusy(binding) {
		return fmt.Errorf("%w: AgentChat conversation is running", agentruntime.ErrOperationActive)
	}
	return nil
}

func (s *Service) loadSession(ctx context.Context, binding Binding) (*projectRuntime, *session.Session, error) {
	project, err := s.projectRuntime(ctx, binding.ProjectID)
	if err != nil {
		return nil, nil, err
	}
	sess, err := project.store.Get(binding.SessionID)
	return project, sess, err
}

func (s *Service) openProjectSession(ctx context.Context, binding Binding) (Binding, *projectRuntime, *session.Session, error) {
	resolved, err := s.ResolveBinding(binding)
	if err != nil {
		return Binding{}, nil, nil, err
	}
	project, sess, err := s.loadSession(ctx, resolved)
	return resolved, project, sess, err
}

func (s *Service) agentSession(ctx context.Context, binding Binding, taskID string) (*agentruntime.Session, error) {
	project, sess, err := s.loadSession(ctx, binding)
	if err != nil {
		return nil, err
	}
	snapshot, _ := sess.RuntimeConfig()
	return s.host.AgentEngines().ConversationSession(project.executionRuntime, runtimeOptions(binding, taskID), sess, snapshot.Engine())
}

func (s *Service) externalController(ctx context.Context, binding Binding) (*agentruntime.ExternalController, bool, error) {
	_, sess, err := s.loadSession(ctx, binding)
	if err != nil {
		return nil, false, err
	}
	snapshot, found := sess.RuntimeConfig()
	if !found || snapshot.Engine().Kind == config.RuntimeNative {
		return nil, false, nil
	}
	opts := runtimeOptions(binding, "")
	state, err := agentruntime.SessionState(opts, sess)
	if err != nil {
		return nil, true, err
	}
	control, err := s.host.AgentEngines().ExternalControl(opts, state)
	return control, true, err
}

func bindingKey(b Binding) string {
	return strings.TrimSpace(b.ProjectID) + "\x00" + strings.TrimSpace(b.SessionID)
}

func runtimeOptions(b Binding, taskID string) agentrun.Options {
	return agentrun.Options{
		AgentKind: b.agentKind, ProjectID: b.ProjectID, StateRoot: b.stateRoot,
		TaskID: strings.TrimSpace(taskID), SessionID: b.SessionID, Workspace: b.Workspace, Mode: RuntimeMode,
	}
}

func canonicalWorkspaceKey(path string) string {
	if path = strings.TrimSpace(path); path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if canonical, err := filepath.EvalSymlinks(path); err == nil {
		path = canonical
	}
	return filepath.Clean(path)
}

func refreshRuntimeConfig(project *projectRuntime) (config.Config, error) {
	if project == nil {
		return config.Config{}, appagentruntime.ErrNoWorkspace
	}
	return appsettings.RefreshProject(project.cfg, project.workspace, project.stateRoot)
}

func getOrCreateConversation(project *projectRuntime, binding Binding) (*session.Session, bool, error) {
	runtimeCfg, err := refreshRuntimeConfig(project)
	if err != nil {
		return nil, false, err
	}
	created := !project.store.Exists(binding.SessionID)
	sess, _, err := agentconversation.GetOrCreateSession(project.store, binding.SessionID, &runtimeCfg, binding.agentKind)
	return sess, created, err
}
