// Package stream provides cancellable provider-neutral stream readers and pipes.
package stream

import (
	"errors"
	"fmt"
	"io"
	"sync"

	agentasync "github.com/alfredxw/denova/agent/internal/async"
)

type PanicError = agentasync.PanicError

var (
	ErrNoValue         = errors.New("no value")
	ErrRecvAfterClosed = errors.New("recv after stream closed")
)

type streamItem[T any] struct {
	value T
	err   error
}

type pipeState[T any] struct {
	mu           sync.Mutex
	changed      *sync.Cond
	items        []streamItem[T]
	head         int
	count        int
	capacity     int
	writerClosed bool
	readerClosed bool
}

func (s *pipeState[T]) send(value T, err error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.capacity > 0 && s.count >= s.capacity && !s.readerClosed && !s.writerClosed {
		s.changed.Wait()
	}
	if s.readerClosed || s.writerClosed {
		return true
	}
	if s.capacity > 0 {
		if len(s.items) == 0 {
			s.items = make([]streamItem[T], s.capacity)
		}
		tail := (s.head + s.count) % len(s.items)
		s.items[tail] = streamItem[T]{value: value, err: err}
		s.count++
	} else {
		s.items = append(s.items, streamItem[T]{value: value, err: err})
		s.count++
	}
	s.changed.Broadcast()
	return false
}

func (s *pipeState[T]) recv() (T, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.count == 0 && !s.writerClosed && !s.readerClosed {
		s.changed.Wait()
	}
	var zero T
	if s.readerClosed {
		return zero, ErrRecvAfterClosed
	}
	if s.count == 0 {
		return zero, io.EOF
	}
	var item streamItem[T]
	if s.capacity > 0 {
		item = s.items[s.head]
		s.items[s.head] = streamItem[T]{}
		s.head = (s.head + 1) % len(s.items)
		s.count--
	} else {
		item = s.items[s.head]
		s.items[s.head] = streamItem[T]{}
		s.head++
		s.count--
		if s.count == 0 {
			s.items = s.items[:0]
			s.head = 0
		} else if s.head > len(s.items)/2 && s.head >= 64 {
			copy(s.items, s.items[s.head:])
			clear(s.items[s.count:])
			s.items = s.items[:s.count]
			s.head = 0
		}
	}
	s.changed.Broadcast()
	return item.value, item.err
}

func (s *pipeState[T]) close(reader bool) {
	s.mu.Lock()
	if reader {
		s.readerClosed, s.items, s.head, s.count = true, nil, 0, 0
	} else {
		s.writerClosed = true
	}
	s.changed.Broadcast()
	s.mu.Unlock()
}

type StreamWriter[T any] struct {
	state *pipeState[T]
	once  sync.Once
}

func (w *StreamWriter[T]) Send(value T, err error) bool {
	return w == nil || w.state == nil || w.state.send(value, err)
}

func (w *StreamWriter[T]) Close() {
	if w != nil && w.state != nil {
		w.once.Do(func() { w.state.close(false) })
	}
}

type StreamReader[T any] struct {
	recvFn  func() (T, error)
	closeFn func()
	mu      sync.Mutex
	closed  bool
}

func (r *StreamReader[T]) Recv() (T, error) {
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		var zero T
		return zero, ErrRecvAfterClosed
	}
	return r.recvFn()
}

func (r *StreamReader[T]) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	r.mu.Unlock()
	if r.closeFn != nil {
		r.closeFn()
	}
}

func Pipe[T any](capacity int) (*StreamReader[T], *StreamWriter[T]) {
	if capacity == 0 {
		capacity = 1
	}
	s := &pipeState[T]{capacity: capacity}
	s.changed = sync.NewCond(&s.mu)
	return &StreamReader[T]{recvFn: s.recv, closeFn: func() { s.close(true) }}, &StreamWriter[T]{state: s}
}

func StreamReaderFromArray[T any](values []T) *StreamReader[T] {
	snap := append([]T(nil), values...)
	var mu sync.Mutex
	idx := 0
	return &StreamReader[T]{recvFn: func() (T, error) {
		mu.Lock()
		defer mu.Unlock()
		if idx >= len(snap) {
			var zero T
			return zero, io.EOF
		}
		v := snap[idx]
		idx++
		return v, nil
	}}
}

type convertOptions struct {
	errWrapper func(error) error
	onEOF      func() (any, error)
}

type ConvertOption func(*convertOptions)

func WithErrWrapper(wrapper func(error) error) ConvertOption {
	return func(o *convertOptions) { o.errWrapper = wrapper }
}

func WithOnEOF(callback func() (any, error)) ConvertOption {
	return func(o *convertOptions) { o.onEOF = callback }
}

func StreamReaderWithConvert[T, D any](source *StreamReader[T], convert func(T) (D, error), opts ...ConvertOption) *StreamReader[D] {
	options := &convertOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(options)
		}
	}
	var mu sync.Mutex
	eofHandled := false
	return &StreamReader[D]{closeFn: source.Close, recvFn: func() (D, error) {
		for {
			value, err := source.Recv()
			if err != nil {
				var zero D
				if errors.Is(err, io.EOF) {
					mu.Lock()
					cb := options.onEOF
					if cb == nil || eofHandled {
						mu.Unlock()
						return zero, io.EOF
					}
					eofHandled = true
					mu.Unlock()
					finalVal, finalErr := cb()
					if errors.Is(finalErr, io.EOF) {
						return zero, io.EOF
					}
					if finalVal == nil {
						return zero, finalErr
					}
					converted, ok := finalVal.(D)
					if !ok {
						return zero, fmt.Errorf("stream onEOF returned %T, want destination type", finalVal)
					}
					return converted, finalErr
				}
				if options.errWrapper != nil {
					if err = options.errWrapper(err); err == nil {
						continue
					}
				}
				return zero, err
			}
			converted, err := convert(value)
			if errors.Is(err, ErrNoValue) {
				continue
			}
			return converted, err
		}
	}}
}
