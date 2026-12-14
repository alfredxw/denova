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

const coalesceWindow = 50 * time.Millisecond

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

func newChangeCoalescer() *changeCoalescer {
	return &changeCoalescer{changes: make(map[string]Change)}
}

func (c *changeCoalescer) add(change Change) {
	rel := normalizeRelativePath(change.Path)
	if rel == "" {
		return
	}
	change.Path = rel
	prev, exists := c.changes[rel]
	if !exists {
		c.changes[rel] = change
		c.order = append(c.order, rel)
		return
	}
	nextType, keep := mergeChangeTypes(prev.Type, change.Type)
	if !keep {
		delete(c.changes, rel)
		return
	}
	prev.Type = nextType
	c.changes[rel] = prev
}

func (c *changeCoalescer) take() []Change {
	if len(c.changes) == 0 {
		c.order = c.order[:0]
		return nil
	}
	result := make([]Change, 0, len(c.changes))
	emitted := make(map[string]struct{}, len(c.changes))
	for _, p := range c.order {
		change, ok := c.changes[p]
		if !ok {
			continue
		}
		if _, dup := emitted[p]; dup || (change.Type == ChangeDeleted && c.hasDeletedParent(p)) {
			continue
		}
		result = append(result, change)
		emitted[p] = struct{}{}
	}
	c.changes = make(map[string]Change)
	c.order = c.order[:0]
	return result
}

func (c *changeCoalescer) hasDeletedParent(p string) bool {
	for i := strings.LastIndexByte(p, '/'); i >= 0; i = strings.LastIndexByte(p, '/') {
		p = p[:i]
		if ch, ok := c.changes[p]; ok && ch.Type == ChangeDeleted {
			return true
		}
	}
	return false
}

func mergeChangeTypes(prev, next ChangeType) (ChangeType, bool) {
	switch prev {
	case ChangeAdded:
		if next == ChangeDeleted {
			return "", false
		}
		return ChangeAdded, true
	case ChangeUpdated:
		if next == ChangeDeleted {
			return ChangeDeleted, true
		}
		return ChangeUpdated, true
	case ChangeDeleted:
		if next == ChangeDeleted {
			return ChangeDeleted, true
		}
		return ChangeUpdated, true
	default:
		return next, true
	}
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
	events    chan batch
	done      chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
}

func newWorkspaceWatcher(root string) (*workspaceWatcher, error) {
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
	w := &workspaceWatcher{root: filepath.Clean(root), native: native, known: make(map[string]bool), events: make(chan batch, 8), done: make(chan struct{})}
	if _, err := w.watchDirectoryTree(w.root, false); err != nil {
		_ = native.Close()
		return nil, err
	}
	w.wg.Add(1)
	go w.runSafely()
	return w, nil
}

func (w *workspaceWatcher) Events() <-chan batch { return w.events }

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

func (w *workspaceWatcher) runSafely() {
	defer w.wg.Done()
	defer close(w.events)
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("[filewatch] watcher panic recovered", "workspace", w.root, "error", recovered)
		}
	}()
	pending := newChangeCoalescer()
	pendingResync := false
	var timer *time.Timer
	var timerC <-chan time.Time
	var ready *batch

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
		var output chan batch
		var outputValue batch
		if ready != nil {
			output, outputValue = w.events, *ready
		}
		select {
		case <-w.done:
			if timer != nil {
				timer.Stop()
			}
			return
		case output <- outputValue:
			ready = nil
		case raw, ok := <-w.native.Events():
			if !ok {
				w.deliverFinalResync()
				return
			}
			for _, change := range w.normalizeEvent(raw, queueResync) {
				pending.add(change)
				schedule()
			}
		case err, ok := <-w.native.Errors():
			if !ok {
				w.deliverFinalResync()
				return
			}
			queueResync(err)
		case <-timerC:
			timer, timerC = nil, nil
			next := batch{changes: pending.take(), resync: pendingResync}
			pendingResync = false
			if len(next.changes) == 0 && !next.resync {
				continue
			}
			if ready == nil {
				ready = &next
			} else {
				merged := newChangeCoalescer()
				for _, c := range ready.changes {
					merged.add(c)
				}
				for _, c := range next.changes {
					merged.add(c)
				}
				ready.changes, ready.resync = merged.take(), ready.resync || next.resync
			}
		}
	}
}

func (w *workspaceWatcher) deliverFinalResync() {
	select {
	case w.events <- batch{resync: true}:
	case <-w.done:
	}
}

func (w *workspaceWatcher) normalizeEvent(event fsnotify.Event, resync func(error)) []Change {
	rel, ok := w.relativeVisiblePath(event.Name)
	if !ok {
		return nil
	}
	if event.Op&(fsnotify.Remove|fsnotify.Rename) != 0 && event.Op&(fsnotify.Create|fsnotify.Write) == 0 {
		w.removeDirectoryWatches(rel)
		w.removeKnown(rel)
		return []Change{{Path: rel, Type: ChangeDeleted}}
	}
	if event.Op&fsnotify.Create != 0 {
		wasDir, existed := w.known[rel]
		changeType := ChangeAdded
		if existed {
			changeType = ChangeUpdated
		}
		info, err := os.Lstat(event.Name)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				resync(fmt.Errorf("stat created path %q: %w", rel, err))
			}
			return []Change{{Path: rel, Type: changeType}}
		}
		isDir := info.IsDir()
		w.known[rel] = isDir
		changes := []Change{{Path: rel, Type: changeType}}
		if isDir {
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
	if event.Op&fsnotify.Write != 0 {
		if isDir, exists := w.known[rel]; exists && isDir {
			return nil
		}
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
		if p != root && ignoredDirectoryEntry(entry) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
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
	if err == nil {
		for p, wasDir := range previous {
			if isDir, ok := w.known[p]; wasDir && (!ok || !isDir) {
				w.removeDirectoryWatch(p)
			}
		}
		return nil
	}
	for p, isDir := range previous {
		if _, ok := w.known[p]; !ok {
			w.known[p] = isDir
		}
	}
	return err
}

func (w *workspaceWatcher) relativeVisiblePath(p string) (string, bool) {
	rel, err := filepath.Rel(w.root, p)
	if err != nil {
		return "", false
	}
	if rel = normalizeRelativePath(rel); rel == "" || isIgnoredPath(rel) {
		return "", false
	}
	return rel, true
}

func (w *workspaceWatcher) removeKnown(p string) {
	delete(w.known, p)
	for k := range w.known {
		if strings.HasPrefix(k, p+"/") {
			delete(w.known, k)
		}
	}
}

func (w *workspaceWatcher) removeDirectoryWatches(p string) {
	for k, isDir := range w.known {
		if isDir && (k == p || strings.HasPrefix(k, p+"/")) {
			w.removeDirectoryWatch(k)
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

func hasHiddenSegment(p string) bool {
	for seg := range strings.SplitSeq(filepath.ToSlash(p), "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

func ignoredDirectoryEntry(entry fs.DirEntry) bool {
	if entry == nil || !entry.IsDir() {
		return false
	}
	_, ignored := ignoredDirectoryNames[entry.Name()]
	return ignored || strings.HasPrefix(entry.Name(), ".")
}

func isIgnoredPath(p string) bool {
	for seg := range strings.SplitSeq(filepath.ToSlash(p), "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
		if _, ignored := ignoredDirectoryNames[seg]; ignored {
			return true
		}
	}
	return false
}
