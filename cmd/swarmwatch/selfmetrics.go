package main

import (
	"context"
	"os"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/alert"
	"github.com/langstroth-ai/swarmwatch/internal/backup"
	"github.com/langstroth-ai/swarmwatch/internal/diskguard"
	"github.com/langstroth-ai/swarmwatch/internal/ingest"
	"github.com/langstroth-ai/swarmwatch/internal/metrics"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// selfSource exports the server's own health on /metrics
// (metrics.SelfCatalog). Every field may be nil.
type selfSource struct {
	recv    *ingest.Receiver
	st      *sqlite.Store
	disk    *diskguard.Guard
	backups *backup.Runner
	disp    *alert.Dispatcher
}

func (s *selfSource) Samples(ctx context.Context, now time.Time) ([]metrics.Sample, error) {
	var out []metrics.Sample
	add := func(name string, v float64, labels ...string) {
		out = append(out, metrics.Sample{Name: name, Value: v, Labels: labels})
	}
	if s.recv != nil {
		st := s.recv.Stats()
		for sig, n := range st.Accepted {
			add("swarmwatch_ingest_requests_accepted_total", float64(n), sig)
		}
		for k, n := range st.Rejected {
			add("swarmwatch_ingest_requests_rejected_total", float64(n), k[0], k[1])
		}
		add("swarmwatch_ingest_inflight", float64(st.InFlight))
		add("swarmwatch_ingest_inflight_limit", float64(st.Limit))
	}
	if s.st != nil {
		if n, oldest, err := s.st.PendingStats(ctx); err == nil {
			add("swarmwatch_assembly_pending_sessions", float64(n))
			lag := 0.0
			if !oldest.IsZero() {
				lag = max(0, now.Sub(oldest).Seconds())
			}
			add("swarmwatch_assembly_lag_seconds", lag)
		}
		if p := s.st.Path(); p != ":memory:" {
			var size int64
			for _, f := range []string{p, p + "-wal"} {
				if fi, err := os.Stat(f); err == nil {
					size += fi.Size()
				}
			}
			add("swarmwatch_db_size_bytes", float64(size))
		}
	}
	if s.disk != nil && s.disk.Err() == nil {
		free, total := s.disk.Free()
		add("swarmwatch_disk_free_bytes", float64(free))
		add("swarmwatch_disk_total_bytes", float64(total))
		low := 0.0
		if s.disk.Low() {
			low = 1
		}
		add("swarmwatch_disk_low", low)
	}
	if s.backups != nil {
		last := 0.0
		if t := s.backups.Last(); !t.IsZero() {
			last = float64(t.Unix())
		}
		add("swarmwatch_backup_last_success_timestamp_seconds", last)
		add("swarmwatch_backup_interval_seconds", s.backups.Interval.Seconds())
		add("swarmwatch_backup_failures_total", float64(s.backups.Failures()))
	}
	if s.disp != nil {
		ds := s.disp.Stats()
		add("swarmwatch_alert_notifications_total", float64(ds.Sent), "sent")
		add("swarmwatch_alert_notifications_total", float64(ds.Retries), "retried")
		add("swarmwatch_alert_notifications_total", float64(ds.Failed), "failed")
		add("swarmwatch_alert_notifications_total", float64(ds.Dropped), "dropped")
	}
	return out, nil
}
