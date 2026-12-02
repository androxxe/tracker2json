package queue

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestQueueDeliversAllJobs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	var got []int
	q := New(16, 2, func(_ context.Context, v int) {
		mu.Lock()
		got = append(got, v)
		mu.Unlock()
	}, nil)
	q.Start(ctx)

	for i := range 10 {
		if !q.Enqueue(ctx, i) {
			t.Fatalf("enqueue %d failed", i)
		}
	}
	deadline := time.Now().Add(time.Second)
	for {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n == 10 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d jobs processed", n)
		}
		time.Sleep(time.Millisecond)
	}

	cancel()
	q.Wait()
}

func TestQueueDropsWhenFull(t *testing.T) {
	ctx := context.Background()
	dropped := 0
	block := make(chan struct{})
	q := New(1, 1, func(context.Context, int) { <-block }, func() { dropped++ })
	// Workers are intentionally not started: the first job fills the buffer.
	if !q.Enqueue(ctx, 1) {
		t.Fatal("first enqueue failed")
	}
	if q.Enqueue(ctx, 2) {
		t.Fatal("second enqueue should drop")
	}
	if dropped != 1 {
		t.Fatalf("dropped = %d", dropped)
	}
	close(block)
}

func TestQueueStopsWithContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	q := New(4, 1, func(context.Context, int) {}, nil)
	q.Start(ctx)
	cancel()

	done := make(chan struct{})
	go func() {
		q.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("workers did not stop")
	}
}

func TestQueueEnqueueAfterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	q := New(1, 1, func(context.Context, int) {}, nil)
	if q.Enqueue(ctx, 1) {
		t.Fatal("enqueue after cancel should fail")
	}
}
