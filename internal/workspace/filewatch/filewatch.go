package filewatch

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

const (
	eventSource    = "watcher"
	coalesceWindow = 50 * time.Millisecond
)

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

// Service owns one on-demand recursive watcher per stable Project identity.
type Service struct {
	mu       sync.Mutex
	sequence uint64
	projects map[string]*projectWatch
	observer func(Event)
	closed   bool
}

type projectWatch struct {
	projectID, workspace string
	generation           uint64
	watcher              *workspaceWatcher
	subscribers          map[chan Event]struct{}
}

func (e *projectWatch) resyncEvent() Event {
	return Event{ProjectID: e.projectID, Workspace: e.workspace, Source: eventSource, Resync: true}
}

func (e *projectWatch) closeSubscribers() {
	if e == nil {
		return
	}
	for ch := range e.subscribers {
		close(ch)
		delete(e.subscribers, ch)
	}
}

func (e *projectWatch) closeWatcher() {
	if e == nil || e.watcher == nil {
		return
	}
	if err := e.watcher.Close(); err != nil {
		slog.Error("[filewatch] close Project watcher failed", "project_id", e.projectID, "workspace", e.workspace, "error", err)
	}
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
	if projectID = strings.TrimSpace(projectID); projectID == "" {
		close(ch)
		return ch, func() {}, fmt.Errorf("project ID is required")
	}
	canonical, err := filepath.Abs(strings.TrimSpace(workspace))
	if err != nil {
		close(ch)
		return ch, func() {}, err
	}
	canonical = filepath.Clean(canonical)

	var replaced *projectWatch
	s.mu.Lock()
	if s.closed {
		close(ch)
		s.mu.Unlock()
		return ch, func() {}, nil
	}
	entry := s.projects[projectID]
	if entry != nil && entry.workspace != canonical {
		replaced, entry = entry, nil
		replaced.closeSubscribers()
		delete(s.projects, projectID)
	}
	if entry == nil {
		s.sequence++
		entry = &projectWatch{projectID: projectID, workspace: canonical, generation: s.sequence, subscribers: make(map[chan Event]struct{})}
		s.projects[projectID] = entry
	}
	generation := entry.generation
	var watchErr error
	startedWatcher := false
	if entry.watcher == nil {
		startedWatcher = true
		entry.watcher, watchErr = newWorkspaceWatcher(canonical, func(changes []Change, resync bool) {
			paths := make([]string, len(changes))
			for i, c := range changes {
				paths[i] = c.Path
			}
			s.publish(projectID, generation, Event{ProjectID: projectID, Workspace: canonical, Source: eventSource, Changes: changes, Paths: paths, Resync: resync})
		})
	}
	entry.subscribers[ch] = struct{}{}
	resync := entry.resyncEvent()
	ch <- resync
	s.mu.Unlock()
	// Only notify server observers when a watcher starts or relinks; attaching
	// an additional client tab must not wipe server caches or trigger rescans.
	if startedWatcher || replaced != nil {
		s.observe(resync)
	}
	replaced.closeWatcher()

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
	entry.closeSubscribers()
	s.mu.Unlock()
	entry.closeWatcher()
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
	entry.closeWatcher()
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
		entry.closeSubscribers()
		entries = append(entries, entry)
		delete(s.projects, id)
	}
	s.mu.Unlock()
	for _, entry := range entries {
		entry.closeWatcher()
	}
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
			for draining := true; draining; {
				select {
				case <-sub:
				default:
					draining = false
				}
			}
			select {
			case sub <- entry.resyncEvent():
			default:
			}
		}
	}
}

type nativeWatcher interface {
	Events() <-chan fsnotify.Event
	Errors() <-chan error
	Add(path string) error
	Remove(path string) error
	Close() error
}

type changeCoalescer struct {
	changes map[string]Change
	order   []string
}

func newChangeCoalescer() *changeCoalescer { return &changeCoalescer{changes: make(map[string]Change)} }

func (c *changeCoalescer) add(change Change) {
	rel := normalizeRelativePath(change.Path)
	if rel == "" {
		return
	}
	prev, exists := c.changes[rel]
	if !exists {
		c.changes[rel], c.order = Change{Path: rel, Type: change.Type}, append(c.order, rel)
		return
	}
	if nextType, keep := mergeChangeTypes(prev.Type, change.Type); !keep {
		delete(c.changes, rel)
	} else {
		c.changes[rel] = Change{Path: rel, Type: nextType}
	}
}

func (c *changeCoalescer) take() []Change {
	if len(c.changes) == 0 {
		c.order = c.order[:0]
		return nil
	}
	result, emitted := make([]Change, 0, len(c.changes)), make(map[string]struct{}, len(c.changes))
	for _, p := range c.order {
		ch, ok := c.changes[p]
		if !ok {
			continue
		}
		if _, dup := emitted[p]; dup || (ch.Type == ChangeDeleted && c.hasDeletedParent(p)) {
			continue
		}
		result, emitted[p] = append(result, ch), struct{}{}
	}
	clear(c.changes)
	c.order = c.order[:0]
	return result
}

func (c *changeCoalescer) hasDeletedParent(p string) bool {
	for i := strings.LastIndexByte(p, '/'); i >= 0; i = strings.LastIndexByte(p, '/') {
		if p = p[:i]; c.changes[p].Type == ChangeDeleted {
			return true
		}
	}
	return false
}

func mergeChangeTypes(prev, next ChangeType) (ChangeType, bool) {
	if prev == ChangeAdded && next == ChangeDeleted {
		return "", false
	}
	if next == ChangeDeleted {
		return ChangeDeleted, true
	}
	if prev == ChangeDeleted {
		return ChangeUpdated, true
	}
	return prev, true
}

func normalizeRelativePath(p string) string {
	p = strings.TrimPrefix(filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(p)))), "./")
	if p == "" || p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return ""
	}
	return p
}

type workspaceWatcher struct {
	root      string
	native    nativeWatcher
	known     map[string]bool
	onBatch   func([]Change, bool)
	done      chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
}

func newWorkspaceWatcher(root string, onBatch func([]Change, bool)) (*workspaceWatcher, error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("stat workspace watcher root: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("workspace watcher root is not a directory: %s", root)
	}
	native, err := newNativeWatcher(root)
	if err != nil {
		return nil, fmt.Errorf("create filesystem watcher: %w", err)
	}
	w := &workspaceWatcher{root: filepath.Clean(root), native: native, known: make(map[string]bool), onBatch: onBatch, done: make(chan struct{})}
	if _, err := w.watchDirectoryTree(w.root, false); err != nil {
		_ = native.Close()
		return nil, err
	}
	w.wg.Add(1)
	go w.runSafely()
	return w, nil
}

func (w *workspaceWatcher) Close() error {
	if w == nil {
		return nil
	}
	var closeErr error
	w.closeOnce.Do(func() {
		close(w.done)
		closeErr = w.native.Close()
		w.wg.Wait()
	})
	return closeErr
}

func (w *workspaceWatcher) emit(changes []Change, resync bool) {
	select {
	case <-w.done:
	default:
		if w.onBatch != nil {
			w.onBatch(changes, resync)
		}
	}
}

func (w *workspaceWatcher) runSafely() {
	defer w.wg.Done()
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
		if recovered := recover(); recovered != nil {
			slog.Error("[filewatch] watcher panic recovered", "workspace", w.root, "error", recovered)
			w.emit(nil, true)
		}
	}()
	pending, pendingResync := newChangeCoalescer(), false
	var timerC <-chan time.Time
	schedule := func() {
		if timer == nil {
			timer = time.NewTimer(coalesceWindow)
			timerC = timer.C
		}
	}
	queueResync := func(err error) {
		pendingResync = true
		if err != nil {
			if repairErr := w.reconcileDirectoryWatches(); repairErr != nil {
				slog.Warn("[filewatch] resync required; watcher repair incomplete", "workspace", w.root, "event_err", err, "repair_err", repairErr)
			} else {
				slog.Info("[filewatch] resync required; recursive watches repaired", "workspace", w.root, "err", err)
			}
		}
		schedule()
	}
	for {
		select {
		case <-w.done:
			return
		case raw, ok := <-w.native.Events():
			if !ok {
				w.emit(nil, true)
				return
			}
			for _, ch := range w.normalizeEvent(raw, queueResync) {
				pending.add(ch)
				schedule()
			}
		case err, ok := <-w.native.Errors():
			if !ok {
				w.emit(nil, true)
				return
			}
			queueResync(err)
		case <-timerC:
			timer, timerC = nil, nil
			changes, resync := pending.take(), pendingResync
			pendingResync = false
			if len(changes) > 0 || resync {
				w.emit(changes, resync)
			}
		}
	}
}

func (w *workspaceWatcher) normalizeEvent(event fsnotify.Event, resync func(error)) []Change {
	rel, ok := w.relativeVisiblePath(event.Name)
	if !ok {
		return nil
	}
	if event.Op&(fsnotify.Remove|fsnotify.Rename) != 0 && event.Op&(fsnotify.Create|fsnotify.Write) == 0 {
		w.removeSubtree(rel)
		return []Change{{Path: rel, Type: ChangeDeleted}}
	}
	if event.Op&fsnotify.Create != 0 {
		wasDir, existed := w.known[rel]
		ct := ChangeAdded
		if existed {
			ct = ChangeUpdated
		}
		info, err := os.Lstat(event.Name)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				resync(fmt.Errorf("stat created path %q: %w", rel, err))
			}
			return []Change{{Path: rel, Type: ct}}
		}
		w.known[rel] = info.IsDir()
		changes := []Change{{Path: rel, Type: ct}}
		if info.IsDir() {
			added, watchErr := w.watchDirectoryTree(event.Name, true)
			changes = append(changes, added...)
			if watchErr != nil {
				resync(watchErr)
			}
		} else if wasDir {
			resync(fmt.Errorf("watched directory replaced by file path=%q", rel))
		}
		return changes
	}
	if event.Op&fsnotify.Write != 0 && !w.known[rel] {
		return []Change{{Path: rel, Type: ChangeUpdated}}
	}
	return nil
}

func (w *workspaceWatcher) watchDirectoryTree(root string, emit bool) ([]Change, error) {
	var changes []Change
	err := filepath.WalkDir(root, func(p string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == w.root {
			if err := w.native.Add(p); err != nil {
				return fmt.Errorf("watch workspace root %q: %w", p, err)
			}
			return nil
		}
		if p != root && entry.IsDir() && isIgnoredName(entry.Name()) {
			return filepath.SkipDir
		}
		rel, ok := w.relativeVisiblePath(p)
		if !ok {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		_, existed := w.known[rel]
		w.known[rel] = entry.IsDir()
		if entry.IsDir() {
			if err := w.native.Add(p); err != nil {
				return fmt.Errorf("watch workspace directory %q: %w", rel, err)
			}
		}
		if emit && !existed {
			changes = append(changes, Change{Path: rel, Type: ChangeAdded})
		}
		return nil
	})
	if err != nil {
		return changes, fmt.Errorf("register recursive workspace watcher root=%q: %w", root, err)
	}
	return changes, nil
}

func (w *workspaceWatcher) reconcileDirectoryWatches() error {
	previous := w.known
	w.known = make(map[string]bool)
	_, err := w.watchDirectoryTree(w.root, false)
	for p, wasDir := range previous {
		if err == nil && wasDir && !w.known[p] {
			w.removeDirectoryWatch(p)
		} else if err != nil {
			if _, ok := w.known[p]; !ok {
				w.known[p] = wasDir
			}
		}
	}
	return err
}

func (w *workspaceWatcher) relativeVisiblePath(p string) (string, bool) {
	if rel, err := filepath.Rel(w.root, p); err == nil {
		if rel = normalizeRelativePath(rel); rel != "" && !isIgnoredPath(rel) {
			return rel, true
		}
	}
	return "", false
}

func (w *workspaceWatcher) removeSubtree(p string) {
	isDir, existed := w.known[p]
	if existed {
		if isDir {
			w.removeDirectoryWatch(p)
		}
		delete(w.known, p)
		if !isDir {
			return
		}
	}
	prefix := p + "/"
	for k, childIsDir := range w.known {
		if strings.HasPrefix(k, prefix) {
			if childIsDir {
				w.removeDirectoryWatch(k)
			}
			delete(w.known, k)
		}
	}
}

func (w *workspaceWatcher) removeDirectoryWatch(p string) {
	if err := w.native.Remove(filepath.Join(w.root, filepath.FromSlash(p))); err != nil && !errors.Is(err, fsnotify.ErrNonExistentWatch) {
		slog.Error("[filewatch] remove recursive directory watch failed", "workspace", w.root, "path", p, "error", err)
	}
}

var ignoredDirectoryNames = map[string]struct{}{
	".git": {}, ".next": {}, "build": {}, "coverage": {}, "dist": {}, "node_modules": {}, "target": {}, "vendor": {},
}

func isIgnoredName(name string) bool {
	_, ignored := ignoredDirectoryNames[name]
	return ignored || strings.HasPrefix(name, ".")
}

func isIgnoredPath(p string) bool {
	for seg := range strings.SplitSeq(filepath.ToSlash(p), "/") {
		if isIgnoredName(seg) {
			return true
		}
	}
	return false
}
