package alert_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/store"
)

type flaky struct {
	failFirst int32
	calls     atomic.Int32
	mu        sync.Mutex
	got       []string
	block     chan struct{}
}

func (f *flaky) Name() string { return "flaky" }
func (f *flaky) Notify(ctx context.Context, n alert.Notification) error {
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if f.calls.Add(1) <= f.failFirst {
		return errors.New("503")
	}
	f.mu.Lock()
	f.got = append(f.got, n.Alert.ID)
	f.mu.Unlock()
	return nil
}

func note(id string) alert.Notification {
	return alert.Notification{Alert: store.Alert{ID: id, State: store.AlertFiring}}
}

// A notifier that fails transiently is retried with capped backoff.
func TestDispatcherRetries(t *testing.T) {
	f := &flaky{failFirst: 2}
	d := &alert.Dispatcher{Notifiers: []alert.Notifier{f}, BaseBackoff: time.Millisecond, MaxBackoff: 5 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.Start(ctx)
	d.Enqueue(note("a"))
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.mu.Lock()
		n := len(f.got)
		f.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not delivered after retries (calls %d)", f.calls.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if s := d.Stats(); s.Retries != 2 || s.Sent != 1 || s.Dropped != 0 {
		t.Fatalf("stats %+v", s)
	}
}

// A dead notifier never blocks the caller or grows memory: its queue is
// bounded and overflow is dropped and counted.
func TestDispatcherBoundedQueue(t *testing.T) {
	f := &flaky{block: make(chan struct{})}
	defer close(f.block)
	d := &alert.Dispatcher{Notifiers: []alert.Notifier{f}, QueueSize: 3, Timeout: time.Hour}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.Start(ctx)
	start := time.Now()
	for i := range 20 {
		d.Enqueue(note(string(rune('a' + i))))
	}
	if time.Since(start) > time.Second {
		t.Fatal("Enqueue blocked on a stuck notifier")
	}
	// One in the worker plus three queued; the rest dropped.
	if s := d.Stats(); s.Dropped < 16 {
		t.Fatalf("dropped %d of 20 with a queue of 3", s.Dropped)
	}
}

// After MaxAttempts the notification is given up and counted as failed.
func TestDispatcherGivesUp(t *testing.T) {
	f := &flaky{failFirst: 100}
	d := &alert.Dispatcher{Notifiers: []alert.Notifier{f}, MaxAttempts: 3, BaseBackoff: time.Millisecond, MaxBackoff: time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.Start(ctx)
	d.Enqueue(note("a"))
	deadline := time.Now().Add(5 * time.Second)
	for d.Stats().Failed == 0 {
		if time.Now().After(deadline) {
			t.Fatal("never gave up")
		}
		time.Sleep(2 * time.Millisecond)
	}
	if c := f.calls.Load(); c != 3 {
		t.Fatalf("%d attempts, want 3", c)
	}
}
