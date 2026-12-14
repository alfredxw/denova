package automationapp

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// automationTriggerCoordinator debounces content-trigger checks per Project.
// Concurrent saves coalesce into at most one follow-up pass.
type automationTriggerCoordinator struct {
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	closed  bool
	wg      sync.WaitGroup
	entries map[string]*automationTriggerRequest
}

type automationTriggerRequest struct {
	service   *Service
	snapshot  *automationWorkspaceSnapshot
	operation Operation
	source    string
	dirty     bool
}

func newAutomationTriggerCoordinator() *automationTriggerCoordinator {
	ctx, cancel := context.WithCancel(context.Background())
	return &automationTriggerCoordinator{
		ctx:     ctx,
		cancel:  cancel,
		entries: make(map[string]*automationTriggerRequest),
	}
}

func (c *automationTriggerCoordinator) Enqueue(service *Service, snapshot *automationWorkspaceSnapshot, source string, _ []string) bool {
	if c == nil || service == nil || service.host == nil || snapshot == nil {
		return false
	}
	projectID := strings.TrimSpace(snapshot.projectID)
	if projectID == "" {
		return false
	}
	operation, err := service.host.AcquireProjectOperation(c.ctx, projectID)
	if err != nil {
		return false
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		operation.Release()
		return false
	}
	req := c.entries[projectID]
	if req == nil {
		req = &automationTriggerRequest{
			service:   service,
			snapshot:  snapshot,
			operation: operation,
			source:    strings.TrimSpace(source),
			dirty:     true,
		}
		c.entries[projectID] = req
		c.wg.Add(1)
		go c.run(projectID, req)
	} else {
		req.service = service
		req.snapshot = snapshot
		req.source = strings.TrimSpace(source)
		req.dirty = true
		operation.Release()
	}
	c.mu.Unlock()
	return true
}

func (c *automationTriggerCoordinator) run(projectID string, req *automationTriggerRequest) {
	defer c.wg.Done()
	defer req.operation.Release()
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.ErrorContext(context.Background(), "[automation-trigger] coordinator panic recovered", "project_id", projectID, "err", recovered)
		}
		c.mu.Lock()
		if c.entries[projectID] == req {
			delete(c.entries, projectID)
		}
		c.mu.Unlock()
	}()

	for {
		c.mu.Lock()
		if c.closed || !req.dirty {
			if c.entries[projectID] == req {
				delete(c.entries, projectID)
			}
			c.mu.Unlock()
			return
		}
		req.dirty = false
		service := req.service
		snapshot := req.snapshot
		source := req.source
		c.mu.Unlock()

		service.processContentTriggers(req.operation.Context(), snapshot, time.Now().UTC(), source)
	}
}

func (c *automationTriggerCoordinator) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	cancel := c.cancel
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	c.wg.Wait()
}
