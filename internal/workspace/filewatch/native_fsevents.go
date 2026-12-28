//go:build darwin && cgo

package filewatch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/fsnotify/fsevents"
	"github.com/fsnotify/fsnotify"
)

const fseventsBufferSize = 4096

type fseventsWatcher struct {
	root, realRoot string
	stream         *fsevents.EventStream
	events         chan fsnotify.Event
	errors         chan error
	done           chan struct{}
	closeOnce      sync.Once
	wg             sync.WaitGroup
}

func newNativeWatcher(root string) (nativeWatcher, error) {
	root = filepath.Clean(root)
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace path for FSEvents: %w", err)
	}
	stream := &fsevents.EventStream{
		Events: make(chan []fsevents.Event, fseventsBufferSize),
		Paths:  []string{realRoot},
		Flags:  fsevents.FileEvents | fsevents.NoDefer | fsevents.WatchRoot,
	}
	if err := stream.Start(); err != nil {
		return nil, fmt.Errorf("watch workspace with FSEvents: %w", err)
	}
	w := &fseventsWatcher{
		root: root, realRoot: realRoot, stream: stream,
		events: make(chan fsnotify.Event, fseventsBufferSize),
		errors: make(chan error, 1), done: make(chan struct{}),
	}
	w.wg.Add(1)
	go w.runSafely()
	return w, nil
}

func (w *fseventsWatcher) Events() <-chan fsnotify.Event { return w.events }
func (w *fseventsWatcher) Errors() <-chan error          { return w.errors }

// FSEvents watches the root recursively, so per-directory Add/Remove are no-ops.
func (w *fseventsWatcher) Add(string) error    { return nil }
func (w *fseventsWatcher) Remove(string) error { return nil }

func (w *fseventsWatcher) Close() error {
	w.closeOnce.Do(func() {
		w.stream.Stop()
		close(w.done)
		w.wg.Wait()
	})
	return nil
}

func (w *fseventsWatcher) runSafely() {
	defer w.wg.Done()
	defer close(w.events)
	defer close(w.errors)
	defer func() {
		if recovered := recover(); recovered != nil {
			select {
			case w.errors <- fmt.Errorf("FSEvents watcher panic recovered: %v", recovered):
			default:
			}
		}
	}()
	const resyncFlags = fsevents.MustScanSubDirs | fsevents.UserDropped | fsevents.KernelDropped | fsevents.EventIDsWrapped | fsevents.RootChanged
	for {
		select {
		case <-w.done:
			return
		case batch, ok := <-w.stream.Events:
			if !ok {
				return
			}
			for _, ev := range batch {
				if ev.Flags&resyncFlags != 0 {
					select {
					case w.errors <- errors.New("FSEvents history is incomplete; workspace resync required"):
					default:
					}
					continue
				}
				logical := w.logicalPath(ev.Path)
				if rel, err := filepath.Rel(w.root, logical); err == nil {
					if rel = normalizeRelativePath(rel); rel == "" || isIgnoredPath(rel) {
						continue
					}
				}
				op := fsnotifyOperation(ev)
				if op == 0 {
					continue
				}
				select {
				case w.events <- fsnotify.Event{Name: logical, Op: op}:
				case <-w.done:
					return
				}
			}
		}
	}
}

func (w *fseventsWatcher) logicalPath(p string) string {
	p = filepath.Clean(p)
	rel, err := filepath.Rel(w.realRoot, p)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return p
	}
	if rel == "." {
		return w.root
	}
	return filepath.Join(w.root, rel)
}

func fsnotifyOperation(ev fsevents.Event) fsnotify.Op {
	var op fsnotify.Op
	if ev.Flags&fsevents.ItemCreated != 0 {
		op |= fsnotify.Create
	}
	if ev.Flags&fsevents.ItemModified != 0 {
		op |= fsnotify.Write
	}
	if ev.Flags&(fsevents.ItemRemoved|fsevents.ItemRenamed) != 0 {
		// FSEvents coalesces unlink+recreate/atomic-replace flags onto one path.
		// Verify disk presence before emitting Remove/Rename so live files stay live.
		if _, err := os.Lstat(ev.Path); err == nil {
			op |= fsnotify.Create
		} else {
			if ev.Flags&fsevents.ItemRemoved != 0 {
				op |= fsnotify.Remove
			}
			if ev.Flags&fsevents.ItemRenamed != 0 {
				op |= fsnotify.Rename
			}
		}
	}
	return op
}
