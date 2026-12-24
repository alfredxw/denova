// Package lifecycle owns Session and Run handles, task-tree admission, queues,
// journal transactions, and event publication. Engine checkpoints remain opaque
// here; candidate state becomes visible only after the journal accepts it.
package lifecycle

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	agentengine "github.com/alfredxw/denova/agent/engine"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

var publicIDFallback atomic.Uint64

// RunIDRequest is the application-owned context available when Agent admits a new Run.
type RunIDRequest struct{ Session agentsession.Key }

// RunIDGenerator lets an embedding application define its Run identity policy.
type RunIDGenerator func(RunIDRequest) (string, error)

func newPublicID(prefix string) string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		return prefix + "-" + hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UTC().UnixNano(), publicIDFallback.Add(1))
}

type Option func(*agentOptions) error

type agentOptions struct {
	store     agentsession.Store
	runIDs    RunIDGenerator
	cacheKeys agentschema.CacheKeyGenerator
}

func WithSessionStore(store agentsession.Store, constructionErrors ...error) Option {
	return func(opts *agentOptions) error {
		if err := errors.Join(constructionErrors...); err != nil {
			return fmt.Errorf("construct Agent Session Store: %w", err)
		}
		if store == nil {
			return errors.New("Agent Session Store is nil")
		}
		opts.store = store
		return nil
	}
}

func WithRunIDGenerator(generate RunIDGenerator) Option {
	return func(opts *agentOptions) error {
		if generate == nil {
			return errors.New("Agent Run ID generator is nil")
		}
		opts.runIDs = generate
		return nil
	}
}

func WithCacheKeyGenerator(generate agentschema.CacheKeyGenerator) Option {
	return func(opts *agentOptions) error {
		if generate == nil {
			return errors.New("Agent Cache Key generator is nil")
		}
		opts.cacheKeys = generate
		return nil
	}
}

type sessionOpening struct {
	key  agentsession.Key
	done chan struct{}
}

// Agent owns Session handles and serializes task-tree admission. Journals own
// accepted inputs and execution facts; handles and waiters are process-local.
type Agent struct {
	ctx         context.Context
	cancel      context.CancelFunc
	source      agentengine.Source
	store       agentsession.Store
	runIDs      RunIDGenerator
	cacheKeys   agentschema.CacheKeyGenerator
	mu          sync.RWMutex
	sessions    map[string]*Session
	opening     map[string]sessionOpening
	closed      bool
	admissionMu sync.Mutex
}

func New(lifecycle context.Context, source agentengine.Source, options ...Option) (*Agent, error) {
	if source == nil {
		return nil, errors.New("Agent Definition Source is required")
	}
	if lifecycle == nil {
		lifecycle = context.Background()
	}
	if def, ok := source.(agentengine.Definition); ok {
		initDef, err := agentengine.InitializeDefinition(lifecycle, def)
		if err != nil {
			return nil, err
		}
		source = initDef
	} else if ptr, ok := source.(*agentengine.Definition); ok {
		if ptr == nil {
			return nil, errors.New("Agent Definition Source is required")
		}
		initDef, err := agentengine.InitializeDefinition(lifecycle, *ptr)
		if err != nil {
			return nil, err
		}
		source = initDef
	}
	cfg := agentOptions{store: agentsession.Memory()}
	for i, opt := range options {
		if opt != nil {
			if err := opt(&cfg); err != nil {
				return nil, fmt.Errorf("Agent option %d: %w", i, err)
			}
		}
	}
	ctx, cancel := context.WithCancel(lifecycle)
	return &Agent{
		ctx: ctx, cancel: cancel, source: source, store: cfg.store,
		runIDs: cfg.runIDs, cacheKeys: cfg.cacheKeys, sessions: make(map[string]*Session),
	}, nil
}

func (a *Agent) checkOpen() error {
	if a == nil {
		return agentschema.ErrAgentClosed
	}
	a.mu.RLock()
	closed := a.closed
	a.mu.RUnlock()
	if closed {
		return agentschema.ErrAgentClosed
	}
	return nil
}

func (a *Agent) lookupLive(key agentsession.Key) (*Session, string, error) {
	canonical, err := agentsession.CanonicalKey(key)
	if err != nil {
		return nil, "", err
	}
	if a == nil {
		return nil, "", agentschema.ErrAgentClosed
	}
	a.mu.RLock()
	live, closed := a.sessions[canonical], a.closed
	a.mu.RUnlock()
	if closed {
		return nil, "", agentschema.ErrAgentClosed
	}
	return live, canonical, nil
}

func (a *Agent) nextRunID(key agentsession.Key) (string, error) {
	if a.runIDs != nil {
		return a.runIDs(RunIDRequest{Session: key})
	}
	return newPublicID("run"), nil
}

func (a *Agent) Run(ctx context.Context, input agentschema.Input) (*Run, error) {
	s, err := a.Session(ctx, agentsession.Key{Namespace: "temporary", ID: newPublicID("session")})
	if err != nil {
		return nil, err
	}
	run, err := s.start(ctx, input, runOwnsTemporarySession)
	if err != nil {
		_ = s.Delete(context.Background())
		return nil, err
	}
	return run, nil
}

func (a *Agent) Session(ctx context.Context, key agentsession.Key) (*Session, error) {
	if a == nil {
		return nil, agentschema.ErrAgentClosed
	}
	key, err := agentsession.NormalizeKey(key)
	if err != nil {
		return nil, err
	}
	canonical, err := agentsession.CanonicalKey(key)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			return nil, agentschema.ErrAgentClosed
		}
		if existing := a.sessions[canonical]; existing != nil {
			a.mu.Unlock()
			return existing, nil
		}
		if pending, found := a.opening[canonical]; found {
			a.mu.Unlock()
			select {
			case <-pending.done:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if a.opening == nil {
			a.opening = make(map[string]sessionOpening)
		}
		done := make(chan struct{})
		a.opening[canonical] = sessionOpening{key: key, done: done}
		a.mu.Unlock()

		openCtx, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(a.ctx, cancel)
		s, err := a.openSession(openCtx, key)
		stop()
		cancel()

		a.mu.Lock()
		closed := a.closed
		if err == nil && !closed {
			a.sessions[canonical] = s
		}
		a.mu.Unlock()
		if err == nil && closed {
			err = errors.Join(agentschema.ErrAgentClosed, s.closeWriterWithReason(writerClosedBeforeActivation))
			s = nil
		}
		a.mu.Lock()
		delete(a.opening, canonical)
		close(done)
		a.mu.Unlock()
		return s, err
	}
}

type sessionAccess uint8

const (
	sessionWriter sessionAccess = iota
	sessionInspection
)

func (a *Agent) openSession(ctx context.Context, key agentsession.Key) (*Session, error) {
	log, err := a.store.Open(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("open Agent Session transcript: %w", err)
	}
	return a.loadSession(ctx, key, log, sessionWriter)
}

func (a *Agent) loadSession(ctx context.Context, key agentsession.Key, log agentsession.Log, access sessionAccess) (*Session, error) {
	eng, err := agentengine.New(agentengine.Config{Source: a.source, Session: key, CacheKeys: a.cacheKeys})
	if err != nil {
		_ = log.Close()
		return nil, err
	}
	s := &Session{
		agent: a, key: key, engine: eng, log: log,
		capabilities: make(map[string]json.RawMessage), durableCapabilities: make(map[string]json.RawMessage),
		runs: make(map[string]*Run), inputs: make(map[string]*acceptedInput),
		controlReceipts: make(map[string]persistedControlReceipt), observers: make(map[uint64]*sessionObserver),
		taskCompletions: newTaskCompletionMailbox(),
	}
	if canonical, ok := log.(agentsession.CanonicalMessageLog); ok {
		s.canonicalMessages = canonical.CanonicalMessages()
	}
	if err := s.replay(ctx, access); err != nil {
		_ = log.Close()
		return nil, err
	}
	self, _ := agentsession.CanonicalKey(key)
	for _, child := range s.recovery.Children.Pending {
		parent, pErr := ParentSessionKey(child.Key)
		if canonical, _ := agentsession.CanonicalKey(parent); pErr != nil || canonical != self {
			_ = log.Close()
			return nil, fmt.Errorf("child task checkpoint parent identity mismatch")
		}
	}
	if s.revision == 0 {
		s.recovery.Children = childTasks{Initialized: true, Pending: make(map[string]ChildTask)}
	}
	return s, nil
}

// InspectSession reads live state or replays an existing journal without
// registering an execution handle, taking a writer lease, or resuming work.
func (a *Agent) InspectSession(ctx context.Context, key agentsession.Key) (agentevent.SessionSnapshot, error) {
	live, _, err := a.lookupLive(key)
	if err != nil {
		return agentevent.SessionSnapshot{}, err
	}
	if live != nil {
		live.mu.RLock()
		snap := live.snapshotLocked()
		live.mu.RUnlock()
		return snap, nil
	}
	reader, ok := a.store.(agentsession.ReaderStore)
	if !ok {
		return agentevent.SessionSnapshot{}, agentschema.ErrCapabilityUnsupported
	}
	log, err := reader.OpenReader(ctx, key)
	if err != nil {
		return agentevent.SessionSnapshot{}, err
	}
	defer log.Close()
	s, err := a.loadSession(ctx, key, log, sessionInspection)
	if err != nil {
		return agentevent.SessionSnapshot{}, err
	}
	defer func() {
		for _, run := range s.runs {
			run.cancel()
		}
	}()
	return s.snapshotLocked(), nil
}

func (a *Agent) ListSessions(ctx context.Context, selector agentsession.Selector) ([]agentsession.Key, error) {
	if err := a.checkOpen(); err != nil {
		return nil, err
	}
	return a.store.List(ctx, selector)
}

// CountActiveSessions reports matching in-process Runs without opening durable terminal Sessions.
func (a *Agent) CountActiveSessions(ctx context.Context, selector agentsession.Selector) (int, error) {
	if err := a.checkOpen(); err != nil {
		return 0, err
	}
	if err := selector.Validate(); err != nil {
		return 0, err
	}
	if ctx != nil && ctx.Err() != nil {
		return 0, ctx.Err()
	}
	a.mu.RLock()
	if a.closed {
		a.mu.RUnlock()
		return 0, agentschema.ErrAgentClosed
	}
	sessions := make([]*Session, 0, len(a.sessions))
	for _, s := range a.sessions {
		if selector.Matches(s.key) {
			sessions = append(sessions, s)
		}
	}
	a.mu.RUnlock()
	count := 0
	for _, s := range sessions {
		active, found, err := s.Active(ctx)
		if errors.Is(err, agentschema.ErrSessionClosed) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if found && active != nil && !active.isSuspended() {
			count++
		}
	}
	return count, nil
}

func (a *Agent) CloseSessions(ctx context.Context, selector agentsession.Selector) error {
	if err := selector.Validate(); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		a.mu.RLock()
		var waiting <-chan struct{}
		for _, p := range a.opening {
			if sessionSelectorMatchesTree(selector, p.key) {
				waiting = p.done
				break
			}
		}
		a.mu.RUnlock()
		if waiting == nil {
			break
		}
		select {
		case <-waiting:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	a.mu.RLock()
	var open []*Session
	for _, s := range a.sessions {
		if sessionSelectorMatchesTree(selector, s.key) {
			open = append(open, s)
		}
	}
	a.mu.RUnlock()
	var res error
	for _, s := range open {
		res = errors.Join(res, s.Close(ctx))
	}
	return res
}

func (a *Agent) Close(ctx context.Context) error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	sessions := make([]*Session, 0, len(a.sessions))
	for _, s := range a.sessions {
		sessions = append(sessions, s)
	}
	opening := make([]chan struct{}, 0, len(a.opening))
	for _, p := range a.opening {
		opening = append(opening, p.done)
	}
	a.mu.Unlock()
	a.cancel()
	for _, done := range opening {
		<-done
	}
	var res error
	for _, s := range sessions {
		res = errors.Join(res, s.Close(ctx))
	}
	return res
}

// SessionExists checks one exact identity without replay or catalog discovery.
func (a *Agent) SessionExists(ctx context.Context, key agentsession.Key) (bool, error) {
	live, canonical, err := a.lookupLive(key)
	if err != nil {
		return false, err
	}
	if live != nil {
		return true, nil
	}
	if reader, ok := a.store.(agentsession.ReaderStore); ok {
		log, err := reader.OpenReader(ctx, key)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return true, log.Close()
	}
	keys, err := a.ListSessions(ctx, agentsession.Selector{Namespace: key.Namespace, ID: key.ID, Attributes: key.Attributes})
	if err != nil {
		return false, err
	}
	for _, candidate := range keys {
		id, err := agentsession.CanonicalKey(candidate)
		if err != nil {
			return false, err
		}
		if id == canonical {
			return true, nil
		}
	}
	return false, nil
}

// DeleteSessions closes matching in-process handles, then removes their transcript logs.
func (a *Agent) DeleteSessions(ctx context.Context, selector agentsession.Selector) error {
	if a == nil || a.store == nil {
		return agentschema.ErrAgentClosed
	}
	if err := selector.Validate(); err != nil {
		return err
	}
	if selector.All {
		return errors.New("delete Agent Sessions requires a constrained selector")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	keys, err := a.store.List(ctx, selector)
	if err != nil {
		return err
	}
	byCanonical, queue := make(map[string]agentsession.Key, len(keys)), make([]string, 0, len(keys))
	remember := func(k agentsession.Key) error {
		canonical, err := agentsession.CanonicalKey(k)
		if err != nil {
			return err
		}
		if _, exists := byCanonical[canonical]; !exists {
			byCanonical[canonical], queue = k, append(queue, canonical)
		}
		return nil
	}
	for _, k := range keys {
		if err := remember(k); err != nil {
			return err
		}
	}
	a.mu.RLock()
	for _, s := range a.sessions {
		if sessionSelectorMatchesTree(selector, s.key) {
			if err := remember(s.key); err != nil {
				a.mu.RUnlock()
				return err
			}
		}
	}
	a.mu.RUnlock()
	for i := 0; i < len(queue); i++ {
		attrs, err := ChildSessionAttributes(byCanonical[queue[i]])
		if err != nil {
			return err
		}
		children, err := a.store.List(ctx, agentsession.Selector{Attributes: attrs})
		if err != nil {
			return err
		}
		for _, child := range children {
			if err := remember(child); err != nil {
				return err
			}
		}
	}
	ordered := make([]string, 0, len(byCanonical))
	for canonical := range byCanonical {
		ordered = append(ordered, canonical)
	}
	sort.Slice(ordered, func(i, j int) bool { return sessionTreeDepth(byCanonical[ordered[i]]) > sessionTreeDepth(byCanonical[ordered[j]]) })
	var res error
	for _, canonical := range ordered {
		a.mu.RLock()
		open := a.sessions[canonical]
		a.mu.RUnlock()
		if open != nil {
			res = errors.Join(res, open.Close(ctx))
		}
		res = errors.Join(res, a.store.Delete(ctx, byCanonical[canonical]))
	}
	return res
}

func sessionSelectorMatchesTree(selector agentsession.Selector, key agentsession.Key) bool {
	for depth := 0; depth <= agentsession.MaxAttributes; depth++ {
		if selector.Matches(key) {
			return true
		}
		var err error
		if key, err = ParentSessionKey(key); err != nil {
			return false
		}
	}
	return false
}

func sessionTreeDepth(key agentsession.Key) int {
	for depth := 0; depth <= agentsession.MaxAttributes; depth++ {
		var err error
		if key, err = ParentSessionKey(key); err != nil {
			return depth
		}
	}
	return agentsession.MaxAttributes + 1
}

func (s *Session) Delete(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if s.agent == nil {
		return agentschema.ErrSessionClosed
	}
	key := s.Key()
	if err := s.Close(ctx); err != nil {
		return err
	}
	return s.agent.store.Delete(ctx, key)
}
