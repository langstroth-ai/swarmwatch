package pipeline_test

import (
	"context"
	"testing"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
	"github.com/langstroth-ai/swarmwatch/internal/pipeline"
	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/store/sqlite"
)

// Retention prunes rows older than a cutoff, so a record stamped far in
// the future is kept forever, keeps its run "active" and shows a negative
// stall. Times beyond the allowed clock skew are clamped to receive time.
func TestFarFutureTimestampsClamped(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	p := pipeline.New(st, redact.Policy{}, nil)
	p.Now = func() time.Time { return now }
	future := now.Add(100 * 365 * 24 * time.Hour)
	b := model.Batch{
		Spans: []model.Span{{TraceID: "t1", SpanID: "s1", Name: "chat", Kind: model.KindChat, Runtime: "my-agent",
			SessionID: "sess", Start: future, End: future}},
		Events:  []model.Event{{Name: "x", Runtime: "my-agent", Time: future, SessionID: "sess"}},
		Metrics: []model.MetricPoint{{Name: "m", Runtime: "my-agent", Time: future, Value: 1}},
	}
	if err := p.Write(ctx, b); err != nil {
		t.Fatal(err)
	}
	limit := now.Add(pipeline.MaxClockSkew).UnixNano()
	for _, q := range []string{
		`SELECT MAX(start_ns) FROM spans`, `SELECT MAX(end_ns) FROM spans`,
		`SELECT MAX(time_ns) FROM events`, `SELECT MAX(time_ns) FROM metric_points`,
	} {
		var v int64
		if err := st.DB().QueryRow(q).Scan(&v); err != nil {
			t.Fatal(q, err)
		}
		if v > limit {
			t.Errorf("%s = %s, beyond now+skew", q, time.Unix(0, v).UTC())
		}
	}
}
