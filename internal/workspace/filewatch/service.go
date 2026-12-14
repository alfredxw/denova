package filewatch

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
)

const eventSource = "watcher"

// ChangeType is the normalized filesystem operation exposed to callers.
type ChangeType string

const (
	ChangeAdded   ChangeType = "added"
	ChangeUpdated ChangeType = "updated"
	ChangeDeleted ChangeType = "deleted"
)

type Change struct {
	Path string     `json:"path"`
	Type ChangeType `json:"type"`
}

// Event is an ephemeral synchronization hint; callers re-read canonical state.
type Event struct {
	ProjectID string   `json:"project_id"`
	Workspace string   `json:"workspace"`
	Source    string   `json:"source"`
	Changes   []Change `json:"changes,omitempty"`
	Paths     []string `json:"paths,omitempty"`
	Resync    bool     `json:"resync,omitempty"`
}

type batch struct {
	changes []Change
	resync  bool
}

// Service owns one on-demand recursive watcher per stable Project identity.
type Service struct {
	mu       sync.Mutex
	sequence uint64
	projects map[string]*projectWatch
	observer func(Event)
	closed   bool
}

type projectWatch struct {
	projectID   string
	workspace   string
	generation  uint64
	watcher     *workspaceWatcher
	forwarding  bool
	subscribers map[chan Event]struct{}
}

func NewService() *Service { return &Service{projects: make(map[string]*projectWatch)} }

func (s *Service) SetObserver(observer func(Event)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.observer = observer
	s.mu.Unlock()
}

func (s *Service) Subscribe(projectID, workspace string) (<-chan Event, func(), error) {
	ch := make(chan Event, 8)
	if s == nil {
		close(ch)
		return ch, func() {}, nil
	}
	projectID, workspace = strings.TrimSpace(projectID), strings.TrimSpace(workspace)
	if projectID == "" {
		close(ch)
		return ch, func() {}, fmt.Errorf("project ID is required")
	}
	canonical, err := filepath.Abs(workspace)
	if err != nil {
		close(ch)
		return ch, func() {}, err
	}
	canonical = filepath.Clean(canonical)

	var watcherToClose *workspaceWatcher
	s.mu.Lock()
	if s.closed {
		close(ch)
		s.mu.Unlock()
		return ch, func() {}, nil
	}
	entry := s.projects[projectID]
	if entry != nil && entry.workspace != canonical {
		watcherToClose = entry.watcher
		closeSubscribers(entry)
		delete(s.projects, projectID)
		entry = nil
	}
	if entry == nil {
		s.sequence++
		entry = &projectWatch{projectID: projectID, workspace: canonical, generation: s.sequence, subscribers: make(map[chan Event]struct{})}
		s.projects[projectID] = entry
	}
	var watchErr error
	if entry.watcher == nil {
		entry.watcher, watchErr = newWorkspaceWatcher(canonical)
	}
	entry.subscribers[ch] = struct{}{}
	resync := projectResyncEvent(entry)
	ch <- resync
	watcher, generation := entry.watcher, entry.generation
	shouldForward := watcher != nil && !entry.forwarding
	if shouldForward {
		entry.forwarding = true
	}
	s.mu.Unlock()
	s.observe(resync)

	if watcherToClose != nil {
		if closeErr := watcherToClose.Close(); closeErr != nil {
			slog.Error("[filewatch] close relinked Project watcher failed", "project_id", projectID, "workspace", canonical, "error", closeErr)
		}
	}
	if shouldForward {
		go s.forwardSafely(projectID, generation, canonical, watcher)
	}
	var once sync.Once
	release := func() { once.Do(func() { s.release(projectID, generation, ch) }) }
	if watchErr != nil {
		return ch, release, fmt.Errorf("watch Project %s directory %q: %w", projectID, canonical, watchErr)
	}
	return ch, release, nil
}

func (s *Service) CloseProject(projectID string) {
	if s == nil {
		return
	}
	projectID = strings.TrimSpace(projectID)
	s.mu.Lock()
	entry := s.projects[projectID]
	delete(s.projects, projectID)
	closeSubscribers(entry)
	s.mu.Unlock()
	closeProjectWatcher(entry)
}

func (s *Service) release(projectID string, generation uint64, ch chan Event) {
	s.mu.Lock()
	entry := s.projects[projectID]
	if entry == nil || entry.generation != generation {
		s.mu.Unlock()
		return
	}
	if _, ok := entry.subscribers[ch]; ok {
		delete(entry.subscribers, ch)
		close(ch)
	}
	if len(entry.subscribers) > 0 {
		s.mu.Unlock()
		return
	}
	delete(s.projects, projectID)
	s.mu.Unlock()
	closeProjectWatcher(entry)
}

func (s *Service) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	entries := make([]*projectWatch, 0, len(s.projects))
	for id, entry := range s.projects {
		closeSubscribers(entry)
		entries = append(entries, entry)
		delete(s.projects, id)
	}
	s.mu.Unlock()
	for _, entry := range entries {
		closeProjectWatcher(entry)
	}
}

func closeSubscribers(entry *projectWatch) {
	if entry == nil {
		return
	}
	for ch := range entry.subscribers {
		close(ch)
		delete(entry.subscribers, ch)
	}
}

func closeProjectWatcher(entry *projectWatch) {
	if entry == nil || entry.watcher == nil {
		return
	}
	if err := entry.watcher.Close(); err != nil {
		slog.Error("[filewatch] close Project watcher failed", "project_id", entry.projectID, "workspace", entry.workspace, "error", err)
	}
}

func (s *Service) forwardSafely(projectID string, generation uint64, workspace string, watcher *workspaceWatcher) {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("[filewatch] Project event forwarding panic recovered", "project_id", projectID, "workspace", workspace, "error", recovered)
			s.publish(projectID, generation, Event{ProjectID: projectID, Workspace: workspace, Source: eventSource, Resync: true})
		}
	}()
	for next := range watcher.Events() {
		paths := make([]string, len(next.changes))
		for i, change := range next.changes {
			paths[i] = change.Path
		}
		s.publish(projectID, generation, Event{ProjectID: projectID, Workspace: workspace, Source: eventSource, Changes: next.changes, Paths: paths, Resync: next.resync})
	}
	s.publish(projectID, generation, Event{ProjectID: projectID, Workspace: workspace, Source: eventSource, Resync: true})
}

func (s *Service) publish(projectID string, generation uint64, event Event) {
	s.mu.Lock()
	entry := s.projects[projectID]
	if s.closed || entry == nil || entry.generation != generation {
		s.mu.Unlock()
		return
	}
	broadcastProjectEvent(entry, event)
	s.mu.Unlock()
	s.observe(event)
}

func (s *Service) observe(event Event) {
	s.mu.Lock()
	observer := s.observer
	s.mu.Unlock()
	if observer == nil {
		return
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("[filewatch] projection observer panic recovered", "project_id", event.ProjectID, "workspace", event.Workspace, "error", recovered)
		}
	}()
	observer(event)
}

func broadcastProjectEvent(entry *projectWatch, event Event) {
	for sub := range entry.subscribers {
		select {
		case sub <- event:
		default:
			for len(sub) > 0 {
				select {
				case <-sub:
				default:
					goto sendResync
				}
			}
		sendResync:
			select {
			case sub <- projectResyncEvent(entry):
			default:
			}
		}
	}
}

func projectResyncEvent(entry *projectWatch) Event {
	return Event{ProjectID: entry.projectID, Workspace: entry.workspace, Source: eventSource, Resync: true}
}
