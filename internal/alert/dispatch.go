package alert

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"
)

// Dispatcher delivers notifications off the evaluation path: one bounded
// queue and worker per notifier (a dead webhook does not delay ntfy), and
// retries with capped exponential backoff. A full queue drops the new
// notification and counts it; nothing blocks the engine or grows without
// bound.
type Dispatcher struct {
	Notifiers []Notifier
	// QueueSize bounds each notifier's queue (default 256).
	QueueSize int
	// MaxAttempts per notification (default 5).
	MaxAttempts int
	// BaseBackoff doubles per retry up to MaxBackoff (defaults 1s, 1m).
	BaseBackoff, MaxBackoff time.Duration
	// Timeout bounds one attempt (default 10s).
	Timeout time.Duration
	Log     *slog.Logger

	queues                         []chan Notification
	sent, retries, failed, dropped atomic.Int64
}

// DispatchStats are cumulative counts.
type DispatchStats struct {
	Sent, Retries, Failed, Dropped int64
	Queued                         int
}

// Stats returns the counts so far.
func (d *Dispatcher) Stats() DispatchStats {
	s := DispatchStats{Sent: d.sent.Load(), Retries: d.retries.Load(), Failed: d.failed.Load(), Dropped: d.dropped.Load()}
	for _, q := range d.queues {
		s.Queued += len(q)
	}
	return s
}

// Start launches one worker per notifier; they stop when ctx ends
// (queued notifications are then abandoned).
func (d *Dispatcher) Start(ctx context.Context) {
	if d.QueueSize <= 0 {
		d.QueueSize = 256
	}
	if d.MaxAttempts <= 0 {
		d.MaxAttempts = 5
	}
	if d.BaseBackoff <= 0 {
		d.BaseBackoff = time.Second
	}
	if d.MaxBackoff <= 0 {
		d.MaxBackoff = time.Minute
	}
	if d.Timeout <= 0 {
		d.Timeout = 10 * time.Second
	}
	d.queues = make([]chan Notification, len(d.Notifiers))
	for i, nt := range d.Notifiers {
		q := make(chan Notification, d.QueueSize)
		d.queues[i] = q
		go d.work(ctx, nt, q)
	}
}

// Enqueue hands a notification to every notifier without blocking.
func (d *Dispatcher) Enqueue(n Notification) {
	for i, q := range d.queues {
		select {
		case q <- n:
		default:
			d.dropped.Add(1)
			if d.Log != nil {
				d.Log.Warn("alert notification dropped: queue full", "notifier", d.Notifiers[i].Name(), "alert", n.Alert.ID)
			}
		}
	}
}

func (d *Dispatcher) work(ctx context.Context, nt Notifier, q chan Notification) {
	for {
		select {
		case <-ctx.Done():
			return
		case n := <-q:
			d.deliver(ctx, nt, n)
		}
	}
}

func (d *Dispatcher) deliver(ctx context.Context, nt Notifier, n Notification) {
	wait := d.BaseBackoff
	for attempt := 1; ; attempt++ {
		actx, cancel := context.WithTimeout(ctx, d.Timeout)
		err := nt.Notify(actx, n)
		cancel()
		if err == nil {
			d.sent.Add(1)
			return
		}
		if attempt >= d.MaxAttempts || ctx.Err() != nil {
			d.failed.Add(1)
			if d.Log != nil {
				d.Log.Warn("alert notification failed", "notifier", nt.Name(), "alert", n.Alert.ID, "attempts", attempt, "err", err)
			}
			return
		}
		d.retries.Add(1)
		select {
		case <-ctx.Done():
			d.failed.Add(1)
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, d.MaxBackoff)
	}
}
