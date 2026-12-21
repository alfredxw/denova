package app

import (
	"context"
	"testing"
	"time"

	agentrun "denova/internal/agents/run"
	apptask "denova/internal/app/task"
)

func TestAppCloseCancelsRootContextAndReturnsWithinTimeoutOnWedgedTask(t *testing.T) {
	a := newTestApp(t)
	rootDone := a.rootCtx.Done()

	// Register a task whose runner ignores Abort and never finishes on its own.
	release := make(chan struct{})
	defer close(release)
	wedged := apptask.New(func(context.Context, *apptask.Task, func(agentrun.Event)) {
		<-release
	})
	a.mu.Lock()
	if a.workspaceTasks == nil {
		a.workspaceTasks = map[*apptask.Task]registeredWorkspaceTask{}
	}
	a.workspaceTasks[wedged] = registeredWorkspaceTask{workspace: "test"}
	a.mu.Unlock()

	started := time.Now()
	a.closeWithTimeout(120 * time.Millisecond)
	elapsed := time.Since(started)

	select {
	case <-rootDone:
	default:
		t.Fatal("App.Close did not cancel rootCtx")
	}
	if elapsed > time.Second {
		t.Fatalf("App.Close ignored shutdown timeout and took %v", elapsed)
	}
}
