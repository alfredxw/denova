package concurrency

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestKeyedLock(t *testing.T) {
	lock := NewKeyedLock(nil)
	var wg sync.WaitGroup
	var mu sync.Mutex
	held, failed := false, false
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer lock.Lock("same")()
			mu.Lock()
			if held {
				failed = true
			}
			held = true
			mu.Unlock()
			mu.Lock()
			held = false
			mu.Unlock()
		}()
	}
	wg.Wait()
	if failed {
		t.Fatal("keyedlock allowed concurrent holders on same key")
	}

	unlockA := lock.Lock("a")
	done := make(chan struct{})
	go func() { lock.Lock("b")(); close(done) }()
	<-done
	unlockA()
	lock.Lock("a")()

	aliased := NewKeyedLock(func(k string) string {
		if k == "alias" {
			return "canonical"
		}
		return k
	})
	defer aliased.Lock("canonical")()
	started, blocked := make(chan struct{}), make(chan struct{})
	go func() { close(started); aliased.Lock("alias")(); close(blocked) }()
	<-started
	select {
	case <-blocked:
		t.Fatal("key func should collapse alias onto canonical lock")
	default:
	}
}

func TestScopeCloseFencesAndWaitsForLeases(t *testing.T) {
	root := NewRoot("app")
	ws, err := root.Child("workspace")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := ws.Acquire()
	if err != nil {
		t.Fatal(err)
	}
	ws.BeginClose()
	if _, err := ws.Acquire(); !errors.Is(err, ErrClosing) {
		t.Fatalf("Acquire after fence = %v, want ErrClosing", err)
	}
	select {
	case <-ws.done:
		t.Fatal("scope closed before lease release")
	default:
	}
	lease.Release()
	if err := ws.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Acquire(); !errors.Is(err, ErrClosed) {
		t.Fatalf("Acquire after close = %v, want ErrClosed", err)
	}

	root2 := NewRoot("app")
	ws2, err := root2.Child("workspace")
	if err != nil {
		t.Fatal(err)
	}
	lease2, err := ws2.Acquire()
	if err != nil {
		t.Fatal(err)
	}
	root2.BeginClose()
	if _, err := root2.Child("late"); !errors.Is(err, ErrClosing) {
		t.Fatalf("Child after fence = %v, want ErrClosing", err)
	}
	select {
	case <-root2.done:
		t.Fatal("root closed before child lease release")
	default:
	}
	lease2.Release()
	if err := root2.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}
