// Package canonicalstore routes Denova Agent Sessions to their owning product
// journals: SQLite sessions.db for writing/chat/image/automation and delegated
// children, and Story JSONL for game branches.
package canonicalstore

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	agentrun "denova/internal/agents/run"
	productsession "denova/internal/agents/session"
	"denova/internal/interactive"
	"denova/internal/project"

	"github.com/alfredxw/denova/agent"
	agentsession "github.com/alfredxw/denova/agent/session"
)

type Store struct {
	dataDir  string
	registry *project.Registry

	mu     sync.Mutex
	opened map[string]agentsession.Key
}

func New(dataDir string, registry *project.Registry) (*Store, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" || registry == nil {
		return nil, fmt.Errorf("canonical Agent Session Store requires data directory and Project Registry")
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	return &Store{dataDir: filepath.Clean(abs), registry: registry, opened: make(map[string]agentsession.Key)}, nil
}

func (store *Store) Open(ctx context.Context, key agentsession.Key) (agentsession.Log, error) {
	key, err := agentsession.NormalizeKey(key)
	if err != nil {
		return nil, err
	}
	log, err := store.openResolved(ctx, key, true, false)
	if err != nil {
		return nil, err
	}
	canonical, _ := agentsession.CanonicalKey(key)
	store.mu.Lock()
	store.opened[canonical] = cloneKey(key)
	store.mu.Unlock()
	return log, nil
}

// OpenReader opens a read-only view of a root or delegated child journal.
func (store *Store) OpenReader(ctx context.Context, key agentsession.Key) (agentsession.Log, error) {
	return store.openResolved(ctx, key, false, true)
}

func (store *Store) openResolved(ctx context.Context, key agentsession.Key, requireAvailable, readOnly bool) (agentsession.Log, error) {
	root, child, err := rootSessionKey(key)
	if err != nil {
		return nil, err
	}
	binding, layout, err := store.resolve(root, requireAvailable)
	if err != nil {
		return nil, err
	}
	return store.openLog(ctx, key, binding, layout, child, readOnly)
}

func (store *Store) openLog(ctx context.Context, key agentsession.Key, binding agentrun.RuntimeBinding, layout project.Layout, child, readOnly bool) (agentsession.Log, error) {
	if child {
		if readOnly {
			return productsession.OpenStoreChildAgentReader(ctx, layout.SessionsDir(), key)
		}
		return productsession.OpenStoreChildAgentLog(ctx, layout.SessionsDir(), key)
	}
	if binding.AgentKind == agentrun.AgentKindInteractiveStory {
		if readOnly {
			return interactive.OpenAgentReader(ctx, layout.ContentRoot, store.dataDir, binding.StoryID, key)
		}
		return interactive.OpenAgentLog(ctx, layout.ContentRoot, store.dataDir, binding.StoryID, key)
	}
	if readOnly {
		return productsession.OpenStoreAgentReader(ctx, layout.SessionsDir(), binding.SessionID, key)
	}
	return productsession.OpenStoreAgentLog(ctx, layout.SessionsDir(), store.dataDir, binding.SessionID, binding.AgentKind, key)
}

func (store *Store) List(ctx context.Context, selector agentsession.Selector) ([]agentsession.Key, error) {
	if err := selector.Validate(); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	result := make(map[string]agentsession.Key)
	store.mu.Lock()
	for canonical, key := range store.opened {
		if selector.Matches(key) {
			result[canonical] = cloneKey(key)
		}
	}
	store.mu.Unlock()
	if err := store.discover(ctx, selector, result); err != nil {
		return nil, err
	}
	keys := make([]agentsession.Key, 0, len(result))
	for _, key := range result {
		keys = append(keys, cloneKey(key))
	}
	slices.SortFunc(keys, func(a, b agentsession.Key) int {
		ka, _ := agentsession.CanonicalKey(a)
		kb, _ := agentsession.CanonicalKey(b)
		return strings.Compare(ka, kb)
	})
	return keys, nil
}

func (store *Store) Delete(ctx context.Context, key agentsession.Key) error {
	key, err := agentsession.NormalizeKey(key)
	if err != nil {
		return err
	}
	root, child, err := rootSessionKey(key)
	if err != nil {
		return err
	}
	binding, layout, err := store.resolve(root, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, project.ErrNotFound) {
			return nil
		}
		return err
	}
	if child {
		err = productsession.DeleteStoreAgentKey(ctx, layout.SessionsDir(), key)
	} else {
		log, openErr := store.openLog(ctx, key, binding, layout, false, false)
		if errors.Is(openErr, os.ErrNotExist) {
			return nil
		}
		if openErr != nil {
			return openErr
		}
		defer log.Close()
		deletable, ok := log.(interface{ Delete(context.Context) error })
		if !ok {
			return fmt.Errorf("canonical Agent Session log cannot append a deletion tombstone")
		}
		err = deletable.Delete(ctx)
	}
	if err == nil {
		canonical, _ := agentsession.CanonicalKey(key)
		store.mu.Lock()
		delete(store.opened, canonical)
		store.mu.Unlock()
	}
	return err
}

func (store *Store) resolve(key agentsession.Key, requireAvailable bool) (agentrun.RuntimeBinding, project.Layout, error) {
	binding, err := agentrun.RuntimeBindingFromAgentSessionKey(key)
	if err != nil {
		return agentrun.RuntimeBinding{}, project.Layout{}, err
	}
	if requireAvailable {
		_, layout, err := store.registry.Resolve(binding.ProjectID, true)
		return binding, layout, err
	}
	record, err := store.registry.Get(binding.ProjectID)
	if err != nil {
		return agentrun.RuntimeBinding{}, project.Layout{}, err
	}
	layout, err := store.registry.Layout(record)
	return binding, layout, err
}

type discoveryScope struct {
	agentrun.SessionStorageScope
	childrenOnly bool
}

func (store *Store) discover(ctx context.Context, selector agentsession.Selector, result map[string]agentsession.Key) error {
	scope, err := discoveryScopeForSelector(selector)
	if err != nil {
		return err
	}
	var records []project.Record
	scoped := scope != nil && scope.ProjectID != ""
	if scoped {
		record, getErr := store.registry.Get(scope.ProjectID)
		if errors.Is(getErr, project.ErrNotFound) {
			return nil
		}
		if getErr != nil {
			return getErr
		}
		records = []project.Record{record}
	} else if records, err = store.registry.List(true); err != nil {
		return err
	}
	for _, record := range records {
		if err := ctx.Err(); err != nil {
			return err
		}
		layout, layoutErr := store.registry.Layout(record)
		if layoutErr != nil {
			if scoped {
				return layoutErr
			}
			continue
		}
		if err := store.discoverLayout(ctx, layout, selector, result, scope); err != nil {
			return err
		}
	}
	return nil
}

func discoveryScopeForSelector(selector agentsession.Selector) (*discoveryScope, error) {
	if _, hasParent := selector.Attributes[agent.ParentSessionAttribute]; hasParent {
		parent, err := agent.ParentSessionKey(agentsession.Key{Attributes: selector.Attributes})
		if err != nil {
			return nil, err
		}
		root, _, err := rootSessionKey(parent)
		if err != nil {
			return nil, err
		}
		binding, err := agentrun.RuntimeBindingFromAgentSessionKey(root)
		if err != nil {
			return nil, err
		}
		journal := agentrun.SessionJournalProduct
		if binding.StoryID != "" {
			journal = agentrun.SessionJournalStory
		}
		return &discoveryScope{
			SessionStorageScope: agentrun.SessionStorageScope{
				ProjectID: binding.ProjectID, SessionID: binding.SessionID, StoryID: binding.StoryID, Journal: journal,
			},
			childrenOnly: true,
		}, nil
	}
	if scope, ok := agentrun.StorageScopeFromSessionSelector(selector); ok {
		return &discoveryScope{SessionStorageScope: scope, childrenOnly: strings.HasPrefix(selector.Namespace, "task.")}, nil
	}
	if strings.HasPrefix(selector.Namespace, "task.") {
		return &discoveryScope{childrenOnly: true}, nil
	}
	return nil, nil
}

func (store *Store) discoverLayout(ctx context.Context, layout project.Layout, selector agentsession.Selector, result map[string]agentsession.Key, scope *discoveryScope) error {
	if scope == nil || scope.childrenOnly {
		if err := discoverSessionKeys(ctx, layout.SessionsDir(), "", true, selector, result); err != nil {
			return err
		}
		if scope != nil {
			return nil
		}
	}
	journalScope, sessionID, storyID := agentrun.SessionJournalAny, "", ""
	if scope != nil {
		journalScope, sessionID, storyID = scope.Journal, scope.SessionID, scope.StoryID
	}
	switch journalScope {
	case agentrun.SessionJournalAny:
		if err := discoverSessionKeys(ctx, layout.SessionsDir(), sessionID, false, selector, result); err != nil {
			return err
		}
		return discoverStoryKeys(layout.ContentRoot, store.dataDir, storyID, selector, result)
	case agentrun.SessionJournalProduct:
		return discoverSessionKeys(ctx, layout.SessionsDir(), sessionID, false, selector, result)
	case agentrun.SessionJournalStory:
		return discoverStoryKeys(layout.ContentRoot, store.dataDir, storyID, selector, result)
	default:
		return fmt.Errorf("unsupported Agent Session journal scope %d", journalScope)
	}
}

func discoverSessionKeys(ctx context.Context, sessionsDir, sessionID string, childOnly bool, selector agentsession.Selector, result map[string]agentsession.Key) error {
	keys, err := productsession.ListStoreAgentKeys(ctx, sessionsDir, sessionID, childOnly)
	if err != nil {
		return err
	}
	rememberKeys(keys, selector, result)
	return nil
}

func discoverStoryKeys(contentRoot, dataDir, storyID string, selector agentsession.Selector, result map[string]agentsession.Key) error {
	paths, err := filepath.Glob(filepath.Join(contentRoot, "interactive", "story", "story-*.jsonl"))
	if err != nil {
		return err
	}
	for _, path := range paths {
		name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "story-"), ".jsonl")
		if name == "" || (storyID != "" && name != storyID) {
			continue
		}
		keys, err := interactive.AgentSessionKeys(contentRoot, dataDir, name)
		if err != nil {
			return err
		}
		rememberKeys(keys, selector, result)
	}
	return nil
}

func rememberKeys(keys []agentsession.Key, selector agentsession.Selector, result map[string]agentsession.Key) {
	for _, key := range keys {
		if selector.Matches(key) {
			if canonical, err := agentsession.CanonicalKey(key); err == nil {
				result[canonical] = cloneKey(key)
			}
		}
	}
}

func rootSessionKey(key agentsession.Key) (agentsession.Key, bool, error) {
	root, child := key, false
	for depth := 0; strings.HasPrefix(root.Namespace, "task."); depth++ {
		if depth >= agentsession.MaxAttributes {
			return agentsession.Key{}, false, fmt.Errorf("delegated Agent Session ancestry exceeds limit")
		}
		parent, err := agent.ParentSessionKey(root)
		if err != nil {
			return agentsession.Key{}, false, err
		}
		root, child = parent, true
	}
	return root, child, nil
}

func cloneKey(key agentsession.Key) agentsession.Key {
	key.Attributes = maps.Clone(key.Attributes)
	return key
}

var _ agentsession.Store = (*Store)(nil)
