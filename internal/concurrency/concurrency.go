// Package concurrency provides reference-counted keyed locks and hierarchical
// admission scopes for long-lived application work.
package concurrency

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
)

// KeyFunc canonicalizes a key before locking (e.g. symlinked paths).
type KeyFunc func(string) string

// KeyedLock is a reference-counted, key-addressable mutex.
type KeyedLock struct {
	mu      sync.Mutex
	entries map[string]*lockEntry
	keyFunc KeyFunc
}

type lockEntry struct {
	mu   sync.RWMutex
	refs int
}

func NewKeyedLock(keyFunc KeyFunc) *KeyedLock {
	if keyFunc == nil {
		keyFunc = func(key string) string { return key }
	}
	return &KeyedLock{entries: make(map[string]*lockEntry), keyFunc: keyFunc}
}

func (l *KeyedLock) acquire(key string) (string, *lockEntry) {
	key = l.keyFunc(key)
	l.mu.Lock()
	e := l.entries[key]
	if e == nil {
		e = &lockEntry{}
		l.entries[key] = e
	}
	e.refs++
	l.mu.Unlock()
	return key, e
}

func (l *KeyedLock) release(key string, e *lockEntry) {
	l.mu.Lock()
	if e.refs--; e.refs == 0 {
		delete(l.entries, key)
	}
	l.mu.Unlock()
}

func (l *KeyedLock) Lock(key string) func() {
	key, e := l.acquire(key)
	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		l.release(key, e)
	}
}

func (l *KeyedLock) RLock(key string) func() {
	key, e := l.acquire(key)
	e.mu.RLock()
	return func() {
		e.mu.RUnlock()
		l.release(key, e)
	}
}

var (
	ErrClosing = errors.New("lifecycle scope is closing")
	ErrClosed  = errors.New("lifecycle scope is closed")
)

type scopeState uint8

const (
	scopeOpen scopeState = iota
	scopeClosing
	scopeClosed
)

// Scope is a hierarchical admission and cancellation boundary.
type Scope struct {
	name     string
	parent   *Scope
	ctx      context.Context
	cancel   context.CancelFunc
	mu       sync.Mutex
	state    scopeState
	leases   int
	children map[*Scope]struct{}
	done     chan struct{}
	closeOne sync.Once
}

// Lease represents one operation admitted before the scope was fenced.
type Lease struct {
	scope  *Scope
	once   sync.Once
	cancel context.CancelFunc
	stop   func() bool
}

func newScope(name string, parent *Scope, parentCtx context.Context) *Scope {
	ctx, cancel := context.WithCancel(parentCtx)
	return &Scope{name: name, parent: parent, ctx: ctx, cancel: cancel, children: make(map[*Scope]struct{}), done: make(chan struct{})}
}

func NewRoot(name string) *Scope { return newScope(name, nil, context.Background()) }

func (s *Scope) Child(name string) (*Scope, error) {
	if s == nil {
		return nil, ErrClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.admissionErrorLocked(); err != nil {
		return nil, err
	}
	child := newScope(name, s, s.ctx)
	s.children[child] = struct{}{}
	return child, nil
}

func (s *Scope) Acquire() (*Lease, error) {
	if s == nil {
		return nil, ErrClosed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.admissionErrorLocked(); err != nil {
		return nil, err
	}
	s.leases++
	return &Lease{scope: s}, nil
}

func (s *Scope) AcquireContext(parent context.Context) (context.Context, *Lease, error) {
	if parent == nil {
		parent = context.Background()
	}
	lease, err := s.Acquire()
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	lease.cancel, lease.stop = cancel, context.AfterFunc(s.Context(), cancel)
	return ctx, lease, nil
}

func (s *Scope) Context() context.Context {
	if s == nil {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return ctx
	}
	return s.ctx
}

func (s *Scope) Name() string {
	if s == nil {
		return ""
	}
	return s.name
}

func (s *Scope) ActiveLeases() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.leases
}

func (l *Lease) Release() {
	if l == nil || l.scope == nil {
		return
	}
	l.once.Do(func() {
		if l.stop != nil {
			l.stop()
		}
		if l.cancel != nil {
			l.cancel()
		}
		s := l.scope
		s.mu.Lock()
		if s.leases > 0 {
			s.leases--
		}
		s.tryFinishLocked()
		s.mu.Unlock()
	})
}

func (s *Scope) BeginClose() {
	if s == nil {
		return
	}
	s.closeOne.Do(func() {
		s.mu.Lock()
		s.state = scopeClosing
		s.cancel()
		children := slices.Collect(maps.Keys(s.children))
		s.tryFinishLocked()
		s.mu.Unlock()
		for _, child := range children {
			child.BeginClose()
		}
	})
}

func (s *Scope) Wait(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Scope) Close(ctx context.Context) error {
	s.BeginClose()
	return s.Wait(ctx)
}

func (s *Scope) admissionErrorLocked() error {
	switch s.state {
	case scopeClosing:
		return fmt.Errorf("%w: %s", ErrClosing, s.name)
	case scopeClosed:
		return fmt.Errorf("%w: %s", ErrClosed, s.name)
	default:
		return nil
	}
}

func (s *Scope) tryFinishLocked() {
	if s.state != scopeClosing || s.leases != 0 || len(s.children) != 0 {
		return
	}
	s.state = scopeClosed
	close(s.done)
	if parent := s.parent; parent != nil {
		parent.mu.Lock()
		delete(parent.children, s)
		parent.tryFinishLocked()
		parent.mu.Unlock()
	}
}
