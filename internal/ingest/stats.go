package ingest

import (
	"strings"
	"sync/atomic"
)

// Reject reasons, as exported on /metrics.
const (
	ReasonUnauthorized = "unauthorized"
	ReasonOverloaded   = "overloaded"
	ReasonDiskLow      = "disk_low"
	ReasonTooLarge     = "too_large"
	ReasonInvalid      = "invalid"
	ReasonStoreError   = "store_error"
	ReasonTimeout      = "timeout" // the request message did not arrive within the read timeout
)

var reasons = []string{ReasonUnauthorized, ReasonOverloaded, ReasonDiskLow, ReasonTooLarge, ReasonInvalid, ReasonStoreError, ReasonTimeout}

var signalNames = [...]string{signalTraces: "traces", signalMetrics: "metrics", signalLogs: "logs"}

type counters struct {
	accepted [3]atomic.Int64
	rejected [3][7]atomic.Int64
}

func (c *counters) reject(sig signal, reason string) {
	for i, r := range reasons {
		if r == reason {
			c.rejected[sig][i].Add(1)
			return
		}
	}
}

// signalOf maps a gRPC method to its signal.
func signalOf(method string) (signal, bool) {
	switch {
	case strings.Contains(method, ".trace.v1."):
		return signalTraces, true
	case strings.Contains(method, ".metrics.v1."):
		return signalMetrics, true
	case strings.Contains(method, ".logs.v1."):
		return signalLogs, true
	}
	return 0, false
}

// Stats is a snapshot of the receiver's counters.
type Stats struct {
	Accepted map[string]int64    // signal -> requests
	Rejected map[[2]string]int64 // {signal, reason} -> requests
	InFlight int
	Limit    int
}

// Stats returns the counters so far.
func (r *Receiver) Stats() Stats {
	s := Stats{Accepted: map[string]int64{}, Rejected: map[[2]string]int64{}, InFlight: len(r.slots), Limit: cap(r.slots)}
	for sig, name := range signalNames {
		s.Accepted[name] = r.stats.accepted[sig].Load()
		for i, reason := range reasons {
			if n := r.stats.rejected[sig][i].Load(); n > 0 {
				s.Rejected[[2]string{name, reason}] = n
			}
		}
	}
	return s
}
