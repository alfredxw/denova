package async

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

// PanicError converts a recovered goroutine or extension panic into an error.
type PanicError struct {
	Value any
	Stack []byte
}

func (err *PanicError) Error() string { return fmt.Sprintf("panic recovered: %v", err.Value) }

func RecoveredPanic(value any) *PanicError {
	return &PanicError{Value: value, Stack: append([]byte(nil), debug.Stack()...)}
}

func SafeGo(run func(), onPanic func(error)) {
	go func() {
		defer func() {
			if value := recover(); value != nil {
				func() {
					defer func() { _ = recover() }()
					onPanic(RecoveredPanic(value))
				}()
			}
		}()
		run()
	}()
}

type admissionContextKey struct{}

// ContextWithAdmission binds the task-tree fence to model and tool work.
func ContextWithAdmission(ctx context.Context, admit func(context.Context) error) context.Context {
	return context.WithValue(ctx, admissionContextKey{}, admit)
}

// AdmitWork checks the lifecycle fence before a provider or tool attempt.
func AdmitWork(ctx context.Context) error {
	if admit, _ := ctx.Value(admissionContextKey{}).(func(context.Context) error); admit != nil {
		return admit(ctx)
	}
	return nil
}

func WaitContext(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type idleActivityContextKey struct{}

type idleActivityState struct {
	touch    func()
	duration time.Duration
}

// StartIdleTimeout creates a resettable no-output deadline and joins its single
// recovered watcher when stop is called.
func StartIdleTimeout(parent context.Context, duration time.Duration) (context.Context, func(), func()) {
	ctx, cancel := context.WithCancelCause(parent)
	activity := make(chan struct{}, 1)
	done := make(chan struct{})
	var doneOnce, stopOnce sync.Once
	finish := func() { doneOnce.Do(func() { close(done) }) }
	touch := func() {
		select {
		case activity <- struct{}{}:
		default:
		}
	}
	ctx = context.WithValue(ctx, idleActivityContextKey{}, idleActivityState{touch: touch, duration: duration})
	SafeGo(func() {
		defer finish()
		timer := time.NewTimer(duration)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-activity:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(duration)
			case <-timer.C:
				cancel(agentschema.ErrIdleTimeout)
				return
			}
		}
	}, func(err error) {
		cancel(err)
		finish()
	})
	stop := func() {
		stopOnce.Do(func() {
			cancel(context.Canceled)
			<-done
		})
	}
	return ctx, touch, stop
}

func IdleActivityFromContext(ctx context.Context) func() {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(idleActivityContextKey{}).(idleActivityState)
	return state.touch
}

// IdleTimeoutFromContext returns the active Run-level idle timeout bound to ctx,
// or zero when unlimited.
func IdleTimeoutFromContext(ctx context.Context) time.Duration {
	if ctx == nil {
		return 0
	}
	state, _ := ctx.Value(idleActivityContextKey{}).(idleActivityState)
	return state.duration
}

func TouchIdleActivity(ctx context.Context) {
	if activity := IdleActivityFromContext(ctx); activity != nil {
		activity()
	}
}

const (
	asyncCallActive uint32 = iota
	asyncCallAbandoned
	asyncCallCompleted
)

type asyncCallResult[T any] struct {
	value T
	err   error
}

// AwaitContextCall isolates extension points that may ignore cancellation.
// Cancellation stops the Agent from waiting; the abandoned call retains
// ownership of any late result and cleans it up before its goroutine exits.
func AwaitContextCall[T any](ctx context.Context, call func() (T, error), onCancel func(), discard func(T)) (T, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	var state atomic.Uint32
	result := make(chan asyncCallResult[T], 1)
	discardValue := func(value T) {
		if discard != nil {
			defer func() { _ = recover() }()
			discard(value)
		}
	}
	publish := func(received asyncCallResult[T]) {
		if state.CompareAndSwap(asyncCallActive, asyncCallCompleted) {
			result <- received
			return
		}
		discardValue(received.value)
	}
	SafeGo(func() {
		value, err := call()
		publish(asyncCallResult[T]{value: value, err: err})
	}, func(err error) {
		publish(asyncCallResult[T]{err: err})
	})
	notifyCancel := func() {
		if onCancel != nil {
			SafeGo(onCancel, func(error) {})
		}
	}
	select {
	case received := <-result:
		if err := ctx.Err(); err != nil {
			notifyCancel()
			discardValue(received.value)
			return zero, err
		}
		return received.value, received.err
	case <-ctx.Done():
		notifyCancel()
		if state.CompareAndSwap(asyncCallActive, asyncCallAbandoned) {
			return zero, ctx.Err()
		}
		received := <-result
		discardValue(received.value)
		return zero, ctx.Err()
	}
}
