package queue

import (
	"context"
	"sync"
)

// Queue is a bounded worker pool. Enqueue never blocks the caller: when the
// buffer is full the job is dropped and the drop callback fires. During
// shutdown, jobs still buffered are abandoned (ADR 001 accepts that).
type Queue[T any] struct {
	ch      chan T
	handle  func(context.Context, T)
	onDrop  func()
	workers int
	wg      sync.WaitGroup
}

// New creates a queue with a bounded buffer and a fixed worker count.
func New[T any](size, workers int, handle func(context.Context, T), onDrop func()) *Queue[T] {
	if size <= 0 {
		size = 1
	}
	if workers <= 0 {
		workers = 1
	}
	return &Queue[T]{
		ch:      make(chan T, size),
		handle:  handle,
		onDrop:  onDrop,
		workers: workers,
	}
}

// Start launches the workers. They exit when ctx is cancelled.
func (q *Queue[T]) Start(ctx context.Context) {
	for range q.workers {
		q.wg.Add(1)
		go func() {
			defer q.wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case item := <-q.ch:
					q.handle(ctx, item)
				}
			}
		}()
	}
}

// Enqueue adds a job without blocking. It returns false if the queue is full
// or the context is already done.
func (q *Queue[T]) Enqueue(ctx context.Context, item T) bool {
	select {
	case <-ctx.Done():
		return false
	default:
	}
	select {
	case q.ch <- item:
		return true
	default:
		if q.onDrop != nil {
			q.onDrop()
		}
		return false
	}
}

// Len returns the number of buffered jobs.
func (q *Queue[T]) Len() int {
	return len(q.ch)
}

// Wait blocks until all workers have stopped. Call it after cancelling ctx.
func (q *Queue[T]) Wait() {
	q.wg.Wait()
}
