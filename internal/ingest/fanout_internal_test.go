package ingest

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/langstroth-ai/swarmwatch/internal/normalize"
)

func fanoutTraces(nAttrs, valLen, nSpans, eventsPerSpan int) ptrace.Traces {
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", "my-agent")
	for i := 0; i < nAttrs; i++ {
		rs.Resource().Attributes().PutStr(fmt.Sprintf("k%03d", i), strings.Repeat("v", valLen))
	}
	ss := rs.ScopeSpans().AppendEmpty()
	for i := 0; i < nSpans; i++ {
		sp := ss.Spans().AppendEmpty()
		sp.SetTraceID(pcommon.TraceID{1})
		sp.SetSpanID(pcommon.SpanID{byte(i), byte(i >> 8), byte(i >> 16), 1})
		for e := 0; e < eventsPerSpan; e++ {
			sp.Events().AppendEmpty().SetName("e")
		}
	}
	return td
}

// allocated returns the bytes f allocates.
func allocated(f func()) uint64 {
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

// The memory amplification a request can cause through resource copies
// is bounded: an ~8 KiB resource over the record limit is refused (it
// would cost hundreds of MiB to normalise), and normalising the largest
// request that is accepted allocates at most a small multiple of
// MaxResourceFanout plus a per-record constant.
func TestResourceFanoutBound(t *testing.T) {
	// The amplification attack: an ~8 KiB resource on 20000 tiny spans.
	attack := fanoutTraces(100, 75, DefaultMaxRecords-1, 0)
	if err := checkTraces(attack); err == nil || !strings.Contains(err.Error(), "exceed") {
		t.Fatalf("attack accepted: %v", err)
	}
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	for i := 0; i < 100; i++ {
		rl.Resource().Attributes().PutStr(fmt.Sprintf("k%03d", i), strings.Repeat("v", 75))
	}
	lrs := rl.ScopeLogs().AppendEmpty().LogRecords()
	for i := 0; i < DefaultMaxRecords-1; i++ {
		lrs.AppendEmpty()
	}
	if err := checkLogs(ld); err == nil {
		t.Fatal("log attack accepted")
	}

	const perRecord = 2 << 10 // a record's own fields and maps, without resource copies
	for _, c := range []struct {
		name                   string
		nAttrs, valLen, events int
	}{
		{"many small attributes", 200, 8, 0},
		{"few large attributes", 4, 2000, 0},
		{"span events", 100, 40, 3},
	} {
		td := fanoutTraces(c.nAttrs, c.valLen, 1, c.events)
		cost := resourceCost(td.ResourceSpans().At(0).Resource().Attributes())
		copies := 1
		if c.events > 0 {
			copies += 1 + c.events
		}
		n := min(MaxResourceFanout/(cost*copies), DefaultMaxRecords/(1+c.events))
		td = fanoutTraces(c.nAttrs, c.valLen, n, c.events)
		if err := checkTraces(td); err != nil {
			t.Fatalf("%s: largest request refused: %v", c.name, err)
		}
		if err := checkTraces(fanoutTraces(c.nAttrs, c.valLen, n+DefaultMaxRecords/10, c.events)); err == nil && n+DefaultMaxRecords/10 <= DefaultMaxRecords/(1+c.events) {
			t.Errorf("%s: a request over the budget was accepted", c.name)
		}
		records := uint64(n * (1 + c.events))
		got := allocated(func() { _ = normalize.TracesBatch(td) })
		limit := 3*uint64(MaxResourceFanout) + perRecord*records
		t.Logf("%s: %d spans, resource cost %d B, normalise allocated %d MiB (bound %d MiB)", c.name, n, cost, got>>20, limit>>20)
		if got > limit {
			t.Errorf("%s: normalising allocated %d bytes, bound %d", c.name, got, limit)
		}
	}
}
