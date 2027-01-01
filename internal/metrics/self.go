package metrics

import (
	"context"
	"time"

	dto "github.com/prometheus/client_model/go"
)

// SelfCatalog is swarmwatch's own health: ingest admission, assembly
// backlog, storage, disk, backups and notification delivery
// (docs/adr/0006-resilience.md). The values come from the running server
// through an ExtraSource.
var SelfCatalog = []Desc{
	{"swarmwatch_ingest_requests_accepted_total", "OTLP export requests accepted, by signal.", dto.MetricType_COUNTER, []string{"signal"}},
	{"swarmwatch_ingest_requests_rejected_total", "OTLP export requests refused, by signal and reason (unauthorized, overloaded, disk_low, too_large, invalid, store_error, timeout).", dto.MetricType_COUNTER, []string{"signal", "reason"}},
	{"swarmwatch_ingest_inflight", "OTLP export requests being processed.", dto.MetricType_GAUGE, nil},
	{"swarmwatch_ingest_inflight_limit", "Most OTLP export requests admitted at once.", dto.MetricType_GAUGE, nil},
	{"swarmwatch_assembly_pending_sessions", "Sessions with stored records not yet assembled.", dto.MetricType_GAUGE, nil},
	{"swarmwatch_assembly_lag_seconds", "Age of the oldest unassembled session mark.", dto.MetricType_GAUGE, nil},
	{"swarmwatch_db_size_bytes", "Database file size including its WAL.", dto.MetricType_GAUGE, nil},
	{"swarmwatch_disk_free_bytes", "Free bytes on the data volume.", dto.MetricType_GAUGE, nil},
	{"swarmwatch_disk_total_bytes", "Size of the data volume.", dto.MetricType_GAUGE, nil},
	{"swarmwatch_disk_low", "1 while ingest is refused for low disk space.", dto.MetricType_GAUGE, nil},
	{"swarmwatch_backup_last_success_timestamp_seconds", "When the newest backup was taken (unix seconds; 0 = never).", dto.MetricType_GAUGE, nil},
	{"swarmwatch_backup_interval_seconds", "Configured time between scheduled backups.", dto.MetricType_GAUGE, nil},
	{"swarmwatch_backup_failures_total", "Scheduled backups that failed or were skipped.", dto.MetricType_COUNTER, nil},
	{"swarmwatch_alert_notifications_total", "Alert notification deliveries by result (sent, retried, failed, dropped).", dto.MetricType_COUNTER, []string{"result"}},
}

func init() { Catalog = append(Catalog, SelfCatalog...) }

// Combine merges extra sources; a failing source is skipped so the rest
// still export.
func Combine(srcs ...ExtraSource) ExtraSource {
	return func(ctx context.Context, now time.Time) ([]Sample, error) {
		var out []Sample
		for _, s := range srcs {
			if s == nil {
				continue
			}
			ss, err := s(ctx, now)
			if err != nil {
				continue
			}
			out = append(out, ss...)
		}
		return out, nil
	}
}
